#!/usr/bin/env python3
"""在两个网络命名空间里端到端测试 wgt：nginx + wgt-server + 内核 WireGuard ⇄ wgt-client。

需要 root，依赖 wg、nginx、openssl、iperf3、tcpdump、tshark、curl。
所有改动都限制在命名空间和临时目录内；唯一的宿主机文件是 /etc/netns/<ns>/hosts，结束时删除。
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass, field
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]

SERVER_NS = "wgt-e2e-srv"
CLIENT_NS = "wgt-e2e-cli"
SERVER_VETH = "veth-srv"
CLIENT_VETH = "veth-cli"
SERVER_IP = "192.0.2.1"
CLIENT_IP = "192.0.2.2"
VETH_PREFIX = 24

DOMAIN = "vpn.e2e.test"
SECRET_PATH = "/e2e-secret-path"
BACKEND_ADDR = "127.0.0.1:18080"

WG_PORT = 51820
TUNNEL_SERVER_IP = "10.66.0.1"
TUNNEL_CLIENT_IP = "10.66.0.2"


@dataclass(frozen=True)
class ServerSite:
    """一台 wgt 服务器：独立的 wg 网卡、wgt-server、nginx vhost 和管理 socket。"""

    name: str
    domain: str
    secret_path: str
    backend_addr: str
    wg_interface: str
    wg_port: int
    tunnel_server_ip: str
    tunnel_prefix: int = 24

    @property
    def tunnel_cidr(self) -> str:
        return f"{self.tunnel_server_ip}/{self.tunnel_prefix}"

    @property
    def tunnel_network(self) -> str:
        base = self.tunnel_server_ip.rsplit(".", 1)[0]
        return f"{base}.0/{self.tunnel_prefix}"


# SITE_SG 是主服务器，SITE_JP 用来测试客户端在两台服务器之间切换。
SITE_SG = ServerSite(
    name="sg",
    domain=DOMAIN,
    secret_path=SECRET_PATH,
    backend_addr=BACKEND_ADDR,
    wg_interface="wg0",
    wg_port=WG_PORT,
    tunnel_server_ip=TUNNEL_SERVER_IP,
)
SITE_JP = ServerSite(
    name="jp",
    domain="vpn2.e2e.test",
    secret_path="/e2e-secret-path-2",
    backend_addr="127.0.0.1:18081",
    wg_interface="wg1",
    wg_port=51822,
    tunnel_server_ip="10.67.0.1",
)

# 限速检查：iperf3 测得的吞吐与限额的允许偏差。
LIMIT_MBPS = 20
LIMIT_TOLERANCE = 0.15
LIMIT_IPERF_SECONDS = 6

# 基线：不经过 wgt 的原版内核 WireGuard，走 UDP。
BASELINE_PORT = 51821
BASELINE_SERVER_IP = "10.77.0.1"
BASELINE_CLIENT_IP = "10.77.0.2"

# 只能经隧道到达的地址，用于验证全局路由。
REMOTE_ONLY_IP = "198.51.100.1"

# Chrome 的 JA4 中间段（密码套件哈希）是稳定的，可以用来判断 ClientHello 是否像 Chrome。
CHROME_JA4_CIPHER_HASH = "8daaf6152771"

CONNECT_TIMEOUT = 20.0

# 保活检查：空闲时间要超过 nginx 模板里的 proxy_read_timeout（60s），证明 ping/pong 能刷新它。
# 客户端消失后，服务端内核 WireGuard 还会重试握手约 105 秒（等 15s 没回应后重试 90s），
# 这些包同样刷新读超时，所以僵死连接约在 105 + 60 秒后被回收，再留出余量。
IDLE_SECONDS = 75
STALE_RECLAIM_TIMEOUT = 200.0
STALE_RECOVERY_TIMEOUT = 120.0

# wgt-server 每接受一条连接记一行这样的日志，用来数重连次数。
SERVER_CONNECT_LOG = 'msg="client connected"'

# user list 输出里 ONLINE 是第 4 列。
USER_LIST_ONLINE_COLUMN = 3

PERF_SCENARIOS: list[tuple[str, str | None]] = [
    ("clean link", None),
    ("50ms RTT", "delay 25ms"),
    ("50ms RTT + 1% loss", "delay 25ms loss 1%"),
    ("50ms RTT + 3% loss", "delay 25ms loss 3%"),
]
IPERF_SECONDS = 10


@dataclass
class CheckResult:
    name: str
    passed: bool
    detail: str = ""


@dataclass
class Context:
    workdir: Path
    bin_dir: Path
    processes: list[subprocess.Popen] = field(default_factory=list)
    results: list[CheckResult] = field(default_factory=list)
    perf_rows: list[tuple[str, str, float | None, float | None]] = field(
        default_factory=list
    )

    def record(self, name: str, passed: bool, detail: str = "") -> None:
        self.results.append(CheckResult(name, passed, detail))
        mark = "PASS" if passed else "FAIL"
        print(f"[{mark}] {name}" + (f" — {detail}" if detail else ""), flush=True)


def run(
    cmd: list[str], ns: str | None = None, check: bool = True, env: dict | None = None
) -> str:
    """执行命令（可选地在命名空间内），返回 stdout。"""
    if ns is not None:
        cmd = ["ip", "netns", "exec", ns, *cmd]

    completed = subprocess.run(
        cmd, capture_output=True, text=True, env=env, check=False
    )
    if check and completed.returncode != 0:
        raise RuntimeError(
            f"command failed: {' '.join(cmd)}\n{completed.stdout}{completed.stderr}"
        )

    return completed.stdout


def start(
    ctx: Context, cmd: list[str], ns: str, log_name: str, env: dict | None = None
) -> subprocess.Popen:
    """在命名空间内启动后台进程，输出写到工作目录下的日志文件。"""
    # 子进程继承了文件描述符，父进程这边可以立即关闭。
    with open(ctx.workdir / log_name, "w") as log_file:
        process = subprocess.Popen(
            ["ip", "netns", "exec", ns, *cmd],
            stdout=log_file,
            stderr=subprocess.STDOUT,
            env=env,
        )
    ctx.processes.append(process)
    return process


def stop(process: subprocess.Popen) -> None:
    if process.poll() is not None:
        return

    process.send_signal(signal.SIGTERM)
    try:
        process.wait(timeout=10)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


def wait_until(predicate, timeout: float, interval: float = 0.2) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(interval)
    return False


def can_ping(ns: str, target: str) -> bool:
    completed = subprocess.run(
        ["ip", "netns", "exec", ns, "ping", "-c", "1", "-W", "1", target],
        capture_output=True,
        check=False,
    )
    return completed.returncode == 0


# ---------- 拓扑 ----------


def cleanup_topology() -> None:
    for ns in (SERVER_NS, CLIENT_NS):
        subprocess.run(["ip", "netns", "del", ns], capture_output=True, check=False)
        shutil.rmtree(Path("/etc/netns") / ns, ignore_errors=True)

    # /etc/netns 可能是本脚本创建的，空了就删掉，不在宿主机上留痕迹。
    netns_dir = Path("/etc/netns")
    if netns_dir.is_dir() and not any(netns_dir.iterdir()):
        netns_dir.rmdir()


def setup_topology() -> None:
    cleanup_topology()

    run(["ip", "netns", "add", SERVER_NS])
    run(["ip", "netns", "add", CLIENT_NS])
    run(
        [
            "ip",
            "link",
            "add",
            SERVER_VETH,
            "netns",
            SERVER_NS,
            "type",
            "veth",
            "peer",
            CLIENT_VETH,
            "netns",
            CLIENT_NS,
        ]
    )

    for ns, dev, addr in (
        (SERVER_NS, SERVER_VETH, SERVER_IP),
        (CLIENT_NS, CLIENT_VETH, CLIENT_IP),
    ):
        run(["ip", "link", "set", "lo", "up"], ns=ns)
        run(["ip", "addr", "add", f"{addr}/{VETH_PREFIX}", "dev", dev], ns=ns)
        run(["ip", "link", "set", dev, "up"], ns=ns)
        run(["sysctl", "-q", "-w", "net.ipv4.tcp_congestion_control=bbr"], ns=ns)

    run(["ip", "addr", "add", f"{REMOTE_ONLY_IP}/32", "dev", "lo"], ns=SERVER_NS)

    # 客户端命名空间里的域名解析：ip netns exec 会把 /etc/netns/<ns>/hosts 绑定挂载到 /etc/hosts。
    hosts_dir = Path("/etc/netns") / CLIENT_NS
    hosts_dir.mkdir(parents=True, exist_ok=True)
    (hosts_dir / "hosts").write_text(
        f"127.0.0.1 localhost\n{SERVER_IP} {SITE_SG.domain}\n{SERVER_IP} {SITE_JP.domain}\n"
    )


# ---------- 服务端 ----------


def setup_server_wireguard(ctx: Context, site: ServerSite) -> str:
    """创建内核 WG 网卡（不加 peer，由 wgt-server 管理），并只允许回环访问 WG 端口；返回服务端公钥。"""
    private_key = run(["wg", "genkey"]).strip()
    key_file = ctx.workdir / f"{site.name}-server.key"
    key_file.write_text(private_key + "\n")
    key_file.chmod(0o600)

    dev = site.wg_interface
    run(["ip", "link", "add", dev, "type", "wireguard"], ns=SERVER_NS)
    run(
        [
            "wg",
            "set",
            dev,
            "listen-port",
            str(site.wg_port),
            "private-key",
            str(key_file),
        ],
        ns=SERVER_NS,
    )
    run(["ip", "addr", "add", site.tunnel_cidr, "dev", dev], ns=SERVER_NS)
    run(["ip", "link", "set", dev, "up"], ns=SERVER_NS)
    run(
        [
            "iptables",
            "-I",
            "INPUT",
            "-p",
            "udp",
            "--dport",
            str(site.wg_port),
            "!",
            "-i",
            "lo",
            "-j",
            "DROP",
        ],
        ns=SERVER_NS,
    )

    return run_with_input(["wg", "pubkey"], private_key)


def run_with_input(cmd: list[str], stdin: str) -> str:
    return subprocess.run(
        cmd, input=stdin, capture_output=True, text=True, check=True
    ).stdout.strip()


def render_site(ctx: Context, site: ServerSite, site_root: Path) -> tuple[str, str]:
    """为一台服务器生成自签证书并渲染 nginx 站点配置，返回（配置内容, 证书指纹）。"""
    tls_dir = ctx.workdir / f"tls-{site.name}"
    pin = run(
        [
            str(REPO_ROOT / "deploy/nginx/gen-selfsigned-cert.sh"),
            site.domain,
            str(tls_dir),
        ]
    ).strip()

    template = (REPO_ROOT / "deploy/nginx/wgt.conf.template").read_text()
    replacements = {
        "__DOMAIN__": site.domain,
        "__SECRET_PATH__": site.secret_path,
        "__CERT__": str(tls_dir / f"{site.domain}.crt"),
        "__KEY__": str(tls_dir / f"{site.domain}.key"),
        "__BACKEND__": site.backend_addr,
        "__SITE_ROOT__": str(site_root),
        "__HTTP_PORT__": "80",
        "__HTTPS_PORT__": "443",
    }
    for placeholder, value in replacements.items():
        template = template.replace(placeholder, value)

    return template, pin


def setup_nginx(ctx: Context, sites: list[ServerSite]) -> dict[str, str]:
    """在服务端命名空间启动 nginx，每台服务器一个按 SNI 区分的 vhost；返回各服务器的证书指纹。"""
    site_root = ctx.workdir / "site"
    shutil.copytree(REPO_ROOT / "deploy/nginx/site", site_root)

    nginx_dir = ctx.workdir / "nginx"
    nginx_dir.mkdir()
    pins = {}
    includes = []
    for index, site in enumerate(sites):
        config, pins[site.name] = render_site(ctx, site, site_root)
        # 模板开头的 limit zone 和 map 只能定义一次，后面的 vhost 只保留 server 块（共用同一组 zone）。
        if index > 0:
            config = config[config.index("server {") :]
        conf_path = nginx_dir / f"{site.name}.conf"
        conf_path.write_text(config)
        includes.append(f"    include {conf_path};")

    include_lines = "\n".join(includes)
    (nginx_dir / "nginx.conf").write_text(f"""
user root;
worker_processes 2;
pid {nginx_dir}/nginx.pid;
error_log {nginx_dir}/error.log;
events {{ worker_connections 1024; }}
http {{
    include /etc/nginx/mime.types;
    access_log {nginx_dir}/access.log;
    client_body_temp_path {nginx_dir}/client_body;
    proxy_temp_path {nginx_dir}/proxy;
    fastcgi_temp_path {nginx_dir}/fastcgi;
    uwsgi_temp_path {nginx_dir}/uwsgi;
    scgi_temp_path {nginx_dir}/scgi;
{include_lines}
}}
""")

    run(["nginx", "-t", "-c", str(nginx_dir / "nginx.conf")], ns=SERVER_NS)
    run(["nginx", "-c", str(nginx_dir / "nginx.conf")], ns=SERVER_NS)
    return pins


def stop_nginx(ctx: Context) -> None:
    pid_file = ctx.workdir / "nginx/nginx.pid"
    if pid_file.exists():
        subprocess.run(
            ["kill", "-QUIT", pid_file.read_text().strip()],
            capture_output=True,
            check=False,
        )


def write_server_config(
    ctx: Context, site: ServerSite, server_pubkey: str, pin: str, allowed_ips: list[str]
) -> Path:
    path = ctx.workdir / f"server-{site.name}.json"
    path.write_text(
        json.dumps(
            {
                "listen_addr": site.backend_addr,
                "path": site.secret_path,
                "wireguard_addr": f"127.0.0.1:{site.wg_port}",
                "wireguard_interface": site.wg_interface,
                "tunnel_cidr": site.tunnel_cidr,
                "users": [],
                "client_defaults": {
                    "url": f"wss://{site.domain}{site.secret_path}",
                    "cert_pin_sha256": pin,
                    "wireguard_public_key": server_pubkey,
                    "allowed_ips": allowed_ips,
                },
            },
            indent=2,
        )
    )
    path.chmod(0o600)
    return path


def server_env(ctx: Context, site: ServerSite) -> dict:
    """每台 wgt-server 用自己的管理 socket，user 命令通过它通知对应的服务重新加载。"""
    env = dict(os.environ)
    env["WGT_ADMIN_SOCKET"] = str(ctx.workdir / f"admin-{site.name}.sock")
    return env


def start_server(
    ctx: Context, site: ServerSite, server_config: Path, log_name: str
) -> subprocess.Popen:
    process = start(
        ctx,
        [str(ctx.bin_dir / "wgt-server"), "run", "-config", str(server_config)],
        SERVER_NS,
        log_name,
        env=server_env(ctx, site),
    )
    admin_socket = Path(server_env(ctx, site)["WGT_ADMIN_SOCKET"])
    if not wait_until(admin_socket.exists, 5):
        raise RuntimeError(f"wgt-server {site.name} admin socket did not appear")
    return process


def server_cli(
    ctx: Context, site: ServerSite, server_config: Path, *args: str, check: bool = True
) -> str:
    """在服务端命名空间执行 wgt-server 子命令，-config 自动插在子命令参数最前面。"""
    command, *rest = args
    if command == "user":
        cmd = ["user", rest[0], "-config", str(server_config), *rest[1:]]
    else:
        cmd = [command, *rest]
    return run(
        [str(ctx.bin_dir / "wgt-server"), *cmd],
        ns=SERVER_NS,
        check=check,
        env=server_env(ctx, site),
    )


def user_add(ctx: Context, site: ServerSite, server_config: Path, user_id: str) -> Path:
    """用 wgt-server user add 建用户：自动分配地址、加 WG peer、通知运行中的服务。"""
    client_config = ctx.workdir / f"{site.name}-{user_id}.json"
    server_cli(
        ctx, site, server_config, "user", "add", "-out", str(client_config), user_id
    )
    return client_config


# ---------- 客户端 ----------


def client_env(ctx: Context) -> dict:
    env = dict(os.environ)
    env["WGT_CONTROL_SOCKET"] = str(ctx.workdir / "control.sock")
    return env


def client_cli(ctx: Context, *args: str, check: bool = True) -> str:
    return run(
        [str(ctx.bin_dir / "wgt-client"), *args],
        ns=CLIENT_NS,
        check=check,
        env=client_env(ctx),
    )


def client_config_dir(ctx: Context) -> Path:
    return ctx.workdir / "client-config"


def start_client_daemon(ctx: Context, log_name: str) -> subprocess.Popen:
    process = start(
        ctx,
        [
            str(ctx.bin_dir / "wgt-client"),
            "run",
            "-config-dir",
            str(client_config_dir(ctx)),
        ],
        CLIENT_NS,
        log_name,
        env=client_env(ctx),
    )
    socket_path = ctx.workdir / "control.sock"
    if not wait_until(socket_path.exists, 5):
        raise RuntimeError("wgt-client control socket did not appear")
    return process


def client_state(ctx: Context) -> str:
    output = client_cli(ctx, "status", check=False)
    for line in output.splitlines():
        if line.startswith("state:"):
            return line.split(":", 1)[1].strip()
    return ""


# ---------- 检查项 ----------


def check_probing(ctx: Context) -> None:
    """主动探测：秘密路径和任意不存在路径的 404 必须一致，首页是伪装站点。"""
    curl = [
        "curl",
        "-sk",
        "--resolve",
        f"{DOMAIN}:443:{SERVER_IP}",
        "-o",
        "-",
        "-w",
        "\n%{http_code}",
    ]
    base = f"https://{DOMAIN}"

    home = run([*curl, f"{base}/"], ns=CLIENT_NS)
    ctx.record(
        "probe: homepage serves decoy site", home.endswith("200") and "Welcome" in home
    )

    missing = run([*curl, f"{base}/no-such-page"], ns=CLIENT_NS)
    secret = run([*curl, f"{base}{SECRET_PATH}"], ns=CLIENT_NS)
    upgrade_headers = [
        "-H",
        "Connection: Upgrade",
        "-H",
        "Upgrade: websocket",
        "-H",
        "Sec-WebSocket-Version: 13",
        "-H",
        "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==",
    ]
    secret_upgrade = run(
        [*curl, *upgrade_headers, "--http1.1", f"{base}{SECRET_PATH}"], ns=CLIENT_NS
    )
    bad_token = run(
        [
            *curl,
            *upgrade_headers,
            "--http1.1",
            "-H",
            "Authorization: Bearer alice.1.AAAA.BBBB",
            f"{base}{SECRET_PATH}",
        ],
        ns=CLIENT_NS,
    )

    ctx.record(
        "probe: secret path without token == generic 404",
        secret == missing and missing.endswith("404"),
        missing.splitlines()[-1],
    )
    ctx.record(
        "probe: websocket upgrade without token == generic 404",
        secret_upgrade == missing,
    )
    ctx.record("probe: forged token == generic 404", bad_token == missing)

    headers_missing = run(
        [
            "curl",
            "-skI",
            "--resolve",
            f"{DOMAIN}:443:{SERVER_IP}",
            f"{base}/no-such-page",
        ],
        ns=CLIENT_NS,
    )
    headers_secret = run(
        [
            "curl",
            "-skI",
            "--resolve",
            f"{DOMAIN}:443:{SERVER_IP}",
            f"{base}{SECRET_PATH}",
        ],
        ns=CLIENT_NS,
    )
    ctx.record(
        "probe: 404 headers identical (except Date)",
        strip_date(headers_missing) == strip_date(headers_secret),
    )

    udp_probe = subprocess.run(
        [
            "ip",
            "netns",
            "exec",
            CLIENT_NS,
            "bash",
            "-c",
            f"echo probe > /dev/udp/{SERVER_IP}/{WG_PORT}",
        ],
        capture_output=True,
        check=False,
    )
    counters = run(["iptables", "-L", "INPUT", "-v", "-n", "-x"], ns=SERVER_NS)
    dropped = any(
        f"dpt:{WG_PORT}" in line and line.split()[0] != "0"
        for line in counters.splitlines()
    )
    ctx.record(
        "probe: external UDP to WireGuard port is dropped",
        udp_probe.returncode == 0 and dropped,
    )


def strip_date(headers: str) -> str:
    """去掉每次请求都不同的 Date 头，便于比较两次响应。"""
    return "\n".join(
        line for line in headers.splitlines() if not line.lower().startswith("date:")
    )


def check_tunnel_basic(ctx: Context, client_config: Path) -> subprocess.Popen:
    """旧版单服务器配置自动迁移，导入、连接、状态查询。"""
    config_dir = client_config_dir(ctx)
    config_dir.mkdir(mode=0o700)
    legacy = config_dir / "client.json"
    shutil.copy(client_config, legacy)

    daemon = start_client_daemon(ctx, "client.log")

    servers = client_cli(ctx, "list")
    ctx.record(
        "client: legacy client.json migrated to a named server",
        DOMAIN in servers
        and not legacy.exists()
        and (config_dir / "client.json.migrated").exists(),
        servers.strip().replace("\n", " | "),
    )

    status_before = client_cli(ctx, "status")
    ctx.record(
        "client: status before connect shows disconnected",
        "disconnected" in status_before,
    )

    client_cli(ctx, "import", str(client_config))
    imported = config_dir / "servers" / f"{DOMAIN}.json"
    ctx.record(
        "client: import writes servers/<domain>.json with mode 0600",
        imported.exists() and (imported.stat().st_mode & 0o777) == 0o600,
    )

    started = time.monotonic()
    client_cli(ctx, "connect")
    connected = wait_until(
        lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT
    )
    ctx.record(
        "tunnel: ping server through wss tunnel",
        connected,
        f"{time.monotonic() - started:.1f}s to first ping",
    )

    ctx.record(
        "client: status reports connected",
        wait_until(lambda: client_state(ctx) == "connected", 10),
    )
    return daemon


def check_wire_traffic(ctx: Context) -> None:
    """抓包确认线上只有 TCP 443，没有 UDP；并检查 ClientHello 的 JA4 指纹像 Chrome。"""
    pcap = ctx.workdir / "wire.pcap"
    capture = start(
        ctx,
        ["tcpdump", "-i", SERVER_VETH, "-w", str(pcap), "-U", "not arp"],
        SERVER_NS,
        "tcpdump.log",
    )
    time.sleep(1)

    # 断开重连一次，抓到新的 TLS 握手。
    client_cli(ctx, "disconnect")
    client_cli(ctx, "connect")
    wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)
    run(["ping", "-c", "20", "-i", "0.05", TUNNEL_SERVER_IP], ns=CLIENT_NS)
    time.sleep(1)
    stop(capture)

    udp_packets = run(
        ["tshark", "-r", str(pcap), "-Y", "udp", "-T", "fields", "-e", "frame.number"]
    ).split()
    ctx.record(
        "wire: no UDP packets on the wire",
        not udp_packets,
        f"{len(udp_packets)} udp packets",
    )

    port_pairs = run(
        [
            "tshark",
            "-r",
            str(pcap),
            "-Y",
            "tcp",
            "-T",
            "fields",
            "-e",
            "tcp.srcport",
            "-e",
            "tcp.dstport",
        ]
    ).splitlines()
    non_https = [pair for pair in port_pairs if "443" not in pair.split()]
    ctx.record(
        "wire: every TCP packet is to/from port 443",
        bool(port_pairs) and not non_https,
        f"{len(port_pairs)} tcp packets, {len(non_https)} on other ports",
    )

    ja4_values = run(
        [
            "tshark",
            "-r",
            str(pcap),
            "-Y",
            "tls.handshake.type == 1",
            "-T",
            "fields",
            "-e",
            "tls.handshake.ja4",
        ]
    ).split()
    ja4 = ja4_values[0] if ja4_values else ""
    ctx.record(
        "wire: ClientHello JA4 matches Chrome cipher fingerprint",
        CHROME_JA4_CIPHER_HASH in ja4 and ja4.startswith("t13d") and ja4[8:10] == "h2",
        ja4,
    )

    sni = run(
        [
            "tshark",
            "-r",
            str(pcap),
            "-Y",
            "tls.handshake.type == 1",
            "-T",
            "fields",
            "-e",
            "tls.handshake.extensions_server_name",
        ]
    ).split()
    ctx.record(
        "wire: SNI is the configured domain", sni[:1] == [DOMAIN], ",".join(sni[:1])
    )


def check_user_stats(ctx: Context, server_config: Path) -> None:
    """user list 和 top 能看到在线用户、来源 IP 和流量。"""
    run(["ping", "-c", "20", "-i", "0.05", TUNNEL_SERVER_IP], ns=CLIENT_NS)

    listing = server_cli(ctx, SITE_SG, server_config, "user", "list")
    alice_line = next(
        (line for line in listing.splitlines() if line.startswith("alice")), ""
    )
    ctx.record(
        "server: user list shows alice online with traffic",
        TUNNEL_CLIENT_IP in alice_line
        and " 1 " in alice_line
        and " 0 B" not in alice_line,
        alice_line,
    )

    pinger = start(
        ctx, ["ping", "-i", "0.05", TUNNEL_SERVER_IP], CLIENT_NS, "ping-top.log"
    )
    top = server_cli(ctx, SITE_SG, server_config, "top", "-count", "1")
    stop(pinger)
    top_line = next((line for line in top.splitlines() if line.startswith("alice")), "")
    ctx.record(
        "server: top shows alice from the real client IP with a live rate",
        CLIENT_IP in top_line and "bit/s" in top_line and " 0 bit/s" not in top_line,
        top_line,
    )


def iperf_rate(target: str, reverse: bool) -> float | None:
    """限速检查用的短时 iperf3，返回接收端吞吐（Mbit/s）。"""
    output = run(
        [
            "iperf3",
            "-c",
            target,
            "-t",
            str(LIMIT_IPERF_SECONDS),
            "-J",
            *(["-R"] if reverse else []),
        ],
        ns=CLIENT_NS,
        check=False,
    )
    try:
        report = json.loads(output)
        return report["end"]["sum_received"]["bits_per_second"] / 1e6
    except (json.JSONDecodeError, KeyError):
        print(f"[LIMIT] iperf3 failed: {output[:200]}", flush=True)
        return None


def within_limit(rate: float | None, limit: int) -> bool:
    return rate is not None and abs(rate - limit) <= limit * LIMIT_TOLERANCE


def check_limits(ctx: Context, server_config: Path) -> None:
    """单用户限速上下行都生效，在线修改立即生效，取消后 tc 规则和 IFB 网卡都被清掉。"""
    iperf_server = start(ctx, ["iperf3", "-s"], SERVER_NS, "iperf3-limit.log")
    time.sleep(1)

    try:
        server_cli(
            ctx, SITE_SG, server_config, "user", "limit", "alice", str(LIMIT_MBPS)
        )
        up = iperf_rate(TUNNEL_SERVER_IP, reverse=False)
        down = iperf_rate(TUNNEL_SERVER_IP, reverse=True)
        ctx.record(
            f"limit: {LIMIT_MBPS} Mbit/s applied to both directions",
            within_limit(up, LIMIT_MBPS) and within_limit(down, LIMIT_MBPS),
            f"up {format_rate(up).strip()} / down {format_rate(down).strip()} Mbit/s",
        )

        doubled = LIMIT_MBPS * 2
        server_cli(ctx, SITE_SG, server_config, "user", "limit", "alice", str(doubled))
        down = iperf_rate(TUNNEL_SERVER_IP, reverse=True)
        ctx.record(
            f"limit: live change to {doubled} Mbit/s takes effect",
            within_limit(down, doubled),
            f"down {format_rate(down).strip()} Mbit/s",
        )

        server_cli(ctx, SITE_SG, server_config, "user", "limit", "alice", "default")
        qdiscs = run(["tc", "qdisc", "show", "dev", SITE_SG.wg_interface], ns=SERVER_NS)
        ifb = run(
            ["ip", "link", "show", f"{SITE_SG.wg_interface}-ifb"],
            ns=SERVER_NS,
            check=False,
        )
        down = iperf_rate(TUNNEL_SERVER_IP, reverse=True)
        ctx.record(
            "limit: back to unlimited removes tc rules and the ifb device",
            "htb" not in qdiscs
            and not ifb
            and down is not None
            and down > doubled * 1.5,
            f"down {format_rate(down).strip()} Mbit/s",
        )
    finally:
        stop(iperf_server)


def online_sessions(ctx: Context, server_config: Path, user_id: str) -> int:
    """从 user list 读出用户的在线连接数；列之间至少两个空格，列内只有单个空格。"""
    listing = server_cli(ctx, SITE_SG, server_config, "user", "list")
    for line in listing.splitlines():
        fields = re.split(r"\s{2,}", line.strip())
        if fields[0] == user_id and len(fields) > USER_LIST_ONLINE_COLUMN:
            return int(fields[USER_LIST_ONLINE_COLUMN])

    raise RuntimeError(f"user {user_id} not found in user list:\n{listing}")


def check_idle_and_stale_sessions(ctx: Context, server_config: Path) -> None:
    """空闲连接靠 ping/pong 撑过 nginx 的读超时；客户端无声消失后，僵死连接被及时回收。"""
    server_log = ctx.workdir / f"server-{SITE_SG.name}.log"
    connects_before = server_log.read_text().count(SERVER_CONNECT_LOG)
    time.sleep(IDLE_SECONDS)
    reconnects = server_log.read_text().count(SERVER_CONNECT_LOG) - connects_before
    ctx.record(
        f"keepalive: idle tunnel survives {IDLE_SECONDS}s without reconnecting",
        reconnects == 0 and can_ping(CLIENT_NS, TUNNEL_SERVER_IP),
        f"{reconnects} reconnect(s)",
    )

    # 两端 veth 全部丢包：客户端发不出 FIN，服务端只能靠 nginx 的读超时发现连接已死。
    set_netem("loss 100%")
    started = time.monotonic()
    try:
        reclaimed = wait_until(
            lambda: online_sessions(ctx, server_config, "alice") == 0,
            STALE_RECLAIM_TIMEOUT,
            interval=2,
        )
        ctx.record(
            "keepalive: half-open connection is reclaimed after the client vanishes",
            reclaimed,
            f"{time.monotonic() - started:.0f}s",
        )
    finally:
        set_netem(None)

    started = time.monotonic()
    recovered = wait_until(
        lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), STALE_RECOVERY_TIMEOUT
    )
    sessions = online_sessions(ctx, server_config, "alice")
    ctx.record(
        "keepalive: tunnel back after the link recovers, one session online",
        recovered and sessions == 1,
        f"{time.monotonic() - started:.1f}s, {sessions} session(s)",
    )


def wg_peer_count(site: ServerSite) -> int:
    return len(run(["wg", "show", site.wg_interface, "peers"], ns=SERVER_NS).split())


def check_user_delete(ctx: Context, server_config: Path) -> None:
    """新增用户立即可用；删除后它的 peer 被移除、在线连接被断开，重连也被拒。"""
    bob_config = user_add(ctx, SITE_SG, server_config, "bob")
    client_cli(ctx, "import", "-name", "bob", str(bob_config))
    client_cli(ctx, "connect", "bob")
    bob_ip = json.loads(bob_config.read_text())["interface"]["addresses"][0].split("/")[
        0
    ]
    connected = wait_until(
        lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT
    )
    ctx.record(
        "server: user added while running can connect at once",
        connected and wg_peer_count(SITE_SG) == 2,
        f"bob got {bob_ip}",
    )

    server_cli(ctx, SITE_SG, server_config, "user", "del", "bob")
    kicked = wait_until(lambda: not can_ping(CLIENT_NS, TUNNEL_SERVER_IP), 10)
    time.sleep(3)
    status = client_cli(ctx, "status", check=False)
    ctx.record(
        "server: deleted user is kicked, its peer removed and reconnects rejected",
        kicked and wg_peer_count(SITE_SG) == 1 and "status 404" in status,
        status.strip().splitlines()[-1],
    )

    client_cli(ctx, "remove", "bob")
    client_cli(ctx, "connect", DOMAIN)
    wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)


def check_multi_server(ctx: Context, jp_config: Path) -> None:
    """客户端导入两台服务器，按名字切换，同一时间只连一台。"""
    client_cli(ctx, "import", "-name", "jp", str(jp_config))
    servers = client_cli(ctx, "list")
    ctx.record(
        "multi-server: list shows both servers, current one marked",
        "jp" in servers and f"* {DOMAIN}" in " ".join(servers.split()),
        servers.strip().replace("\n", " | "),
    )

    client_cli(ctx, "connect", "jp")
    on_jp = wait_until(
        lambda: can_ping(CLIENT_NS, SITE_JP.tunnel_server_ip), CONNECT_TIMEOUT
    )
    ctx.record(
        "multi-server: switch to jp, sg tunnel torn down",
        on_jp and not can_ping(CLIENT_NS, TUNNEL_SERVER_IP),
    )

    client_cli(ctx, "connect", DOMAIN)
    on_sg = wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)
    status = client_cli(ctx, "status")
    ctx.record(
        "multi-server: switch back to sg",
        on_sg
        and not can_ping(CLIENT_NS, SITE_JP.tunnel_server_ip)
        and f"server:         {DOMAIN}" in status,
    )


def check_recovery(ctx: Context, server_config: Path) -> subprocess.Popen:
    """杀掉 wgt-server 再拉起，客户端应自动重连。"""
    for process in list(ctx.processes):
        if process.args[-1] == str(server_config):
            stop(process)
    ctx.record(
        "recovery: tunnel down while wgt-server is stopped",
        wait_until(lambda: not can_ping(CLIENT_NS, TUNNEL_SERVER_IP), 20),
    )

    server = start_server(ctx, SITE_SG, server_config, "server-restarted.log")
    started = time.monotonic()
    recovered = wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), 60)
    ctx.record(
        "recovery: tunnel back after wgt-server restart",
        recovered,
        f"{time.monotonic() - started:.1f}s",
    )
    return server


def check_wrong_pin(ctx: Context, client_config: Path) -> None:
    config = json.loads(client_config.read_text())
    config["transport"]["cert_pin_sha256"] = "00" * 32
    bad = ctx.workdir / "client-badpin.json"
    bad.write_text(json.dumps(config))

    client_cli(ctx, "disconnect")
    client_cli(ctx, "import", str(bad))
    client_cli(ctx, "connect", check=False)
    time.sleep(3)
    status = client_cli(ctx, "status", check=False)
    ctx.record(
        "security: wrong certificate pin refuses to connect",
        "pin mismatch" in status and not can_ping(CLIENT_NS, TUNNEL_SERVER_IP),
        status.strip().splitlines()[-1],
    )

    client_cli(ctx, "disconnect")
    client_cli(ctx, "import", str(client_config))


def check_full_tunnel(ctx: Context, full_config: Path) -> None:
    """全局路由：0.0.0.0/0 走隧道，到服务器的连接走排除路由，断开后路由表恢复原状。"""
    routes_before = run(["ip", "route", "show"], ns=CLIENT_NS)

    client_cli(ctx, "disconnect")
    client_cli(ctx, "import", str(full_config))
    client_cli(ctx, "connect")

    reachable = wait_until(lambda: can_ping(CLIENT_NS, REMOTE_ONLY_IP), CONNECT_TIMEOUT)
    ctx.record("full tunnel: remote-only address reachable via tunnel", reachable)

    route_to_server = run(["ip", "route", "get", SERVER_IP], ns=CLIENT_NS)
    route_to_remote = run(["ip", "route", "get", REMOTE_ONLY_IP], ns=CLIENT_NS)
    ctx.record(
        "full tunnel: server IP excluded from tunnel",
        CLIENT_VETH in route_to_server,
        route_to_server.split("\n")[0],
    )
    ctx.record(
        "full tunnel: other traffic routed into tunnel",
        "wgt0" in route_to_remote,
        route_to_remote.split("\n")[0],
    )

    client_cli(ctx, "disconnect")
    time.sleep(1)
    routes_after = run(["ip", "route", "show"], ns=CLIENT_NS)
    ctx.record(
        "full tunnel: routes restored after disconnect", routes_before == routes_after
    )


# ---------- GUI 截图 ----------

GUI_DISPLAY = ":97"
GUI_SCREEN = "800x700x24"
GUI_SETTLE_SECONDS = 4

# 界面跟随系统语言时读的环境变量取值。
GUI_LANG_ZH = "zh_CN.UTF-8"
GUI_LANG_EN = "en_US.UTF-8"

# Wails 在 Linux 上登记登录自启写的 XDG autostart 文件名（与 loginItemID 一致）。
GUI_AUTOSTART_FILE = "autostart/com.wgt.gui.desktop"
GUI_SETTINGS_FILE = "wgt/gui.json"


@dataclass
class GuiSession:
    """在 Xvfb 中运行 wgt-gui（Linux 测试构建），用于截图验证界面状态。"""

    ctx: Context
    out_dir: Path
    xvfb: subprocess.Popen | None = None
    gui: subprocess.Popen | None = None

    @property
    def config_home(self) -> Path:
        """界面的用户配置目录：隔离在工作目录里，不碰本机 root 的 ~/.config。"""
        return self.ctx.workdir / "gui-home" / ".config"

    def start(self, dark: bool = False, lang: str = GUI_LANG_ZH) -> None:
        if self.xvfb is None:
            self.xvfb = subprocess.Popen(
                ["Xvfb", GUI_DISPLAY, "-screen", "0", GUI_SCREEN],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            time.sleep(1)

        env = client_env(self.ctx)
        env["DISPLAY"] = GUI_DISPLAY
        env["HOME"] = str(self.config_home.parent)
        env["XDG_CONFIG_HOME"] = str(self.config_home)
        env["LANG"] = lang
        for name in ("LANGUAGE", "LC_ALL", "LC_MESSAGES"):
            env.pop(name, None)
        if dark:
            env["GTK_THEME"] = "Adwaita:dark"

        with open(self.ctx.workdir / "gui.log", "a") as log_file:
            # 新会话便于整组结束 dbus-run-session 和 GUI 进程。
            self.gui = subprocess.Popen(
                ["dbus-run-session", "--", str(self.ctx.bin_dir / "wgt-gui-test")],
                stdout=log_file,
                stderr=subprocess.STDOUT,
                env=env,
                start_new_session=True,
            )
        time.sleep(GUI_SETTLE_SECONDS)

    def stop_gui(self) -> None:
        if self.gui is not None and self.gui.poll() is None:
            os.killpg(self.gui.pid, signal.SIGTERM)
            self.gui.wait(timeout=10)
        self.gui = None

    def stop(self) -> None:
        self.stop_gui()
        if self.xvfb is not None:
            stop(self.xvfb)
            self.xvfb = None

    def screenshot(self, name: str) -> Path:
        time.sleep(GUI_SETTLE_SECONDS)
        path = self.out_dir / f"{name}.png"
        run(["import", "-display", GUI_DISPLAY, "-window", "root", str(path)])
        return path

    def press(self, *keys: str, focus_main: bool = True) -> None:
        display_env = {**os.environ, "DISPLAY": GUI_DISPLAY}
        if focus_main:
            window_ids = run(
                ["xdotool", "search", "--name", "wgt VPN"], env=display_env
            ).split()
            # 带 --window 的 xdotool key 发的是合成事件，GTK 会忽略；先给窗口焦点，再发真实按键。
            run(["xdotool", "windowfocus", "--sync", window_ids[-1]], env=display_env)
        for key in keys:
            run(["xdotool", "key", key], env=display_env)
            time.sleep(0.3)

    def type_text(self, text: str) -> None:
        """向当前焦点窗口（例如文件选择框）输入文字。"""
        display_env = {**os.environ, "DISPLAY": GUI_DISPLAY}
        run(["xdotool", "type", "--delay", "20", text], env=display_env)
        time.sleep(0.3)


def remove_all_servers(ctx: Context) -> None:
    for line in client_cli(ctx, "list").splitlines()[1:]:
        name = line.lstrip("* ").split()[0]
        client_cli(ctx, "remove", name)


def check_gui_first_run(ctx: Context, session: GuiSession) -> None:
    """第一次运行应按默认值登记登录自启，并写入设置文件。"""
    autostart = session.config_home / GUI_AUTOSTART_FILE
    settings = session.config_home / GUI_SETTINGS_FILE
    ctx.record(
        "gui: first run enables launch at login",
        autostart.exists() and "-autostart" in autostart.read_text(),
        str(autostart),
    )
    ctx.record(
        "gui: first run writes settings",
        settings.exists()
        and json.loads(settings.read_text()).get("initialized") is True,
    )


def capture_gui_settings(ctx: Context, session: GuiSession) -> list[Path]:
    """设置对话框：中文截图、关掉登录启动后的联动、键盘切到英文并保存，再按系统英文启动。"""
    settings_file = session.config_home / GUI_SETTINGS_FILE

    # 第一个 Tab 是右上角的设置按钮；对话框打开后焦点在“登录后启动”开关上。
    session.press("Tab", "Return")
    shots = [session.screenshot("9-settings")]

    session.press("space", focus_main=False)
    shots.append(session.screenshot("10-settings-launch-off"))
    session.press("Escape", focus_main=False)
    time.sleep(1)
    ctx.record(
        "gui: cancelling the dialog keeps launch at login",
        (session.config_home / GUI_AUTOSTART_FILE).exists(),
    )

    # 重启界面再打开（取消后不应保存，焦点也回到初始位置），
    # Tab 两次到语言下拉框，跟随系统 → 中文 → English，再 Tab 两次到保存。
    session.stop_gui()
    session.start()
    session.press("Tab", "Return")
    session.press(
        "Tab", "Tab", "Down", "Down", "Tab", "Tab", "Return", focus_main=False
    )
    shots.append(session.screenshot("11-switched-to-english"))

    stored = json.loads(settings_file.read_text())
    autostart = session.config_home / GUI_AUTOSTART_FILE
    ctx.record(
        "gui: settings saved from the dialog",
        stored.get("language") == "en" and autostart.exists(),
        json.dumps(stored),
    )

    # 改回跟随系统，用英文系统语言启动，主窗口应是英文。
    stored["language"] = "system"
    settings_file.write_text(json.dumps(stored))
    session.stop_gui()
    session.start(lang=GUI_LANG_EN)
    shots.append(session.screenshot("12-system-english"))
    session.press("Tab", "Return")
    shots.append(session.screenshot("13-settings-english"))
    session.press("Escape", focus_main=False)
    return shots


def capture_gui_states(
    ctx: Context, client_config: Path, jp_config: Path, out_dir: Path
) -> None:
    """按真实守护进程驱动 GUI 进入各个状态并截图，结果需要人工查看。"""
    out_dir.mkdir(parents=True, exist_ok=True)
    session = GuiSession(ctx, out_dir)

    try:
        client_cli(ctx, "disconnect")
        remove_all_servers(ctx)
        session.start()
        shots = [session.screenshot("1-empty")]
        check_gui_first_run(ctx, session)

        client_cli(ctx, "import", str(client_config))
        client_cli(ctx, "import", "-name", "jp", str(jp_config))
        client_cli(ctx, "connect", DOMAIN)
        session.stop_gui()
        client_cli(ctx, "disconnect")
        session.start()
        shots.append(session.screenshot("2-disconnected"))

        client_cli(ctx, "connect", DOMAIN)
        wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)
        run(["ping", "-c", "50", "-i", "0.02", TUNNEL_SERVER_IP], ns=CLIENT_NS)
        shots.append(session.screenshot("3-connected"))

        # 键盘操作：Tab 经过设置按钮到服务器下拉框，方向键选 jp，按钮应变成“切换到 jp”。
        session.press("Tab", "Tab", "Up")
        shots.append(session.screenshot("4-switch-target"))

        # Tab 到删除按钮，回车打开删除确认框。
        session.press("Tab", "Return")
        shots.append(session.screenshot("5-remove-dialog"))
        session.press("Escape")

        # Tab 到“添加服务器”，在文件选择框里输入路径；选同域名的配置，名称框应提示会覆盖。
        session.press("Tab", "Tab", "Return")
        time.sleep(2)
        session.press("ctrl+l", focus_main=False)
        session.type_text(str(client_config))
        session.press("Return", focus_main=False)
        shots.append(session.screenshot("6-import-dialog"))
        session.press("Escape")

        bad = ctx.workdir / "client-badpin.json"
        if bad.exists():
            session.stop_gui()
            client_cli(ctx, "disconnect")
            client_cli(ctx, "import", str(bad))
            client_cli(ctx, "connect", check=False)
            session.start()
            shots.append(session.screenshot("7-retrying"))
            client_cli(ctx, "disconnect")
            client_cli(ctx, "import", str(client_config))

        session.stop_gui()
        client_cli(ctx, "connect", DOMAIN)
        session.start(dark=True)
        shots.append(session.screenshot("8-connected-dark"))

        session.stop_gui()
        session.start()
        shots.extend(capture_gui_settings(ctx, session))
    finally:
        session.stop()

    ctx.record(
        "gui: screenshots captured", all(shot.exists() for shot in shots), str(out_dir)
    )


# ---------- 性能 ----------


def setup_baseline_wireguard(ctx: Context) -> None:
    """在同一拓扑上搭一条原版内核 WireGuard（UDP 直连）作为性能基线。"""
    keys = {}
    for side in ("srv", "cli"):
        private_key = run(["wg", "genkey"]).strip()
        key_file = ctx.workdir / f"baseline-{side}.key"
        key_file.write_text(private_key + "\n")
        keys[side] = (key_file, run_with_input(["wg", "pubkey"], private_key))

    pairs = (
        (SERVER_NS, "srv", "cli", BASELINE_SERVER_IP, CLIENT_IP, BASELINE_CLIENT_IP),
        (CLIENT_NS, "cli", "srv", BASELINE_CLIENT_IP, SERVER_IP, BASELINE_SERVER_IP),
    )
    for ns, me, peer, my_ip, peer_endpoint, peer_ip in pairs:
        run(["ip", "link", "add", "wgb0", "type", "wireguard"], ns=ns)
        run(
            [
                "wg",
                "set",
                "wgb0",
                "listen-port",
                str(BASELINE_PORT),
                "private-key",
                str(keys[me][0]),
                "peer",
                keys[peer][1],
                "endpoint",
                f"{peer_endpoint}:{BASELINE_PORT}",
                "allowed-ips",
                f"{peer_ip}/32",
            ],
            ns=ns,
        )
        run(["ip", "addr", "add", f"{my_ip}/24", "dev", "wgb0"], ns=ns)
        run(["ip", "link", "set", "wgb0", "mtu", "1420", "up"], ns=ns)


IPERF_ATTEMPTS = 3

# 高丢包下上一轮测试的服务端收尾较慢，两次测试之间留出间隔，避免 "server is busy"。
IPERF_PAUSE_SECONDS = 3


def iperf(target: str, reverse: bool) -> float | None:
    """返回 iperf3 的接收端吞吐（Mbit/s）；高丢包下 iperf3 偶尔建连失败，重试后仍失败返回 None。"""
    args = [
        "iperf3",
        "-c",
        target,
        "-t",
        str(IPERF_SECONDS),
        "-J",
        "--connect-timeout",
        "5000",
    ]
    if reverse:
        args.append("-R")

    for _ in range(IPERF_ATTEMPTS):
        time.sleep(IPERF_PAUSE_SECONDS)
        output = run(args, ns=CLIENT_NS, check=False)
        try:
            report = json.loads(output)
        except json.JSONDecodeError:
            print(f"[PERF] iperf3 produced no json: {output[:200]}", flush=True)
            continue

        if "error" in report:
            print(f"[PERF] iperf3 error: {report['error']}", flush=True)
            continue

        return report["end"]["sum_received"]["bits_per_second"] / 1e6

    return None


def format_rate(mbps: float | None) -> str:
    return f"{mbps:9.1f}" if mbps is not None else f"{'failed':>9}"


def set_netem(spec: str | None) -> None:
    """在两端 veth 上设置相同的丢包/延迟；spec 为 None 时清除。"""
    for ns, dev in ((SERVER_NS, SERVER_VETH), (CLIENT_NS, CLIENT_VETH)):
        subprocess.run(
            ["ip", "netns", "exec", ns, "tc", "qdisc", "del", "dev", dev, "root"],
            capture_output=True,
            check=False,
        )
        if spec:
            run(
                ["tc", "qdisc", "add", "dev", dev, "root", "netem", *spec.split()],
                ns=ns,
            )


def run_perf(ctx: Context, scenarios: list[tuple[str, str | None]]) -> None:
    start(ctx, ["iperf3", "-s"], SERVER_NS, "iperf3.log")
    time.sleep(1)

    for label, netem in scenarios:
        set_netem(netem)
        for name, target in (
            ("kernel WireGuard (UDP)", BASELINE_SERVER_IP),
            ("wgt (WSS over TCP)", TUNNEL_SERVER_IP),
        ):
            up = iperf(target, reverse=False)
            down = iperf(target, reverse=True)
            ctx.perf_rows.append((label, name, up, down))
            print(
                f"[PERF] {label:<22} {name:<24} up {format_rate(up)}  down {format_rate(down)}",
                flush=True,
            )

    set_netem(None)


# ---------- 主流程 ----------


def print_summary(ctx: Context) -> int:
    failed = [result for result in ctx.results if not result.passed]
    print("\n========== summary ==========")
    print(f"checks: {len(ctx.results) - len(failed)} passed, {len(failed)} failed")
    for result in failed:
        print(f"  FAIL {result.name}: {result.detail}")

    if ctx.perf_rows:
        print("\nthroughput (Mbit/s, iperf3 single TCP stream, 10s):")
        print(f"  {'scenario':<22} {'tunnel':<24} {'up':>9} {'down':>9}")
        for label, name, up, down in ctx.perf_rows:
            print(f"  {label:<22} {name:<24} {format_rate(up)} {format_rate(down)}")

    return 1 if failed else 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--bin-dir", type=Path, default=REPO_ROOT / "bin/linux-amd64")
    parser.add_argument("--skip-perf", action="store_true")
    parser.add_argument("--keep-workdir", action="store_true")
    parser.add_argument(
        "--clean-only", action="store_true", help="only measure the clean-link scenario"
    )
    parser.add_argument(
        "--scenario",
        action="append",
        choices=[label for label, _ in PERF_SCENARIOS],
        help="only measure this scenario (repeatable)",
    )
    parser.add_argument(
        "--perf-repeat",
        type=int,
        default=1,
        help="measure each selected scenario this many times; single runs are noisy under loss",
    )
    parser.add_argument(
        "--gui-screenshots",
        type=Path,
        help="run wgt-gui-test under Xvfb and save screenshots of each state to this directory",
    )
    args = parser.parse_args()

    if os.geteuid() != 0:
        print("must run as root", file=sys.stderr)
        return 1

    # 被 SIGTERM 终止时也走 finally 清理命名空间和进程。
    signal.signal(signal.SIGTERM, lambda signum, frame: sys.exit(128 + signum))

    workdir = Path(tempfile.mkdtemp(prefix="wgt-e2e-"))
    ctx = Context(workdir=workdir, bin_dir=args.bin_dir.resolve())
    print(f"workdir: {workdir}", flush=True)

    try:
        setup_topology()
        pins = setup_nginx(ctx, [SITE_SG, SITE_JP])

        server_configs = {}
        for site in (SITE_SG, SITE_JP):
            server_pubkey = setup_server_wireguard(ctx, site)
            server_configs[site.name] = write_server_config(
                ctx, site, server_pubkey, pins[site.name], [site.tunnel_network]
            )
            start_server(
                ctx, site, server_configs[site.name], f"server-{site.name}.log"
            )
        server_config = server_configs[SITE_SG.name]

        # 服务端运行中再 user add，验证通过管理 socket 热加载用户。
        client_config = user_add(ctx, SITE_SG, server_config, "alice")
        jp_config = user_add(ctx, SITE_JP, server_configs[SITE_JP.name], "alice")

        check_probing(ctx)
        check_tunnel_basic(ctx, client_config)
        check_wire_traffic(ctx)
        check_user_stats(ctx, server_config)
        check_limits(ctx, server_config)
        check_idle_and_stale_sessions(ctx, server_config)
        check_user_delete(ctx, server_config)
        check_multi_server(ctx, jp_config)
        check_recovery(ctx, server_config)
        check_wrong_pin(ctx, client_config)

        full_config = ctx.workdir / "alice-full.json"
        full = json.loads(client_config.read_text())
        full["peer"]["allowed_ips"] = ["0.0.0.0/0"]
        full_config.write_text(json.dumps(full))
        check_full_tunnel(ctx, full_config)

        if args.gui_screenshots:
            capture_gui_states(
                ctx, client_config, jp_config, args.gui_screenshots.resolve()
            )

        if not args.skip_perf:
            client_cli(ctx, "import", str(client_config))
            client_cli(ctx, "connect", DOMAIN)
            wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)
            setup_baseline_wireguard(ctx)
            if args.clean_only:
                scenarios = PERF_SCENARIOS[:1]
            elif args.scenario:
                scenarios = [
                    item for item in PERF_SCENARIOS if item[0] in args.scenario
                ]
            else:
                scenarios = PERF_SCENARIOS
            run_perf(ctx, scenarios * args.perf_repeat)
    except (
        RuntimeError,
        OSError,
        subprocess.SubprocessError,
        ValueError,
        KeyError,
    ) as exc:
        # 记录为失败项并继续清理命名空间，退出码由 print_summary 决定。
        ctx.record("e2e harness", False, str(exc))
    finally:
        for process in reversed(ctx.processes):
            stop(process)
        stop_nginx(ctx)
        cleanup_topology()
        if not args.keep_workdir:
            shutil.rmtree(workdir, ignore_errors=True)

    return print_summary(ctx)


if __name__ == "__main__":
    sys.exit(main())
