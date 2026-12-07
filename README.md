# brutald

`brutald` 是一个轻量级 Linux 守护进程：通过原生 gRPC API 实时对接 [sing-box](https://sing-box.sagernet.org/)（1.14+）和/或 [Xray-core](https://github.com/XTLS/Xray-core)，获取已认证用户的客户端公网 IP，并自动下发和维护 `tcp-brutal` 内核加速规则与路由策略。

## 功能特性

- **纯 API 接入，零日志依赖**：
  - **sing-box 1.14+**：订阅原生 `api` service 的 `daemon.StartedService/SubscribeConnections` 实时事件流（毫秒级推送新连接，支持 Bearer `secret` 认证、TLS 与入站 tag 白名单，断线自动退避重连）。
  - **Xray-core**：查询 `StatsService`（优先单次 RPC `GetUsersStats`，遇到旧版自动降级为 `GetAllOnlineUsers` + `GetStatsOnlineIpList`）。
  - **多源并发**：支持在 `[[sources]]` 中同时配置一个或多个 sing-box / Xray 实例，无需开启访问日志落盘。
- **精准识别已认证用户**：仅处理携带已认证用户标识（sing-box 用户名 / Xray client `email`）的连接，自动忽略回环、链路本地、未指定及组播地址。
- **按用户配置带宽（支持 NAT 合并）**：支持默认带宽与按用户名分别设置速率（Mbps）；当多个用户共享同一公网 IP 时，自动取活跃用户中的最高速率。
- **自动维护内核规则与路由**：
  - 向 `/proc/net/tcp_brutal/rules` 写入并同步速率规则（支持 `gain` 与 `lock`）。
  - 通过 Netlink 自动维护 `congctl [lock] brutal` 主机路由（protocol `233`，无需调用外部 `ip` 命令）。
- **状态持久化与低写盘开销**：使用嵌入式 `bbolt` 数据库持久化规则；通过 `renew_before` 延迟续期机制大幅降低磁盘写入。
- **自动过期与内核状态对账**：定期与内核规则对账，按 `ttl` 自动回收不活跃 IP 的规则和路由，重启后自动恢复。

---

## 前置要求

1. **已加载 `tcp_brutal` 内核模块**，且系统存在规则接口文件 `/proc/net/tcp_brutal/rules`。
2. **已启用对应的上游 API**（按你使用的代理服务端二选一或同时启用）：

   #### sing-box 1.14+（原生 `api` service）
   ```json
   {
     "services": [
       {
         "type": "api",
         "tag": "api",
         "listen": "127.0.0.1",
         "listen_port": 9090,
         "secret": "your-optional-secret"
       }
     ]
   }
   ```

   #### Xray-core（gRPC `StatsService`）
   ```json
   {
     "api": {
       "tag": "api",
       "listen": "127.0.0.1:8080",
       "services": ["StatsService"]
     },
     "stats": {},
     "policy": {
       "levels": {
         "0": {
           "statsUserOnline": true
         }
       }
     }
   }
   ```
   > 注意：Xray 入站 `clients[]` 中需为已认证用户配置非空 `"email"`，且确保 Xray 能获取到客户端真实公网 IP（若经反代或回落，需正确传递真实 IP，避免来源为 `127.0.0.1` 被 Xray `OnlineMap` 忽略）。

3. Linux `amd64` (`x86_64`) 或 `arm64` (`aarch64`) 环境（推荐使用 systemd 管理服务）。

---

## 安装

本项目的 APT / DNF 软件源、GPG 公钥、一键安装脚本与 `tar.gz` 安装包均托管在 GitHub Pages（`https://ibrother.github.io/brutald`），保留最近 **2 个版本**；同时每次发布也会同步上传至 [GitHub Releases](https://github.com/ibrother/brutald/releases)。

### 1. Debian 13 / Ubuntu 26.04 / Ubuntu 26.10（APT 软件源）

支持的发行版与架构：
- **Debian 13** (`trixie`) — `amd64` / `arm64`
- **Ubuntu 26.04 LTS** (`resolute`) — `amd64` / `arm64`
- **Ubuntu 26.10** (`stonking`) — `amd64` / `arm64`

使用现代 deb822 `.sources` 格式添加源并安装：

```bash
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL https://ibrother.github.io/brutald/gpg.key | sudo tee /etc/apt/keyrings/brutald.asc >/dev/null

CODENAME="$(. /etc/os-release && echo "$VERSION_CODENAME")"
sudo tee /etc/apt/sources.list.d/brutald.sources >/dev/null <<EOF
Types: deb
URIs: https://ibrother.github.io/brutald/apt
Suites: ${CODENAME}
Components: main
Signed-By: /etc/apt/keyrings/brutald.asc
EOF

sudo apt-get update
sudo apt-get install -y brutald
```

> 也提供二进制格式公钥 `https://ibrother.github.io/brutald/gpg.gpg`。

### 2. Fedora 最新版（DNF 软件源）

支持的架构：`x86_64` / `aarch64`（同时校验 RPM 包签名与仓库元数据 `repomd.xml.asc` 签名）。

```bash
sudo curl -fsSL https://ibrother.github.io/brutald/rpm/brutald.repo -o /etc/yum.repos.d/brutald.repo
sudo dnf install -y brutald
```

### 3. 通用 Linux（一键安装脚本 / `tar.gz` 安装包）

#### 在线一键安装（自动识别 `amd64` / `arm64` 并校验 SHA256）

```bash
curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash
```

#### 可选参数

```bash
# 安装指定版本
curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash -s -- --version v1.0.0

# 同时验证 SHA256SUMS.asc 的 GPG 签名（需本机安装 gpg）
curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash -s -- --verify-gpg

# 卸载（保留 /etc/brutald 配置与 /var/lib/brutald 状态数据）
curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash -s -- --uninstall

# 彻底卸载并删除配置与状态数据
curl -fsSL https://ibrother.github.io/brutald/install.sh | sudo bash -s -- --uninstall --purge
```

#### 离线手动安装 `tar.gz`

可从 `https://ibrother.github.io/brutald/` 或 [GitHub Releases](https://github.com/ibrother/brutald/releases) 下载对应架构的 `brutald_<version>_linux_<arch>.tar.gz`：

```bash
# 方式 A：使用自带安装脚本
tar -xzf brutald_<version>_linux_<arch>.tar.gz
cd brutald_<version>_linux_<arch>
sudo ./install.sh --local

# 方式 B：直接指定本地压缩包
sudo ./install.sh --tarball ./brutald_<version>_linux_<arch>.tar.gz
```

### 安装路径说明

| 安装方式 | 二进制路径 | systemd Unit 路径 | 配置文件路径 | 状态目录 |
| :--- | :--- | :--- | :--- | :--- |
| `.deb` / `.rpm` | `/usr/bin/brutald` | `/usr/lib/systemd/system/brutald.service` | `/etc/brutald/config.toml` | `/var/lib/brutald` |
| `tar.gz` / `install.sh` | `/usr/local/bin/brutald` | `/etc/systemd/system/brutald.service` | `/etc/brutald/config.toml` | `/var/lib/brutald` |

> **注意**：首次安装不会自动启用或启动服务，便于你先编辑 `/etc/brutald/config.toml`；后续升级时不会覆盖已有配置文件，若服务正在运行会自动重启以生效。

### 4. 从源码构建

需要 Go 版本满足 [go.mod](go.mod) 要求：

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(git describe --tags --always)" -o brutald ./cmd/brutald
```

---

## 配置说明

配置文件位于 `/etc/brutald/config.toml`（默认模板见 [deploy/config.toml](deploy/config.toml)）：

```toml
# bbolt 状态数据库路径
db_path   = "/var/lib/brutald/brutald.db"

# tcp-brutal 内核模块规则接口路径
proc_path = "/proc/net/tcp_brutal/rules"

# 未在 [users] 中单独指定的已认证用户默认带宽（Mbps）
default_mbps = 100

# 客户端 IP 在此时间内无新认证活动则自动移除规则
ttl = "24h"

# 与内核规则对账、过期清理和持久化的周期
reconcile_interval = "30s"

# 延迟续期阈值：剩余有效期小于该值时才触发数据库续写，减少写盘（需 > 0 且 <= ttl）
renew_before = "1h"

# 是否自动安装/清理 congctl lock brutal 路由（proto 233）
manage_route = true

# 可选：cwnd gain（单位 0.1，0 表示使用内核默认）以及是否锁定拥塞控制算法
gain = 0
lock = true

# 上游 API 数据源（至少配置一个，可同时配置多个 sing-box / xray）
[[sources]]
type    = "sing-box"
address = "127.0.0.1:9090"   # 也支持 unix:///path/to/api.sock
# secret       = ""          # 可选：sing-box api service 的 secret
# tls          = false       # 可选：是否启用 gRPC TLS
# tls_insecure = false       # 可选：跳过 TLS 证书校验
# server_name  = ""          # 可选：TLS SNI
# inbounds     = ["vless-in"] # 可选：仅接受指定 inbound tag 的连接事件

# [[sources]]
# type          = "xray"
# address       = "127.0.0.1:8080"
# poll_interval = "2s"       # 可选：Xray StatsService 轮询周期（默认 2s，最小 500ms）

# 按用户名（sing-box 用户名或 Xray client email）单独设置带宽（Mbps）
[users]
# alice = 200
# bob = 50
```

---

## 启动与运维命令

```bash
# 编辑配置
sudo editor /etc/brutald/config.toml

# 启用并启动服务
sudo systemctl enable --now brutald.service

# 查看运行状态与实时日志
sudo systemctl status brutald.service
sudo journalctl -u brutald.service -f

# 查看版本号
brutald version

# 查看当前持久化的规则与过期时间（若数据库被占用则自动回退读取内核规则）
sudo brutald dump

# 查看内核中的 tcp-brutal 规则与路由
cat /proc/net/tcp_brutal/rules
ip route show proto 233
ip -6 route show proto 233
```

---

## 仓库发布与 CI/CD 说明（维护者）

项目使用 [.github/workflows/release.yml](.github/workflows/release.yml) 完成自动化构建、多发行版打包验证与发布：

- **单 Runner 跨架构构建与打包**：
  - 在 `ubuntu-24.04` 上执行 `go vet`、`go test -race`，利用 Go 原生交叉编译（`CGO_ENABLED=0`）一次产出 `linux/amd64` 与 `linux/arm64` 静态二进制。
  - 直接生成双架构通用 `.deb`（共享 `apt/pool/main`，发布至 Debian 13 `trixie`、Ubuntu 26.04 `resolute`、Ubuntu 26.10 `stonking` 三个 suite）和 `.tar.gz`，并在 `debian:13` 容器中对 `.deb` 与 `install.sh` 做实装冒烟测试。
  - 在单个 `fedora:latest` 容器中通过 `rpmbuild --target` 产出 `x86_64` 与 `aarch64` `.rpm`（同步完成 `x86_64` 实装验证、RPM 包 GPG 签名与 `createrepo_c` 元数据签名）。
- **签名与软件源发布**：
  - 使用 GPG 私钥签名 APT 仓库（`Release.gpg`、`InRelease`，SHA-256，兼容 Debian 13 / Ubuntu 26.x 的 Sequoia `sqv`）、RPM 安装包、`repomd.xml.asc` 及 `SHA256SUMS.asc`。
  - 发布前自动在 `debian:13` 容器中校验全部 3 个 APT suite 的 Sequoia 验签与索引，并在 `fedora:latest` 容器中校验 RPM 与 `repomd.xml.asc` 签名。
  - 推送到 `gh-pages` 分支时自动清理旧版本，仅保留最近 **2 个版本**。
- **触发方式**：
  - 推送 `v*` 标签（如 `git tag v1.0.0 && git push origin v1.0.0`）：构建发布到 `gh-pages` 并同步创建 GitHub Release。
  - 手动触发 `workflow_dispatch`：支持自定义版本号以及选择是否推送 `gh-pages`。

### 首次配置步骤

1. **生成 GPG 签名密钥**（推荐使用 RSA 4096 或 Ed25519，确保兼容 Sequoia PGP）：
   ```bash
   gpg --batch --passphrase '<YOUR_PASSPHRASE>' --quick-generate-key \
     "brutald Packaging <ibrother@users.noreply.github.com>" rsa4096 sign 0
   # 导出私钥内容，用于配置到 GitHub Secret GPG_PRIVATE_KEY
   gpg --armor --export-secret-keys "brutald Packaging"
   ```
2. **配置 GitHub Repository Secrets**（仓库 `Settings -> Secrets and variables -> Actions -> New repository secret`）：
   - `GPG_PRIVATE_KEY`：上述导出的完整 ASCII-armored 私钥（含 `BEGIN/END PGP PRIVATE KEY BLOCK`）
   - `GPG_PASSPHRASE`：生成密钥时设置的密码短语（若无密码可留空或不设）
3. **开启 GitHub Pages**（仓库 `Settings -> Pages`）：
   - Source 选择 **Deploy from a branch**
   - Branch 选择 `gh-pages` 与 `/ (root)` 并保存（首次运行 workflow 后会自动创建 `gh-pages` 分支）

---

## 许可证

本项目基于 [GNU General Public License v3.0](LICENSE) 开源。
