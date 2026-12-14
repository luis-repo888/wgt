# wgt

把 WireGuard 流量封装进 TLS + WebSocket，外部看起来是在访问一个普通的 HTTPS 网站。适用于只放行 TCP/443、有 DPI 检测的网络，规模按单台服务器、少于 50 个用户设计。

```
客户端（Linux / Windows / macOS Intel）
  wgt-gui（Win/mac 托盘界面）──IPC──> wgt-client 守护进程（系统服务）
                                      wireguard-go + TUN
                                      └─ uTLS(Chrome 指纹) + 证书 pin + WebSocket + HMAC token
                                                 │ wss://<域名>/<随机路径>
服务端（Linux）                                  ▼
  nginx :443（自签证书 + 伪装站点）
    ├─ /<随机路径> ─> wgt-server 127.0.0.1:18080（校验 token，失败返回 nginx 的 404）
    │                  └─ 每条连接一个 UDP socket ─> 内核 WireGuard 127.0.0.1:51820
    └─ 其他路径 ─> 静态伪装页面
```

## 安全与抗检测

- **TLS 指纹**：客户端用 uTLS 模拟 Chrome 133 的 ClientHello（ALPN 为 http/1.1），服务端 TLS 由真实 nginx 提供。
- **自签证书**：客户端用证书公钥（SPKI）的 SHA-256 做 pin，不信任任何 CA，中间人无法冒充服务器。
- **抗主动探测**：访问随机路径时必须带 HMAC token（±60s 时间窗口 + nonce 防重放）。没有 token 或 token 错误时，返回的 404 和 nginx 普通 404 完全一致（除 Date 头外逐字节相同）。
- **外网看不到 UDP**：WireGuard 只接受本机流量，iptables 丢弃外部发往 51820 的 UDP。
- **WireGuard 层**：Curve25519 + ChaCha20-Poly1305，每个用户额外配置 PresharedKey。
- **已知局限**：WG 握手包长度固定、keepalive 有周期，理论上可以通过包长和时序分析识别；当前没有做 padding。

## 构建

需要 Go 1.23+。打包另需 [nfpm](https://nfpm.goreleaser.com/)（deb/rpm）和 `makensis`（Windows 安装包）。

```bash
make build           # 编译三个平台的二进制，输出到 bin/
make package         # dist/ 下生成 deb、rpm 和 Windows 安装包（会下载并校验 wintun.dll）
make test lint       # 单元测试 + golangci-lint（linux/windows/darwin 三个平台）
sudo make e2e        # 端到端测试：网络命名空间 + 真实 nginx + 内核 WG，需要 root
```

macOS 安装包需要在 Mac 上构建：`packaging/darwin/build-pkg.sh 0.1.0`。设置 `SIGN_APP_IDENTITY`、`SIGN_PKG_IDENTITY`、`NOTARY_PROFILE` 时会顺带签名和公证。

## 服务端部署

```bash
# 1. 安装（Debian/Ubuntu；RHEL 系用 rpm）
apt install ./wgt-server_0.1.0_amd64.deb

# 2. 一键初始化：WireGuard、自签证书、nginx 站点、随机路径、BBR
/usr/share/wgt/setup-server.sh vpn.example.com
#    可选参数：隧道网段（默认 10.66.0.1/24），客户端 AllowedIPs（默认只走隧道网段；全局代理填 0.0.0.0/0）
#    环境变量：WGT_BACKEND_ADDR 指定 wgt-server 监听的回环地址（默认 127.0.0.1:18080）；
#              WGT_SKIP_BBR=1 不修改本机 TCP 拥塞控制

# 3. 添加用户：生成客户端配置文件，并输出需要追加到 wg0.conf 的 [Peer] 段
wgt-server add-peer -address 10.66.0.2/32 -out alice.json alice
#    按提示把 [Peer] 段追加到 /etc/wireguard/wg0.conf，然后应用（不会断开已有用户）：
wg syncconf wg0 <(wg-quick strip wg0)
systemctl reload wgt-server
```

`alice.json` 里有用户的私钥，需要通过安全渠道发给用户。`setup-server.sh` 可以重复执行，不会覆盖已有的密钥和配置。

## 客户端

| 平台 | 安装 | 使用 |
|---|---|---|
| Linux | `apt install ./wgt-client_*.deb` 或 `dnf install ./wgt-client-*.rpm` | `sudo wgt-client import alice.json && sudo systemctl start wgt-client`，开机自动连接 |
| Windows | 运行 `wgt-setup-*.exe` | 托盘图标 → 打开主窗口 → 导入配置 → 连接 |
| macOS Intel | 安装 `wgt-*.pkg` | 菜单栏图标 → 打开主窗口 → 导入配置 → 连接 |

macOS 需要 13（Ventura）及以上。日志在 `/var/log/wgt-client.log`（守护进程）和 `~/Library/Logs/wgt-gui.log`（菜单栏界面），满 10 MB 自动轮转。卸载：`sudo /usr/local/share/wgt/uninstall.sh`，加 `--purge` 同时删除配置和私钥。

命令行（所有平台）：`wgt-client import <file> | connect | disconnect | status | version`。Linux 下普通用户加入 `wgt` 组后，不用 sudo 也能执行这些命令。

连接时会自动设置：
- 隧道地址；
- 路由：全局模式下拆成 0/1 + 128/1，并给服务器 IP 加排除路由防止环路；
- DNS（Linux 通过 resolvectl）。

断开连接或服务停止时会全部还原。网络切换后守护进程会自动重连。

## 目录

```
cmd/wgt-server     服务端：桥接 + add-peer
cmd/wgt-client     客户端守护进程和命令行
cmd/wgt-gui        Wails v3 托盘界面（Windows / macOS）
internal/          auth、transport（uTLS/WS/分帧）、wsbind（wireguard-go Bind）、netcfg、ipc、config
deploy/            setup-server.sh、nginx 模板、证书脚本、伪装站点
packaging/         nfpm、systemd、NSIS、macOS pkg/launchd
test/e2e           端到端和性能测试
```
