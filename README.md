<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.png">
  <img alt="DockHop" src="docs/images/logo-light.png" width="420">
</picture>

**只需两步，把整个 Docker 服务安全、完整地搬到新服务器**

[![CI](https://github.com/lx969788249/dockhop/actions/workflows/ci.yml/badge.svg)](https://github.com/lx969788249/dockhop/actions/workflows/ci.yml)
[![Apps](https://github.com/lx969788249/dockhop/actions/workflows/apps.yml/badge.svg)](https://github.com/lx969788249/dockhop/actions/workflows/apps.yml)
[![Release](https://img.shields.io/github/v/release/lx969788249/dockhop)](https://github.com/lx969788249/dockhop/releases/latest)
[![Stars](https://img.shields.io/github/stars/lx969788249/dockhop?style=flat&logo=github)](https://github.com/lx969788249/dockhop/stargazers)
![Platform](https://img.shields.io/badge/platform-Linux-FCC624?logo=linux&logoColor=black)

[快速开始](#快速开始) · [和手动迁移的区别](#和手动迁移的区别) · [迁移哪些东西](#迁移哪些东西) · [更多用法](#更多用法) · [常见问题](#常见问题)

</div>

**DockHop** 是一个用 **Go** 编写的零依赖 Linux Docker 整机/单服务迁移工具。通过一条引导命令拉起校验后的单二进制程序，两台服务器无需配置 SSH、无需额外安装依赖、无需拉取第三方辅助镜像，就能把正在运行的容器、Compose 项目、数据卷、挂载目录、自定义网络与容器内改动原样迁到新服务器——**端到端加密传输，失败自动事务回滚，用完自动清理无残留**。

## 快速开始

在**旧服务器**和**新服务器**上运行同一条命令（入口脚本会自动校验二进制 SHA-256，国内优先走 Gitee 镜像）：

```bash
bash <(curl -fsSL https://dockhop.run)
```

1. **旧服务器**：选 `[1] 迁出`，勾选要迁移的容器或 Compose 项目。短暂停机打包完数据后服务立即恢复运行，屏幕会给出一条加密迁移链接（此时保持窗口开着）。
2. **新服务器**：选 `[2] 迁入`，粘贴这条链接。预检、断点续传下载、安全校验、镜像加载、数据恢复与启动验证全部自动完成；成功后旧服务器自动退出并销毁链接。

```text
# 第一步：旧服务器（迁出）
$ bash <(curl -fsSL https://dockhop.run)
[1/6] 检查环境 ✓ Docker 27.5 · Compose v2
[2/6] 选择要迁移的服务 ✓ halo, postgres
[3/6] 读取配置 ✓ 2 个容器 · 1.2GB
[4/6] 停机并打包数据 ✓ 停机 8 秒（已恢复运行）
[5/6] 导出镜像 ✓ 2 个镜像
[6/6] 等待新服务器连接 → 复制屏幕上的迁移链接（迁入成功后自动结束）

# 第二步：新服务器（迁入）
$ bash <(curl -fsSL https://dockhop.run)
[1/6] 检查环境 ✓ Docker 29.2 · Compose v2
[2/6] 迁入前检查 ✓ 空间与端口无冲突
[3/6] 下载迁移包 ✓ 1.2GB · 校验通过
[4/6] 加载镜像 ✓ 2 个镜像
[5/6] 恢复数据 ✓ 1 卷 · 1 目录 · 已核对摘要
[6/6] 启动服务 ✓ 2 个容器运行正常
✅ 迁入成功
```

> [!NOTE]
> 迁移链接里含有一次性解密密钥，不要发给别人。新服务器上也只粘贴你自己旧服务器上显示的链接：迁入会照着迁移包在这台服务器上重建容器、写入数据。

> [!TIP]
> 新服务器连不上，几乎都是旧服务器没有放行端口（默认 TCP 8080）。在云服务商的安全组和服务器防火墙里放行即可；旧服务器如果处于 NAT 后面或有多张网卡，可加 `out --host 公网IP`（或内网直连 IP）。

## 核心特性

- **真正完整，不丢隐蔽配置**：直接通过 Docker API 原样读取与重建容器配置，保留 GPU、自定义停止等待时间、`-it`、资源限制、健康检查、自定义网络与固定 IP；Compose 项目（包括单服务项目）整套配置与引用文件原样迁走，迁完照常 `docker compose up -d`；连容器可写层里没挂载出来的改动文件也不丢。
- **失败自动回滚，断电也能补救**：对新服务器的每一处改动都先写事务日志。任何一步失败、按 Ctrl+C，甚至进程被强杀或断电重启，都能把这次迁入的内容清理干净、把被替换的原有服务和数据放回原处，不留半截烂摊子。
- **端到端加密与全链路校验**：传输走证书指纹绑定的 HTTPS，迁移包与镜像文件用 [`age`](https://age-encryption.org/) 加密，迁移计划附带 SHA-256 防调包，卷与挂载目录在打包和写入两道关卡逐流核对文件清点与校验和；大文件传输支持自动断点续传。
- **离线可用、小系统盘友好、零残留**：单二进制不依赖系统库，不拉取 `alpine` 等辅助镜像（国内服务器/内网同样可用）；遇到软路由/NAS/双盘 VPS“小系统盘 + 大数据盘”场景时，会自动改用 Docker 数据盘作临时工作目录；运行结束后自动清理中间产物与程序自身。
- **真机 CI 持续验收**：每次提交及每周定时在真实双机 Docker 环境中跑完 **21 个端到端迁移场景**，覆盖 WordPress、Nextcloud、Gitea、Vaultwarden、Uptime Kuma、Halo、Memos、1Panel（跨项目共享网络）、离线仓库、digest 固定镜像，以及 **Docker 20.10 ↔ 27.5 ↔ 29（containerd 存储）跨版本双向迁移**。

## 和手动迁移的区别

| 迁移痛点 | 手动 `tar` / `rsync` / `docker save` | DockHop |
|---|---|---|
| 匿名卷、自定义网络固定 IP、别名、GPU、`stop_timeout` | 极易漏迁，跑起来才发现配置变样 | 直接通过 Docker API 原样读取与重建 |
| 容器内未挂载但修改过的文件（如临时改过的配置） | 直接丢失 | 自动识别可写层改动（含删除记录）一并迁移 |
| 停机时间 | 往往要等镜像导出和跨机传输都完成 | 仅打包数据时短暂停止，打包完立刻恢复源机服务 |
| 跨机大文件传输中断 | 重头再来，或手动处理续传和校验 | 自动断点续传 + `age` 加密 + 流式 SHA-256 核验 |
| 迁到一半端口冲突 / 磁盘满 / 容器起不来 | 新服务器已改脏，需要手工逐项清理还原 | 事务日志自动回滚，新机回到迁入前的原样 |
| 新机已有相同镜像，或能直接从仓库按摘要拉取 | 仍然傻传整份大镜像 | 自动跳过重复传输，仅补传缺失镜像 |
| 跨 Docker 版本（如 20.10 → 29 containerd 存储） | 导出格式与差异行为变化易踩坑 | 每个版本 CI 实测 20.10 ↔ 27.5 ↔ 29 双向迁移 |

## 迁移哪些东西

- **镜像**：与旧服务器版本完全一致。新服务器本机已有、或能从镜像仓库按摘要拉到一致平台与版本时，自动跳过传输
- **数据卷与挂载目录**：原样保留属主、权限、修改时间、软链接、硬链接、扩展属性（ACL/xattr）与稀疏文件；打包与恢复两道关卡核对文件数、字节数与流 SHA-256
- **容器内未挂载的改动**：容器可写层中新增、修改或删除的文件一并迁走
- **全部运行参数**：端口映射、环境变量、启动命令、重启策略、GPU/设备、资源限制、健康检查、停止信号与超时等
- **网络配置**：自定义网络（含 `internal` 隔离属性）、固定 IP、网络别名
- **Docker Compose 项目**：项目目录、配置文件、`.env` 与项目外引用的文件，迁完直接继续 `docker compose` 管理
- **容器状态**：原样还原运行、暂停或停止状态，并按 `depends_on` 依赖顺序拉起

## 系统要求

- Linux，`x86_64`、`arm64` 或 `armv7`，用 `root` 运行
- Docker `20.10` 或更新版本
- 迁移 Compose 项目时，新服务器已安装 `docker compose`
- 引导命令需要 `curl`（或 `wget`）和 `sha256sum`，常见发行版均自带
- 新服务器能连通旧服务器的一个 TCP 端口（默认 `8080`，可用 `--port` 修改）

## 更多用法

平时直接按交互菜单走就够了。需要自定义端口、内网直连或自动化执行时，把选项加在命令后面，例如：

```bash
bash <(curl -fsSL https://dockhop.run) out --port 9000
```

| 选项 | 作用 |
|---|---|
| `out --port 端口` | 下载服务用的端口，默认 `8080`。安全组只放行了特定端口时用它 |
| `out --host 地址` | 链接里用的 IP 或域名。自动探测不准（NAT、多网卡），或者想走内网直连时用 |
| `out --include a,b` | 只迁移这几个容器（或它们所在的 Compose 项目），不显示选择菜单 |
| `out --stop-shared` | 允许临时停掉和所选容器共用数据的其他容器，打包完自动恢复 |
| `in --yes` | 检查发现的常规问题自动按推荐方式处理（高危覆盖类冲突仍需人工确认） |
| `in --existing replace\|skip\|fail` | 新服务器已有同名服务时：替换（先备份）、保留已有的，或者停止迁入 |
| `in --keep-succeeded` | 一次迁多组服务、部分起不来时，保留已经正常运行的，只删除起不来的 |

| 环境变量 | 作用 |
|---|---|
| `DOCKHOP_HOME` | 指定工作目录，默认 `~/.dockhop`（不设置时，系统盘空间不足会自动切到 Docker 所在的大容量本地盘） |
| `DOCKHOP_MIRROR` | 下载程序用的镜像站。不设置时，国内先用 Gitee，其他地方先用 GitHub |
| `DOCKHOP_NO_STATS=1` | 不统计、也不显示迁移次数（同时识别 `DO_NOT_TRACK=1`） |

完整说明见 `dockhop --help`。

## 常见问题

<details>
<summary><b>新服务器连不上怎么办？</b></summary>

多半是端口没放行。在旧服务器的云服务商安全组和防火墙里放行 TCP 8080（或者 `--port` 指定的端口），例如 `ufw allow 8080/tcp`，然后在新服务器上用同一个链接重新迁入。

链接里的 IP 不对（NAT、多网卡、或者想走内网）时，在旧服务器上用 `out --host 目标IP` 重新迁出。
</details>

<details>
<summary><b>旧服务器要停机多久？打包后旧服务器新产生的数据会同步吗？</b></summary>

只在打包数据时停一下，打包完马上恢复。小服务不到 1 秒，几百 MB 的数据库几十秒。导出镜像和跨机传输都不影响旧服务器上的服务。

注意：DockHop 迁移的是**停机打包时刻的容器数据快照**（只停掉相关容器，不冻结非 Docker 宿主机进程或共享存储的外部写入；打包期间若检测到宿主机文件被外部改动会自动中止）；旧服务器恢复运行后产生的新写入不会同步到新服务器。如果你希望彻底不丢一笔写入再切流，请在迁出前先停止外部写入流量，等新服务器迁入验证后再切流量。对于挂载 NFS/CIFS 或外部存储插件的远端共享卷，迁入默认拒绝把旧快照写回共享存储，避免覆写源机新数据，仅在人工确认后挂载原存储而不回灌旧快照。
</details>

<details>
<summary><b>迁入失败了，新服务器会不会被弄乱？</b></summary>

不会。迁入失败或按了 Ctrl+C，这次迁入的内容会被删掉，被替换的原有服务放回原处。删除、放回的过程中再按 Ctrl+C，会先提醒现在停止可能留下没收拾完的东西（下次运行会接着处理），确定要停止就再按一次。处理好问题后用同一个链接重新迁入，已经下载好的不用重新下载。

程序被强制结束（比如 OOM 或断电）也没关系，下次运行时会先按事务日志还原。
</details>

<details>
<summary><b>新服务器上已经有同名的容器或 Compose 项目？</b></summary>

迁入前会问你：替换它（先备份，迁入失败时放回原来的），还是保留已有的、跳过这一项。

数据卷和目录也一样：新服务器上已有同名的数据卷，或者同一个目录里已经有东西时，迁入前会提示，迁移过来的数据会替换它们（同样先备份，失败时放回原来的）。

替换的是 Compose 项目、迁入又失败了的话，放回去的容器里有没挂载出来的改动时，它的镜像名会变成 `dockhop-rollback:…`：这些改动是先存成这个镜像、再按它放回去才保住的。容器正用着这个镜像，删不掉；以后这个服务按项目重建（更新镜像、`docker compose up -d --force-recreate`）时会换回项目里写的镜像，容器里没挂载出来的改动也会和平时重建一样丢掉，之后可以用 `docker rmi` 删掉这个镜像。
</details>

<details>
<summary><b>一次迁了好几个服务，只有一个起不来？</b></summary>

会问你全部删除（推荐），还是只删起不来的、保留已经正常运行的。之后用同一个链接重新迁入，已经迁好的会跳过。
</details>

<details>
<summary><b>为什么有的容器镜像名变成了 <code>dockhop-image:…</code>？</b></summary>

两种情况：这个容器里删过镜像自带的文件；或者它用的镜像在旧服务器上已经被更新掉，实际跑的是旧版本。DockHop 迁的是容器实际在用的内容，所以给镜像起了这个名字。以后想升级，用原来的镜像名重新创建就行（容器里没挂载出来的改动会丢）。
</details>

<details>
<summary><b>需要多少磁盘空间？系统盘很小怎么办？</b></summary>

两边都会提前算好：旧服务器在停机之前检查，新服务器在下载之前检查，不够就先停下。

如果你是软路由（如 iStoreOS / OpenWrt）、NAS 或双盘 VPS，默认 `~/.dockhop` 所在的系统盘空间不足、但 Docker 数据目录在另一块更大的本地盘上时，DockHop 会自动改用那块数据盘作为临时工作目录（迁完自动清理）；也可以手动加 `DOCKHOP_HOME=/大一点的盘/dockhop` 指定目录。
</details>

<details>
<summary><b>会在服务器上留下文件吗？</b></summary>

不会。程序每次运行完就删掉，迁移成功后临时工作目录也会删掉。迁入失败时会留下日志和已下载的加密迁移包，方便用同一个链接断点续传重试；不再迁移时直接删除即可。
</details>

<details>
<summary><b>迁移次数是怎么统计的？会上传我的信息吗？</b></summary>

迁入成功后，程序向 `dockhop.run` 发一个空请求，成功次数加 1；迁出、迁入动手之后失败时也发一个请求，失败次数加 1，并只附带失败所在的固定步骤代号（如 `in:start`、`in:data`，用来改进稳定性；还没改动服务器就停下的不算）。统计里只存次数和步骤代号，不存 IP，也不存任何服务器信息（IP 只用来防止有人刷次数），只把累计成功次数显示在程序开头菜单。

如果迁移失败且你在交互终端运行，程序还会另外询问你是否同意将**脱敏后的错误日志**上传给开发者，用来排查故障。默认选项是**否**（直接回车不上传），绝不自动上传；只有你明确输入 `y` 才会上传。上传前会自动剥离容器输出、健康检查输出与 Compose 原始输出，并隐藏密码、密钥、Token、公私网 IP、迁移链接、主机名、邮箱和家目录用户名等隐私信息，仅保留系统/Docker 版本、迁移步骤、容器/项目名与报错摘要以便排障（不会上传容器内业务数据，也不会对外公开展示）。不想统计也不希望看到上传询问的话，运行前设置 `DOCKHOP_NO_STATS=1`（也认 `DO_NOT_TRACK=1`）。

另外，旧服务器的网卡上没有公网地址时（例如在 NAT 后面），迁出会访问 api.ipify.org 等网站查出自己的公网 IP，写进迁移链接；用 `out --host 公网IP` 指定了就不查。
</details>

<details>
<summary><b>链接被别人拿到了会怎样？</b></summary>

旧服务器的下载服务开着的时候，拿到完整链接的人能下载并解开你的数据；只拿到 `#` 前面那部分的人什么也下载不了。迁入成功后链接自动失效；不想迁了，在旧服务器上按 Esc 再按回车，链接马上失效；新服务器 30 分钟没有连过来，旧服务器也会自动结束传输，链接随即失效。
</details>

<details>
<summary><b>出错了怎么反馈？</b></summary>

失败时程序会询问是否同意上传脱敏后的错误日志（默认不上传），帮助改进 DockHop。结果里也会给出本地日志位置——本地日志虽然已自动隐藏密码和密钥，但为了方便你在本机排障会保留容器原始输出，若要手动附到公开 [Issue](https://github.com/lx969788249/dockhop/issues)，请先核对其中是否包含业务文本。
</details>

## 参与开发

DockHop 用 Go 编写，编译成一个不依赖系统库的单二进制程序。设计说明见 [docs/design.md](docs/design.md)，每个版本在设计上改了什么、为什么改见 [docs/changelog.md](docs/changelog.md)，写代码的规矩见 [CLAUDE.md](CLAUDE.md)。

```bash
go test ./...                                # 单元测试
go test ./internal/ui -update                # 屏幕输出改了以后，更新快照
go test ./internal/codecheck -run Report -v   # 结构体检：复杂度最高的函数（发布前看一次）
scripts/build.sh 0.0.0-dev dist              # 编译三个架构，生成带校验值的 run.sh
go test -c -tags integration -o dockhop.test ./test/integration
CGO_ENABLED=0 go build -tags testpoint -o dockhop ./cmd/dockhop   # 测试版：认测试用的设置（模拟失败、中断）
sudo DOCKHOP_BIN=$PWD/dockhop ./dockhop.test -test.v              # 在真实 Docker 上的验收测试（需要 root）
test/apps/run.sh wordpress                   # 在两台模拟服务器之间迁移一个真实应用
```

一行命令用的 `run.sh` 是发布时由 `scripts/run.sh.in` 生成的，不要直接改它。

改了设计时，`docs/design.md` 直接改成新的样子，改了什么、为什么改记在 `docs/changelog.md`。修缺陷和加功能分开提交，方便单独回滚和审查。

## Star History

[![Star History Chart](https://api.star-history.com/svg?repos=lx969788249/dockhop&type=Date)](https://star-history.com/#lx969788249/dockhop&Date)

## 许可证

[GPL-3.0](LICENSE)：可以自由使用、修改和分发；分发修改后的版本时，也要以 GPL-3.0 公开源代码。
