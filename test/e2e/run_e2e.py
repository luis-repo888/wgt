#!/usr/bin/env python3
"""在两个网络命名空间里端到端测试 wgt：nginx + wgt-server + 内核 WireGuard ⇄ wgt-client。

需要 root，依赖 wg、nginx、openssl、iperf3、tcpdump、tshark、curl。
所有改动都限制在命名空间和临时目录内；唯一的宿主机文件是 /etc/netns/<ns>/hosts，结束时删除。
"""

from __future__ import annotations

import argparse
import json
import os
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

# 基线：不经过 wgt 的原版内核 WireGuard，走 UDP。
BASELINE_PORT = 51821
BASELINE_SERVER_IP = "10.77.0.1"
BASELINE_CLIENT_IP = "10.77.0.2"

# 只能经隧道到达的地址，用于验证全局路由。
REMOTE_ONLY_IP = "198.51.100.1"

# Chrome 的 JA4 中间段（密码套件哈希）是稳定的，可以用来判断 ClientHello 是否像 Chrome。
CHROME_JA4_CIPHER_HASH = "8daaf6152771"

CONNECT_TIMEOUT = 20.0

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
    (hosts_dir / "hosts").write_text(f"127.0.0.1 localhost\n{SERVER_IP} {DOMAIN}\n")


# ---------- 服务端 ----------


def setup_server_wireguard(ctx: Context) -> str:
    """创建内核 wg0，并只允许回环访问 WG 端口；返回服务端公钥。"""
    private_key = run(["wg", "genkey"]).strip()
    key_file = ctx.workdir / "server.key"
    key_file.write_text(private_key + "\n")
    key_file.chmod(0o600)

    run(["ip", "link", "add", "wg0", "type", "wireguard"], ns=SERVER_NS)
    run(
        ["wg", "set", "wg0", "listen-port", str(WG_PORT), "private-key", str(key_file)],
        ns=SERVER_NS,
    )
    run(["ip", "addr", "add", f"{TUNNEL_SERVER_IP}/24", "dev", "wg0"], ns=SERVER_NS)
    run(["ip", "link", "set", "wg0", "up"], ns=SERVER_NS)
    run(
        [
            "iptables",
            "-I",
            "INPUT",
            "-p",
            "udp",
            "--dport",
            str(WG_PORT),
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


def setup_nginx(ctx: Context) -> str:
    """生成自签证书、渲染站点模板并在服务端命名空间启动 nginx；返回证书指纹。"""
    tls_dir = ctx.workdir / "tls"
    pin = run(
        [str(REPO_ROOT / "deploy/nginx/gen-selfsigned-cert.sh"), DOMAIN, str(tls_dir)]
    ).strip()

    site_root = ctx.workdir / "site"
    shutil.copytree(REPO_ROOT / "deploy/nginx/site", site_root)

    template = (REPO_ROOT / "deploy/nginx/wgt.conf.template").read_text()
    replacements = {
        "__DOMAIN__": DOMAIN,
        "__SECRET_PATH__": SECRET_PATH,
        "__CERT__": str(tls_dir / f"{DOMAIN}.crt"),
        "__KEY__": str(tls_dir / f"{DOMAIN}.key"),
        "__BACKEND__": BACKEND_ADDR,
        "__SITE_ROOT__": str(site_root),
        "__HTTP_PORT__": "80",
        "__HTTPS_PORT__": "443",
    }
    for placeholder, value in replacements.items():
        template = template.replace(placeholder, value)

    nginx_dir = ctx.workdir / "nginx"
    nginx_dir.mkdir()
    (nginx_dir / "wgt.conf").write_text(template)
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
    include {nginx_dir}/wgt.conf;
}}
""")

    run(["nginx", "-t", "-c", str(nginx_dir / "nginx.conf")], ns=SERVER_NS)
    run(["nginx", "-c", str(nginx_dir / "nginx.conf")], ns=SERVER_NS)
    return pin


def stop_nginx(ctx: Context) -> None:
    pid_file = ctx.workdir / "nginx/nginx.pid"
    if pid_file.exists():
        subprocess.run(
            ["kill", "-QUIT", pid_file.read_text().strip()],
            capture_output=True,
            check=False,
        )


def write_server_config(
    ctx: Context, server_pubkey: str, pin: str, allowed_ips: list[str]
) -> Path:
    path = ctx.workdir / "server.json"
    path.write_text(
        json.dumps(
            {
                "listen_addr": BACKEND_ADDR,
                "path": SECRET_PATH,
                "wireguard_addr": f"127.0.0.1:{WG_PORT}",
                "users": [],
                "client_defaults": {
                    "url": f"wss://{DOMAIN}{SECRET_PATH}",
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


def add_peer(ctx: Context, server_config: Path, user_id: str, tunnel_ip: str) -> Path:
    """用 wgt-server add-peer 生成客户端配置，并把 peer 加到内核 WG。"""
    client_config = ctx.workdir / f"{user_id}.json"
    run(
        [
            str(ctx.bin_dir / "wgt-server"),
            "add-peer",
            "-config",
            str(server_config),
            "-address",
            f"{tunnel_ip}/32",
            "-out",
            str(client_config),
            user_id,
        ]
    )

    client = json.loads(client_config.read_text())
    client_pubkey = run_with_input(["wg", "pubkey"], client["interface"]["private_key"])
    psk_file = ctx.workdir / f"{user_id}.psk"
    psk_file.write_text(client["peer"]["preshared_key"] + "\n")
    psk_file.chmod(0o600)

    run(
        [
            "wg",
            "set",
            "wg0",
            "peer",
            client_pubkey,
            "preshared-key",
            str(psk_file),
            "allowed-ips",
            f"{tunnel_ip}/32",
        ],
        ns=SERVER_NS,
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


def start_client_daemon(
    ctx: Context, config_path: Path, log_name: str
) -> subprocess.Popen:
    process = start(
        ctx,
        [str(ctx.bin_dir / "wgt-client"), "run", "-config", str(config_path)],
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
    daemon = start_client_daemon(
        ctx, ctx.workdir / "client-installed.json", "client.log"
    )

    status_before = client_cli(ctx, "status")
    ctx.record(
        "client: status before import shows disconnected",
        "disconnected" in status_before,
    )

    client_cli(ctx, "import", str(client_config))
    imported = ctx.workdir / "client-installed.json"
    ctx.record(
        "client: import writes config with mode 0600",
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


def check_recovery(ctx: Context, server_config: Path) -> subprocess.Popen:
    """杀掉 wgt-server 再拉起，客户端应自动重连。"""
    for process in list(ctx.processes):
        if process.args[-1] == str(server_config):
            stop(process)
    ctx.record(
        "recovery: tunnel down while wgt-server is stopped",
        wait_until(lambda: not can_ping(CLIENT_NS, TUNNEL_SERVER_IP), 20),
    )

    server = start(
        ctx,
        [str(ctx.bin_dir / "wgt-server"), "run", "-config", str(server_config)],
        SERVER_NS,
        "server-restarted.log",
    )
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


@dataclass
class GuiSession:
    """在 Xvfb 中运行 wgt-gui（Linux 测试构建），用于截图验证界面状态。"""

    ctx: Context
    out_dir: Path
    xvfb: subprocess.Popen | None = None
    gui: subprocess.Popen | None = None

    def start(self, dark: bool = False) -> None:
        if self.xvfb is None:
            self.xvfb = subprocess.Popen(
                ["Xvfb", GUI_DISPLAY, "-screen", "0", GUI_SCREEN],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            time.sleep(1)

        env = client_env(self.ctx)
        env["DISPLAY"] = GUI_DISPLAY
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

    def press(self, *keys: str) -> None:
        window_ids = run(
            ["xdotool", "search", "--name", "wgt VPN"],
            env={**os.environ, "DISPLAY": GUI_DISPLAY},
        ).split()
        display_env = {**os.environ, "DISPLAY": GUI_DISPLAY}
        # 带 --window 的 xdotool key 发的是合成事件，GTK 会忽略；先给窗口焦点，再发真实按键。
        run(["xdotool", "windowfocus", "--sync", window_ids[-1]], env=display_env)
        for key in keys:
            run(["xdotool", "key", key], env=display_env)
            time.sleep(0.3)


def capture_gui_states(ctx: Context, client_config: Path, out_dir: Path) -> None:
    """按真实守护进程驱动 GUI 进入各个状态并截图，结果需要人工查看。"""
    out_dir.mkdir(parents=True, exist_ok=True)
    installed = ctx.workdir / "client-installed.json"
    session = GuiSession(ctx, out_dir)

    try:
        client_cli(ctx, "disconnect")
        installed.unlink(missing_ok=True)
        session.start()
        shots = [session.screenshot("1-empty")]

        client_cli(ctx, "import", str(client_config))
        shots.append(session.screenshot("2-disconnected"))

        client_cli(ctx, "connect")
        wait_until(lambda: can_ping(CLIENT_NS, TUNNEL_SERVER_IP), CONNECT_TIMEOUT)
        run(["ping", "-c", "50", "-i", "0.02", TUNNEL_SERVER_IP], ns=CLIENT_NS)
        shots.append(session.screenshot("3-connected"))

        # 键盘操作：Tab 到“导入新配置”，回车打开二次确认框。
        session.press("Tab", "Tab", "Return")
        shots.append(session.screenshot("4-confirm-dialog"))
        session.press("Escape")

        bad = ctx.workdir / "client-badpin.json"
        if bad.exists():
            client_cli(ctx, "disconnect")
            client_cli(ctx, "import", str(bad))
            client_cli(ctx, "connect", check=False)
            shots.append(session.screenshot("5-retrying"))
            client_cli(ctx, "disconnect")
            client_cli(ctx, "import", str(client_config))

        session.stop_gui()
        client_cli(ctx, "connect")
        session.start(dark=True)
        shots.append(session.screenshot("6-connected-dark"))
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
        server_pubkey = setup_server_wireguard(ctx)
        pin = setup_nginx(ctx)

        server_config = write_server_config(ctx, server_pubkey, pin, ["10.66.0.0/24"])
        start(
            ctx,
            [str(ctx.bin_dir / "wgt-server"), "run", "-config", str(server_config)],
            SERVER_NS,
            "server.log",
        )
        time.sleep(0.5)

        # 先启动服务端再 add-peer，验证 SIGHUP 热加载用户。
        client_config = add_peer(ctx, server_config, "alice", TUNNEL_CLIENT_IP)
        server_process = ctx.processes[-1]
        server_process.send_signal(signal.SIGHUP)
        time.sleep(0.5)

        check_probing(ctx)
        check_tunnel_basic(ctx, client_config)
        check_wire_traffic(ctx)
        check_recovery(ctx, server_config)
        check_wrong_pin(ctx, client_config)

        full_config = ctx.workdir / "alice-full.json"
        full = json.loads(client_config.read_text())
        full["peer"]["allowed_ips"] = ["0.0.0.0/0"]
        full_config.write_text(json.dumps(full))
        check_full_tunnel(ctx, full_config)

        if args.gui_screenshots:
            capture_gui_states(ctx, client_config, args.gui_screenshots.resolve())

        if not args.skip_perf:
            client_cli(ctx, "import", str(client_config))
            client_cli(ctx, "connect")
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
