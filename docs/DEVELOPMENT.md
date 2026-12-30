# GitHub 本地软件管理与更新工具 · 详细开发文档

- **文档版本**：v1.0（定稿基线）
- **目标平台**：Windows 10 / 11（x64 优先，兼容 arm64 包处理），普通用户权限运行
- **技术栈**：Go（本机已验证 1.27.5，`CGO_ENABLED=0`）+ `github.com/vivaui/viva`（**精确锁定 `v0.7.1`**）+ `github.com/pelletier/go-toml/v2`（`v2.4.3`）+ `golang.org/x/sys`（`v0.50.0`）
- **配套文件**：同目录 `ui-design.html`（离线可交互高保真原型）、`screenshots/`（原型参考截图）

---

## 0. 导读与定稿决策速查

### 0.1 交付物说明

> **品牌定稿更名公告（2026-12-30）**：本工具正式定名 **GhStash**（图标选定「雾蓝立体封箱」方案），按全新独立工具处理，不再兼容任何旧 `ghstash` 命名的路径/凭据/环境变量：
> - Go 模块：`github.com/qingyu910/ghstash`（原占位 `github.com/example/ghstash`）；入口：`./cmd/ghstash`；构建产物：`ghstash.exe`（PE 版本信息 `GhStash` / publisher `ghstash` / 窗口类 `app.ghstash`）。
> - 窗口标题、顶栏标题、托盘 Tooltip 均为 **`GhStash`**；单实例 ID 使用全新 GUID `ghstash-9f4b2c81-6e3d-4a7f-8c5b-20261230`。
> - 凭据管理器 service 名为 **`ghstash`**（无旧 `ghstash` 回退）；数据目录环境变量为 **`GHSTASH_DATA_DIR`**（无 `GHPM_DATA_DIR` 回退）；门控测试环境变量前缀统一改为 `GHSTASH_*`。
> - 临时/备份目录统一新前缀：`.ghstash-dl-*`、`.ghstash-staging-*`、`.ghstash-backup-*`、`.ghstash-oldbackup-*`、`.ghstash-rollback-*`、`<原名>.pre-ghstash-backup-*`；解包临时目录 `%TEMP%\ghstash-extract-*`（归属标记文件 `.ghstash-extract-owned`）。下文中的旧代号残留均已同步替换。


| 文件 | 用途与打开方式 |
|---|---|
| `ui-design.html` | 双击用 Chrome / Edge 打开即可，完全离线、不请求任何网络。顶部的深色细条是**“原型预览工具条”（不属于正式软件界面）**，可一键切换全局异常横幅、直达各个弹窗、切换深/浅色主题。默认停在网格视图仅用于展示，正式版首次启动默认列表视图并记住用户选择。 |
| `screenshots/01-grid-dark.png` | 深色主题 · 网格视图（5 列自适应卡片 + 底部紧凑摘要栏） |
| `screenshots/02-list-dark.png` | 深色主题 · 列表视图（5 列富行 + 底部完整上下文详情区） |
| `screenshots/03-modal-root-tree.png` | “选择程序根目录”对话框（Tauri NSIS 示例：解包总根 + 顶层忽略清单勾选） |
| `screenshots/04-modal-add.png` | “添加软件”对话框（常显基础项 + 折叠高级选项 + 测试匹配） |
| `screenshots/05-modal-rename.png` | 已安装软件改名/改路径导致目标目录变化时的“三选一（无默认勾选）”对话框 |
| `screenshots/06-modal-uninstall.png` | “卸载”确认框（列出待移入回收站的具体路径与大小、备用“仅移除条目”链接） |
| `screenshots/07-tasks-logs.png` | “任务与日志”页（活动任务卡：运行中 + 等待确认根目录；历史记录与结构化错误详情） |
| `screenshots/08-settings.png` | “设置”页（安装与更新、网络与 GitHub、解包工具、存储与日志） |

### 0.2 已定稿决策速查表（实现不得偏离）

| 领域 | 定稿结论 |
|---|---|
| 软件来源 | 仅**公开 GitHub 仓库 Releases**。手动维护条目。不支持私有仓库；Token 仅用于公开仓库 API 提额。 |
| 安装包原则 | **绝不运行安装程序**（不静默执行 `.exe` 安装器，不调 `msiexec`，不调 `lessmsi` 之外的 msiexec 替代也不调）。全部用外部工具把文件解出来，作为普通绿色目录使用。 |
| 外部解包工具 | 只用三类：**`7z`**（核心必需，完整 `7z.exe` + 同目录 `7z.dll`）、**`innounp`**（仅 Inno Setup）、**`dark`**（仅 WiX Burn Bundle 外层；识别到同类 `wix.exe` 可作替代）。**不引入 `lessmsi`**。 |
| 目录命名规则 | `<生效上级根位置>\<软件名称>`。全局默认位置与单软件 `install_root_override` **含义完全一致（都是上级目录）**，最里一层永远是软件名称。 |
| 改名 / 改上级位置导致已安装目录变化 | 弹窗三选一：`移动文件夹` / `保留旧文件夹` / `取消修改`，**三个单选初始均不勾选**，选择后才可确认。保留旧文件夹后，后续更新写入实际 `installed_dir`。 |
| 包格式优先级 | 全局默认 `archive_first`（同架构**优先 `.zip` / `.7z`**，没有再选离线 NSIS `.exe`）。单个软件可覆盖为 `exe_first` 或 `archive_only`（只用压缩包）。`Web Setup`/`web-setup`/`*.blockmap` 一律硬排除。 |
| 解包器路由 | `auto` 按包特征选首选工具，失败后按顺序换候选兜底，全程在独立临时目录试错。单软件可锁定只用 `7z` / `innounp` / `dark`。 |
| 嵌套解包 | 只继续拆**安装载荷层**（如 Electron 内层 `app-64.7z`、MSI 外层 `.cab` 介质），绝不拆软件内部资源压缩包或运行库安装包。多个内层载荷让用户选一次并记住规则。 |
| 程序根目录确认 | **首次安装必须弹出目录树窗口由用户手动确认**。确认后保存泛化掉版本号的 `root_pattern`、内层载荷规则 `payload_rule`、顶层忽略项 `top_ignores` 和成功的解包器路由。更新套不上时进入 `等待确认根目录`（释放并发名额），旧目录不动。 |
| 文件替换策略 | **干净暂存目录整体替换**（不就地覆盖合并，避免旧 DLL/asar 残留）。安装后记录干净基线；更新时**自动对比带回**安装后新增/修改的非程序用户文件（排除二进制后缀和缓存日志目录），可在详情查看 `carried_files`、在设置或单软件关闭。 |
| 备份与回滚 | 默认在同级保留**最近 1 份**隐藏备份目录（设置可关）。提供手动“回滚到上一版本”（同样走事务切换，不回滚 `%APPDATA%` 等外部配置）；更新过程失败自动回滚。 |
| 快捷方式 | 默认不建；单软件可勾选开始菜单 / 桌面。只管理本工具创建并记录的 `.lnk`，工作目录设为程序所在目录。路径用系统 Known Folder（兼容 OneDrive 桌面）。 |
| 网络与加速 | 代理三模式：`跟随系统`（默认）/ `直连` / `自定义`（HTTP/HTTPS/SOCKS5），带“测试连接”。只走官方 GitHub 链接 + 代理，**不接第三方加速前缀**。TLS 证书强制校验。 |
| 更新触发 | 默认**启动时自动检查更新（只检查不下载）**，设置可关。下载、安装、更新、回滚必须由用户点击触发。 |
| 卸载 | 主菜单只放一个 `卸载…`，确认后把本工具管理的安装目录、隐藏备份、自建 `.lnk` **移入 Windows 回收站**并移除条目；弹窗内提供不显眼的“仅移除条目（保留文件）”备用链接。回收站放不下需永久删除时必须经系统/工具明确确认，绝不静默永久删。永不自动删 `%APPDATA%` / `%LOCALAPPDATA%` 个人数据。 |
| 配置与状态文件 | **纯便携**：全部放在程序 `exe` 同级 `data\` 目录。**全局设置用 `config.toml`（支持注释）**，**软件条目用 `apps.json`（JSON）**，**安装事实/检查缓存/界面偏好用 `state.json`**，基线单独存 `state\baselines\<id>.json`。密钥存 Windows 凭据管理器，不进任何文件。 |
| UI 与视图 | 单窗口三页签：`软件列表` / `任务与日志` / `设置`。主列表支持 `列表` 与 `网格` 切换（`ui.Choice`），视图偏好存 `state.json`（首次默认 `list`）。 |

---

## 1. 产品边界与运行约束

### 1.1 支持矩阵

| 类别 | 首版支持情况 | 说明 |
|---|---|---|
| `.zip` / `.7z` 绿色压缩包 | 完整支持（首选） | `7z x` 解包；自动推断单外层目录 + 首次手动确认根目录。 |
| Tauri NSIS `.exe`（`*-setup.exe`） | 完整支持（解包，不运行） | `7z` 解外层一次。主程序与 `resources\` 平铺在根目录；默认建议忽略 `$PLUGINSDIR`、含 WebView2 安装器的 `$TEMP`、根目录卸载程序。 |
| Electron-builder NSIS `.exe` | 完整支持（两层解包，不运行） | 外层 `7z` → 按目标架构**只选一个**内层包 `$PLUGINSDIR\app-64.7z`（或 `.zip`）、`app-arm64.*`、`app-32.*` → 再 `7z` 解内层。多架构包绝不混拆。 |
| Electron-builder 便携 `.exe`（portable target） | 支持（含 `useZip` 变体） | 若内部为 `app-*.7z` 按内层包处理；若 `useZip` 变体无内层包，程序文件位于 `$TEMP\<随机目录>\` 或 `$PLUGINSDIR\app`，在目录树确认窗口按“含主程序与资源的目录”候选高亮，由用户确认。工具内启动时可注入 `PORTABLE_EXECUTABLE_DIR`（见 §10.6）。 |
| Inno Setup `.exe` | 支持（外部解包） | `innounp` 专用解包（`7z` 对 Inno 支持不完整，作为兜底尝试）。Inno ≠ NSIS，严禁路由错。 |
| WiX Burn Bundle 外层 `.exe` | 支持（外层 + 内层载荷） | `dark`（或同类 `wix.exe burn extract`）拆外层，按 `UX\manifest.xml` 把 `a0` 等匿名载荷映射回真实文件名，再对内层 `.msi` 走 7z 流程。 |
| `.msi` 文件资源 | 支持（尽力解包 + 人工确认把关） | 仅用 `7z x` 解（MSI 在 7z 中属 `Compound` 处理器），若只有顶层 `.cab` 安装介质则继续解外层 CAB；文件名可能与安装后不完全一致，由首次根目录确认窗口展示真实结果给用户把关，确认不了就不装。 |
| `.exe` 联网下载器（`nsis-web` / Web Setup） | **不支持，硬排除** | 安装包内没有应用本体，运行时才联网下载，纯静态解包拿不到程序。 |
| 加密压缩包 / 加密安装包 | **不支持** | 非交互运行 + 输出特征检测，明确报 `E_ENCRYPTED_ARCHIVE`，绝不卡在密码输入提示。 |
| Windows 服务 / 驱动 / 文件关联 / 右键菜单注册 | **不做** | 纯解包的固有边界。界面在首次根目录确认窗口和文档说明中明示。依赖系统服务才能运行的软件不适合本工具。 |
| WebView2 运行时安装 | **不代装** | 本工具自身 UI 用 Win32 + Direct3D 11（不需要 WebView2）。被管理的 Tauri 软件若目标系统缺 WebView2 导致启动失败，提供微软官方下载链接提示。 |
| 本工具更新它自己 | **首版不支持** | Windows 锁住正在运行的 exe 及目录。用户手动下载新版 zip 覆盖 exe 即可，`data\` 不受影响。 |

### 1.2 运行与进程模型

- 普通用户权限运行，**不请求管理员提权、不弹 UAC**。权限不足（如安装根目录或 `data\` 不可写）时明确提示用户更换目录。
- 单实例运行：第二实例启动时唤起已有主窗口并退出自身（见 §11.8）。
- 平时关闭窗口即退出，不常驻后台；若有任务正在运行，关窗时弹窗提供 `最小化到托盘继续` 与 `取消任务并退出`（见 §11.7）。
- 被工具“启动”的用户软件和“外部解包器”子进程采用**两种完全隔离的进程生命周期**：解包器放进 `KILL_ON_JOB_CLOSE` 的 Job Object（工具退出或取消任务时全部杀掉）；用户启动的软件**绝不放进该 Job**（工具退出后软件照常运行）。

---

## 2. 技术栈、版本锁定与构建

### 2.1 依赖与版本锁定（硬性纪律）

`github.com/vivaui/viva` 当前处于 `0.x` 快速演进期，官方明言小版本不保证 API 兼容（`v0.7.0` 删除了 `ui.C` 参数，`v0.7.1` patch 版本也直接移除了旧按钮变体 API）。且官网在线文档部分页面跟随 `main` 分支，可能包含已发布版没有的签名。

**纪律**：
1. `go.mod` 精确写 `github.com/vivaui/viva v0.7.1`（不带 `>=`、不用 `latest`），提交 `go.sum`。
2. **绝不执行 `go get -u` 或在未评估的情况下升级 Viva**。升级 Viva 必须单独立项：阅读对应版本 release notes、对照源码改签名、跑 `go tool viva vet` 和全量测试。
3. 写代码时以本地模块缓存源码和 `go doc github.com/vivaui/viva/ui ...` 为准，不从旧博客复制签名。
4. 优先使用主包 `ui.*` 内置组件；不使用 `viva add` 把组件源码复制进项目（减少升级分叉面）。需要子包时按需 import（如 `ui/markdown`、`ui/textview`）。

### 2.2 `go.mod` 模板

```go
module github.com/qingyu910/ghstash

go 1.27

require (
	github.com/pelletier/go-toml/v2 v2.4.3
	github.com/vivaui/viva v0.7.1
	golang.org/x/sys v0.50.0
)

// 开发工具锁定：无需全局安装 viva CLI，通过 go tool viva 调用
tool github.com/vivaui/viva/cmd/viva
```

> 说明：`golang.org/x/net`（用于自定义 SOCKS5 代理 `proxy.SOCKS5` 或校验）若直接使用，也作为显式间接依赖固定版本，不写死未验证版本号，初始化时执行 `go mod tidy` 锁定。Viva 自身已依赖 `golang.org/x/sys v0.50.0` 与 `pelletier/go-toml/v2 v2.4.3`，本机模块缓存已确认这两个版本可用。

### 2.3 常用构建与检查命令

```powershell
# 开发期运行（可看到 stderr 日志，便于调试）
$env:CGO_ENABLED = "0"
go run ./cmd/ghstash

# 静态检查与 Viva 声明式规则检查
go vet ./...
go tool viva vet ./...

# 正式发布构建（viva build 在 Windows 自动加 -H=windowsgui 与图标资源，不弹黑色控制台窗口）
go tool viva build -o dist/ghstash.exe ./cmd/ghstash

# 纯 go build 等价参数（图标资源需先用 rsrc / windres 或 viva build 生成 .syso）
go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist/ghstash.exe ./cmd/ghstash

# 单元测试（纯逻辑包可在任意平台跑）
go test ./internal/...

# 无头 UI 布局检查与截图（vivahead 构建标签）
$env:CGO_ENABLED = "0"
go test -tags vivahead ./internal/ui/...
```

> **关于 `-race`**：Windows 下 Go 的竞态检测器依赖 C 编译器（cgo），本机 `CGO_ENABLED=0` 无 GCC 时跑不了 `-race`。因此要求所有核心业务包（配置合并、队列状态机、资源匹配、基线对比、journal 恢复）**不依赖 Windows API 即可编译**，在 Linux CI（或 WSL 开 `CGO_ENABLED=1`）中跑 `go test -race ./...`。

### 2.4 本机工具链实测基线（供联调参照）

本机当前环境实测结果（代码不得硬编码这些路径，只用于测试对照）：
- Go：`go1.27.5 windows/amd64`，`CGO_ENABLED=0`。
- `PATH` 第一个 `7z.exe`：`D:\Tools\7-Zip\7z.exe`（版本 26.03，同目录有 `7z.dll`，`7z i` 支持 `Nsis`）。
- `PATH` 第二个 `7z`（Scoop shim）：`%USERPROFILE%\scoop\shims\7z.exe`（指向 `%USERPROFILE%\scoop\apps\7zip\current\7z.exe`，版本 26.06，支持 `Nsis`）。
- `SCOOP` 与 `SCOOP_GLOBAL` 环境变量**均为空**，但 `PATH` 包含 `%USERPROFILE%\scoop\shims`，且 `7z.shim`、`dark.shim`、`innounp.shim` 文件都存在。
- `dark`：`%USERPROFILE%\scoop\apps\dark\current\dark.exe`（WiX 3.14.1）。
- `innounp`：`%USERPROFILE%\scoop\apps\innounp\current\innounp.exe`（2.72.0）。
- **7z 格式命名陷阱**：MSI 在 `7z i` 与 `7z l -slt` 里对应的处理器名是 **`Compound`**（`Compound msi msp`），**不是 `Msi`**；NSIS 是 **`Nsis`**。

---

## 3. 工程结构与目录规划

### 3.1 源码仓库布局

```text
ghstash/
├─ go.mod
├─ go.sum
├─ assets/
│  └─ app.ico                     # 应用与托盘图标
├─ cmd/
│  └─ ghstash/
│     └─ main.go                  # 入口：单实例锁、data 目录初始化、恢复检查、启动 Viva
└─ internal/
   ├─ domain/                     # 纯数据结构、枚举、错误码（不 import ui / windows）
   │  ├─ types.go                 # Settings, AppEntry, RootRule, InstallState 等
   │  ├─ status.go                # 条目状态与任务阶段枚举
   │  └─ errors.go                # AppError（Code, Stage, Message, Cause, Retryable, Hint）
   ├─ config/                     # config.toml 与 apps.json 读写、保注释、原子写、外部监听
   │  ├─ store.go                 # 配置加载、校验、last-known-good 缓存
   │  ├─ toml_edit.go             # 基于 pelletier unstable AST 的局部值替换
   │  ├─ atomic.go                # Windows MoveFileEx 原子替换、.bak 轮换
   │  └─ watch.go                 # 封装 app.WatchDirectory + 防抖 + 自写哈希抑制
   ├─ state/                      # state.json、baselines、安装事务 journal 持久化
   │  ├─ store.go
   │  └─ journal.go
   ├─ secrets/                    # Token / 代理密码安全存储接口
   │  ├─ store.go                 # Store 接口（Get/Set/Delete）
   │  └─ wincred.go               # 基于 app.StoreSecret / LoadSecret / DeleteSecret 实现
   ├─ netx/                       # HTTP 客户端、代理三模式、限速与重试
   │  ├─ client.go                # Transport 构造、自定义代理 dialer
   │  ├─ proxy.go                 # system(app/proxy)/direct/custom 适配
   │  └─ redact.go                # 日志与错误信息脱敏
   ├─ github/                     # GitHub REST API 与 Release 模型
   │  ├─ client.go                # ETag、Token 域限制、RateLimit 解析、CheckRedirect
   │  ├─ releases.go              # ListReleases、GetRepo、缓存结构
   │  └─ matcher.go               # 资源硬排除、架构匹配、优先级、关键词匹配与评分
   ├─ download/                   # 流式下载、.part、断点续传、SHA-256 校验
   │  └─ downloader.go
   ├─ tools/                      # 外部解包器发现、能力检测、版本查询
   │  ├─ discover.go              # PATH / 注册表 PATH / Scoop .shim / SCOOP env / 手动覆盖
   │  └─ capabilities.go          # 7z.dll 检查、7z i 格式检测、缓存结果
   ├─ extract/                    # 解包执行与多层载荷处理、目录树构建、根目录规则
   │  ├─ runner.go                # 非交互进程封装、Job Object、输出环形缓冲、超时取消
   │  ├─ sevenzip.go              # 7z l -slt 类型识别、7z x 参数
   │  ├─ inno.go                  # innounp 参数与错误判定
   │  ├─ wixdark.go               # dark / wix.exe 参数、manifest.xml 载荷名映射
   │  ├─ pipeline.go              # 路由 + 兜底 + 内层载荷策略
   │  ├─ safeflags.go             # 解压产物路径穿越 / 链接 / 重解析点安全检查
   │  └─ rootrule.go              # root_pattern 匹配、版本号泛化、映射到暂存目录
   ├─ install/                    # 安装事务核心：预检、基线、替换、回滚、恢复、卸载
   │  ├─ manager.go               # 任务队列、并发信号量、取消与状态发布
   │  ├─ tx.go                    # 目录交换、回滚、journal 恢复
   │  ├─ baseline.go              # 基线记录与用户改动自动带回 diff
   │  ├─ process.go               # Windows 进程快照与 installed_dir 占用检测
   │  └─ space.go                 # 磁盘可用空间与所需空间预算
   ├─ win32/                      # Windows 专用薄封装（非 Windows 构建用 stub 以便跨平台编译测试）
   │  ├─ job_windows.go           # Job Object KILL_ON_JOB_CLOSE 绑定子进程
   │  ├─ recycle_windows.go       # IFileOperation 移入回收站（STA COM）
   │  ├─ shortcut_windows.go      # IShellLinkW / IPersistFile 创建与删除 .lnk
   │  ├─ knownfolder_windows.go   # windows.KnownFolderPath 包装
   │  ├─ launch_windows.go        # 受控 explorer.exe 打开目录、启动软件 exe（脱离 Job）
   │  └─ *.go                     # 非 Windows 占位实现，仅用于逻辑测试编译，不在非 Windows 发布
   ├─ app/                        # 应用服务层：连接 domain 与 UI 的用例编排（不 import ui）
   │  ├─ service.go               # CheckAll / Install / Update / Rollback / Uninstall 等门面
   │  ├─ events.go                # 事件类型：离散事件 vs 进度快照
   │  └─ single.go                # 单实例参数回调处理
   └─ ui/                         # Viva 界面层（仅在窗口线程读写 model）
      ├─ root.go                  # app.Run / Window 配置、主题、OnCloseRequest、托盘
      ├─ model.go                 # UI 模型、Delivery.Post / PostLatest 分发
      ├─ page_apps.go             # 软件列表页（工具栏、摘要、List/Grid、详情区）
      ├─ page_tasks.go            # 任务与日志页
      ├─ page_settings.go         # 设置页
      ├─ modal_app_edit.go        # 添加/编辑软件对话框、测试匹配
      ├─ modal_tree.go            # 选择程序根目录对话框
      ├─ modal_confirm.go         # 改名三选一、运行占用、非空目录、卸载确认、回滚确认
      └─ modal_release.go         # Release 说明查看
```

**依赖方向硬规则**：
- `domain` 不依赖任何其他 internal 包。
- `config`、`state`、`netx`、`github`、`tools`、`extract`、`download`、`win32`、`install` **一律不得 import `vivaui/viva/ui`**。允许 `config/watch.go` 和 `secrets/wincred.go` 通过极小的适配接口调用 Viva `app` 包的系统能力，或者用函数注入（如 `type SecretBackend interface`）让测试可替换。推荐函数/接口注入，保持核心包纯净。
- `ui` 只调用 `app`（应用服务层）暴露的方法与订阅事件，**绝不直接执行 `exec.Command`、绝不直接写 `config.toml`**。

### 3.2 运行时便携目录结构

程序启动时通过 `os.Executable()` 取得 exe 路径（调用 `filepath.EvalSymlinks` 解析可能存在的快捷方式/符号链接），取其所在目录 `<AppDir>`：

```text
<AppDir>\
├─ ghstash.exe
└─ data\
   ├─ config.toml              # 全局设置（TOML，支持注释，双向同步）
   ├─ config.toml.bak          # 上一次成功写入前的内容（1 份）
   ├─ apps.json                # 软件条目与规则（2 空格缩进 JSON）
   ├─ apps.json.bak
   └─ state\
      ├─ state.json            # 安装事实、检查缓存、备份指针、UI 偏好、事务恢复信息索引
      ├─ baselines\
      │  └─ <app-uuid>.json    # 每个软件一份干净基线清单
      └─ logs\
         ├─ app-2026-12-29.log # 应用运行日志（按天切分）
         └─ task-<taskid>.log  # 单次安装/更新任务详细日志
```

- **不写 `%APPDATA%` 存自身配置**，不写注册表卸载项。
- **启动写权限预检**：启动时对 `data\` 执行一次真实写入测试（创建 `data\.write-test-<pid>` 临时文件 → 写入几个字节 → `Close` → 删除）。若失败（例如用户把工具放进了 `C:\Program Files` 且未提权），弹出阻断式提示框：说明当前路径无写权限，提供“更换工作目录提示说明”和“退出”选项，**不静默退回 `%APPDATA%` 造成数据分裂**，也不主动请求 UAC。
- **大数据不进 `data\`**：下载中的 `.part` 文件、解包临时目录、安装暂存与备份目录全部放在**目标安装目录同级**的隐藏目录里（见 §3.3），既保证同卷原子改名，又避免大体量临时文件挤占系统盘或触发杀软/同步盘锁冲突。
- **与自我更新隔离**：任何条目的安装、回滚、卸载路径校验都必须排除 `<AppDir>` 与 `<AppDir>\data`（包含“等于、位于其内部、或其父目录”三种关系判断，防止把工具自己所在的盘或上级目录当软件目录清掉）。

### 3.3 临时、下载与事务目录命名规范

对目标安装目录 `D:\Apps\Pot`（父目录 `P = D:\Apps`，软件目录名 `Foo = Pot`）：

| 用途 | 路径模板 | 说明 |
|---|---|---|
| 下载临时文件 | `<父目录 P>\.ghstash-dl-<appid前8位>.part` | 下载完成校验通过后才用于解包；取消/失败按策略清理。 |
| 安装暂存目录 | `<父目录 P>\.ghstash-staging-<appid前8位>` | 新版文件映射后的完整目录，与 `Foo` **同一卷、同一父目录**，保证目录改名瞬间完成。 |
| 上一版隐藏备份 | `<父目录 P>\.ghstash-backup-<appid前8位>` | 同级隐藏目录（设置 `FILE_ATTRIBUTE_HIDDEN`），**不塞进 `Foo` 内部**，不占软件目录空间。 |
| 解包临时目录 | `<系统 %TEMP%>\ghstash-extract-<taskid>\` | 外部解包器多层试错都在这里的独立子目录（如 `attempt-1`, `layer-2`）进行。解包成功映射到暂存目录后即清理。 |
| 事务日志 | `data\state\tx-<appid前8位>.json` | 在每次目录改名**之前**落盘，崩溃后据此恢复（见 §10.4）。 |

命名约束：
- 隐藏临时目录名只含 ASCII（`[a-zA-Z0-9-]`），不随软件中文名变化，避免控制台工具与编码问题。
- 清理时**只删除本工具登记过的具体事务目录**（凭 `state.json` / journal 中的明确路径记录），**绝不按 `.ghstash-*` 通配符扫描父目录后批量强删**，防止误删用户同名文件或其他正在运行实例的目录。
- 创建目录后设置隐藏属性（`SetFileAttributes` 加 `FILE_ATTRIBUTE_HIDDEN`）仅作用于 `.ghstash-*` 目录本身。

---

## 4. 配置、数据模型与持久化

### 4.1 `config.toml`（全局设置，TOML，支持注释）

默认首次启动生成的模板内容如下（也是文档级的字段说明）：

```toml
schema_version = 1

# 默认安装上级目录：软件实际安装到 <默认安装位置>\<软件名称>
default_install_root = "C:\\Users\\User\\AppData\\Local\\Programs"

# 同时执行安装/更新的最大任务数（1-3，默认 2）
# 注意：处于「等待确认根目录」或「等待处理运行占用」的任务不占用该名额
max_parallel_installs = 2

# 启动时自动检查更新（只检查不下载）
auto_check_on_launch = true

# 默认包含预览版 Release（单个软件可在 apps.json 中覆盖；false 时排除 prerelease 与 draft）
include_prerelease_default = false

# 默认包类型优先级：archive_first（优先 zip/7z）| exe_first（优先离线 NSIS exe）| archive_only（只用 zip/7z）
package_preference = "archive_first"

# 更新时是否自动对比基线并带回「安装后新增或修改的用户文件」（排除二进制与缓存日志）
auto_carry_user_changes = true

# 更新成功后是否保留最近 1 份上一版备份目录（供手动回滚）
keep_backup = true

# 全局额外排除关键词（与内置硬排除叠加，语法见 §7.3）
extra_exclude_keywords = []

# 代理模式：system（跟随系统，支持 WinHTTP 静态代理/PAC/WPAD）| direct（直连）| custom（自定义）
proxy_mode = "system"
# 自定义代理地址，仅在 proxy_mode = "custom" 时生效；支持 http://、https://、socks5://
# 若代理有密码，不要把密码写在这里，程序会剥离 userinfo 中的密码并转存 Windows 凭据管理器
proxy_url = ""

# 日志保留天数（注意：必须写在 [tools] 之前，否则在 TOML 语义中归属 tools.log_retention_days 触发未知字段错误）
log_retention_days = 30

# 外部解包工具路径手动覆盖；留空表示自动检测（设置页「解包工具」卡片可视化查看）
[tools]
seven_zip = ""
innounp = ""
dark = ""
```

Go 结构体与校验规则：

```go
type Settings struct {
	SchemaVersion          int    `toml:"schema_version"`
	DefaultInstallRoot     string `toml:"default_install_root"`
	MaxParallelInstalls    int    `toml:"max_parallel_installs"`
	AutoCheckOnLaunch      bool   `toml:"auto_check_on_launch"`
	IncludePrerelease      bool   `toml:"include_prerelease_default"`
	PackagePreference      string `toml:"package_preference"`
	AutoCarryUserChanges   bool   `toml:"auto_carry_user_changes"`
	KeepBackup             bool   `toml:"keep_backup"`
	ExtraExcludeKeywords   []string `toml:"extra_exclude_keywords"`
	ProxyMode              string `toml:"proxy_mode"`
	ProxyURL               string `toml:"proxy_url"`
	Tools                  ToolPaths `toml:"tools"`
	LogRetentionDays       int    `toml:"log_retention_days"`
}

type ToolPaths struct {
	SevenZip string `toml:"seven_zip"`
	Innounp  string `toml:"innounp"`
	Dark     string `toml:"dark"`
}
```

校验（加载和保存前都必须执行）：
- `schema_version` 必须为 `1`；更高版本提示“配置文件由更新版本的工具生成”，只读打开不覆盖。
- 解码使用 `toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields()`，发现拼错的键名时报具体错误，**不静默忽略**（避免用户以为改了配置其实键名打错）。
- 严格解码只作用于 `toml` 包返回的语法/未知字段错误：`toml.StrictMissingError` 类型可用 `errors.As` 提取所有未命中字段一次性提示用户。
- `default_install_root` 非空、为绝对路径（`filepath.IsAbs`）、不是盘符根目录（如 `C:\` 允许做上级目录吗？——**允许把盘符根目录配为上级根位置**因为最终还会拼 `<软件名>`，但**禁止软件最终目录 `installed_dir` 是盘符根目录**）、不是 Windows 系统目录（`%WINDIR%`、`%ProgramFiles%` 根层本身）。
- 路径环境变量展开：支持用户手写 `%LOCALAPPDATA%\Programs`（或 POSIX 风格 `$LOCALAPPDATA`）。**勘误**：Go 标准库 `os.ExpandEnv` 只展开 `$VAR`/`${VAR}`，**不展开 Windows 的 `%VAR%`**（此前直接写 `os.ExpandEnv` 会把 `%LOCALAPPDATA%` 原样保留导致 `filepath.IsAbs` 失败）；实现统一用 `domain.ExpandEnvString`（先用正则展开 `%VAR%`，再调 `os.ExpandEnv` 展开 `$VAR`，未定义变量保留原样便于用户发现拼写错误）展开为绝对路径保存于内存模型；**UI 写回 TOML 时保留用户原本写的 `%LOCALAPPDATA%\...` 形式还是写展开值？** 统一规则：UI 保存时若用户未改该字段则保留原文；若用户改了，写入展开后的绝对路径（用 `toml` 字符串编码保证反斜杠转义正确）。
- `max_parallel_installs` 限定 `[1, 3]`，越界报校验错误（界面用下拉 1/2/3 限制）。
- `package_preference` 限定 `archive_first | exe_first | archive_only`。
- `proxy_mode` 限定 `system | direct | custom`；为 `custom` 时 `proxy_url` 必须可 `url.Parse`，scheme 仅允许 `http`、`https`、`socks5`、`socks5h`，且 Host 非空。若 `proxy_url` 含 `User` 密码：提取密码存入 Credential Manager（account=`proxy-password`），落盘前将 `proxy_url` 的 `User` 清空（或只保留用户名 `url.User(username)` 不含密码），并给用户轻提示“代理密码已转入系统凭据管理器保存”。
- `log_retention_days` 限定 `[1, 365]`。

### 4.2 `apps.json`（软件条目与规则，JSON）

数组根结构（建议根对象包一层 `schema_version` 和 `apps`，便于后续演进）：

```json
{
  "schema_version": 1,
  "apps": [
    {
      "id": "6f2b9c40-1a2b-4c3d-8e4f-112233445566",
      "name": "Pot",
      "name_locked": false,
      "repo": "https://github.com/pot-app/pot-desktop",
      "install_root_override": "E:\\Portable",
      "arch": "auto",
      "package_preference": "exe_first",
      "include_prerelease": false,
      "extractor": "auto",
      "include_keywords": [],
      "exclude_keywords": ["webview"],
      "root_rule": {
        "root_pattern": ".",
        "payload_rule": "",
        "top_ignores": ["$PLUGINSDIR", "$TEMP", "uninstall.exe"],
        "confirmed_extractor": "7z",
        "root_dir_label": "解包输出总根"
      },
      "carry_user_changes": null,
      "preserve_extra_paths": ["portable-config.json"],
      "launch_file": "pot.exe",
      "shortcut_start_menu": true,
      "shortcut_desktop": false,
      "note": "Tauri NSIS，优先解 setup.exe",
      "created_at": "2026-12-20T10:00:00+08:00",
      "updated_at": "2026-12-25T14:30:00+08:00"
    }
  ]
}
```

字段说明表：

| 字段 | 类型 / 默认值 | 说明 |
|---|---|---|
| `id` | string (UUIDv4)，必填 | 内部稳定主键。改名称、改仓库地址都不变；关联 `state.json`、`baselines/<id>.json`、任务 ID。 |
| `name` | string，必填 | 显示名称，也是目录名来源。添加时由 GitHub URL 仓库段自动生成；联网成功可校正但**仅在 `name_locked=false` 时**。 |
| `name_locked` | bool，默认 `false` | 用户在界面手动改过名称后置 `true`。编辑框“恢复项目名”按钮把它设回 `false` 并填回仓库名。 |
| `repo` | string，必填 | 规范化为 `https://github.com/<owner>/<repo>`。粘贴输入兼容 `owner/repo`、`https://github.com/owner/repo/releases/tag/...`、末尾 `/`、`.git` 后缀；非 `github.com` 域名拒绝。 |
| `install_root_override` | string / null，默认 `null` | **上级目录覆盖**，非 null 时必须是绝对路径。最终目录 = `<override 或 default_install_root>\<清理后的软件名>`。 |
| `arch` | string，默认 `"auto"` | `auto`（跟随本机系统架构）/ `x64` / `x86` / `arm64`。 |
| `package_preference` | string / null，默认 `null` | `null` 跟随全局；可选 `archive_first` / `exe_first` / `archive_only`。 |
| `include_prerelease` | bool / null，默认 `null` | `null` 跟随全局。`draft` 始终排除。 |
| `extractor` | string，默认 `"auto"` | `auto`（自动路由+兜底）或锁定 `7z` / `innounp` / `dark`。 |
| `include_keywords` | []string，默认 `[]` | 附加包含关键词（AND 关系；每项内部 `|` 为 OR）。 |
| `exclude_keywords` | []string，默认 `[]` | 附加排除关键词（任一命中即排除）。 |
| `root_rule` | object / null，默认 `null` | 首次根目录确认后写入；`null` 表示尚未确认，首次安装必弹目录树。 |
| `root_rule.root_pattern` | string | 相对于解包后候选根的目录模式（语法见 §9.6），如 `.`（解包总根本身）、`app-64`、`*\bin`、`*\{app}`。 |
| `root_rule.payload_rule` | string | 内层载荷定位规则，如 `PLUGINSDIR/app-64.7z`（支持 `app-<arch>.7z` 占位与精确文件名），普通压缩包为空。 |
| `root_rule.top_ignores` | []string | **仅当 `root_pattern` 解析结果为解包输出总根（`.`）时生效** 的顶层忽略相对路径列表（如 `$PLUGINSDIR`、`$TEMP`、`uninstall.exe`）。若 `root_pattern` 指向子目录，子目录内部结构**原样完整复制，不应用 `top_ignores`**。 |
| `root_rule.confirmed_extractor` | string | 首次确认成功的解包器标识，供后续更新优先尝试。 |
| `carry_user_changes` | bool / null | `null` 跟随全局；`true`/`false` 单软件强制开关。 |
| `preserve_extra_paths` | []string | 额外强制保留的相对路径或通配模式（如 `config\*.yaml`），即使二进制后缀或位于子目录也保留（仍限制在 `installed_dir` 内）。 |
| `launch_file` | string / null | 启动用主程序相对路径（如 `resources\bin\foo.exe` 覆盖）。必须落在安装目录内。未指定时安装流程从确认的 `.exe` 中推断并记入 `state.installed_main_exe`。 |
| `shortcut_start_menu` / `shortcut_desktop` | bool，默认 `false` | 勾选后安装/更新时确保快捷方式存在。 |
| `note` | string | 备注文本。 |

软件名称到目录名的清理规则（`SanitizeDirName(name string) (string, error)`）：
1. 替换 `< > : " / \ | ? *` 及 ASCII 控制字符 `0x00-0x1F` 为 `_`。
2. 去掉末尾空格与点号（Windows 资源管理器不支持目录末尾 `.` 或空格）。
3. 拒绝空结果、`.`、`..`。
4. 拒绝 Windows 保留设备名（不区分大小写，含扩展名也拦截，如 `CON`、`CON.txt`、`PRN`、`AUX`、`NUL`、`COM1`-`COM9`、`LPT1`-`LPT9`）：命中时提示改名，不静默加后缀造成困惑（UI 预览中实时提示）。
5. 全库查重：不允许两个**未选择保留旧目录共享同一 `installed_dir`** 的条目推导出相同的 `filepath.Clean(targetDir)`（Windows 不区分大小写，比较时统一 `strings.ToLower`）。若冲突，添加/保存时报错“该安装目录已被另一个条目使用”。

### 4.3 `state.json`（机器运行状态，仅程序写）

放在 `data\state\state.json`，原子写。结构示例：

```json
{
  "schema_version": 1,
  "ui": {
    "main_view_mode": "list",
    "window_width": 1120,
    "window_height": 720
  },
  "installs": {
    "6f2b9c40-1a2b-4c3d-8e4f-112233445566": {
      "installed_dir": "E:\\Portable\\Pot",
      "installed_tag": "3.0.6",
      "installed_release_id": 192837465,
      "installed_asset_id": 998877,
      "installed_asset_name": "pot_3.0.6_x64-setup.exe",
      "installed_asset_updated_at": "2026-11-01T08:00:00Z",
      "installed_digest": "sha256:abcdef...",
      "installed_size": 25165824,
      "installed_main_exe": "pot.exe",
      "installed_at": "2026-12-20T10:05:12+08:00",
      "baseline_file": "baselines/6f2b9c40-1a2b-4c3d-8e4f-112233445566.json",
      "last_backup_dir": "E:\\Portable\\.ghstash-backup-6f2b9c40",
      "backup_tag": "3.0.5",
      "managed_shortcuts": [
        "C:\\Users\\User\\AppData\\Roaming\\Microsoft\\Windows\\Start Menu\\Programs\\Pot.lnk"
      ],
      "last_install_result": "success",
      "last_install_error": "",
      "last_carried_files": ["portable-config.json"],
      "carry_baseline": {
        "auto": true,
        "extra_paths": ["portable-config.json"]
      }
    }
  },
  "checks": {
    "6f2b9c40-1a2b-4c3d-8e4f-112233445566": {
      "etag": "W/\"abc123\"",
      "checked_at": "2026-12-29T13:04:00+08:00",
      "latest_tag": "3.0.7",
      "latest_release_id": 193000001,
      "latest_name": "3.0.7",
      "latest_html_url": "https://github.com/pot-app/pot-desktop/releases/tag/3.0.7",
      "latest_published_at": "2026-12-28T12:00:00Z",
      "body_cache_file": "release-notes/6f2b9c40.md",
      "candidate_assets": [
        {"id": 1001, "name": "pot_3.0.7_x64-setup.exe", "size": 26112000, "digest": "sha256:...", "updated_at": "...", "browser_download_url": "https://github.com/..."}
      ],
      "selected_asset": {
        "id": 1001, "name": "pot_3.0.7_x64-setup.exe", "size": 26112000, "digest": "sha256:...", "updated_at": "..."
      },
      "check_state": "update_available",
      "check_error_code": "",
      "check_error_message": "",
      "rate_remaining": 58,
      "rate_reset_at": "2026-12-29T14:00:00Z",
      "canonical_repo": ""
    }
  }
}
```

关键设计说明：
- **“有更新”判定规则**（不只看 Tag，防作者同 Tag 重打包）：
  - 若未安装（`installed_dir` 为空或目录已不存在）：显示 `未安装`；若已查到 Release，主按钮为 `安装`。
  - 已安装时满足任一条件判为 `有更新`：
    1. `latest_release_id != installed_release_id`（且 `latest_tag != installed_tag`；若作者删了旧 Release 发同名新 Release，Release ID 不同也会触发更新，详情提示“版本号未变但 Release 已重新发布”）；
    2. Release 相同（`latest_release_id == installed_release_id`），但匹配到的资产与上次安装资产不同，或资产 `updated_at` 比 `installed_asset_updated_at` 新，或 `digest` 非空且与 `installed_digest` 不同，或大小不同。
  - 若 `latest_tag` 字符串排序更旧（例如用户手动重装过旧版本）也允许更新/重装，UI 明确显示 `当前 → 最新` 的实际值。
- Release 说明 `body` 可能几十 KB，不要全部塞进 `state.json`：单条 `body` 写到 `data\state\release-notes\<appid>.md` 缓存文件，`state.json` 只存相对路径和字节长度。清理缓存时一并删除。
- `state.json` 损坏时：改名保留为 `state.corrupt-<timestamp>.json`，弹窗告知“运行状态缓存已损坏已备份重置；**软件条目 `apps.json` 与已安装文件不受影响**，可点击‘从现有目录重新扫描安装状态’”，并提供恢复指引。绝不连带删除 `apps.json`。

### 4.4 密钥存储（不进任何 JSON / TOML）

- 后端：Viva 内置 `app.StoreSecret` / `app.LoadSecret` / `app.LoadSecretIfUnlocked` / `app.DeleteSecret`（Windows 底层为 Credential Manager）。`service` 统一为 `"ghstash"`，`account` 分别为 `"github-token"`、`"proxy-password"`。
- 接口隔离：

  ```go
  type SecretStore interface {
      Get(ctx context.Context, key string) ([]byte, error)
      Set(ctx context.Context, key string, val []byte) error
      Delete(ctx context.Context, key string) error
  }
  ```

  单元测试注入内存 map 实现；生产用 Viva `app` 实现。
- **重要源码细节**：Viva 的 `StoreSecretAsync` / `LoadSecretAsync` 在原生桌面平台**仍是同步执行完底层调用后才回调**（Async 主要为 Web Promise 设计）。因此统一封装成同步接口，需要时放在 worker goroutine 中执行，再 `Delivery.Post` 回窗口线程；不要在窗口线程绘制回调里直接调。
- 密码框输入不回填明文；已设置时占位提示 `已设置（不回显明文）· 留空表示不修改`，提供独立 `清除 Token` 按钮（二次确认后调 `Delete`）。
- Token 校验：用户在设置页点“保存 Token”前可先调 `GET https://api.github.com/rate_limit` 验证是否 200 有效（该端点**不消耗**主限额额度），401 则提示 Token 无效不保存。

---

## 5. 持久化可靠性：原子写、外部修改冲突与保注释 TOML 写回

### 5.1 Windows 文件与目录原子操作的真实语义（源码已核实）

- Go 1.27 在 Windows 的 `os.Rename` 走 `internal/syscall/windows.Rename` → `MoveFileEx(from, to, MOVEFILE_REPLACE_EXISTING)`。因此**文件覆盖替换可用 `os.Rename`**。
- **但 `MoveFileEx` / `os.Rename` 不能覆盖一个已存在的非空目录**，也没有 POSIX `renameat2(RENAME_EXCHANGE)` 的目录交换原子性。所以：
  - 配置/状态文件的原子写：写同目录 `config.toml.tmp-<pid>` → `f.Sync()` → `f.Close()` → `os.Rename(tmp, target)`（失败时若是杀软瞬时占用，做 3 次、间隔 150ms 的有限重试）。
  - 安装目录切换：必须走“先把旧目录改名让位 → 再把暂存目录改名上位 → 失败时把备份改回去”的两步事务，配合 journal 恢复（见 §10.3、§10.4），**绝不能写 `os.Rename(staging, installDir)` 指望它替换非空旧目录**。
- 目录 fsync：Windows 普通文件句柄不能对目录调 `FlushFileBuffers`（会报错），目录持久性依赖 NTFS 元数据日志与 `MOVEFILE_WRITE_THROUGH`。如需更强保证，可自封装 `windows.MoveFileEx(src, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)` 用于文件替换。

### 5.2 通用原子写入流程（`config.toml` / `apps.json` / `state.json` / journal 共用）

1. 序列化内容到内存（JSON 用 `json.MarshalIndent(v, "", "  ")` + 末尾 `\n`；TOML 走局部替换后的文本）。
2. 写前完整性自检：把内存序列化结果再 `Unmarshal` 回结构体并执行业务校验（确保写出去的东西自己读得回来且合法）。
3. 写同目录 `.tmp-<pid>-<rand>` 文件，`Write` → `Sync` → `Close`。
4. 若目标文件已存在且本次是**用户/界面触发的配置修改**（而非机器状态 `state.json` 的后台刷新）：将当前磁盘目标原样复制一份到 `<name>.bak`（先写 `.bak.tmp` 再 rename 覆盖 `.bak`）。`state.json` 也保留 1 份 `.bak` 供状态损坏时尝试恢复，开销极小。
5. `os.Rename(tmp, target)` 原子替换。
6. 记录本次写入内容的 SHA-256 到内存 `lastSelfWriteHash[file]`，供 `WatchDirectory` 过滤自写事件。

任何步骤失败都清理自己的 `.tmp` 文件，绝不碰原文件。

### 5.3 外部手改热重载与冲突处理

使用 Viva 内置 `app.WatchDirectory(dir string, wake func()) (*app.DirectoryWatch, error)` 监听 `data\` 目录（源码已核实：Windows 底层用 `ReadDirectoryChangesW`，专门处理了编辑器“写临时文件再改名替换原文件”的行为，不会把监听句柄锁死在旧 inode/文件对象上）。
真实方法签名为：
- `watch.Changes(buf []string) app.DirectoryChanges`（返回结构体 `{Names []string, Resync bool}`，内部复用传入的 `buf` 减少分配；`Names` 只是直接位于该目录下的条目名称，不带事件类型——因为各编辑器保存方式不同，**收到名字后自己重新 `os.ReadFile` 看当前状态即可**）。
- `ch.Resync == true` 表示系统丢弃了部分事件或目录本身被移动/重建，此时必须**把所有关心的配置文件（`config.toml`、`apps.json`）都重新读取一遍**。
- `watch.Close()` 释放监听资源。

使用规则（基于 Viva 开发规范）：
- `wake` 回调在后台 goroutine 被调用，**只做一次非阻塞唤醒**，用 `Delivery.Post` 投递到窗口线程；**绝不在 `wake` 里直接解析文件或改 UI 状态**。
- 窗口线程收到唤醒后调用 watcher 的 `Changes()` 取出变化事件并 `Resync()`。对文件名过滤出 `config.toml` 或 `apps.json`（`state.json` 外部手改也监听，但仅提示不自动合并运行中状态）。
- **防抖合并**：用 `time.AfterFunc(300*time.Millisecond, ...)` 起一次性定时器，回调里再通过窗口 `del.Post` 把重载闭包投递到窗口线程执行；新事件来时 `timer.Stop()` 并用 `atomic.Bool` 取消标记抑制旧闭包。**注意 v0.7.1 的 `ui.After(fn func())` 是“本帧绘制之后立即执行”，没有 `(duration, fn)` 定时签名**（源码 `ui/engine.go:134` / `base.After` 已核实），不能拿它做时间防抖。
- **自写回声抑制**：读取磁盘文件算 SHA-256，若等于 `lastSelfWriteHash[path]`，说明是自己刚写触发的通知，直接忽略（不重载、不清编辑表单状态）。

**推荐接线代码骨架（已按 v0.7.1 签名核对，可直接编译改写）**：

```go
del := &app.Delivery{} // 在 main 中创建并传给 app.Config.Delivery

watch, err := app.WatchDirectory(dataDir, func() {
    // wake 在后台 goroutine 调用：绝不阻塞、绝不在这里读文件或调 Close()。
    // 通过 Delivery.Post 投递回窗口线程执行重载判断（比在 OnWake 里轮询干净——
    // OnWake 在每次按键、过渡帧也会跑，不适合做文件重读）。
    if !del.Post(func() { model.scheduleReloadFromDisk() }) {
        // 返回 false 说明窗口已关闭，无需处理
    }
})
if err != nil {
    // 监听不可用时降级：界面保留「手动重新加载配置」按钮，不影响正常使用
}
// model 字段（仅窗口线程访问）：
var watchBuf []string

func (m *Model) drainWatch(watch *app.DirectoryWatch) {
    ch := watch.Changes(watchBuf) // 非阻塞，立即返回并清空已积攒变更
    watchBuf = ch.Names[:0]       // 复用底层数组
    // ch.Resync 为 true 或 Names 含 config.toml / apps.json 时，走防抖重载（time.AfterFunc 300ms 后 del.Post）
    _ = ch.Resync
}
```
- **外部修改后的加载结果**：
  - **解析与校验成功**：
    - 若当前没有打开涉及该文件的编辑表单/设置页未保存修改：直接替换内存模型并刷新 UI，Toast 轻提示“已加载外部修改的配置”。
    - 若设置页正开着且有未保存改动：顶部显示内联提示条“磁盘上的 `config.toml` 已被外部修改” + `重新加载磁盘版本（放弃当前未保存修改）` / `保留我的修改（保存时覆盖）` 按钮，不静默顶掉用户正在输入的内容。
  - **解析或校验失败**：
    - **保留内存中最后一次正常工作的配置（last-known-good）继续运行**，绝不把 `apps` 清空成空列表、绝不崩溃退出。
    - 顶部全局错误横幅显示：`配置文件 apps.json 格式错误（第 12 行：...）。当前仍使用内存中的有效配置运行。` + 按钮 `打开所在目录` / `用默认编辑器打开`（用 `notepad.exe <path>` 或受控 `explorer.exe` 定位，不用 `app.OpenPath`）/ `暂不提示`。
    - 文件后续修好并再次触发监听、重载成功后，横幅自动消失并 Toast“配置已恢复有效”。

**界面保存时的外部冲突检查**：
- 打开“添加/编辑软件”对话框或进入“设置”页编辑时，记录当时磁盘文件的 `baseHash`。
- 点保存时先读一次当前磁盘文件算 SHA-256：
  - 若等于 `baseHash`：直接走原子写。
  - 若不等于 `baseHash` 且不等于 `lastSelfWriteHash`：说明用户在我们打开表单后改过文件。弹出确认框：
    - `重新加载外部版本`（丢弃本次表单输入，用磁盘最新内容重填表单）
    - `合并并保存`（对 `apps.json`：只把当前编辑的这一条 `AppEntry` 按 `id` 合并进最新读到的 apps 列表，若该条目在外部被删除则询问“恢复此条目/取消”；对 `config.toml`：基于**最新磁盘 TOML 文本**做局部键值写回——**这正是 TOML 保注释写回的一大优势，外部新加的注释和无关段落都不会丢**）
    - `取消`

### 5.4 `config.toml` 保注释局部写回（核心算法与已核实 API）

目标：用户在 `config.toml` 手写的 `# 注释`、空行、段顺序、无关键排版，在设置页点“保存设置”后**原样保留**；只有真正变动的键的值被替换。

#### 5.4.1 为什么不用第三方“注释保留库”

调研已核实：`stricttools/go-toml-edit` 与 `amarbel-llc/tommy` 的 GitHub 上游仓库当前均返回 **404**；`creachadair/tomledit` README 明示 WIP 不建议生产使用。因此使用成熟且 Viva 已依赖的 `github.com/pelletier/go-toml/v2 v2.4.3`，借助其公开子包 `unstable` 的 AST 字节偏移做局部替换。

#### 5.4.2 `unstable` AST 的真实 API 与两个易踩坑点（已对照 v2.4.3 源码）

已核实 `unstable/parser.go`、`unstable/ast.go`、`unstable/kind.go`：

```go
type Parser struct { KeepComments bool; /* ... */ }
func (p *Parser) Reset(b []byte)
func (p *Parser) NextExpression() bool
func (p *Parser) Error() error
func (p *Parser) Raw(raw Range) []byte

type Node struct {
    Kind Kind
    Raw  Range
    Data []byte
    // ... 私有字段
}
func (n *Node) Child() *Node
func (n *Node) Next() *Node
func (n *Node) Key() Iterator   // 对 KeyValue 返回键节点序列
func (n *Node) Value() *Node    // 对 KeyValue 返回值节点
type Range struct { Offset uint32; Length uint32 }
type Kind int // kind.go 已核实常量名：Invalid, Comment, Key, Table, ArrayTable, KeyValue, Array, InlineTable, String, Bool（注意不叫 Boolean）, Float, Integer, LocalDate, LocalTime, LocalDateTime, DateTime
```

**两个必须背下来的坑**：
1. **`KeyValue` 节点的 `Child()`（第一个子节点）是【值】，不是键！** `ast.go` 注释明确写“KeyValue have at least two children. The first one is the value. The rest make a potentially dotted key.”因此 `Key()` 实现是从 `n.Child().Next()` 开始迭代，而 `Value()` 直接返回 `n.Child()`。**一律调用 `node.Key()` 和 `node.Value()` 方法，绝不自己用 `Child()` 猜顺序**（`Table`/`ArrayTable` 没有 `Value()`，它们的 `Key()` 从 `Child()` 开始）。
2. **迭代器生命周期约束**：`parser.go` 注释明确“Each top-level expression needs to be fully processed before calling `NextExpression()` again. Otherwise, calls to various Node methods may panic”。因此每拿到一个顶层 `expr`，**必须在调用下一次 `NextExpression()` 之前**把需要的 `Raw` 偏移、键路径、值区间全部拷贝成普通的 Go `int` 区间记录下来，不能存 `*Node` 指针留到下一轮循环用。另外解析时**不要开 `KeepComments`**（我们按行边界处理注释，开 KeepComments 会把注释节点混进表达式流）。
3. `p.Raw(r)` 只是 `p.data[r.Offset : r.Offset+r.Length]` 切片视图；字符串字面量节点的 `Range` 覆盖**包括引号在内的原始字面量**（如 `"abc"` 的 Raw 长度是 5），所以替换 `Value().Raw` 区间就是把旧引号值整体换成新引号值，不会留下双引号。数组值的 `Raw` 覆盖整个 `[...]`。

#### 5.4.3 局部替换算法

步骤：
1. 读取磁盘原始字节 `orig`（确保 UTF-8 无 BOM；若用户编辑器存了 UTF-8 BOM，保留文件头 3 字节 `\xEF\xBB\xBF` 不动，仅对剩余部分解析替换；若含中文非 UTF-8 编码则按语法错误提示用户转 UTF-8）。
2. `p := &unstable.Parser{}; p.Reset(content)`，循环 `for p.NextExpression() { expr := ... }`，收集：
   - `currentTablePath`：遇到 `Kind == Table` 时，拼接 `expr.Key()` 的所有键名（对 `Key` 节点取其解码后文本；简单 key 直接 `string(p.Raw(k.Raw))`，带引号 key 用 `toml.Unmarshal` 单独解该字面量得到准确字符串），如 `[tools]` → `["tools"]`。遇到 `ArrayTable` 我们配置里不使用，原样跳过不主动改。
   - 对每个 `Kind == KeyValue` 的 `expr`：组合键路径 `fullKey = append(currentTablePath, keyPathOf(expr)...)`，记录 `valueRange = expr.Value().Raw` 的 `[start, end)` 字节区间，同时记录**该键所在行的结束偏移** `lineEnd` 与**表达式起始位置** `exprStart`（用于后面插入新键时定位段尾）。
3. 循环结束后必须检查 `p.Error()`，非空则整体报错，不尝试部分修补。
4. 对 UI 提交的每个变更键 `(path, valueGo)`：
   - 先在收集到的 map 中查找 `strings.Join(path, ".")`。
   - **若存在**：用 `formatTOMLValue(valueGo)` 生成新的值文本（**只序列化单个值**，不序列化成带 `key = ` 的整行！实现方式：定义单字段临时结构体 `struct { V T } `toml:"v"`` 执行 `toml.Marshal`，得到的输出是 `"v = <值>\n"`，剥掉前缀 `"v = "` 和尾部换行即得到干净的 `<值>` 字面量，转义规则 100% 与编码器一致）。记录替换区间 `[start, end)`。
   - **若不存在（例如用户在 TOML 里删掉了某可选键，而设置页给了非默认值）**：找到其父表最后一个已知键所在行的末尾（若该表只有表头 `[tools]` 没有任何键，则插到表头行末尾的下一行），插入一行 `key = <值>`；若父表本身也不存在于文件中，在文件末尾追加 `[parent]\nkey = <值>\n`。插入位置从原文字节缓冲区推算。
5. **应用补丁**：把所有替换/插入补丁按 `start` **从大到小排序**后依次 `append(append(append([]byte{}, content[:start]...), patchBytes...), content[end:]...)`（同起点时先插后替或合并为一个补丁，避免偏移互相影响）。因为替换的是 `Value().Raw` 精确范围，**行尾 `  # 我的注释` 在 `end` 之后，分毫不动**。
6. 写回前再次用 `DisallowUnknownFields()` 解码完整新文本 + 业务校验；校验失败说明算法有 bug，直接返回错误并**保留磁盘原文件不动**，同时回退到“内存模型已更新、磁盘未改”并显示错误条，不输出坏文件。

> 单元测试必须覆盖：CRLF 与 LF 混合、行尾注释、键上方连续多行注释、`tools` 段内注释、含 `#` 和 `\` 的字符串值（如密码符号、正则、Windows 路径）、数组值跨多行书写（`extra_exclude_keywords = [\n  "a", # 注释\n  "b",\n]`：替换整个 Array 的 `Raw` 区间会保留数组上方的说明注释，数组内部手写注释会随数组整体重写而更新——设置页里数组项由多值编辑器管理，属可接受行为，在 UI 提示“多值列表修改会重排该列表”即可）、UTF-8 BOM 保留。

---

## 6. 网络层、GitHub API 与限额控制

### 6.1 HTTP 客户端与代理三模式

所有出站请求（GitHub API、`github.com` 附件跳转后的 CDN 下载、代理测试）统一经过 `netx` 包构造的 `*http.Client`，共享连接池（`MaxIdleConns: 32`, `IdleConnTimeout: 90s`），强制 TLS 最低版本 1.2，**绝不设置 `InsecureSkipVerify: true`**。

`http.Transport` 关键参数：
- `TLSHandshakeTimeout: 15s`
- `ResponseHeaderTimeout: 30s`（下载大文件时不设整个 `Client.Timeout` 一刀切——否则慢速大文件下到一半会被误杀；改用 `ResponseHeaderTimeout` 限制首字节 + 流式读取空闲超时看门狗：连续 45 秒无任何字节到达才判超时取消）
- `DialContext`: `net.Dialer{Timeout: 15s, KeepAlive: 30s}`
- 自定义代理开启时显式 `Transport.Proxy = http.ProxyURL(proxyURL)`；`direct` 模式显式 `Transport.Proxy = nil`（注意 Go 的 `http.ProxyFromEnvironment` 会读环境变量 `HTTPS_PROXY`，所以 `direct` 必须为 `nil`，不能留默认 `ProxyFromEnvironment` 漏连代理）。

三模式实现：

| 模式 | 实现 | 注意点 |
|---|---|---|
| `direct` | `Transport.Proxy = nil` | 完全不走系统代理也不走 `HTTPS_PROXY` 环境变量。 |
| `system`（默认） | 用 Viva `app/proxy` 包的 `proxy.SystemProxyContext(ctx context.Context, target *url.URL) (*url.URL, error)`（注意参数是 `*url.URL`）。 | 源码已核实：`app/proxy/native_windows.go` 走 **WinHTTP**（`WinHttpGetIEProxyConfigForCurrentUser` + `WinHttpGetProxyForUrl`），支持静态代理、PAC 脚本、WPAD 自动检测；但它**优先遵循 `HTTPS_PROXY`/`HTTP_PROXY` 环境变量**（在 PAC 评估之前先查 `envProxyFunc`）。另外源码注释明确 **Windows PAC 原生评估函数不接受 ctx 取消**（传入 WinHTTP 的 ctx 只在进入前检查），所以必须只在网络 worker goroutine 调用，不能在窗口线程调用。把结果适配成 `func(*http.Request) (*url.URL, error)`：对每个请求 URL 调 `SystemProxyContext(req.Context(), req.URL.String())`；返回的代理 URL 若为 `socks5://` 而 WinHTTP 不处理 SOCKS5 的情况，对系统返回的 `socks=` 或 `socks5://` 代理走 SOCKS5 DialContext（可用 `golang.org/x/net/proxy`）。 |
| `custom` | `url.Parse(settings.ProxyURL)`：scheme 为 `http`/`https` 时 `http.ProxyURL(u)`；scheme 为 `socks5`/`socks5h` 时用 `proxy.SOCKS5("tcp", u.Host, auth, dialer)` 设置 `Transport.DialContext` 并把 `Transport.Proxy` 置 nil。 | 代理密码从 `secrets.Store` 读取（key `proxy-password`）注入 `auth`，不写日志。SOCKS5 用 `socks5h` 语义（远端解析域名）防止本地 DNS 污染。 |

**“测试连接”三段独立报告**（后台 goroutine 执行，`Delivery.Post` 回结果）：
1. **代理与目标连通性**：向 `https://api.github.com/rate_limit` 发 GET（不带 Token 或带 Token 均可，此端点**不消耗**主限额额度）→ 报告 TCP/代理握手延迟与 HTTP 状态。
2. **GitHub API 与配额**：解析 `rate_limit` 响应的 `rate.remaining / rate.limit / rate.reset`（匿名 limit 60，认证 limit 5000）→ 显示“额度剩余 58/60，重置时间 xx:xx”。若配了 Token，同时验证 Token 有效性（401 说明 Token 失效，单独提示）。
3. **官方附件 CDN TLS 连通性**：仅对 `https://objects.githubusercontent.com/` 和 `https://github.com/` 发起 **HEAD** 请求（不下载文件体；若 CDN 根路径返回 404 也代表 TLS 握手与 HTTP 链路完全正常！判定标准为“能拿到任意 HTTP 响应状态码且 TLS 证书验证通过”，而不是强求 200）。分开列出三项绿/黄/红结果与错误原因。

### 6.2 Token 安全与重定向策略

- Token 只附加在发往 **`https://api.github.com`** 的请求头：`Authorization: Bearer <token>`，同时统一带 `Accept: application/vnd.github+json` 和 `X-GitHub-Api-Version: 2022-11-28`，以及 `User-Agent: ghstash/<version>`（GitHub API 要求必须带 User-Agent，否则返回 403）。
- **精确 Host 判断**：判断条件必须是解析后的 `req.URL.Scheme == "https" && strings.EqualFold(req.URL.Hostname(), "api.github.com")`（端口为空或 443）。**绝不用 `strings.Contains(url, "api.github.com")`**，防止恶意重定向到 `api.github.com.evil.com` 骗走 Token。
- 自定义 `http.Client.CheckRedirect(req *http.Request, via []*http.Request) error`：
  - 最多跟随 10 次重定向。
  - 新目标必须是 `https`（若从 https 降级到 http 直接拒绝）。
  - 一旦 `req.URL.Hostname()` 不等于上一跳的 `Hostname()`（跨域跳转，例如从 `github.com` 跳到 `objects.githubusercontent.com` 或 `release-assets.githubusercontent.com`），**主动 `req.Header.Del("Authorization")`**，确保 Token 绝不发往 CDN 或其他主机。
  - 对 API 请求（`api.github.com`），`301` 永久重定向后记录最终 URL 供上层提示仓库已迁移。
- 下载附件使用 Release API 返回的 `browser_download_url`（`https://github.com/<owner>/<repo>/releases/download/<tag>/<asset>`），**从不拼猜测 URL、不带 Token**，走同一个代理 Transport 与 CDN 跳转策略。

### 6.3 GitHub API 端点选择与限流规则

**仓库校验与元信息**：`GET /repos/{owner}/{repo}`
- 200：取 `full_name`（用于名称校正）、`private`（若为 true 提示“当前仅支持公开仓库”并拒绝添加安装）、`default_branch`、`archived`（归档仓库给黄色提示不阻断）。
- 301：跟随并记录新的 `full_name`（仓库改名/迁移），UI 提示“仓库已迁移至 owner/new-repo”并在用户确认后更新 `apps.json` 的 `repo`（遵循 `name_locked` 不覆盖已锁名称）。
- 401 / 404：统一错误文案“仓库不存在、地址有误，或为私有仓库（当前仅支持公开仓库）”（GitHub 对无权限的私有仓库返回 404 而非 403，防止探测）。

**Release 获取**：**不用 `/releases/latest`**，而用：

```text
GET /repos/{owner}/{repo}/releases?per_page=10&page=1
```

原因：
- `/releases/latest` 会硬跳过 `prerelease` 且只按创建时间/语义不精确返回单个结果；当软件“只有预览版”或“一个正式版都没有”时无法区分原因。
- 拉最近 10 条（缓存响应体与 ETag）：
  - 先过滤掉 `draft == true`。
  - 若 `include_prerelease` 为 false，再排除 `prerelease == true`。
  - 按 GitHub 返回顺序（GitHub Releases 列表按 `created_at` 倒序；若接口顺序与 `published_at` 不一致，选过滤后**第一条非 draft 且已发布（`published_at != nil`）**的项作为目标版本——与 GitHub 页面“Latest”语义接近且可预期；不自己实现语义版本大小比较去跨 tag 猜“最新”，因为有些项目 tag 不规范如 `nightly`）。
  - 过滤后为空且原始列表非空（说明有预览版但被排除了）→ 状态显示特殊原因 `仅有预览版 Release（可在高级选项开启包含预览版）`，而不是笼统的“无更新”或“检查失败”。
  - 原始列表为空 → “该仓库尚未发布任何 Release”。
- `per_page=10` 固定不变，保证 URL 稳定以提高 304 命中率（GitHub 官方最佳实践明确建议“保持 URL 稳定且具体，以便更多请求返回 304”）。

**ETag 条件请求**：
- 缓存每个仓库 Release 列表 URL 对应的 `etag` 和已解析的 Release 列表数据到 `state.json`（或磁盘缓存 `release-list-<hash>.json`，推荐单独文件避免 `state.json` 膨胀，**ETag 值和 `latest_*` 摘要存 `state.json`**；若拆文件注意 `state.json` 是机器状态的一部分，统一存 `state.json` 的 `releases_cache` 压缩字段或单仓库一个小 JSON 文件均可。为保持实现简单，ETag 存 `state.checks[appid].etag`，列表缓存存 `data\state\releases\<appid>.json`）。
- 下次请求带 `If-None-Match: <etag>`：
  - 收到 `304 Not Modified`：直接沿用本地缓存的 Release 数据，更新 `checked_at`，不重复解析。
  - 收到 `200 OK`：更新缓存与 `etag`。
- **关于 304 与限额（官方文档核实）**：GitHub 官方《Best practices for using the REST API》当前版本明确写的是“**经身份验证（携带 Authorization）的条件请求返回 304 时不计入主速率限制**”（早期旧文档示例对匿名请求也作同样说明，但新版限定认证请求）。因此：
  - 有 Token 时：放心用 ETag 控制消耗。
  - 无 Token 时：仍使用 ETag 节省带宽，但**不假设 304 一定不消耗匿名 60 次/小时配额**；通过低并发、错误退避和限额感知保护配额。

**并发与二级限流保护**：
- GitHub 官方建议避免对 API 并发轰炸（防止触发 **secondary rate limit**）。本工具“检查全部”采用**受控 worker 池（固定 3 个并发 API 请求 worker）**，不要 50 个软件同时发 50 个请求。
- 相同 `owner/repo` 的多个条目在一次“检查全部”内**去重合并为一次 API 请求**（内存去重 key = 规范化后的 `owner/repo` + `include_prerelease` 参数，因为 Release 列表与是否含预览版无关，按仓库 `owner/repo` 去重即可，预览版过滤在本地做）。
- 每次 API 请求间隔至少 200ms（队列节流）。

**限额与 403/429 处理矩阵**：

| 响应特征 | 处理策略 | 用户反馈 |
|---|---|---|
| `403` 或 `429` 且响应头 `x-ratelimit-remaining: 0` | 读取 `x-ratelimit-reset`（**UTC epoch 秒**），转成剩余等待时长。不自动立即重试；本次批量检查中**后续所有匿名请求若共享同一出口 IP 额度，直接快速失败/暂停**（避免连续打出几十个 403 加重封禁），或只在用户配了 Token 而单 resource 限流时对该 resource 暂停。 | 状态 `检查失败`（原因 `E_RATE_LIMIT`），提示“GitHub API 额度已耗尽，将于 HH:mm 重置；可在设置中配置 Token 将额度提升至 5000 次/小时”。 |
| `403` 且 `x-ratelimit-remaining > 0` 或 `429`（通常是二级限流） | 若有 `Retry-After` 头，按其秒数等待；否则指数退避 60s、120s（最多自动重试 2 次，仅在该单任务 worker 内 `time.Timer` 等待且响应 ctx 取消，绝不阻塞其他 worker）。 | 提示“触发 GitHub 二级限流，稍后自动重试（第 1/2 次）”；最终失败给出建议“稍后手动重试或配置 Token”。 |
| `401` | 不重试。若带了 Token 提示“Token 无效或已过期”，提供 `前往设置更换/清除 Token`（用户可选择“本次匿名重试公开仓库”按钮——仅对公开仓库有效）。 | 同上。 |

每次响应都更新内存全局额度视图（`rate_limit`, `rate_remaining`, `rate_reset_at`），顶栏网络状态胶囊在鼠标悬停时显示剩余额度与重置时间。

---

## 7. Release 资源匹配算法

### 7.1 候选输入与硬排除（先于任何偏好排序执行）

输入：目标 Release 的 `Assets []Asset`、目标架构（`resolveArch(app.arch)`：`auto` 映射 `runtime.GOARCH` → `amd64` 归一为 `x64`，`arm64` 为 `arm64`，`386` 为 `x86`）、包优先级、关键词规则。

**硬排除项（无条件排除，UI 匹配预览可折叠展示被排除原因）**：

1. 扩展名不在允许集合：仅保留 `.zip`、`.7z`、`.exe`、`.msi`（`.tar.gz` 等首版不做，排除并说明；`.7z.001` 分卷包首版不支持自动拼卷，排除）。
2. 联网安装器与元数据文件（对文件名做不区分大小写匹配）：
   - Web Setup / 联网下载器：包含 `web-setup`、`websetup`、`web setup`（如 `App Web Setup 1.2.exe`、`*-web-setup-*.exe`）。
   - 差分更新元数据与索引：`*.blockmap`、文件名含 `latest.yml`、`latest-mac.yml`、`*-latest.yml`、`app-update.yml`、`update-info.json`，以及 **Tauri 更新器专用压缩包 `*.nsis.zip` / `*.msi.zip`**（真机实测 `pot-app/pot-desktop 3.0.7` 样本发现：`.nsis.zip` 文件名带 `-setup` 且扩展名是 `.zip`，但内部是 Tauri 更新器用的 NSIS 脚本/临时结构而非干净程序目录，误选会导致解包后装错东西；归入 `metadata` 类硬排除）。
   - 校验与签名：文件名含 `checksum`、`checksums`、`sha256`、`sha512`、`sha1sums`、`md5`、`shasums`，或以 `.sig`、`.asc`、`.pem`、`.cer`、`.sha256`、`.sha512`、`.txt` 结尾。
   - 符号表与调试包：含 `symbols`、`debug-symbols`、`pdb.zip`、`dsym`。
   - 包管理器专用格式：`.deb`、`.rpm`、`.dmg`、`.AppImage`、`.snap`、`.flatpak`、`.pkg.tar.zst`、`.msixbundle`（纯解包不适合）、`.appx`。
   - GitHub 自动生成的源码压缩包（`Source code (zip)` 不在 `assets` 里，接口的 `zipball_url` 与 `tarball_url` 字段直接忽略，不参与匹配）。
3. 明确的非 Windows 标识（用**词边界分隔符**分割后再判断 token，分隔符包括 `-`、`_`、`.`、空格、`(`、`)`、`[`、`]`）：
   - 含 `macos`、`mac`、`osx`、`darwin`、`apple`、`dmg` → 排除（注意：`mac` 作为独立 token 排除，不要对 `machine` 之类子串误伤；对文件名先 `strings.ToLower` 再用非字母数字切分 tokens，同时检查原始 lower 字符串中的 `darwin`）。
   - 含 `linux`、`ubuntu`、`debian`、`fedora`、`appimage`（且没有同时声明 `win`/`windows`/`win32`/`win64`）→ 排除。
   - 含 `android`、`apk` → 排除。
4. 明确的非目标架构标识（重要：x64 包常写 `x86_64` 或 `amd64` 或 `win64`，**绝不能因为字符串里包含 `x86` 或 `64` 就误判**）：
   - 归一化 token 集合：
     - `archTokensX64`: `x64`, `x86_64`（按下划线整体匹配也按 `-` 切分后的组合判断）, `x86-64`, `amd64`, `win64`, `win-x64`, `64bit`, `64-bit`, `x8664`。
     - `archTokensArm64`: `arm64`, `aarch64`, `arm64v8`。
     - `archTokensX86`: `x86`, `i386`, `i686`, `ia32`, `win32`, `x32`（注意：**`win32` 是 Windows API 统称**，很多 x64 包也写 `win32`！所以规则修正：**`win32` 不单独作为 x86 排除证据**，只有 `x86`（且同文件不含 `x86_64`/`x64`）、`i386`、`i686`、`ia32`、`x32` 才算明确 x86）。
   - 判定流程：
     - 计算文件架构标签 `assetArch` ∈ `{x64, arm64, x86, universal, unknown}`。
     - 若同时命中 x64 与 x86 标记（极少见通用包），标记 `universal`。
     - 若目标为 `x64`：排除 `assetArch == arm64` 或 `assetArch == x86`（`universal` 保留但在备注标注“未区分架构的通用包，请确认”）。
     - 若目标为 `arm64`：优先 `arm64`；无 arm64 候选时才允许降级考虑 `x64` 候选并在界面明确警告“该附件为 x64 包，将以 x64 兼容模式运行（性能与兼容性可能受限）”（**只有无原生 arm64 时才启用，且详情与安装确认显著标注**；x64 缺失时也不自动拿 x86，除非用户把 `arch` 显式设为 `x86`——x64 Windows 能跑 x86，但默认不混用）。
     - 若目标为 `x86`：只选 `x86`（或无架构标识的 `unknown` 作为候选降权）。

### 7.2 包优先级与补充关键词

对通过硬排除的候选，先过滤补充规则（§7.3），再按包优先级分组：

设 `isArchive = ext in {.zip, .7z}`，`isOfflineExe = ext == .exe`（已通过 Web Setup 排除）。

| 包优先级 `package_preference` | 排序顺序（优先级组从高到低，组内再评分） |
|---|---|
| `archive_first`（默认） | ① `.zip` / `.7z`（`isArchive`）→ ② 离线 `.exe` → ③ `.msi`（最低，仅在无压缩包和 exe 时兜底，并在详情标注“MSI 解包文件名可能需人工确认”） |
| `exe_first` | ① 离线 `.exe` → ② `.zip` / `.7z` → ③ `.msi` |
| `archive_only` | ① `.zip` / `.7z`（不选 EXE 和 MSI；无压缩包时显示 `需选资源规则` 并说明“当前为只用压缩包模式，Release 中无匹配压缩包，可在高级选项修改包优先级”） |

组内优先级微调（同组内降序）：
- 架构精确匹配（`assetArch == 目标 arch` > `unknown` > `arm64 回退 x64`）。
- 文件名含 `portable`（对 archive 组正向加分；对 NSIS exe 组不强制）。
- **Windows 原生 MSVC 构建优先于 MinGW/GNU 交叉构建**：含 `msvc` 加分（+20），解决真机 `BurntSushi/ripgrep 16.0.0` 的 `x86_64-pc-windows-msvc.zip` 与 `x86_64-pc-windows-gnu.zip` 同分并列问题；用户需要 GNU 版时用包含关键词 `gnu` 显式指定。
- **特殊运行时捆绑/修复变体降权**：文件名含 `webview2`（如 `pot_3.0.7_x64_fix_webview2_runtime-setup.exe`）减分（-30），保证标准版 `pot_3.0.7_x64-setup.exe` 默认唯一命中；特殊变体仍可通过 `include_keywords = ["webview2"]` 显式选用。
- 若条目记忆了上次成功安装的资产名模式（例如上次装的是 `App-1.2-x64.zip`，这次候选里有 `App-1.3-x64.zip` 和 `App-1.3-arm64.zip`），可复用去数字版本号后的文件名骨架相似度加分。

### 7.3 关键词匹配语法

`include_keywords` 与 `global_extra_exclude / exclude_keywords` 使用同一套解析器：

- 列表中每个字符串元素为一条**条件表达式**；多条之间是 **AND**。
- 单条表达式内部用 `|`（竖线）分隔的多个词为 **OR**（任一命中即满足这一条）。例如 UI 输入框也接受英文逗号分隔成多条（输入 `"portable, x64|amd64"` 拆为 `["portable", "x64|amd64"]`）。
- 每个词先 `TrimSpace` + `ToLower`；忽略空项（如 `"a||b"` 视为 `"a|b"`，`" , "` 视为空规则）。
- 匹配方式：在 `strings.ToLower(asset.Name)` 上做子串包含匹配（简单直观，符合用户直觉；UI 在高级选项旁写明规则示例 `portable` + `x64|amd64`，并提示“注意子串匹配：写 `x64` 也会命中 `x86_64` 以外但想排除 32 位请用排除词”）。

规则应用：
- `include_keywords`：候选名必须满足**每一条**条件（每条至少命中一个 `|` 分支），否则排除。
- `exclude_keywords` 与全局 `extra_exclude_keywords`：候选名若命中**任意一条**条件（即该条的任一 OR 分支命中）则排除。

### 7.4 命中结果与状态映射

| 结果 | 条目状态 | 用户可操作项 |
|---|---|---|
| 恰好 1 个最高分候选，且**没有**与它同分并列的不同文件 | 正常（`有更新` / `已是最新` / 未安装可装），记录 `selected_asset` | `安装` / `更新` 直接可用（不弹确认，受管目录前提下） |
| 0 个候选通过硬排除 | `需选资源规则`（子原因 `no_asset_for_arch`） | 详情显示硬排除统计（如“共 6 个附件：3 个其他系统、1 个 Web Setup、1 个 blockmap、1 个其他架构”），按钮 `调整匹配规则` |
| 有候选进入组内，但补充关键词全部排除 | `需选资源规则`（子原因 `filtered_by_keywords`） | 显示“附件 A、B 被排除关键词 `xxx` 排除”，提供一键移除该排除词 |
| 最高优先级非空组中，最高分有 ≥2 个候选**且评分完全相同**（或 `root` 匹配规则无法唯一确定内层包） | `需选资源规则`（子原因 `ambiguous`） | 详情列出并列候选（文件名、大小），用户点击其中一个“选用此资源”——工具自动反推建议关键词填入 `include_keywords`（提取该文件名独有的特征 token）并立即本地重测到唯一命中后才保存（不记 asset ID 到规则里，因为 asset ID 每个版本都会变） |

**“测试匹配”按钮**：
- 在“添加/编辑软件”对话框点击 `测试匹配` 才发网络请求（输入地址时不自动狂刷 API）。
- 用 `ui.Effect`（或独立 `context.WithCancel` 并在弹窗关闭/key 变化时取消）调 `GET /releases?per_page=10`，展示选中的目标 Release Tag、是否预览版、命中的候选（高亮）、每个候选的大小和 `digest` 是否存在、被排除候选及原因。
- 若用户未改 URL 等 key 而重复点击，使用内存中刚拉到的 Release 列表做本地即时重算（即时反馈关键词效果），不需要每次敲关键词都重新请求 GitHub。


---

## 8. 外部解包器发现与能力检测

### 8.1 工具清单与必需性

| 工具 ID | 可执行文件 | 必需性 | 负责格式 | 缺失时的 UI 行为 |
|---|---|---|---|---|
| `7z` | `7z.exe`（**同目录必须有 `7z.dll`**） | **核心必需** | `.zip`、`.7z`、所有 NSIS `.exe`、`.msi`（及外层 CAB）、兜底解压 | 顶部全局横幅警告：“未找到完整 7-Zip（7z.exe + 7z.dll），安装与更新功能不可用”。设置页解包工具卡片标红，提供 `浏览…` 指定与“可用 Scoop 安装 `7zip`”文字提示（只给命令文本供复制，工具不自动帮用户执行包管理器命令改系统环境）。 |
| `innounp` | `innounp.exe` | 按需 | Inno Setup 安装器 | 不弹横幅、不拦启动。仅在条目遇到 Inno 包且无 `innounp` 时，在任务详情提示缺少 `innounp` 并继续尝试 `7z` 兜底（或若已锁定 `innounp` 则直接报错）。 |
| `dark` | `dark.exe`（或同类 `wix.exe`，见 §9.3） | 按需 | WiX Burn Bundle 外层 `.exe` | 同上，仅在遇到 WiX Burn Bundle 时使用。 |

### 8.2 自动查找顺序（精确算法）

每个工具按以下优先级解析候选路径，取**第一个通过存在性验证**的候选，并记录其来源（`manual` / `path` / `shim` / `scoop_env` / `registry_path`）供设置页显示：

1. **`manual`**：`config.toml` 的 `[tools]` 中手动指定的路径（`seven_zip` / `innounp` / `dark`）。
   - 若用户选的是 Scoop shim 目录下的 `7z.exe` 或目录路径：若给的是目录，拼上 `<tool>.exe`；若该文件旁边存在同名 `.shim` 文件（如 `7z.shim`），按第 2 步的 shim 规则解析真实 exe（这样设置页可以直接显示真实 exe 路径并提示来源）。
2. **当前进程 `PATH` 查找**：遍历 `os.Getenv("PATH")` 按 `;` 分割的每个目录（逐项 `strings.TrimSpace` 并去掉包裹引号），拼接 `<tool>.exe` 检查文件存在且非目录。
   - **重要**：如果找到的是 Scoop 生成的 shim（判断依据：同目录存在同名 `<tool>.shim` 文件），**读取 `.shim` 文本里的 `path = ...` 定位真实 exe**，并把该真实 exe 所在目录一并记下来（Scoop 的 shim 目录里不放 `7z.dll`，真实 `7z.exe` 所在目录才有 `7z.dll`；直接执行真实 exe 能减少一层 shim 进程句柄转发，取消任务时杀进程树更可靠）。
3. **Scoop 环境变量**：读取 `SCOOP` 和 `SCOOP_GLOBAL`（进程环境变量为空时，补查注册表 `HKCU\Environment` 与 `HKLM\SYSTEM\CurrentControlSet\Control\Session Manager\Environment` 中的同名值，用 `ExpandEnvironmentStrings` 展开 `%...%`）。对非空根目录查 `<SCOOP>\shims\<tool>.exe` 及对应 `.shim` 目标。
4. **注册表用户/系统 `PATH` 补充**：查找第 3 步提到的两个注册表 `Path` 值（注意类型为 `REG_EXPAND_SZ` 时需展开 `%...%`），合并解析后再查一遍 `<dir>\<tool>.exe`（含 `.shim` 解析）。
   - 目的：用户刚用包管理器装完解包工具，但资源管理器启动的本工具进程还是旧 PATH；补查注册表让用户点“重新检测”即可发现，不必重启电脑或重启工具。
5. **常见固定安装位置兜底（仅 `7z`）**：`ProgramFiles` 环境变量下的 `7-Zip\7z.exe` 与 `ProgramFiles(x86)` 下的 `7-Zip\7z.exe`（通过环境变量拼接，不硬编码盘符）。

**`.shim` 文件解析规则**：
- 纯文本（UTF-8 或 ANSI/GBK 容错读取），逐行找以 `path` 开头（不区分大小写）后接 `=` 的行，取等号后内容 `TrimSpace`。
- 若 `path` 值是相对路径（少见），相对于 `.shim` 文件所在目录 `filepath.Join` 解析为绝对路径。
- 校验解析出的目标文件存在。若 `.shim` 解析失败（文件不存在/格式不对），回退为直接执行这个 shim `.exe`（shim 本身仍能工作），但 `7z` 仍需验证 DLL 与格式支持能力。

### 8.3 能力验证与缓存（避免每次安装都跑检测命令）

工具检测结果缓存在内存中，启动时后台异步执行一次，设置页“重新检测”按钮手动刷新：
- 运行 `<7z.exe> i`（超时 10 秒，工作目录 `Dir` 设为 `7z.exe` 所在目录以确保 `7z.dll` 能被加载，stdin 接 NUL）：
  - 同时检查 `filepath.Join(exeDir, "7z.dll")` 文件存在（若不存在，判定为精简版 `7za` 或缺 DLL，标记“不支持完整 NSIS 解包”，提示用户指定完整 7-Zip）。
  - 解析输出格式表，确认包含 `7z`、`zip` 以及 **`Nsis`**。解析时提取格式名列的 token（`7z i` 输出格式段位于固定表头 `Formats:` 与 `Codecs:` 之间，每行左侧编码标记右侧到备注前为格式名与扩展名列表），不要死匹配空格列宽。记录版本号（首行 `7-Zip ...`）。
  - MSI 属于 `Compound` 处理器，不要求单独叫 `Msi`。
- `innounp`：运行 `innounp`（**不带 `-h`！本机实测 `-h` 参数含义是“不显示版本头”而非 help，不带参数才显示帮助与版本**）或 `innounp -i`（列出支持的 Inno 版本），超时 10 秒，从首行解析版本（如 `innounp - the Inno Setup Unpacker, version 2.72.0`）。
- `dark`：运行 `dark -?`（帮助文本）或读取文件属性版本；若手动指定或检测到的文件名为 `wix.exe`，标记 `kind = wix-cli` 使用 §9.3.3 的 `wix` 参数分支。

设置页“解包工具”表格每行展示：工具名与必需性徽标、状态徽章（`已就绪` 绿 / `未找到` 灰或红 / `缺少 7z.dll 或不支持 Nsis` 黄）、当前生效真实路径（等宽、点击可复制）、版本与能力摘要、来源（手动 / PATH / Scoop `.shim`）、手动覆盖路径输入框与 `浏览…` / `清除` 按钮。编辑手动路径后点“保存设置”或“重新检测”立即生效。

---

## 9. 解包流水线（不运行任何安装器）

### 9.1 安全总原则

- 任何 `.exe` / `.msi` 安装包文件**绝不作为进程启动**（不用 `ShellExecute`，不交给 Windows 资源管理器运行，不调 `msiexec`）。唯一执行的二进制是我们自己确认的解包器可执行文件（`7z.exe`、`innounp.exe`、`dark.exe` / `wix.exe`）。
- 外部解包器**只处理临时目录中的下载文件**，产物落在独立临时目录 `T = %TEMP%\ghstash-extract-<taskid>` 下。任何试错都在 `T` 的子目录里进行，不触碰现有安装目录。
- 所有解包器子进程：非交互参数 + `stdin` 重定向到空设备（`os.DevNull`）+ 超时 + `ctx` 取消时**终止整个 Job 进程树**（见 §9.4）+ 输出限长缓冲。

### 9.2 包类型探测与首选解包器路由

下载校验通过后，先执行只读列表探测（不运行安装器）：

```text
7z l -slt "<package-file>"
```

**实现要点**：
- **不要加 `-ba`**！`-ba` 会禁止输出归档头部信息，而我们要解析的 `Type = Nsis` / `Type = Compound` 就在归档头部里。不加 `-ba` 时，`7z l -slt` 先输出 `----------` 分隔线**之前**的归档信息块（含 `Type = ...`、`Method = ...`、`Solid = ...` 等），分隔线之后再是各文件的 `Path = ...`、`Size = ...` 块。
- 解析器只取**第一个 `----------` 分隔线之前**的 `Key = Value` 行中的 `Type`（trim 后原样保留，如 `7z`、`zip`、`Nsis`、`Compound`、`PE`）。**真机补充勘误**：遇到 PE 内嵌 CAB 时（如 `wix314.exe`），在 `----------` 文件列表分隔线之前会先出现 `Type = PE`，随后经 `----`（4 个短横线）子块分隔再出现内嵌 CAB 的 `Type = Cab`——因此**一旦遇到长度 ≥4 的纯横线行（如 `----`）或已读到 `Type` 后遇到任意 ≥2 的纯横线行，就必须锁定外层头部 `Type`/`Fields` 不再覆盖**（注意 `Listing archive:` 之后、`Path`/`Type` 之前 7z 会先打一条 2 横线的 `--` 横幅分隔线，不能看到 `--` 就锁头部），而文件 `Path` 列表仍只在 ≥10 个短横线的 `----------` 主分隔线之后收集（防把嵌套块里的 `Path = [0]` 当成文件项）。文件列表块中的 `Path` 行（第一个 `----------` 之后）另外收集文件名集合用于判断是否存在 `UX/manifest.xml`（7z 列表里路径分隔符统一是 `\`，比较时统一替换为 `/` 匹配后缀 `UX/manifest.xml`）等特征。
- 若 `7z l` 退出码非 0（rc=1 警告或 rc=2 致命错误，或提示 `Cannot open the file as archive`）：
  - 可能是 Inno Setup（部分新版本 7z 只能当 PE 打开或直接报错）、加壳 exe 或损坏文件。不立即判死刑：若扩展名为 `.exe` 且策略允许 `innounp`，进入 Inno 候选尝试。
- 若 `7z l` 超时（15 秒）或输出包含 `Cannot open encrypted archive` / `password is required` / 条目属性 `Encrypted = +`：直接返回 `E_ENCRYPTED_ARCHIVE`（加密包不解）。

**包类型判定决策表**（`extractor = "auto"` 时）：

| 文件扩展名 / 探测特征 | 判定类型 | 首选工具链（失败后按序兜底） |
|---|---|---|
| `.zip` / `.7z`（且 `Type` 为 `zip`/`7z` 或正常压缩归档） | 标准压缩包 | `7z`（`7z` 失败则报错，不换工具） |
| `.exe` 且 `Type == "Nsis"`（含**二次 `-tNsis` 探测确认为 Nsis** 的现代签名 NSIS 3 包——真机勘误：`draw.io 33.0.9`、`Notepad++ 8.9.9.1` 在默认 `7z l -slt` 下报 `Type = PE` 并把 NSIS 藏在 `[0]` 子块中，需追加一次 `7z l -slt -tNsis <exe>` 确认） | NSIS 安装包（Tauri / Electron / electron-builder portable / 其他 NSIS） | `7z x -tNsis` 强制按 NSIS 格式解外层（避免按 PE 拆出 `$_XX_` 原始块垃圾）→ 检测并处理内层载荷（§9.5）。**绝不用 `innounp` 试 NSIS**。另注：Notepad++ 新版本已改用 NSIS 而非 Inno Setup。 |
| `.exe` 且非上述 NSIS / Bundle（`7z` 探测不到归档，或 `Type` 为 `PE` 且非 NSIS） | 疑似 Inno Setup 或其他可解 EXE | ① `innounp`（若已安装且 `extractor` 未排除）→ ② 若 `innounp` 退出码非 0 或解出目录为空/无可用结构，回退 `7z x` 尝试 |
| `.exe` 且 `7z l -slt` 文件列表里存在 `UX/manifest.xml` 或路径含 `AttachedContainer` / `WixAttachedContainer`（Bundle 特征），**或 PE 前 64 KiB 节表中含 8 字节节名 `.wixburn`**（M1 后真机勘误：`wix314.exe` 实测 `7z l -slt` 只列原始流名 `0`/`u0`… 而不出现字面 `UX/manifest.xml`，但 PE 节表必带 `.wixburn` 节名，可作为无歧义二进制识别特征） | WiX Burn Bundle | ① `dark`（若可用；未安装 `dark` 时报 `E_EXTRACTOR_MISSING` 提示安装 `dark`，或若允许兜底可尝试 `7z` 拆外层 CAB）→ `manifest.xml` 载荷名映射 → 内层载荷处理 |
| `.msi`（或 `Type == "Compound"` 且扩展名 `.msi`；`.msp` 补丁包在资源匹配阶段已排除） | Windows Installer 包 | `7z` 直接解 `.msi` → 若产物只有顶层 `.cab` 介质无程序树，继续用 `7z` 解顶层外层 `.cab`（§9.5.3） |

若用户在 `apps.json` 设置了 `extractor` 为 `7z`、`innounp` 或 `dark`：**外层严格只用指定工具**（若锁定了 `7z` 外层，已定位的内层 `.7z`/`.zip` 压缩载荷仍用 `7z` 解开；若锁定 `dark` 但下载的是 `.zip`，视为配置矛盾报错“当前锁定解包器为 dark，不能解压缩包，请改回自动”）。锁定时**不自动换其他解包器兜底**（锁定的意义就是“只用这个工具，解不开就明确报错”）。

### 9.3 三类解包器的精确命令行（本机实测参数 + Scoop 源码交叉核对）

所有命令均使用 Go `os/exec` 传入**参数切片**（不走 shell 字符串拼接，防止路径带空格或 `&` 导致命令注入）。下文示例中的 `proc.Dir` 均指 Go `exec.Cmd.Dir`（子进程工作目录），不是任何 shell 命令。

**通用参数处理函数**：
- 直接用 `filepath.Clean(dir)` 清理目标目录路径：它会去掉非根目录末尾的 `\`（`C:\out\` → `C:\out`），同时保留盘符根目录的 `\`（`C:\` 不变），避免 `-o` / `-d` 合并参数在 Windows C 运行时命令行解析时因末尾 `\"` 转义掉闭引号而出错。
- 所有 `-o<dir>`、`-d<dir>` 写成单个字符串 `"-o" + filepath.Clean(outDir)`（前缀与目录之间无空格，整体作为一个参数传给子进程）。

#### 9.3.1 `7z`（完整版 `7z.exe`）

列表探测：
```text
args = ["l", "-slt", archivePath]
proc.Dir = filepath.Dir(sevenZipExe)   // 确保 7z.dll 在 exe 同级可被加载
```

解压：
```text
args = ["x", archivePath, "-o" + filepath.Clean(outDir), "-y", "-aoa", "-xr!*.nsis", "-bso0", "-bsp1"]
# NSIS 外层包（Type=Nsis 或 -tNsis 确认的 Nsis）额外加 "-tNsis"：args = ["x", "-tNsis", archivePath, ...]（真机验证 7z 26.03 下干净解出且无 $_XX_ 原始块）
```

- **rc=1 警告语义**：`7z l` / `7z x` 退出码 `0`=无警告，`1`=警告（常见于带 Authenticode 数字签名的安装器，`-tNsis` 会提示 `Tail Size` “There are data after the end of archive”，但 `Type = Nsis` 与文件列表完全有效），`2`=致命错误。探测解析器不得仅因 `rc == 1` 就把已识别出的有效归档判为 `OpenFailed`。
- **`$_NN_` 目录名的真实含义**：7z 的 NSIS 解包器对目标不是 `$INSTDIR` 而是 `$APPDATA`、`$LOCALAPPDATA` 等变量的安装条目，会合成 `$_23_`、`$_24_` 等目录名（真机实测 Notepad++ 的 `$_23_` 内是其 AppData 用户配置模板、`$_24_` 内是 AppData 插件 DLL）。这是包内原始结构而非错误产物，应在根目录确认树中如实展示并由用户选择忽略或选具体子目录（工具不擅自改写这类目录的映射目标）。

参数解释与取舍：
- `x`：保留完整目录结构解压（**严禁用 `e`**，`e` 会摊平所有目录把同名文件混在一起）。
- `-o<dir>`：输出目录紧跟 `-o` 无空格。
- `-y`：所有询问回答 Yes。
- `-aoa`：覆盖目标临时目录内同名文件（每次尝试都使用全新空目录，双保险）。
- `-xr!*.nsis`：**Scoop 官方做法**（Scoop `Expand-7zipArchive` 源码参数即为 `x <pkg> -o<dir> -xr!*.nsis -y`），排除 7z 解 NSIS 时顺带反编译出的 `[NSIS].nsis` 脚本文件，避免它污染软件根目录。
- `-bso0`：关闭正常文件列表 stdout 输出（防止几万行文件名刷爆内存/管道）；`-bsp1`：把**进度百分比**重定向到 stdout（格式如 ` 12%`），我们逐行正则提取 `(\d+)%` 更新解压阶段进度（若该行无百分比则忽略；stderr 单独收集最后 64 KB 用于报错诊断）。
- 进度显示：解压进度条只作阶段参考（7z 对固实包先扫描后解压百分比非线性），UI 显示当前阶段文字 + 百分比即可。
- stdin 固定设为空设备：即使意外遇到加密包提示 `Enter password (will not be echoed):`，读到 EOF 会立即失败退出而非挂起，配合输出中 `Enter password` / `Wrong password` 关键词检测映射为 `E_ENCRYPTED_ARCHIVE`。

#### 9.3.2 `innounp`（仅 Inno Setup；本机 2.72.0 实测帮助核对）

```text
args = ["-x", "-b", "-y", "-o", "-u", "-q", "-d" + filepath.Clean(outDir), archivePath]
```

- `-x`：解压文件（**不加 `-e`**，`-e` 不带路径摊平）。
- `-b`：batch 非交互模式——本机帮助原文 `will not prompt for password or disk changes`（遇加密或换盘请求不会挂起询问）。
- `-y`：覆盖询问全部 Yes。
- `-o`：**no colored console output**（关闭 ANSI 颜色码，避免污染日志；注意 `-o` 在 innounp 里不是输出目录，输出目录是 `-d`，千万别写混！）。
- `-u`：**use UTF-8 for console output**（让日志中的文件名按 UTF-8 输出，方便我们按 UTF-8 读 stdout/stderr）。
- `-q`：不打印每文件进度，缩短输出解析负担（解压阶段 UI 显示不定进度条 `indet` 即可）。
- `-d<dir>`：目标目录紧跟 `-d`，**无空格**。
- **`-h` 千万不要加**：本机 2.72.0 帮助实测说明 `-h` 是“do not display headline with program info”（去掉版本头），不是帮助或隐藏窗口。窗口隐藏用 Go `SysProcAttr.HideWindow` 与 `CREATE_NO_WINDOW` 实现。
- **为什么不加 `-c{app}`（与 Scoop 的差异说明）**：Scoop 默认加 `-c{app}` 是因为它直接往目标目录装，不需要后续的“根目录映射层”。而本工具规定“**解包器原样完整解出，根目录定位统一由 `root_pattern` 映射层负责**”。首次安装不加 `-c{app}`，让 `{app}`、`{tmp}`、`{pf}` 等原始目录完整呈现在目录树确认窗口里，由用户亲手选 `{app}`（或其他真实程序目录），保存成 `root_pattern` 后后续更新复用。这样各类型包根目录规则完全统一。
- 错误判定：退出码非 0（如 `-b` 下遇到密码保护返回非 0），且输出含 `password` / `encrypted` → `E_ENCRYPTED_ARCHIVE`；输出含 `not a valid Inno Setup` / `Unrecognized` 等 → 该候选不适合 innounp，若策略允许兜底则交给 `7z` 再试一次。

#### 9.3.3 `dark`（WiX Burn Bundle 外层；本机 3.14.1 实测 + Scoop 源码核对）

本机 `dark -?` 实测语法：`dark.exe [-?] [-nologo] database.msi [source.wxs]`，其中 `-x <path>` 表示 `export binaries from cabinets and embedded binaries to <path>`，**同时它还会把反编译得到的 `.wxs` 源文件写到 `[source.wxs]` 或 `-out` 指定位置（默认写当前工作目录！）**。

**因此调用时必须隔离工作目录并显式指定输出文件**：

```text
outRoot   = <独立临时目录 dark-out>
wxsFile   = <outRoot>\bundle.wxs
extractTo = <outRoot>\bin      // -x 指向的目录
args = ["-nologo", "-out", wxsFile, "-x", extractTo, bundleExePath]
proc.Dir = outRoot
```

- 把子进程工作目录设为 `outRoot` 并加 `-out wxsFile`，确保反编译产生的 `.wxs` 绝不落进我们的程序目录、下载目录或安装目录。
- 注意 `dark` 的 `-x` 输出目录和容器目录布局（Scoop `Expand-DarkArchive` 以 `-x <DestinationPath>` 调用时，在 `<DestinationPath>` 下检查 `WixAttachedContainer` / `AttachedContainer` 与 `UX`）。为保证两种版本布局都能处理，**映射扫描根 `D` 取 `outRoot`**，并在 `D` 与 `D\bin` 两处查找 `WixAttachedContainer` / `AttachedContainer` 与 `UX\manifest.xml`（找到哪份就在哪份上执行下面的映射）。

**匿名载荷名映射（Scoop `Expand-DarkArchive` 源码逐行核实）**：

1. 若存在 `WixAttachedContainer` 目录，将其改名为同级的 `AttachedContainer`（若目标 `AttachedContainer` 已存在则先合并内容或记录警告，不覆盖同名文件）。
2. 读取对应根下的 `UX\manifest.xml`（UTF-8 XML，注意 XML 文件带 BOM，根节点 `BurnManifest` 的 `xmlns` 为 `http://schemas.microsoft.com/wix/2008/Burn`——真机 `wix314.exe` 实测）：
   - 遍历 XML 中 `BurnManifest` 下的两类 `Payload` 节点：
     - `BurnManifest.Payload`（主载荷列表）：相对基准目录为 `AttachedContainer`（若 `Payload.Container` 属性指定了其他容器名则按对应容器子目录解析）；
     - `BurnManifest.UX.Payload`（UX 载荷列表）：相对基准目录为 `UX`。
   - 对每个 `<Payload>` 执行 `SourcePath` → `FilePath` 重命名（基准目录不变，目标子目录自动 `MkdirAll` 创建）。
3. **真机 `manifest.xml` 勘误后的安全路径与过滤规则（替换原“仅允许纯文件名”限制）**：
   - 真机 WiX 3.14 的 `manifest.xml` 中 `FilePath` 常为 **`data\core.msi`**（带容器内子目录的相对路径，非纯文件名！），`SourcePath` 为 `a0`/`u0` 等容器内相对路径，并带 `Packaging="embedded"` 或 `Packaging="external"`。
   - **`Packaging="external"` 直接静默跳过**（这类载荷（如 .NET Framework redist）安装时才从 URL 下载，本来就不嵌入包内，本地无源文件属正常，**不得产生警告刷屏**）。
   - `SourcePath` 与 `FilePath` **允许容器内相对子路径**（如 `data\core.msi`），但必须严格满足：非绝对路径、非 `/` 开头、无 `..` 段、无空段、不含盘符或 NTFS ADS `:`、不含控制字符；拼接后再次用 `IsPathWithinOrEqual` 复核源与目标均在基准容器目录内。目标 `<FilePath>` 已存在时记警告跳过不强行覆盖；`SourcePath` 文件不存在时静默跳过（**`dark` 3.14 实测已自行将部分载荷按 `FilePath` 输出到 `data\*.msi` 并命名，因此重跑映射天然幂等、第二次执行 0 重命名**；只有旧版 `dark` 留下的匿名 `a0` 文件会被这一步改名为真实 `FilePath`）。
4. **Go `encoding/xml` 解析结构示例**（实现直接使用）：

```go
type burnPayload struct {
    SourcePath string `xml:"SourcePath,attr"`
    FilePath   string `xml:"FilePath,attr"`
}
type burnUX struct {
    Payloads []burnPayload `xml:"Payload"`
}
type burnManifest struct {
    XMLName  xml.Name      `xml:"BurnManifest"`
    UX       burnUX        `xml:"UX"`
    Payloads []burnPayload `xml:"Payload"`
}
```

5. 映射完成后，外层有效载荷根候选为：`AttachedContainer` 目录（主安装载荷如内层 `.msi` 通常在这里面）与 `UX` 目录（若为纯自定义 BA Bundle 载荷在 UX）。将含 `.msi` 的 `AttachedContainer` 内主安装载荷交给 §9.5.3 的 `.msi` 处理（多个 `.msi` 候选时不乱拆，全部列在根目录确认前的一步“选择内层载荷”或直接列入目录树根部的候选分组由用户确认选哪个载荷继续解）。为符合“多个内层载荷让你选一次并记住规则”的定稿：
   - 若发现内层有 **≥2 个 `.msi` / 应用载荷候选**，先弹“选择要安装的内层组件”选择窗口（列出文件名、所在目录、文件大小；自动排除明显的运行库安装包如 `vc_redist`、`webview2` 但允许展开全部查看），用户选一个后把它的相对路径模式（泛化版本号）存入 `root_rule.payload_rule`，然后只对这一个载荷继续解包。下次更新直接按 `payload_rule` 定位，不再询问；定位不到时再弹选择窗口。

6. **`wix.exe`（WiX v4+ CLI）替代分支**：若解析到的可执行文件名为 `wix.exe`，采用 Scoop 的对应参数：
   ```text
   args = ["burn", "extract", bundleExePath, "-out", filepath.Clean(outDir), "-outba", filepath.Join(filepath.Clean(outDir), "UX")]
   ```
   该分支输出结构由 `wix` 自带命名，跳过 `a0` 重命名步骤，直接扫描 `outDir` 下的载荷。首版默认优先用 `dark.exe`。

### 9.4 外部进程安全执行与 Job Object 隔离

所有解包器调用统一走 `extract/runner.go` 的 `RunTool(ctx, opts)`：

**Go 启动参数设置**：
- `runCtx` 统一派生自外部 `ctx` 与本次 `timeout`（`context.WithTimeout(ctx, timeout)`），随后 `proc := exec.CommandContext(runCtx, exePath, args...)`（参数切片，不用 shell），自定义 `proc.Cancel`（Go 1.20+ 支持）与 `proc.WaitDelay = 1 * time.Second`。
  - **M1 源码级重大勘误（针对 Stage 0 实现）**：Go 1.27 `os/exec` 的 `Cmd.Wait()` 中只有 `c.ctxResult != nil` 时才会取 `timer` 传给 `awaitGoroutines(timer)`，而 `c.ctxResult` **仅由 `exec.CommandContext` 创建**，裸 `exec.Command` 下 `cmd.WaitDelay` **完全失效**（管道 IO 被外部句柄持有时 `cmd.Wait()` 会无限挂起，只能靠外层超时兜底拖慢取消）。Stage 0 最初用裸 `exec.Command` + 5s 外层兜底，连测时出现 `1.2s + 5s = 6.2s` 偶发超时；改回 `exec.CommandContext` 并把 `timeout` 统一并入 `runCtx` 后，`WaitDelay` 真正生效。
  - `proc.Cancel` 实现：调用 `windows.TerminateJobObject(job, 1)` 同步终止 Job 内全部进程（exitCode=1），再用 Toolhelp32 进程快照（`CreateToolhelp32Snapshot` + `Process32First/Next`）自根 PID 收集后代并按“先孙后子”顺序 `TerminateProcess` 兜底杀任何在 Assign 微秒窗口逃逸的孙进程，最后 `proc.Process.Kill()` 保底；返回 `nil`（上层按 `ctx.Err()` 区分取消返回 `context.Canceled`、按 `timeout` 到期返回 `ErrProcessTimeout`）。
  - **M1 修正后实测**：改用 Go 测试二进制自拉起的父子孙 helper 进程（避免 PowerShell CLR 启动抖动与杀软拦截）连跑 18 轮取消/超时：`cancel` 从触发到回收完成约 **0.15s**，`timeout` 约 **0.82s**（含 0.8s 设定超时），孙进程 PID 全部确认退出、零孤儿残留，无一次卡 5s 兜底。
- `proc.Dir` 设为专用临时目录（`outRoot` 或 `outDir` 父目录），绝不留空（避免落在程序当前工作目录写临时文件）。
- `proc.Stdin` = `os.DevNull` 打开的句柄。
- `proc.Stdout` / `proc.Stderr` 接入限长缓冲（各保留最后 64 KB 的环形字节缓冲 + 进度行解析器；任何一行超过 4 KB 截断），防止子进程输出失控撑爆内存。实现上给 `proc.Stdout` 赋自定义 `io.Writer` 时，Go `os/exec` 会为每个非 `*os.File` 的 Writer 各起一个 goroutine 用 `io.Copy` 拷贝，goroutine 安全，不要在自己的 Writer 里直接回调 UI。
- `proc.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 /* CREATE_NO_WINDOW */}`。
- `proc.Cancel` 实现：调用 `TerminateJobObject(jobHandle, 1)` 终止整棵进程树，返回 nil（随后 `proc.Wait()` 返回非 0 退出码，上层通过 `ctx.Err() != nil` 判断是否是本任务被取消，若是则返回标准错误 `ErrTaskCanceled` 而非笼统“解包失败”）。
- **Job Object 绑定（`win32/job_windows.go`）**：
  - 用 `windows.CreateJobObject(nil, nil)` 创建 Job。
  - 用 `SetInformationJobObject` 设置 `JobObjectExtendedLimitInformation`，其 `BasicLimitInformation.LimitFlags` 设为 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`（`0x2000`）。
  - 绑定方式采用**挂起创建法**确保孙进程也无法逃逸：
    1. 启动参数加 `CREATE_SUSPENDED`（`0x00000004`）标志创建进程（`exec.Command` 配合 `SysProcAttr.CreationFlags` 为 `CREATE_NO_WINDOW | CREATE_SUSPENDED`）。
    2. 调 `AssignProcessToJobObject(job, uint32(proc.Process.Pid))`（用 `windows.OpenProcess(PROCESS_SET_QUOTA|PROCESS_TERMINATE, ...)` 拿句柄再 `AssignProcessToJobObject`）。注意如果系统本身把本进程放在不允许嵌套 Job 的父 Job 里，Win10 1607+ 支持嵌套 Job 通常可成功；若 `AssignProcessToJobObject` 返回 `ERROR_ACCESS_DENIED`，降级为仅 `proc.Process.Kill` 并在日志记录警告。
    3. 调用 `ResumeThread` 恢复主线程（若用 `exec.Command` 拿主线程句柄不便，简化方案为：先正常 `proc.Start()`，紧接着立即 `AssignProcessToJobObject`，7z/dark 这种短启动进程在毫秒窗口内创建孙进程并逃逸的概率极低，且后续取消时配合 Toolhelp 快照按父子 PID 级联清理兜底——**推荐实现：`Start` 后立即 Assign + 取消时用快照级联杀进程树作为兜底**，代码简单可靠无需操作线程句柄）。
  - 任务正常结束时 `windows.CloseHandle(job)`：若解包器仍残留未退出的子进程，关 Job 会自动清理它们；正常情况下解包器已退出不受影响。
  - 超时控制：每次 `7z l` 15s、单层解压默认 10 分钟（context 带 timeout），超时触发取消杀整棵树并返回 `E_EXTRACT_TIMEOUT`。

### 9.5 多层解包与“只拆安装载荷”策略

外层解包成功（退出码 0）后，得到目录 `L1`。**绝不无差别递归解压 `L1` 里的所有压缩包**（否则会把软件自带离线帮助文档 zip、驱动包、WebView2 离线安装包、VC++ Redist exe 全拆乱）。按以下精确规则决定是否进入第 2 层：

#### 9.5.1 识别 Electron-builder NSIS 内层包

在 `L1` 中检查 `$PLUGINSDIR` 目录（Windows 目录名允许 `$` 字符）下的特定文件：

- 匹配内层包文件名（不区分大小写）：
  - `app-64.7z` / `app-64.zip`（x64）
  - `app-arm64.7z` / `app-arm64.zip`（arm64）
  - `app-32.7z` / `app-32.zip`（x86/ia32）
  - 兼容无架构后缀的 `app.7z` / `app.zip`
- 目标架构为 `x64`：若存在 `app-64.*` 选它（同架构同时有 `.7z` 和 `.zip` 时优先 `.7z`，仍并列则进候选确认）。
- 目标架构为 `arm64`：优先 `app-arm64.*`；若只有 `app-64.*`（无 arm64 原生），按 §7.1 的 arm64 回退策略：明确警告“将使用 x64 应用包兼容运行”并在确认中提示，用户确认后才继续解 `app-64.*`。
- 目标架构为 `x86`：选 `app-32.*`。
- **绝不把 `app-32.7z` 和 `app-64.7z` 都解开混在一起**。
- 用 `7z x` 把选中的内层包解到一个**全新的独立目录 `L2`**（不覆盖在 `L1` 里！）。后续根目录候选主要在 `L2` 中寻找。
- 若 `root_rule.payload_rule` 非空（上次记住的内层包相对路径模式）：先在 `L1` 按 `payload_rule` 定位内层包（支持 `*` 匹配单段目录或文件名通配），找到唯一文件直接解它；找不到再按上面的默认架构文件名规则找；若有多个匹配或规则套不上，列出候选让用户选一次并更新 `payload_rule`。

#### 9.5.2 Tauri NSIS 与无内层包的 NSIS / 便携 EXE

- `L1` 根目录下直接存在主程序 `.exe`（或 `resources\` 目录），且 `$PLUGINSDIR` 下没有 `app-*` 内层应用包 → **停止解包**，`L1` 本身就是根目录候选来源（典型 Tauri NSIS：`Pot.exe`、`resources\` 平铺在 `L1` 根）。
- Electron `portable` 的 `useZip` 变体：文件直接在 `$TEMP\<随机目录>\` 下（或 `$PLUGINSDIR\app`）→ 不强行拼死路径，扫描所有子目录构建候选树，让“首次根目录确认窗口”高亮含有效主程序 `.exe` 的目录，由用户点选。
- 若 `$TEMP` 或 `$PLUGINSDIR` 下只躺着 `MicrosoftEdgeWebview2Setup.exe`、`MicrosoftEdgeWebView2RuntimeInstaller*.exe`、`VC_redist.*.exe`、`vcredist_*.exe` 这类运行库安装包 → **绝不把它们当内层载荷继续解包**，并且它们所在的目录**不进入推荐根候选**（标记为“运行库安装器目录，非软件本体”）。

#### 9.5.3 `.msi`（经 7z）与 WiX 内层载荷

- 外层是 `.msi`（或 dark 映射回真实文件名后选定的一个 `.msi` 载荷）时，用 `7z x` 解到独立临时目录 `M`。
- 检查 `M`：
  - 若 `M` 中已经存在像样的程序目录树（有 `.exe`、`.dll` 等可执行文件，即使目录层级是 `SourceDir\PFiles\<Product>`）→ 停止解包，交目录树确认（`root_pattern` 会记住 `SourceDir\PFiles\<产品名>` 这类层级）。
  - 若 `M` 顶层主要是**一个或多个 `.cab` 文件**（7z 对部分 MSI 直接吐出 `media1.cab` 之类的 CAB 流）而没有正常 `.exe` 树 → **仅对位于 `M` 顶层的 `.cab` 文件**用 `7z x` 再解一层（多个 CAB 分别解到各自独立子目录避免同名覆盖，在目录树窗口并列展示根候选），然后停止，进入根目录确认。
- 统一停止信号与深度上限：**已经形成包含有效主程序 `.exe` 的候选目录**即停止解包；普通压缩包深度为 1，Electron 内层包 / MSI CAB 为深度 2，WiX Bundle → 内层 MSI → CAB 最多深度 3。**硬上限 `maxDepth = 3`**，绝不继续拆软件内部的压缩文件或运行库安装包。

### 9.6 解包产物安全检查（解压后、复制前强制执行）

外部解压器即使自己过滤了部分路径穿越，我们仍必须在把产物映射进安装暂存目录之前，对源目录 `src` 做一次独立的**全量文件系统遍历检查**（`filepath.WalkDir`）：

1. **路径逃逸检查**：对每个条目 `p`，计算 `rel, err := filepath.Rel(cleanRoot, p)`，必须满足 `err == nil` 且 `rel != ".."` 且不以 `".." + string(filepath.Separator)` 开头。
2. **符号链接 / 重解析点（Reparse Point）检查**：
   - 检查每个条目属性是否含 `FILE_ATTRIBUTE_REPARSE_POINT`（`0x400`，符号链接、目录联接 Junction 都属于此类；Go `FileMode()&fs.ModeSymlink != 0` 只能抓一部分，建议结合 `syscall.Win32FileAttributeData` 检查 `FileAttributes`）。
   - **首版策略：只要解包产物中检测到重解析点（链接/联接），一律拒绝自动复制安装**（报错 `E_UNSAFE_ARCHIVE` 或在根目录确认窗口红字提示原因并禁用确认按钮），防止软件更新/卸载时穿透链接删到目录外。安全提示用户“该包包含符号链接/目录联接，为安全起见不适用纯解包安装”。
3. **文件名与长度检查**：检查相对路径每一段不含 `:`（防 NTFS ADS 备用数据流写入）和控制字符，清理只读属性；最终目标完整路径长度建议 `< 240` 字符（超出警告“路径过长，部分旧组件可能无法访问”，程序内部读写使用 `\\?\` 扩展长度路径前缀 API 防自身失败）。
4. **磁盘占用检查**：统计待复制文件总字节数 `S` 与文件数 `N`，确认目标安装盘可用空间 `>= S*2 + 旧目录大小(更新时) + 256MB`（覆盖下载/暂存 + 旧目录备份双份空间）。不足则提前报 `E_DISK_SPACE` 终止，绝不在替换半途才发现空间不够。

### 9.7 程序根目录确认窗口与 `root_pattern` 规则

#### 9.7.1 何时弹出

- `app.root_rule == nil`（首次安装）→ **必须弹窗手动确认**，无自动跳过选项。
- 已存在 `root_rule`，更新时按规则映射失败（匹配 0 个目录、匹配多个目录有歧义、或映射后没有通过 `.exe` 有效性校验）→ 任务进入 `等待确认根目录`（`waiting_root`）状态并弹窗（若窗口正最小化到托盘则发桌面通知/托盘菜单提示）。

#### 9.7.2 窗口内容与数据流（对应 `ui-design.html` 与 `screenshots/03-modal-root-tree.png`）

- 顶部横幅说明当前包类型（Tauri NSIS 平铺 / Electron 内层已解 / Inno / MSI）和一句引导语。
- 左侧：**虚拟化目录树**（只展示目录节点，每行右侧小字显示该目录直接包含的条目数或 `.exe` 数；节点懒加载子目录，避免一次展开十万个文件卡死）。树的根节点是“解包输出总根”（外层或内层解包完成后的逻辑根 `C`）。
- 右侧：选中目录的**直接文件预览**（文件名、大小、识别标签：`主程序候选`（绿）/ `卸载程序`（灰）/ `动态库`（灰）/ `运行库安装器`（橙）等）+ 校验结果提示（“根目录校验通过：找到主程序 Pot.exe” 或 “未在此目录找到可用主程序 .exe”）。
- **顶层忽略清单（仅当用户选中“解包输出总根”即 `root_pattern = "."` 时显示并可编辑）**：
  - 默认预勾选建议忽略项（扫描 `C` 的顶层条目）：
    - `$PLUGINSDIR`（固定建议忽略）
    - `$TEMP`（**仅当 `$TEMP` 内不含主程序候选、只含 WebView2 等运行库安装文件时建议忽略**；若 `$TEMP` 下有主程序如 `useZip` 便携包，则默认**不勾选** `$TEMP` 并提示用户选择 `$TEMP` 下具体子目录！）
    - 顶层卸载程序文件：文件名（小写）前缀为 `unins`、`uninstall`、`uninst` 或以“卸载”开头的 `.exe`
    - 顶层 `install.log`、`$R0` 等安装器辅助文件（可列为默认建议，允许用户取消勾选）
  - 用户可以勾选/取消勾选任意顶层文件或文件夹（`top_ignores` 存相对于 `C` 的**顶层名称**字符串列表）。取消勾选的项会正常复制进安装目录——UI 在“安装后落地预览”里实时列出最终复制后的顶层清单，让用户一眼看到结果。
- **选中非总根的子目录时**（例如 Electron 内层目录里的 `bin`、Inno 的 `{app}`、MSI 的 `SourceDir\PFiles\Pot`）：
  - 隐藏（或禁用并附说明）顶层忽略清单，文案提示“已选择子目录作为程序根：该子目录内的**全部文件原样完整保留**，外层包装目录自动去除，无需顶层忽略”。
  - 映射方式：把该子目录**里面的内容**（以该目录本身作为源根，复制其内部全部子项）复制进暂存目录 `staging`。这样安装目录 `Foo` 下直接就是 `pot.exe`、`resources\`，不会多套一层 `{app}`。
- 若 `root_pattern = "."`（选总根）：
  - 映射方式：把 `C` 下除 `top_ignores` 列表精确匹配的顶层项之外的所有内容复制进 `staging`。
- 底部实时显示：`安装后落地预览 -> D:\Apps\Pot` + 落地后的顶层项列表预览 + 保存的规则预览（`root_pattern`、`payload_rule`、忽略项数）。
- 按钮：`取消安装`（终止本次任务、清理临时解包目录与下载暂存，**现有旧版本目录完全不动**）和 `确认根目录并安装`（仅当映射校验通过后可用）。

**`.exe` 有效性门槛（决定能否点确认）**：
在映射后的预览文件集（递归统计，或重点检查根目录与其第一层子目录）里，至少存在 1 个 `.exe` 满足：
- 文件名小写不匹配卸载器排除模式（前缀 `unins`、`uninstall`、`uninst` 或以“卸载”开头）；
- 文件名小写不匹配运行库/引导安装器（前缀 `microsoftedge`、`webview2`、`vc_redist`、`vcredist`、`dxsetup`、`ndp` 安装器；`setup.exe` 默认不作为首选主程序，但若目录中只有它一个可执行候选，允许在警告提示“主程序文件名为 setup.exe，请确认它不是安装器”后由用户勾选确认或指定为 `launch_file`）；
- 若用户提前在高级选项指定了 `launch_file`（相对路径），则只要该相对路径在映射结果中存在即为校验通过（用户显式指定优先于默认启发式）。

**`main_exe` 推断（写入 `state.installed_main_exe` 供“启动”按钮使用）**：
优先级：
1. `app.launch_file` 非空且在映射结果中存在 → 用它。
2. 映射后**根目录第一层**只有一个符合上述门槛的 `.exe`（排除卸载/运行库后）→ 用它。
3. 有多个候选时：若某候选文件名去扩展名后与 `app.name` 或仓库 `repo` 名规范化相等（如软件叫 `Pot`、仓库 `pot-desktop`，候选 `pot.exe` 命中）→ 选它并在确认窗口标“识别为主程序”；若存在 `<Name>.exe` 在子目录但不在第一层且名字唯一精确匹配 → 也可选它。
4. 仍无法唯一确定 → **根目录确认本身仍可通过**（只要 ≥1 个合法 `.exe`），但 `installed_main_exe` 留空，主界面“启动”按钮置灰并在悬停提示“请在编辑软件 → 高级选项中指定启动文件相对路径”。绝不随便启动一个卸载程序或安装器。

#### 9.7.3 `root_pattern` 泛化保存与更新匹配

用户选中了 `C` 下的相对目录路径 `rel`（`rel == "."` 表示总根）：
- 把 `rel` 按 `\` 拆成路径段，对每一段做**保守版本号泛化**（只泛化版本号，绝不误泛化架构号 `64`/`32` 或产品名）：
  - 整段是版本号：匹配 `^v?\d+\.\d+(\.\d+)?([.-][0-9A-Za-z]+)*$`（如 `1.2.3`、`v1.2.3`、`1.2`、`v2.0.0-rc.1`）→ 整段替换为 `*`。
  - 段尾带分隔符的版本号：匹配 `^(.*?)(?:[-_\s])v?\d+\.\d+(\.\d+)?([-._][0-9A-Za-z]+)*$` 且前缀非空（如 `pot-3.0.7`、`MyApp 1.2.0`）→ 保留分隔符与前缀，版本部分替换为 `*`，得到 `pot-*`、`MyApp *`（后缀限定字符类含 `_`，兼容 `ripgrep-16.0.0-x86_64-pc-windows-msvc` → `ripgrep-*` 这类 triple 目录名）。注意 `app-64` 只有一段数字没有 `.`，**不匹配该正则，保持 `app-64` 不变**（架构目录绝不混淆！）。
  - 其他段（如 `{app}`、`SourceDir`、`PFiles`、`Pot`、`resources`）→ **原样保留字面量**。
- 生成后的 `root_pattern` 示例：
  - 选总根 → `"."`
  - 选 `{app}` → `"{app}"`
  - 选 `pot-3.0.7\bin` → `"pot-*\\bin"`（存 JSON 转义为 `"pot-*\\bin"`）
  - 选 `SourceDir\PFiles\Pot` → `"SourceDir\\PFiles\\Pot"`（产品名不动，精确稳定）
- 更新时匹配 `root_pattern`：
  - 把 pattern 按 `\` 拆段，从 `C` 开始逐级在当前真实目录中找子目录匹配（**不用 `filepath.Match` 处理整段**，避免目录名含 `[` 被当成字符组语法；自定义 `matchSeg(patternSeg, name string) bool`：**支持段内 `*` 通配**——否则上一步 `ToRootPattern("pot-3.0.7")` 产出的 `pot-*` 会匹配不到任何目录、产生自相矛盾！`patternSeg == "*"` 时匹配任意非空段名；含 `*` 时按段内通配匹配；不含 `*` 时 `strings.EqualFold(patternSeg, name)` 字面量比较，`[`/`?` 等其他字符一律字面处理）。
  - 要求最终匹配结果**恰好 1 个目录**且通过 `.exe` 校验 → 复用成功，静默进入替换流程（任务日志记录“沿用已确认根目录规则：`<pattern>`”）。
  - 匹配到 0 个或 ≥2 个，或者匹配后 `.exe` 校验失败 → **不瞎猜、不动旧目录**，进入 `waiting_root`（`等待确认根目录`）重新让用户选。用户在窗口确认新选择后，自动用新 `rel` 更新 `root_pattern` 与 `top_ignores`（写回 `apps.json` 走 §5.3 冲突合并流程），继续本次安装。

**任务状态与并发名额联动（硬性要求）**：
- 进入 `waiting_root`（`等待确认根目录`）或 `waiting_process`（等待关闭占用进程）前，worker 必须把安装/更新并发信号量 token **归还释放**，并把任务状态改为 `waiting_user`（子状态字段区分 `wait_kind = "root" | "process"`），任务卡显示黄色进度条与 `去确认` / `去处理` 按钮。这样用户挂着确认框一下午，也不会卡住其他软件的正常安装。
- 用户在确认窗口点 `确认根目录并安装` 后，重新获取并发信号量（若需排队，任务显示 `排队中`），继续执行暂存映射与替换。确认期间临时解包目录 `T` 保留在磁盘（它不占并发名额）。
- **跨重启处理**：程序退出重启后，**不恢复跨会话的半成品解包临时目录和 `waiting_root` 任务**（重启时清理上次遗留的 `%TEMP%\ghstash-extract-*` 中由本工具 journal/临时目录标记文件确认归属的目录；`apps.json` 中的 `root_rule` 若已保存则保留，下次更新直接按规则走）。退出时若存在 `waiting_root` 任务，关窗确认弹窗明确提示“取消并退出会清理已解包但未安装的临时文件，旧版不受影响”。

---

## 10. 安装、更新、回滚与卸载事务

### 10.1 任务与并发管理模型

应用服务层维护全局任务管理器 `Manager`（运行在普通 Go goroutine 中，不依赖 UI 是否停留在某页面）：
- **全局安装/更新执行信号量**：容量为 `settings.max_parallel_installs`（1–3）。同一时间最多 N 个任务处于下载/解包/替换执行阶段。超出任务显示 `queued`（排队中）。设置修改该值后：调大立即生效；调小则已有运行中任务不中断，后续任务按新上限放行。
- **检查更新池**：独立固定 3 并发（§6.3），不占用安装信号量——用户在下载安装软件的同时仍可检查其他软件更新。
- **同一软件互斥锁（per-app mutex）**：同一 `app.id` 同一时刻只允许一个写任务（安装/更新/重装/回滚/卸载/迁移目录）执行；按钮已切换为 `取消` 时重复触发写操作在服务层二次校验直接拒绝并返回 `E_TASK_CONFLICT`。检查更新与写任务并发时，检查写回 `checks[appid]` 后若发现刚完成了新安装，立即重算一次 `check_state`（避免刚更新完还显示“有更新”）。
- **任务阶段 `stage` 枚举**：
  `queued` → `precheck` → `download`（0–100%）→ `verify` → `extract` → `resolve_root` → `stage_build`（构建干净暂存 + 带回）→ `swap`（目录交换中，不可取消）→ `verify_install` → 终态 `success` / `failed` / `canceled`。
  非运行中子状态：`waiting_user`（`wait_kind` 为 `root` 或 `process` 或 `dir_conflict`，不占并发槽）。
- **进度与事件发布区分**（详见 §11.2）：
  - 进度快照（百分比、已下载字节、速度、当前阶段文字）用 `Delivery.PostLatest`（合并高频快照，队列满不失败）。
  - 离散状态迁移与终态（`任务已创建`、`等待确认根目录`、`任务成功`、`任务失败`、`任务已取消`）**必须用 `Delivery.Post`**，绝不能走 `PostLatest` 被后续进度快照顶掉而漏掉完成通知。

### 10.2 目标目录与目录安全前置检查（`precheck` 阶段）

计算目标安装目录 `target`：
1. 若 `state.installs[id].installed_dir` 非空：
   - **默认规则**：只要 `installed_dir` 已记录且目录仍存在（或处于已备份可恢复状态），**更新永远写入 `installed_dir`**，不重新按当前 `name` 推导路径！这样用户在改名弹窗选了“保留旧文件夹”后，后续更新绝不会在新名字下另装一套。
   - 仅当用户在改名/改位置弹窗中明确选择了 `移动文件夹` 并成功完成 §10.8 迁移后，`installed_dir` 才变更为新路径。
   - 若 `installed_dir` 在磁盘上已被用户手动删除（目录不存在）：
     - 检查其父目录所在盘符是否在线可写：若盘符不存在（如移动硬盘未插），报错 `E_INSTALL_DRIVE_OFFLINE` 提示“安装位置所在磁盘不可用，请连接磁盘或在编辑中修改安装位置”，**绝不把 `E:\Apps` 不存在时误在别处拼路径乱建**。
     - 盘符在线但目录被用户删了：视为“重新安装”，目标仍取 `installed_dir`（保持路径稳定），并在 `state` 中清除“已安装版本”标记让用户知道旧版目录已不在。若 `installed_dir` 父目录也不存在，自动创建父目录。
2. 若 `installed_dir` 为空（从未安装）：`target = filepath.Join(effectiveRoot, SanitizeDirName(app.name))`，其中 `effectiveRoot = app.install_root_override`（非空）否则 `settings.default_install_root`。若目标已存在非空且未被记录管理，走下面的非空目录冲突处理。
3. 通用路径合法性检查（对 `target` 及 `filepath.Dir(target)`）：
   - 必须是绝对本地路径（盘符路径）；检查卷类型 `GetDriveType`：`DRIVE_FIXED` 直接通过；`DRIVE_REMOVABLE` 允许但提示“安装在可移动介质上，盘符变化或拔出会导致路径失效”；`DRIVE_REMOTE`（网络映射盘/UNC 路径）首版拒绝并报 `E_UNSUPPORTED_VOLUME`（网络文件锁与权限语义复杂）。
   - 拒绝安装到：盘符根目录本身（`target` 不能等于 `D:\`）、`%WINDIR%` 及其任意子目录、`%SystemRoot%` 下目录。对 `%ProgramFiles%` / `%ProgramFiles(x86)%` 下的子目录：由于普通用户通常无写权限，做真实写权限预检，不可写则提示改用 `%LOCALAPPDATA%\Programs` 或 `D:\Apps`，不弹 UAC。
   - 拒绝 `target` 与 `<AppDir>`（工具自身 exe 目录）相等、互为父子目录（防止更新/卸载条目时覆盖或删掉工具本体与 `data\`）。
   - 若 `target` 已存在且**不是本工具管理的目录**（`installed_dir` 未记录它，且该目录不是刚刚自己 `staging` 改名的结果）：
     - 空目录 → 可以直接作为安装目标（安装前无需备份空目录）。
     - **非空目录** → 弹出“非空目录冲突”对话框（对应原型预览工具条 `非空目录冲突`），列出目录路径、文件/子文件夹数量（限制遍历时间，超过 5 秒未算完显示“大量文件”即可）、前 20 个子项名称。明确警告“本工具不会直接把文件混进未知目录”。单选项（无默认勾选）：
       - `备份该目录后安装`（把现有目录先改名为 `<target>.pre-ghstash-backup-<时间戳>` 保留在同级，不删除、不进回收站；若后续安装失败且原位置已空则恢复原名；安装成功后保留该备份目录并在界面告知完整路径由用户自行处置）；
       - `返回修改安装位置`（关闭冲突窗并打开编辑软件对话框定位到安装位置字段）；
       - `取消`（放弃安装）。
       **绝不提供“直接合并覆盖未知目录”按钮。**

### 10.3 干净暂存替换完整步骤（安装 / 更新 / 重装统一流程）

记 `target` 为最终安装目录（如 `D:\Apps\Pot`），`parent = filepath.Dir(target)`，`staging = parent\.ghstash-staging-<id8>`，`backup = parent\.ghstash-backup-<id8>`，`<id8>` 为 `app.id` 去掉连字符后的前 8 位小写十六进制字符。

1. **预检（持有并发槽）**：确认磁盘空间充足、7z 等所需解包工具就绪、目录权限可写、无其他同名冲突。确认 `staging` 不存在（若存在上次异常遗留且同名 journal 已恢复完毕的目录，按 `verifyManagedTempPath` 校验后清理再新建）。
2. **下载与校验**（`download` / `verify`）：
   - 下载选中 `asset` 到 `parent\.ghstash-dl-<id8>.part`（放在目标安装盘同级，下载完原地可用且不占 `data\` 空间）。
   - 流式写入同时累计字节数；支持 `Range` 续传时若已有同名 `.part` 且记录了对应资产 ID 与 ETag/大小前缀匹配则续传（简化首版策略：**每次新任务默认重新下载**，`.part` 只在同一任务内部的网络重试（最多 2 次瞬时错误）中尝试续传；任务取消或最终失败立即删除 `.part`，不留垃圾也不拿陈旧包冒险——跨任务断点续传作为后续可选优化）。
   - 校验：`size`（GitHub API `size` 字段，若非空必须与实际下载字节数精确相等）；`digest`（GitHub Release Asset API 字段 `digest`，格式 `"sha256:<64hex>"`：非空且算法前缀为 `sha256:` 时，计算文件 SHA-256 必须与 hex 完全一致，不区分大小写；若为空字符串或未提供，记录日志“GitHub 未提供该资源 SHA-256，已按大小与 HTTPS 传输完整性校验”并在详情“校验方式”中如实展示，不谎称已校验哈希）。
   - 校验通过后 `.part` 保留为本次任务输入文件（无需改名也可直接传给 7z，文件名后缀不影响 7z 按内容/签名识别归档；为避免某些工具按扩展名误判，将 `.part` 改名为 `.ghstash-dl-<id8>.pkg`？`.pkg` 后缀部分工具也不认识，最佳做法是重命名为原始 `asset.Name` 放在同级一个专用临时下载子目录 `.ghstash-dl-<id8>\` 里！即：**`dlDir = parent\.ghstash-dl-<id8>`，包文件为 `filepath.Join(dlDir, filepath.Base(asset.Name))`**——既保留真实原始文件名和扩展名供 `7z`/`innounp` 识别，又整个包在一个独立目录里方便一次性清理。后文统一采用 `dlDir` 方案！）。
3. **解包到系统临时目录**：在 `T = %TEMP%\ghstash-extract-<taskid>` 内按 §9 解包（持有并发槽）。
4. **根目录规则匹配/确认**：得到源目录映射方式（源根 `srcRoot`、是否总根忽略模式、`top_ignores` 集合）。需要人工确认时释放并发槽并进入 `waiting_root`，确认后重新拿槽继续。
5. **构建干净暂存目录 `staging`**（在 `target` 同级新建空目录 `staging`）：
   - 遍历 `srcRoot` 的所有条目（跳过 `top_ignores` 仅限总根模式下的顶层项）：
     - 逐项检查 §9.6 的路径安全规则（无 `..`、无重解析点链接、无 `:` ADS）。
     - 复制文件和子目录到 `staging` 对应位置；复制后清除文件 `FILE_ATTRIBUTE_READONLY` 属性，避免下次带回覆盖或回滚时只读文件报错。
     - 复制过程支持 `ctx` 取消：每复制一批文件检查 `ctx.Err()`，取消时安全清理 `staging`。
6. **生成新基线快照 + 自动带回用户改动**：
   - **纯净基线生成**：在 `staging` 刚从纯净解包内容映射复制完、**还没复制任何用户带回文件之前**，立即遍历 `staging` 生成纯净基线列表 `newBaselineFiles`（内存中生成好，暂存到临时变量，等安装成功后再写入 `baselines\<id>.json`）。
   - **更新带回（仅当本次是更新且原 `target` 存在且有旧基线文件时）**：
     - 读取 `oldBaseline = data\state\baselines\<id>.json`：
       - 若文件存在且校验归属当前 `app.id`：构建 `oldMap`（key = 小写相对路径，value = `{size, mtime}`）。
       - 若基线文件不存在或损坏：在任务日志与详情记录“未找到有效安装基线，本次仅带回 `preserve_extra_paths` 指定的路径，不会自动猜测其他改动文件”，**不要退化成“把整个旧目录都带回来”**（否则旧 DLL 全回来了）。
     - 自动对比带回候选（开关 `effectiveCarry = app.carry_user_changes ?? settings.auto_carry_user_changes` 为 true 且 `oldMap` 可用时执行）：
       遍历当前实际安装目录 `currentDir = target`（若它是刚被冲突预检改名的非受管目录则跳过自动带回）：
       - 计算每个普通文件（非重解析点）相对路径 `r`（统一 `/` 分隔）及小写键 `k`、`size`、`mtime`。
       - 若 `oldMap` 中**没有** `k` → 属于**安装后新增的用户文件**，纳入候选。
       - 若 `oldMap` 中有 `k`，且（`size != old.Size` 或 `abs(mtimeUnixNano - old.MtimeUnixNano) > int64(2*time.Second)`）→ 属于**被修改过的文件**，纳入候选。
     - **候选过滤排除规则**（自动对比候选再过一遍排除过滤器）：
       - **二进制/构建产物后缀排除**（小写后缀匹配）：`.exe`, `.dll`, `.node`, `.asar`, `.pak`, `.so`, `.dylib`, `.ocx`, `.sys`, `.mui`, `.cpl`, `.scr`, `.msi`, `.msm`, `.lib`, `.exp`, `.pdb`, `.ilk`, `.map`。（**特意不排除 `.dat`、`.json`、`.yaml`、`.toml`、`.ini`、`.db`、`.sqlite`、`.cfg`** —— 这些常是用户配置或本地数据！）
       - **缓存/日志/临时目录段排除**（相对路径的任一目录段小写命中即排除）：`cache`, `code cache`, `gpucache`, `dawncache`, `shadercache`, `crashpad`, `logs`, `log`, `temp`, `tmp`, `nssdb`, `.git`。
       - **文件名模式排除**（小写匹配）：`*.log`, `*.tmp`, `*.dmp`, `*.lock`, `lockfile`, `singletonlock`, `singletonsocket`, `singletoncookie`（Chromium 单实例锁文件）、卸载前缀（`unins`、`uninstall`、`uninst` 开头的 `.exe`）。
     - **显式额外保留路径 `app.preserve_extra_paths`**（不受 `effectiveCarry` 开关影响，始终生效）：
       - 每个用户填写的相对路径或通配模式（如 `config\*.yaml`、`data`）先校验非绝对路径、清理后不包含 `..` 逃逸。
       - 若指向 `target` 下已存在的目录 → 该目录下所有文件（递归）加入带回集（跳过目录联接链接）；若指向文件 → 直接加入带回集；若是通配模式 → 在 `target` 内用受控 glob 匹配，结果逐个校验位于 `target` 内。
       - 显式 `preserve_extra_paths` **可以豁免二进制后缀排除**（例如用户明确写了一个插件 exe），但仍不越过“防路径逃逸与重解析点检查”。
     - **执行复制带回**：把最终带回集合中的每个文件从 `target\<rel>` 复制到 `staging\<rel>`（在 `staging` 中 `MkdirAll` 父目录，覆盖写入）。遇到文件被占用或读取失败：重试 2 次（间隔 500ms），仍失败则**中止本次更新并安全清理 `staging`**，报错指出具体哪个文件被锁定，旧 `target` 完全未动。记录最终带回列表到 `carriedFiles`（排序后存入 `state.installs[id].last_carried_files` 供详情展示）。
   - **更新基线的重要规则**：`baselines\<id>.json` 在步骤 11 安装成功后写入的永远是步骤 6 开头生成的**纯净包基线快照**（不包含用户带回文件的覆盖修改！）。这样下次更新时，用户的 `config.json` 依然与纯净基线不同（或与新增文件一样是基线外新增），会持续被识别带回，不会更新一次后“被遗忘”。
7. **运行中进程检查**（即将进入 `swap` 前）：
   - 调用进程快照检测（§10.5）找出所有**可执行文件完整路径位于 `target` 目录内**的进程。
   - 若有进程正在运行：**释放并发信号量**，任务置为 `waiting_user`（`wait_kind = "process"`），弹出对话框（对应原型预览按钮 `运行占用提示`）：列出进程名、PID、exe 路径。
   - 选项：
     - `重新检测并继续`（重新执行进程检查，若已全部退出则重新获取并发槽并重新检查一次用户文件带回——**注意**：如果等待期间用户又改了配置，最稳妥做法是把 `staging` 重新构建一次（重跑步骤 5–6，解包结果 `T` 还在内存/磁盘缓存着，只需几秒）再进入交换，避免带回的是旧配置！流程上直接跳回步骤 5 即可）。
     - `结束列出的进程`（**必须弹出单独的二次确认**：列出将被强制结束的具体 PID 与名称，警告“强制结束可能导致未保存数据丢失”。确认后仅对这些 PID（再次核对 PID 对应 exe 路径仍在 `target` 内，防 PID 复用杀错进程！）调 `TerminateProcess`，然后回到“重新检测并继续”）。
     - `取消本次更新`（清理 `staging`、解包临时目录 `T`、`dlDir`，旧 `target` 原样不动）。
   - **绝不默认自动杀进程**。
8. **不可取消临界区**：即将进入目录交换前，把任务 `can_cancel` 置为 `false`（UI 取消按钮变灰并提示“正在替换目录，请稍候”），用 `Delivery.Post` 同步一次状态。此窗口极短（两次目录改名，通常 < 100ms）。
9. **写事务 Journal 并执行目录交换**：严格按 §10.6 步骤执行。
10. **安装后校验**：
    - 确认 `target` 存在，且主程序（`installed_main_exe` 或 `launch_file`）在 `target` 下存在。
    - 更新快捷方式（若 `shortcut_start_menu` / `shortcut_desktop` 开启，按 §10.11 创建/刷新；若之前开过后来关掉了开关：不自动删用户已有的快捷方式？勾选框取消语义用户通常期望移除本工具建的对应快捷方式——规则：**若勾选框从 true 改为 false 且该 `.lnk` 在 `managed_shortcuts` 中，把它移入回收站并从列表移除；若未创建过则忽略**。逻辑清晰且只动自己创建的项）。
11. **落盘状态、基线与收尾清理**：
    - 原子写入新的 `baselines\<id>.json`（纯净基线快照）。
    - 原子更新 `state.json` 中 `installs[id]`：新 `installed_dir`、`installed_tag`、`installed_release_id`、资产指纹、`installed_main_exe`、`installed_at`、`last_install_result = "success"`、`last_install_error = ""`、`last_carried_files`；若开启了 `keep_backup` 且确实有旧目录备份保留，更新 `last_backup_dir` 与 `backup_tag`，否则清空 `last_backup_dir`。
    - 按 §10.6 步骤 D 清理 `prev_backup_to_purge`、按 `keep_backup` 决定是否保留 `backup`、删除 journal。
    - 清理 `dlDir`（`.ghstash-dl-<id8>`）与 `%TEMP%\ghstash-extract-<taskid>`。
    - 恢复 `can_cancel = true`，发布离散完成事件 `TaskFinished`（走 `Delivery.Post`），写历史记录与日志，刷新 UI（详情区展示本次带回的文件数与列表摘要）。

### 10.4 基线清单文件格式（`data\state\baselines\<id>.json`）

- 结构（可读性优先的对象数组，几千个文件也只有几百 KB）：

```json
{
  "schema_version": 1,
  "app_id": "6f2b9c40-1a2b-4c3d-8e4f-112233445566",
  "installed_dir": "D:\\Apps\\Pot",
  "created_at": "2026-12-29T12:00:00+08:00",
  "files": [
    {"p": "pot.exe", "s": 28400000, "m": 1730000000000000000},
    {"p": "resources/app.asar", "s": 15200000, "m": 1730000000000000000}
  ]
}
```

- `p` 统一用正斜杠 `/` 的相对路径；`s` 为字节数；`m` 为 `mtime` 的 Unix 纳秒时间戳。
- 遍历规则：仅记录**普通文件**（跳过重解析点、链接、目录占位；文件总数上限 20 万条——超出说明是巨型目录，记录警告并跳过自动基线对比，仅保留 `preserve_extra_paths` 功能）。
- 内部索引 map 的 key 用 `strings.ToLower(p)`（Windows 不区分大小写），保存时保留原始大小写。
- **原子替换与回滚保护**：回滚到上一版本时，把回滚前的当前基线文件改名/复制为 `baselines\<id>.rollback-prev.json`，如果存在上次留下的对应备份基线则恢复对应基线；更简单的稳妥实现：在生成备份目录 `backup` 的同一时刻，把当时的 `baselines\<id>.json` 也复制一份到同级临时文件或 `baselines\<id>.bak-<backupTag>.json`（只保留与当前 `backup` 对应的那一份），手动回滚时交换当前基线与备份基线文件。这样回滚后做基线对比依然是“当前程序版本对应的纯净基线”，不会出现“回滚后基线指向新版文件导致新版 DLL 被当成用户修改带回”的逻辑错误（虽然 `.dll` 在排除后缀里不会被带回，但 `.json`/`.dat` 资源文件会被误带回！所以同步交换基线很有必要，实现成本低）。

### 10.5 运行进程占用检测（Windows 实现）

不用窗口标题匹配或只查主程序名（会漏掉 Electron 多进程、`crashpad_handler.exe` 或从同一安装目录启动的其他工具进程）。正确实现（`install/process.go` + `golang.org/x/sys/windows`）：
1. `windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)` 遍历所有进程（`Process32First` / `Process32Next`）得到 PID 与进程 exe 文件名列表（跳过 PID 0、4 和本进程自身 PID）。
2. 对每个 PID：`windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)`（权限不足的系统保护进程直接跳过）。
3. `windows.QueryFullProcessImageName(proc, 0, &size, buf)` 获取可执行文件完整路径。
4. 规范化路径：去掉 `\\?\` 前缀，`filepath.Clean`，去掉末尾 `\`，转小写；若 `target` 含符号链接用 `filepath.EvalSymlinks` 把两边都解析一次。
5. 防兄弟目录前缀误判：`rootNorm = targetNorm + "\\"`；仅当 `strings.HasPrefix(exeNorm, rootNorm)` 才算占用（这样 `D:\Apps\Pot` 绝不会把 `D:\Apps\Pot-2\x.exe` 误判为内部进程）。
6. 返回列表 `[{Pid, Name, ExePath}]`，按 PID 排序去重供弹窗展示与选择性终止。终止前再次用 PID 调 `OpenProcess` + `QueryFullProcessImageName` 校验路径仍在 `target` 内，防 PID 复用误杀。

### 10.6 目录交换协议与事务 Journal（防崩溃、防断电）

#### 10.6.1 为什么必须两步改名 + Journal

Windows 的 `os.Rename`（底层 `MoveFileEx(MOVEFILE_REPLACE_EXISTING)`）**不能原子替换一个已存在的非空目录**，Windows 也没有给用户态普通调用的目录交换原子原语。因此目录切换存在毫秒级空窗期（旧目录刚改名让位、新目录还没改名上位的瞬间）。我们的保障是：
- 空窗期只有两次同卷目录改名，耗时极短；
- 每次状态推进都**先原子写 journal 到磁盘并 `Sync` 再执行改名**；
- 任何一步失败立即补偿回滚；万一进程被强杀或断电，**下次启动第一件事就是扫描 journal 自动修复磁盘**。

#### 10.6.2 Journal 文件（`data\state\tx-<id8>.json`）

```json
{
  "version": 1,
  "app_id": "uuid",
  "kind": "update",
  "target": "D:\\Apps\\Pot",
  "staging": "D:\\Apps\\.ghstash-staging-6f2b9c40",
  "backup": "D:\\Apps\\.ghstash-backup-6f2b9c40",
  "prev_backup_to_purge": "D:\\Apps\\.ghstash-oldbackup-6f2b9c40",
  "keep_backup": true,
  "had_previous_install": true,
  "step": "moving_old_done"
}
```

`step` 取值顺序：`prepared` → `old_moved` → `new_placed` → `done`（事务终结清理用）。

#### 10.6.3 交换执行顺序

前提：`staging` 已完整就绪并通过校验，`journal` 已写入 `prepared` 状态。

**情形 1：首次安装（`target` 当前不存在）**
- 直接 `os.Rename(staging, target)`。
- 成功后 `state.json` 写入安装事实 → 删除 journal。`last_backup_dir` 设为空（首次安装没有上一版本备份；若此前因非空目录冲突预检把用户原有目录改名成了 `.pre-ghstash-backup-...` 目录，保留该目录不动并在界面告知其位置）。
- 失败则报错，由于 `target` 尚未被改变，清理 `staging` 即可。

**情形 2：更新已有安装（`target` 当前存在且为受管目录）**
1. **汰换旧备份腾位（只要旧 `backup` 目录已存在就必须先腾位——含用户刚把 `keep_backup` 改为 false 但磁盘仍留有上次备份的情况）**：**Windows `MoveFileEx`/`os.Rename` 不能覆盖已存在的非空目录**，若只在 `keep_backup==true` 时才把旧 `backup` 移走，用户关闭 `keep_backup` 后紧接着更新会在步骤 A `os.Rename(target, backup)` 报 `Access is denied`（M3 集成测试实测抓出）。因此统一先把旧 `backup` 改名为 `prev_backup_to_purge`；后续 `keep_backup==false` 时步骤 D 会把新换下的 `backup` 和 `prev_backup_to_purge` 一并清除（失败补偿时 `prev_backup_to_purge` 还原回 `backup`，完全回到事务前状态）。
   - 把旧 `backup` 改名为 `prev_backup_to_purge`（`parent\.ghstash-oldbackup-<id8>`，若已存在先确认是工具旧残留并清理之）。journal 中已记录该路径。
2. **步骤 A：旧目录让位** `os.Rename(target, backup)`：
   - 若杀软/资源管理器窗口正好扫描导致占用失败：重试最多 5 次、每次间隔 300ms（`time.Sleep` 在 worker 线程，不阻塞 UI）。
   - 仍失败 → 补偿：若 `prev_backup_to_purge` 存在则把它改回 `backup`；删除 journal（回到 `prepared` 之前的安全态），清理本次 `staging` 保留或清理（报错时清理 `staging`），返回 `E_DIR_LOCKED`（提示用户关闭正在浏览该文件夹的资源管理器窗口或杀毒扫描后重试）。旧 `target` 完好未动。
   - 成功后立即原子更新 journal：`step = "old_moved"`。
3. **步骤 B：新目录切入** `os.Rename(staging, target)`：
   - **若失败**：立即执行回滚 `os.Rename(backup, target)`：
     - 若回滚成功：若 `prev_backup_to_purge` 存在则把它改回 `backup`；更新 journal 后删除 journal，清理残留 `staging`；返回原步骤 B 的错误码 `E_RENAME_FAILED`。
     - **若回滚也失败**（极端磁盘故障）：**绝对不再删除或移动任何目录**，保留 `backup` 与 journal，把 journal 标记 `rollback_failed = true` 保存，任务报严重错误弹窗：“替换中断且自动还原未成功。您的上一版本完整保存在 `<backup>`，当前位置状态已保护。请重启工具自动修复，或手动恢复。”下次启动由恢复逻辑优先处理。
   - 成功后立即原子更新 journal：`step = "new_placed"`。
4. **步骤 C：安装后验证**：检查 `target` 存在、`installed_main_exe` 存在。失败时按“步骤 B 失败后的回滚方式”反向恢复（把当前 `target` 改名到 `staging` 待清理 → `os.Rename(backup, target)` → 清理临时目录）。
5. **步骤 D：落盘 `state.json` 与新基线 → 收尾清理**：
   - 先原子写基线文件与 `state.json`（记录新版本事实和 `last_backup_dir`）。这一步成功后，即使进程立即崩溃，状态也是一致的新版本。
   - 原子更新 journal `step = "done"`。
   - 若 `keep_backup == false`：永久删除 `backup` 目录（这是本次更新换下来的纯目录备份；删除前校验路径确为 `parent` 下精确匹配的 `.ghstash-backup-<id8>`）。
   - 若 `prev_backup_to_purge` 存在：永久删除该 `prev_backup_to_purge`（它已被本次新 `backup` 汰换）。删除失败只记警告日志，下次启动清理，不影响本次更新成功结果。
   - 删除 journal 文件。

#### 10.6.4 启动时崩溃/断电恢复（`journal.go`）

工具启动初始化阶段（后台执行，完成前禁止用户点击新安装/更新，UI 可显示“正在检查上次任务状态…”短暂加载），扫描 `data\state\tx-*.json`，逐个解析并核对磁盘实况恢复：

| journal 状态与磁盘实况 | 恢复动作 |
|---|---|
| `step = prepared`（`target` 存在，`staging` 存在） | 交换尚未发生：按 `verifyManagedTempPath` 校验后删除 `staging` 和临时下载目录，若 `prev_backup_to_purge` 存在且 `backup` 不存在则把它改回 `backup`；删除 journal。 |
| `step = old_moved`，`target` **不存在**，`backup` 存在 | 崩在步骤 A 之后、步骤 B 之前的空窗期：**立即把 `backup` 改回 `target`** 恢复原版本；记录恢复日志；删除 journal（`prev_backup_to_purge` 改回 `backup` 或删除按同规则处理）。下次用户看到列表仍是旧版本完好，Toast 告知“检测到上次更新中断，已自动恢复原有版本”。 |
| `step = old_moved`，`target` 存在（说明步骤 B 已完成或重试过），`staging` 存在 | 检查 `staging` 是否为完整暂存（目录非空）：为绝对安全，**按未提交处理**：若 `target` 存在且 `backup` 存在，说明改名发生过但状态不明，最稳妥是不删 `target` 也不乱删，直接把 `target` 内容核对（比对 `installed_main_exe`）——若当前 `state.json` 仍是旧版本号，则把新出现的 `target` 移到 `staging.failed-<时间戳>` 后把 `backup` 改回 `target`，再清理 `staging`；保证恢复旧版本一致状态。 |
| `step = new_placed` 或 `step = done`（`target` 存在，`backup` 存在，`staging` 不存在） | 说明新版已就位：检查 `state.json` 的 `installed_tag` 是否等于本次任务目标 tag（journal 增加 `target_tag` 字段辅助判断）。相等则视为已成功，直接执行步骤 D 收尾（清理 `prev_backup_to_purge`、按 `keep_backup` 处理 `backup`、删 journal）；不等（崩在写 `state.json` 前）则把当前 `target` 改到 `staging` 临时位置 → `backup` 改回 `target` → 清理 `staging` → 删 journal。 |
| Journal 文件损坏 / `target` 不在 journal 记录的安全路径内 | **绝不自动执行任何删除或改名**！保留现场，界面顶部显示黄色/红色警示条列出文件与涉及路径，提示用户查看处理。 |

### 10.7 手动“回滚到上一版本”

- 可用条件：`state.installs[id].last_backup_dir` 非空、该目录在磁盘上真实存在且通过 `.ghstash-backup-<id8>` 命名与同级位置校验，并且 `keep_backup` 开启时。
- UI 入口：软件 `…` 菜单 → `回滚到上一版本`，或底部详情区 `更多操作 ▾` → `回滚到上一版本`（均不平铺）。点击弹出确认对话框（对应原型预览按钮 `手动回滚`）：
  - 显示：当前版本 `installed_tag` → 回滚至备份版本 `backup_tag`、备份目录完整路径、备份对应大小。
  - **醒目提示文案**：“仅恢复安装目录内的程序文件；存放在 `%APPDATA%`、`%LOCALAPPDATA%` 中的软件配置与登录数据不会回滚。若新版软件升级过外部配置格式，回滚后可能需要手动调整配置。”
- 执行逻辑（**复用目录交换事务骨架，且支持“再次回滚撤销”**）：
  - 要求关闭运行中的软件（复用 §10.5 进程检测与处理弹窗）。
  - 不重新下载、不解包。备份目录本身就是一份完整的旧目录：
    1. 创建回滚专用 journal（`kind = "rollback"`，`target` 为正式目录，`rollbackTmp = parent\.ghstash-rollback-<id8>`，`backup` 为 `last_backup_dir`）。
    2. 若已存在旧的 `rollbackTmp`（之前未清理的）先校验清理。
    3. `os.Rename(target, rollbackTmp)`（当前版本先挪到临时位置，**它马上将成为新的备份**，所以不放进 `backup` 以外会丢名字的位置）。
    4. `os.Rename(backup, target)`（把历史备份切入正式目录）。
       - 若失败：立即 `os.Rename(rollbackTmp, target)` 恢复当前版本，清理 journal，报失败。
    5. 成功后 `os.Rename(rollbackTmp, backup)`（把刚换下来的当前版本变成新的“上一版本备份”）！这样用户回滚错了还能再点一次“回滚到上一版本”滚回来。
    6. 同步交换基线文件：交换前把当前 `baselines\<id>.json` 复制到 `baselines\<id>.rollback-swap.json`，再把上次备份时存的 `baselines\<id>.backup.json`（在每次更新生成新备份目录时顺手复制当时的基线到该文件！）复制到 `baselines\<id>.json`；然后把 `rollback-swap.json` 改名为新的 `baselines\<id>.backup.json`（对应新的 `backup` 目录）。实现就是维护**两个成对文件**：`baselines\<id>.json`（当前正式目录基线）和 `baselines\<id>.backup.json`（备份目录对应的基线），更新时同步写这两份，回滚时交换这两份内容即可，清晰不易错。
    7. 更新 `state.json`：交换 `installed_tag` 与 `backup_tag`，更新 `installed_release_id` 为备份对应记录（journal/state 中额外存 `backup_release_id`、`backup_asset_name` 等一套备份版本指纹字段，在每次生成备份时从当时旧 `installs` 记录里拷贝保存），`last_install_result = "rollback_success"`。保留 `last_backup_dir` 路径不变（因为现在它是交换后的新备份）。删除 journal，发完成事件 Toast“已回滚到 `<backup_tag>`（仅恢复安装目录文件）”。

### 10.8 修改名称 / 覆盖位置引起目录变化（三选一弹窗）

当用户在“编辑软件”对话框修改了 `name` 或 `install_root_override`，且该条目**已安装**（`state.installed_dir` 非空且磁盘存在），并且新推导出的期望路径 `newExpected = Join(effectiveRoot, SanitizeDirName(newName))` 与实际 `installed_dir` 不同（按规范化路径小写比较）：

- 点对话框保存时弹出专门确认窗口（对应 `screenshots/05-modal-rename.png`）：
  - 展示当前路径 `installed_dir` 与新期望路径 `newExpected`。
  - 三个互斥单选项初始值全为未选中（用一个 `choice = ""` 的空字符串状态字段表示）：
    1. `移动文件夹到新路径`
    2. `保留旧文件夹（仅改显示名/设置，以后仍更新到此目录）`
    3. `取消本次路径相关修改`
  - 底部 `确认` 按钮在 `choice == ""` 时禁用（`Disabled()`），选任一项后可点。
- 各分支行为：
  - **选 1（移动文件夹）**：
    - 检查 `installed_dir` 无运行中进程；检查 `newExpected` 不存在（若已存在任何东西，报错不允许覆盖，要求改路径或先自行移走）；检查 `newExpected` 通过 §10.2 全部路径安全校验（含不与其他条目冲突）。
    - **同卷移动**（`filepath.VolumeName(target) == filepath.VolumeName(newExpected)`，忽略大小写）：走事务改名流程（含进程关闭检查、journal、`.lnk` 快捷方式目标更新）。Windows 同卷 `os.Rename` 可跨不同父目录改名移动非空文件夹（无需先建 staging 复制，直接 `os.Rename(oldDir, newDir)` 原子移动！只要目标 `newExpected` 不存在）。若需保留一份“移动前路径恢复能力”：先写 journal（记录 oldDir/newDir），改名成功后立即更新 `state.installed_dir` 和 `baselines` 的 `installed_dir` 字段，再更新自建 `.lnk` 快捷方式，最后删 journal。若改名失败（占用等）报错不保存名称修改。断电恢复时若 `oldDir` 不存在而 `newDir` 存在则核对 `state.json` 补齐记录。
    - **跨卷移动**（例如 `D:\Apps` 移到 `E:\Tools`，`os.Rename` 会失败）：
      流程：提示“跨磁盘移动需要复制文件（约 xx MB），完成后旧目录将移入回收站”。执行：在 `E:\Tools` 下创建临时目录 `.ghstash-staging-<id8>` → 把旧 `installed_dir` 完整复制过去（包含用户当前所有配置，这里不做基线过滤，因为是整体搬家） → 校验复制完整性（文件数和字节数一致） → 原子改名切入 `newExpected` → 更新 `state.installed_dir`、基线路径字段、自建 `.lnk` 目标 → **最后把旧 `installed_dir` 移入回收站**（若移回收站失败则保留旧目录并明确提示路径请用户手动删除，绝不直接永久删旧目录）。任何中间失败都保留旧目录不动并清理目标盘暂存。
  - **选 2（保留旧文件夹）**：不改动 `state.installs[id].installed_dir`，只保存 `apps.json` 中的新 `name` / `install_root_override`。详情区路径行显示实际 `installed_dir`，旁加一行小提示“目录名与当前显示名不同（已按你的选择保留旧文件夹）”。后续更新按 §10.2 规则继续写入 `installed_dir`。
  - **选 3（取消修改）**：放弃本次表单里 `name` 和 `install_root_override` 字段的改动（回退为打开表单前的原值），表单里的其他非路径字段（如关键词、快捷方式开关、备注）照常保存，并 Toast 说明“已保留原安装路径，其他设置已保存”。

### 10.9 卸载流程与 Windows 回收站封装

#### 10.9.1 交互与安全底线

- 菜单唯一入口 `卸载…` → 弹出确认窗口（`screenshots/06-modal-uninstall.png`）：
  - 显示将执行的动作与**逐项列出的完整路径及各自占用大小（或“计算中”）**：
    1. 安装目录：`installed_dir`（若磁盘存在）
    2. 同级隐藏备份：`last_backup_dir`（若存在且通过命名归属校验）以及本次已知的 `.ghstash-backup-<id8>` 同级备份
    3. 本工具创建的快捷方式：`managed_shortcuts` 列表中**确实存在**的 `.lnk` 文件
  - 明确说明：“以上内容将移入 Windows 回收站（可在回收站还原）。存放在 `%APPDATA%`、`%LOCALAPPDATA%` 等位置的软件个人配置与数据不会被删除。”
  - 默认主按钮：`移入回收站并移除条目`（危险按钮样式）。
  - 弹窗内不显眼备用按钮/链接：`仅移除条目（保留本地文件）`。点击后弹一句确认：“将仅从列表删除此条目，**保留磁盘上的安装目录、备份和快捷方式**。确定？”确认后只删 `apps.json` 条目与对应缓存、基线、journal、`state.installs[id]`，**不碰任何磁盘上的用户目录与快捷方式**。
- 主按钮执行顺序：
  1. **路径白名单硬校验（任何一条不过立即中止整个卸载，不删任何东西）**：
     - `installed_dir` 非空、是绝对路径、不为盘符根目录（如 `D:\`）、不在 `%WINDIR%` 内、不包含工具自身 `<AppDir>` 或 `data\`、且 `filepath.EvalSymlinks` 后的真实路径也不命中上述禁区。
     - 若传入的 `installed_dir` 不存在（已被用户手动删了）：跳过删目录项，仅清理存在的备份、快捷方式并移除条目。
     - 备份路径必须与 `installed_dir` 在**同一个父目录下**，且目录名精确等于 `.ghstash-backup-<id8>`（自建备份命名规则！），防止状态文件被外部篡改后传入任意目录删掉。
     - `managed_shortcuts` 中每个路径必须后缀 `.lnk`，且位于当前用户开始菜单 `Programs` 目录或桌面 Known Folder 目录的**直接下一层**（`filepath.Dir(lnk) == startMenuProgramsDir` 或 `desktopDir`，用规范化后比较），并且存在于 `managed_shortcuts` 记录中。
     - 还要求 `installed_dir` 与**其他仍保留在列表中的条目**的 `installed_dir` 不相等也不互为父子关系（防止把两个软件共用的父目录删掉波及另一个软件）。
  2. 检查 `installed_dir` 内是否有进程正在运行：有则提示“软件正在运行，请先关闭后再卸载”（提供 `重新检测` 按钮，不默认强杀）。
  3. **移入回收站（禁止对安装目录直接 `os.RemoveAll`！）**：调用 §10.9.2 的 `RecyclePaths`。
     - 若返回 `aborted == true`（用户取消了，包括回收站放不下时系统原生询问永久删除框里点了“否”）或返回 `ERROR_CANCELLED`：**整个卸载中止**，不移除 `apps.json` 条目，界面提示“已取消卸载，本地文件保持不变”。
     - 若因部分文件被锁定导致部分删除：检查每一项路径是否仍存在；**仅当所有待删目录和快捷方式都已不在磁盘上时**才继续移除条目；若仍有残留，报错 `E_UNINSTALL_PARTIAL` 列出残留路径，**保留条目**让用户重试（不假装已完全卸载）。
  4. 全部移入回收站成功后：从 `apps.json` 删除该 `id` 条目（基于最新磁盘 `apps.json` 合并删除，防外部修改冲突）、删除 `baselines\<id>.json`、`baselines\<id>.backup.json`、Release 说明缓存，更新 `state.json` 移除 `installs[id]` 与 `checks[id]`。写卸载成功历史日志（保留日志文件供回溯，日志按天数自然过期清理）。

#### 10.9.2 回收站 COM（`IFileOperation`）与“绝不静默永久删除”

Viva 没有内置回收站 API，用 `golang.org/x/sys/windows` + COM 接口手工调用（固定 vtable 方法封装，无需第三方包）。

**防静默永久删除的关键机制**：
- Windows 的 `IFileOperation` / `SHFileOperation` 若同时设置 `FOF_NOCONFIRMATION` 与 `FOF_SILENT`，当文件过大超出回收站容量时**可能跳过询问直接永久删除**——这违反我们的安全承诺。
- **正确 Flags 组合**：只设置：
  - `FOF_ALLOWUNDO`（`0x0040`，移入回收站）
  - `FOF_NOCONFIRMMKDIR`（`0x0200`，不询问新建目录）
  - `FOF_NO_CONNECTED_ELEMENTS`（`0x2000`，不连带删除关联文件）
  - **绝不设置 `FOF_NOCONFIRMATION`（`0x0010`）**，**绝不设置 `FOF_SILENT`（`0x0004`）**，也不设置 `FOF_NOERRORUI`。
- 效果：
  - 正常放进回收站时：文件夹删除到回收站默认不弹确认框，后台安静完成。
  - **文件过大放不进回收站时**：Windows 弹出它**自己的原生系统对话框**（“该项目太大，无法放入回收站。是否要永久删除它？”）。只有用户亲手点“是”才会永久删除；点“否”或关闭则操作中止，`PerformOperations` 后 `GetAnyOperationsAborted()` 返回 `TRUE` 或返回 `HRESULT_FROM_WIN32(ERROR_CANCELLED)`，我们据此中止卸载且不删条目。**用 Windows 原生确认框作为“永久删除必须明确二次同意”的终极防线**。
  - 同时保留我们自己的事前软提示：确认窗计算目录总字节数，若超过所在卷总容量的 5%，额外显示黄色提示：“体积较大，若超出回收站容量，Windows 会弹出是否永久删除的确认框，点‘否’即可取消卸载。”
- **COM 实现细节**（`win32/recycle_windows.go`）：
  - 独立 goroutine + `runtime.LockOSThread()`，首行 `windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)`：
    - 返回 `S_OK`（0）或 `S_FALSE`（1）→ 视为成功初始化，结束时配对 `windows.CoUninitialize()` 并 `UnlockOSThread`。
    - 返回 `RPC_E_CHANGED_MODE`（`0x80010106`）→ 说明新线程环境特殊，换一个新 `go func()` 再试（正常每次 `LockOSThread` 的新 goroutine 线程都是干净未初始化 COM 的，不会遇到）。
  - `CoCreateInstance` 获取 `CLSID_FileOperation` 的 `IFileOperation` 接口指针。
  - 调 `SetOperationFlags` 传入上述 Flags。
  - 对每个路径调 `SHCreateItemFromParsingName`（传 `IID_IShellItem`）拿到 `IShellItem`。
  - 调 `DeleteItem(item, nil, 0)` 加入删除队列（带 `FOF_ALLOWUNDO` 时即移入回收站）。
  - 调 `PerformOperations()` 执行，随后调 `GetAnyOperationsAborted(&aborted)` 检查用户是否中止。
  - 所有 COM 对象按创建逆序 `Release`；检查关键调用返回的 `HRESULT`（用 `hr < 0` 判断失败，即高位为 1，转换 `HRESULT_FROM_WIN32`）。
  - 非 Windows 环境提供编译 stub（返回未支持错误），保证 `go test ./internal/...` 跨平台编译通过。

### 10.10 工具自身临时目录清理的代码级护栏

安装/更新/回滚失败后自动物理删除目录（`os.RemoveAll`）的函数只有一个：`removeOwnTempDir(path string, appID string, kind tempKind)`，内部硬编码校验全部通过才执行删除，否则返回错误拒绝：
- `kind` 限定为枚举：`staging`（父目录下 `.ghstash-staging-<id8>`）、`dl`（父目录下 `.ghstash-dl-<id8>`）、`oldbackup`（父目录下 `.ghstash-oldbackup-<id8>`）、`extractTmp`（`%TEMP%` 目录下精确等于 `ghstash-extract-<taskid>`）。
- `filepath.Clean(path)` 后必须 `filepath.Dir(path)` 精确等于预期父目录（`extractTmp` 则必须精确位于 `os.TempDir()` 下），且 `filepath.Base(path)` 精确等于预期生成名（**不接受任何通配符**）。
- 删除前再次确认路径不是符号链接（`os.Lstat` 检查 `ModeSymlink`），是链接时只 `os.Remove(path)` 删链接本身，绝不 `RemoveAll` 穿透链接。

### 10.11 快捷方式（`.lnk`）创建与管理

- 路径获取（禁止手拼 `%USERPROFILE%\Desktop`）：
  - 桌面：`windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)`（已在 Viva 依赖的 `x/sys v0.50.0` 中验证存在）。自动兼容 OneDrive 重定向桌面。
  - 当前用户开始菜单：`windows.KnownFolderPath(windows.FOLDERID_Programs, windows.KF_FLAG_DEFAULT)`（位于当前用户 `AppData\Roaming\...\Programs`，**不需要管理员权限**）。
- 快捷方式文件名：`<SanitizeDirName(app.name)>.lnk`（例如 `Pot.lnk`）。
- 目标与属性（COM `IShellLinkW` + `IPersistFile`）：
  - `SetPath(targetExeAbsPath)`（安装目录内确认的主程序绝对路径）。
  - `SetWorkingDirectory(filepath.Dir(targetExeAbsPath))`（工作目录设为程序所在目录，满足绿色软件相对路径依赖）。
  - `SetIconLocation(targetExeAbsPath, 0)`。
  - `SetDescription("ghstash managed: " + app.repo)`。
  - `IPersistFile::Save(lnkPath, true)` 写盘。
- **同名冲突保护（不覆盖别人的东西）**：
  - 准备创建时若 `lnkPath` 已存在且**不在**该条目 `managed_shortcuts` 列表中：不覆盖，在任务详情与结果摘要提示“未创建快捷方式：同名快捷方式已存在（路径 …），为避免覆盖你的现有入口已跳过”。下次重试若仍存在仍跳过并说明。
- **更新与开关变化**：
  - 版本更新但最终 `installed_dir` 不变且 `installed_main_exe` 不变 → `.lnk` 依然有效，无需重写。
  - 若 `installed_main_exe` 因版本更新变化（例如主程序改名了）：对 `managed_shortcuts` 中仍存在的项重新 `SetPath`/`SetWorkingDirectory` 保存更新。
  - 用户取消勾选某个快捷方式开关：若对应 `.lnk` 在 `managed_shortcuts` 中，把它移入回收站并从 `managed_shortcuts` 移除；若不在列表中则不碰。
- **搬家跟随**：改名弹窗选“移动文件夹”成功后，遍历 `managed_shortcuts` 更新 `SetPath` 与 `SetWorkingDirectory`。
- **记录归属**：只有本工具成功创建或成功接管更新过的 `.lnk` 路径写入 `managed_shortcuts`，卸载时只删列表内的项。

### 10.12 启动软件与打开安装目录（绕开 Viva `app.OpenPath` 限制）

Viva 的 `app.OpenPath(path)` **会拒绝目录**（只接受常规文件），且在 Windows 上**专门拒绝 `.exe`、`.lnk`、`.bat`、`.msi` 等可执行扩展名**（返回 `ErrExecutablePath`）。因此以下功能用受控封装实现（`win32/launch_windows.go`）：

1. **打开安装目录（`OpenInstallDir`）**：
   - 校验 `dir` 存在且为目录。
   - 使用 `exec.Command("explorer.exe", dir)`（不经 shell，`dir` 作为独立参数）。先 `filepath.Abs(dir)` 保证是盘符开头的绝对路径（避免以 `/` 开头的字符串被 `explorer.exe` 当作命令行开关如 `/e`）。
2. **启动软件（`LaunchApp`）**：
   - 解析相对路径 `mainExeRel`（优先 `app.launch_file`，其次 `state.installed_main_exe`）：必须非空；拼成绝对路径后校验 `filepath.Rel(absInstallDir, absTargetExe)` 不以 `..` 开头（防 `../` 逃逸），扩展名为 `.exe` 且文件存在。
   - `exec.Command(absTargetExe)`，`proc.Dir = filepath.Dir(absTargetExe)`（工作目录设为程序所在目录），`proc.Env = os.Environ()`。
   - **可选便携环境变量注入**：增加 `apps.json` 高级字段 `inject_portable_env`（bool，默认 `false`）。开启时追加环境变量 `PORTABLE_EXECUTABLE_DIR=<installed_dir>`（仿照 Electron 便携外壳语义）。默认关闭原因：保持与普通桌面软件一致的配置存放习惯（放 `%APPDATA%`），避免把数据写进安装目录后引起目录膨胀；界面开启时提示“开启后软件可能把便携配置写入安装目录，本工具更新时会通过基线对比保留它们”。
   - `proc.Start()` 成功后，起一个独立 goroutine 执行 `proc.Wait()` 回收进程句柄（或直接 `proc.Process.Release()` 释放 Go 侧句柄让 OS 在软件退出时回收；用 goroutine `Wait` 更干净且不持有资源）。**绝不加入解包用的 `KILL_ON_JOB_CLOSE` Job**，保证用户关闭本工具后软件照常运行。
   - 启动失败：写入详情错误提示。若识别为 Tauri 应用且错误提示缺少 `WebView2Loader.dll` 之外的运行时问题，给出微软官方 WebView2 下载链接 `https://developer.microsoft.com/microsoft-edge/webview2/`（通过 `app.OpenURL` 打开，`app.OpenURL` 源码限制只允许 `http/https/mailto`，安全）。

---

## 11. UI 架构与 Viva `v0.7.1` 实现规范

本章与 `ui-design.html` 及 `screenshots/` 一一对应。写代码时遇到 Viva API 细节疑问，**一律以本地模块缓存 `github.com/vivaui/viva@v0.7.1` 源码和 `go doc` 为准**，不要直接复制官网跟随 `main` 分支的示例或旧博客代码（例如带 `ui.C` 参数的旧示例在 v0.7.1 编译不过）。

### 11.1 页面与对话框清单（对照原型）

整体窗口结构：入口用 **`app.RunApplication` + `desktop.OpenWindow(a, cfg, ui.PageConfig{View: m.page, Theme: &m.theme})`**（包 `"github.com/vivaui/viva/app"` 与 `"github.com/vivaui/viva/ui/desktop"`，Stage 0 真机实测通过；`desktop.OpenWindow` 内部即 `ui.NewPage` + `a.OpenWindow(Configure(...))`，配置 `cfg.MinWidth = 920`、`cfg.MinHeight = 650`）。选 `RunApplication` 而非单窗口 `desktop.Run` 的原因：托盘 `a.AddStatusItem` 需要 `*app.Application`、托盘最小化/恢复需要 `*app.Window` 句柄（`Window.Hide()`/`Show()`/`RequestAttention()`），`desktop.Run` 走 `RunCanvas` 拿不到这两个句柄；单主窗口模型下关最后一个未隐藏窗口会自动结束 `RunApplication`。默认窗口标题 `GhStash`，初始尺寸约 `1120×720`（最小尺寸 920×650），关闭/最小化行为见 §11.7。默认深色或跟随 Viva 系统主题（提供浅/深色切换偏好存 `state.json`；`Theme` 传 `&m.theme` 指针，切主题时整体替换 `m.theme` 值即自动重绘，Stage 0 已验证）。

**视觉与文案基调（原型与参考截图已按此基线定稿）**：
- **桌面窗口感，不做网页后台模板**：窗口内容铺满整个客户区（不做居中带大圆角和外阴影的“网页卡片壳”）。采用中性石墨（深色）/ 暖纸灰（浅色）表面 + 单一克制的青绿色（teal）主色 + Windows 系统红危险色；**不使用蓝紫冷灰底、电光蓝主色、彩色渐变、毛玻璃模糊或发光外阴影**。
- **基础色板**（Viva 代码侧按语义映射到下列 token；文字态 accent 用于文字/图标，solid 用于实心主按钮）：

  | Token | 深色 | 浅色 | 用途 |
  |---|---|---|---|
  | `window_bg` | `#1a1b1e` | `#f5f5f2` | 窗口主背景 |
  | `surface` | `#202125` | `#ffffff` | 卡片、顶栏、对话框背景 |
  | `surface_2` | `#28292e` | `#f3f3f0` | 表头（高 34px）、普通按钮底、次级填充 |
  | `input_bg` | `#17181b` | `#ffffff` | 输入框、目录树/文件预览底 |
  | `border` / `border_strong` | `#35373d` / `#4c4f57` | `#dcdcd5` / `#b9bcb4` | 1px 常规/强调边框 |
  | `text` / `text_2` / `muted` | `#e8e8ea` / `#c4c6cb` / `#9699a1` | `#1d1e20` / `#3e4046` / `#666971` | 主文字 / 次文字 / 弱化文字 |
  | `accent`（文字态） | `#62b6ab` | `#1d6d64` | 选中指示、链接、当前阶段文字 |
  | `accent_solid` / `accent_hover` | `#2a766f` / `#23625c` | `#246f67` / `#1b5b54` | 主按钮底（白字）/ 悬停 |
  | `selected_bg` | `rgba(98,182,171,0.10)` | `rgba(29,109,100,0.08)` | 选中行/树节点低饱和底色（文字仍用 `text`） |
  | `success` / `warning` | `#72c493` / `#e2b35e` | `#1d7541` / `#8a5708` | 状态徽标文字与指示条 |
  | `danger_text` / `danger_solid` / `danger_hover` | `#f08580` / `#c42b1c` / `#a82418` | `#c42b1c` / `#c42b1c` / `#a82418` | 危险文字 / 危险实心按钮（白字，不用浅粉底白字） |
  | `log_bg` / `log_text` | `#141518` / `#d0d3d8` | `#f4f4f1` / `#26282c` | 日志 textview 底色与文字（跟随主题） |

- **形状与状态表达**：圆角统一收敛——按钮/输入框/卡片 `4px`、徽标与小标签 `3px`、对话框 `6px`；`999px` 胶囊只保留给顶栏“网络状态”按钮。状态徽标用细边框 + 浅底 + 文字颜色双编码（不带圆点、不铺大色块）；全局与行内提示条用中性 `surface` 底 + 左侧 `3px` 语义色条（`warning` 琥珀 / `danger_solid` 红 / `accent` 青绿），正文保持 `text`/`text_2` 高对比色。键盘焦点用 `1px` 实色边框 + `1px` outline（无发光光圈）。
- **选中态零位移**：网格采用紧凑卡片（高固定 `102px`、目标宽 `122px`、间距 `8px`、单卡面积约 `1.25 万 px²` 约为旧卡片 `260×206` 的 1/4，列数随可用宽度自适应且不设 5 列上限，宽屏可放 8+ 列；选中只改边框颜色与 `selected_bg` 底色，**禁止边框宽度变化**）；列表行与目录树选中态用 `2px` 左侧青绿指示条 + `selected_bg` 底色。四张摘要卡是紧凑横向筛选条（标签在左、等宽数值在右，最小高 `44px`），**不做 23px+ 大数字 KPI 仪表盘**。设置页底部保存栏固定在视口底部，用通栏 1px 顶分隔线（非浮动卡片）。
- **图标规范**：使用统一 `1.5px` 线宽的几何线性图标（应用图标用归档箱图形，目录树用文件夹轮廓 + 展开/折叠箭头，叶子节点留等宽空白占位；手动锁定名称用小锁图标；列表行与卡片操作用主色实心/线性图标按钮表示，关闭用小叉图标）。**禁止用 `▣`、`▸`、`·`、`*` 等字符冒充文件夹、展开箭头或锁定标记**；`…` 更多菜单按钮使用三点线性图标（`iconMore`），可访问名称保持 `更多操作 <软件名>`。
- **单行输入框不用 `.Mono()`**：viva v0.7.1 的 `TextField.Mono()` 自绘等宽字形但鼠标命中测试按 Segoe UI 比例字体算宽，点击光标位置会越往右越偏；因此所有 `ui.TextField` 均使用默认比例字体，`ui.Text` 静态标签的等宽展示不受影响。
- **文案规范（去 AI 腔与工程腔）**：面向用户的界面说明要平静、具体、简短，不使用“绝不 / 永远不会 / 按你的规则”等口号式或拟人表态措辞；界面正文不出现 `app.OpenURL`、`explorer.exe`、`installed_dir`、`main_view_mode` 等 API 名或内部字段名，也不向用户解释“按钮为什么禁用”（用 tooltip 说明原因即可）。**例外保留**：错误码与阶段码（§12）、日志正文、根目录确认页底部的规则预览字段名（`root_pattern` / `payload_rule` / 忽略项数，§9.7.2）。原型专属说明（默认网格仅供预览、演示结果切换、模拟回收站容量不足等）一律放在顶部原型预览工具条或虚线低强调 `.proto-inline` 框内，正式版不渲染。

**顶栏（始终可见）**：
- 左侧：应用图标 + `GhStash` 标题 + 三页签切换（`ui.Tabs` 或分段控件：`软件列表`、`任务与日志`（右侧徽标显示活动任务数）、`设置`）。
- 右侧：**网络状态胶囊按钮**（文本如 `跟随系统代理 · GitHub 正常 · 额度 58/60`，异常时显示 `自定义代理不可用` 或 `API 限额已满 · HH:mm 重置`）。点击切换到“设置”页并滚动定位到“网络与 GitHub”卡片。右侧再放 `主题切换` 轻按钮（可放在设置里，原型顶栏为便于预览放在了右上，正式版放设置页顶部或顶栏图标按钮均可）。

**全局横幅区（条件显示，位于顶栏下方）**：
按优先级最多同时显示 2 条，其余折叠计数：
1. `data\` 写权限异常（阻断级红色横幅）。
2. `config.toml` / `apps.json` 外部修改后解析失败（红色/黄色横幅：显示文件名、行号与错误摘要 + `打开文件位置` / `忽略本次外部修改` 按钮；提示当前仍用内存有效配置运行）。
3. 核心解包工具 `7z` 缺失或不支持 `Nsis`（黄色/红色横幅：提供 `前往设置指定 7z` 按钮）。
4. 启动崩溃恢复提示（信息级横幅：如“上次更新中断，已自动恢复 Pot 原版本” + `查看日志`）。
5. GitHub API 限额耗尽（信息/黄色横幅：显示重置时间 + `去配置 Token` 按钮；仅在有检查任务遇到限额时出现，不常驻骚扰）。

**页面 1：软件列表页（`screenshots/01-grid-dark.png`、`02-list-dark.png`）**

| 区域 | 组件与内容 |
|---|---|
| 工具栏 | 搜索输入框（占位提示“搜索名称或 owner/repo…（Ctrl+F）”，快捷键 `Ctrl+F` 聚焦搜索框）；状态筛选下拉（`全部` / `有更新` / `未安装` / `需处理与异常` / `已是最新`）；**视图切换分段按钮 `［列表｜网格］`**（用 `ui.Choice` 实现，不要纯图标）；右侧 `更新全部可更新`（仅有 ≥1 个有更新且可自动更新项时启用）、`检查全部更新`（执行中变 `正在检查 x/y` 并可点击取消）、主按钮 `+ 添加软件`。 |
| 视图切换提示 | 不需要原型里那条“原型默认停在网格…”提示文字（那是原型说明，正式版删掉）。 |
| 四宫格摘要卡 | `软件总数`、`可更新`、`未安装`、`需处理 / 异常` 四个可点击卡片（点击切换对应状态筛选，当前筛选中的卡片高亮边框）。计数规则与筛选规则一致：`需处理/异常` = `需选资源规则` + `检查失败` + `等待确认根目录` + `需处理运行占用`。 |
| 列表视图主体 | **表头行 + `ui.List` 虚拟化富行列表**（不用 `ui.Table`：因其 `TableSource.Cell` 只返回 `string`，无法内嵌按钮、进度条、菜单）。5 列：① `软件`（名称，手动改名的带小锁图标表示已锁定名称 + 灰色 `owner/repo` 副标题）；② `当前 → 最新`（等宽字体，未安装显示 `— → <latest>`，未查到版本显示 `—` 或 `?`）；③ `状态`（Badge 文字+颜色双编码；下载中/安装中下方带细进度条或不定进度条）；④ `安装目录`（等宽、单行省略、悬停 tooltip 显示完整路径，未安装时显示计划安装路径并淡色标注）；⑤ `操作`（宽 `218px`，**平铺最多 6 个常用操作的 26×26 纯图标按钮 + 末尾 `…` 完整菜单**；每个图标悬浮显示名称与说明、禁用原因也在 tooltip 说明；主操作实心主色高亮，危险取消红色图标，其余为线性图标；重装、回滚、卸载等收进 `…` 与右键菜单，规则见下表）。 |
| 网格视图主体 | 紧凑卡片虚拟化网格（`ui.List` 每行 N 卡，目标列宽 `122px`、卡高 `102px`、间距 `8px`，面积约为旧卡片 1/4）。每卡结构等高：上半部为可点击选中区（左侧状态色圆点 + 粗体名称省略 → 紧凑版本号 `1.2.0→1.2.3` → 简短状态文案着色，悬浮显示完整仓库/版本/状态/安装目录，右键弹出完整菜单）；底部操作行（左侧主操作 + 去重后的启动/目录快捷图标最多 3 个，右侧 `…` 完整菜单按钮）。 |
| 底部上下文详情区 | 显示当前选中软件的信息。**列表视图默认展开**；**网格视图默认收起为一行紧凑摘要**（已选软件名、状态 Badge、候选资源名/错误摘要 + 右侧 `展开完整详情` 按钮）。展开后信息区显示：实际安装目录（保留旧文件夹导致目录名与显示名不一致时附小提示）、校验方式（如 `SHA-256 已校验` / `仅大小校验`）、推断主程序 `xxx.exe`、匹配资源与大小、上级位置覆盖说明、最近带回的用户文件（`carried_files`）、本次错误详情与建议。**操作按钮同样按常用程度分层，不再一排平铺**：只平铺 `启动`、`打开目录` 两个高频按钮 + 右侧 `更多操作 ▾` 下拉按钮；`Release 说明`（弹 `modal_release` 用 `ui/markdown` 渲染缓存的 `body`）、`检查更新`、`编辑…`、`打开 GitHub 仓库`、`复制路径`、`重新安装当前版本`、`回滚到上一版本` 收进 `更多操作` 菜单。`启动` 在 `installed_main_exe` 为空或软件未安装时禁用并 tooltip 说明原因，`打开目录` 未安装时禁用。 |

**列表行/卡片的上下文主按钮与菜单常用程度分层**：

平铺给当前状态最常用的操作（列表行按 `appQuickActions` 顺序去重后取前 6 个用图标展示并配 tooltip，末尾保留 `…` 完整菜单）；低频维护与破坏性操作收进 `…` / `更多操作` / 右键菜单。下表中全角 `｜` 表示菜单分隔线（`menu-sep`），即菜单内的分组边界（「列表平铺图标」列依次对应各状态的图标组合，第 1 个为主操作实心高亮）：

| 条目状态 `status` | 列表平铺图标（依次最多 6 个 + `…`） | `…` 菜单项（按常用程度自上而下分组，`｜` 为分隔线） |
|---|---|---|
| 未安装 `not_installed` | 安装、检查更新、编辑、GitHub、打开目录（按状态可用项排列） | `安装`、`检查更新`、`编辑…`、`打开 GitHub 仓库` ｜ `移除条目`（定稿：未安装用此文案直接移除，没有本地文件可清，提供带“撤销”的 Toast，不弹卸载框） |
| 有更新 `update_available` | 更新、启动、打开目录、检查更新、编辑、Release 说明 | `更新`、`启动`、`打开安装目录` ｜ `检查更新`、`编辑…`、`查看 Release 说明`、`打开 GitHub 仓库` ｜ `重新安装当前版本`、`回滚到上一版本`（有可用备份才启用）、`卸载…` |
| 已是最新 `up_to_date` | 启动、打开目录、检查更新、编辑、Release 说明、GitHub（启动/开目录未安装或缺主程序时禁用并 tooltip 说明） | `启动`、`打开安装目录`、`检查更新` ｜ `编辑…`、`查看 Release 说明`、`打开 GitHub 仓库` ｜ `重新安装当前版本`（低频重装收进菜单）、`回滚到上一版本`（按备份可用性）、`卸载…` |
| 下载中 / 安装中 `running` | `取消`（`swap` 临界区时禁用并 tooltip 说明） | `取消`、`查看任务日志` ｜ `编辑…`（禁用至任务结束并 tooltip 说明）、`打开 GitHub 仓库` |
| 排队中 `queued` | `取消排队` | `取消排队`、`查看任务日志` |
| 等待确认根目录 `waiting_root` | `去确认`（打开根目录确认窗口） | `去确认根目录` ｜ `打开 GitHub 仓库`、`取消任务`（终止类动作放在分隔线下，防误点） |
| 等待关闭运行程序 `waiting_process` | `去处理`（打开运行占用对话框） | `去处理运行占用` ｜ `取消任务` |
| 需选资源规则 `need_rule` | `去设置`（打开编辑软件对话框并展开高级选项定位关键词/包优先级） | `去设置`、`测试匹配`、`查看候选资源详情` ｜ `检查更新`、`编辑…`、`打开 GitHub 仓库` ｜ `卸载…` |
| 检查失败 `check_failed` | `重试`（重新检查更新；若错误是 404 私有仓库等不可重试错误，主按钮改为 `查看原因` 打开详情） | `重试检查`、`前往网络设置`、`查看详情` ｜ `编辑…`、`打开 GitHub 仓库` ｜ `卸载…` |

- **分组规律**：首组 = 当前状态主行动与日常高频（启动/开目录/检查）；中组 = 中频配置与查看（编辑、Release 说明、仓库外链、测试匹配）；末组 = 低频维护与破坏性操作（重装、回滚、卸载、移除条目）。把终止/取消类动作与主推进动作之间加分隔线（如 `waiting_root`），避免上下相邻误点。
- **`更多操作` 菜单顺序（底部详情区）**：`Release 说明`、`检查更新`、`编辑…`、`打开 GitHub 仓库` ｜ `复制路径`、`重新安装当前版本`（未安装禁用）、`回滚到上一版本`（无备份禁用）。
- **右键菜单与键盘**：行右键菜单（`ui.ContextMenu`）与 `…` 按钮调用**同一个菜单项构建函数**（原型 HTML 已支持行右键弹出同一菜单），因此菜单中保留首项上下文主行动供右键直接调用。弹出菜单用原生可聚焦按钮/`menuitem` 实现，点击外部、`Esc`、切换页签或选中任一菜单项后关闭；再次点击同一个触发按钮（`…` 或 `更多操作`）切换收起。

**主按钮点击事件隔离**：点击 `…`、主按钮、`详情`、`去设置` 等内部按钮时，调用对应动作，**阻止或不再触发卡片选中切换造成的副作用**（Viva 里按钮自身消费点击；卡片行用 `ui.List` 的 `OnSelect` 处理选中，按钮回调只执行动作，二者互不串扰）。**双击列表行/网格卡片绝不触发安装或更新**（双击可以展开/聚焦底部详情或打开 Release 说明，首版统一不做双击特殊动作最安全）。键盘 `↑`/`↓`（网格视图下 `←`/`→` 由焦点移动自然支持）移动选中项并更新详情区，`Enter` 在列表行聚焦时打开详情/不直接装软件，`Ctrl+F` 聚焦搜索，`Esc` 关闭弹出菜单。

**搜索与筛选空态**：
- 未添加任何软件（`len(apps)==0`）：显示引导空状态插画/图标 + “还没有软件条目。粘贴一个公开 GitHub 仓库地址即可添加。” + 主按钮 `+ 添加软件` + 次按钮 `打开 apps.json 目录`。
- 有软件但搜索/筛选后无匹配：显示“没有符合当前筛选条件的软件” + `清除筛选` 按钮（一键清空搜索词并设为全部状态）。若当前选中项不在筛选结果中，自动选筛选后第一项（或取消选中并收起详情）。

**页面 2：任务与日志（`screenshots/07-tasks-logs.png`）**
- 上半部分 `正在执行与等待处理 · N 项`：每个活动/等待任务一张卡片：
  - 标题：`<软件名> · 更新 1.2.0 → 1.2.1` + 状态徽章（`执行中` / `排队中` / `等待确认根目录` / `等待关闭程序`）。
  - 阶段步骤条：`下载 → 校验 → 解包 → 确认/替换`（已完成的打勾变绿，当前阶段高亮）。
  - 进度条：有百分比显示真实百分比 + 下载速度 + 已下载/总大小（如 `18.2 / 24.0 MB · 3.1 MB/s`）；不定总量阶段（解压/替换）显示不定进度条，**不伪造百分比**。处于 `等待确认根目录` 的任务显示整条黄色静态进度条与提示“已下载并安全解包到临时目录，等待你确认程序根目录（当前不占并发名额）”。
  - 右侧操作按钮按状态显示：`去确认根目录`（主按钮）/`去处理运行占用` / `取消任务`（`swap` 阶段禁用）。
  - 次行实时消息（如“正在下载 · 62% · 3.1 MB/s（官方链接，经代理）”或外部解包器当前阶段）。
- 下半部分 `最近记录`：筛选下拉（`全部记录` / `仅失败与取消` / `仅安装更新`），表格列 `时间`、`软件与动作`、`结果`（Badge：绿 `成功：更新至 ...` / 红 `失败：...` / 灰 `已取消：...`）、`耗时`、`操作`（`查看日志`、`重试`）。
- **历史记录写入规则**：安装、更新、重装、回滚、卸载、迁移目录无论成败均写一条历史；**“检查更新成功”不写历史**（只更新软件列表的“最后检查时间”，避免每次自动检查刷屏）；检查失败写历史（去重：同一错误连续失败不无限刷，或仅手动触发的检查失败写历史，自动检查失败只在列表显示状态徽章与详情原因，保持历史页干净）。历史记录持久化最近 200 条在 `state.json` 的 `history` 数组里。
- 底部 `日志与错误详情` 面板：选中一条记录后展示错误码、阶段（如 `E_PROXY_TIMEOUT · 阶段 check_release`）、用户可读的原始错误（已脱敏）、处理建议（如“检查代理客户端是否在运行；设置中点击「测试连接」”），下方用 `ui/textview`（只读、支持选择复制）展示该任务日志尾部若干 KB，按钮：`复制诊断信息（已脱敏）`（调 Viva 剪贴板接口复制一段包含版本、系统架构、代理模式、工具检测结果、错误码、脱敏日志尾部的文本，方便用户反馈）和 `打开日志目录`。

**页面 3：设置（`screenshots/08-settings.png`）**
四张纵向卡片（放在 `ui.Scroll` 中）：
1. **安装与更新**：默认安装位置（文本框 + `浏览…` 调 `app.OpenDirectory`）；同时执行安装/更新任务数（下拉 `1 / 2 / 3`）；默认包类型优先级（下拉三选一）；`默认包含预览版`、`启动时自动检查（只检查不下载）`、`干净替换时自动带回「安装后新增/修改」的非程序用户文件`、`更新成功后保留最近 1 份上一版目录备份` 四个 `ui.Switch` / `ui.Checkbox`（说明文字照抄原型，清晰解释 `%APPDATA%` 不受影响与隐藏备份位置）。顶部提示：修改默认位置不影响已安装软件继续更新原目录；改名导致路径变化会当场询问。
2. **网络与 GitHub**：代理模式下拉（`跟随系统（支持 WinHTTP 静态代理 / PAC / WPAD）` / `直连（不使用代理）` / `自定义`）；当且仅当选中 `自定义` 时显示 `代理地址` 输入框（占位 `http://127.0.0.1:7890` 或 `socks5://127.0.0.1:7890`，有账号密码时可先在输入框粘贴含密码地址，保存时密码自动转存凭据管理器并从框中清除）+ 可选 `代理密码` Secure 输入框（若用户名固定密码分离填更清晰：首版提供一个 `代理密码（可选）` Secure 框 + 地址栏只填 `http://user@host:port` 或 `http://host:port`，保存时组装凭据，界面更简单明确——定稿按“地址框 + 独立可选密码框，保存后密码框清空”实现）；`GitHub Token` Secure 密码框（已设置显示占位“已设置（不回显明文），输入新值则替换”，旁边 `清除` 按钮二次确认后删除凭据）。按钮：`测试连接`（点击后按钮变禁用并转圈，下方内联显示三项结果列表：代理链路 ✓/✗、GitHub API 与配额 ✓/✗、附件 CDN TLS ✓/✗，每项附耗时与原因）。保存设置时若 `proxy_url` 或密码变更先更新凭据存储再写 `config.toml`（凭据写失败则不写配置并报错回滚内存状态）。
3. **解包工具**：顶部说明只使用 `7z`、`innounp`、`dark` 三个外部工具、绝不运行安装程序；右上角 `重新检测` 按钮（后台跑 PATH/注册表/shim/能力检测，转圈数秒）。表格展示三工具（同 §8.3 字段），每行 `浏览…` 调 `app.OpenFiles` 限定选 `.exe`（Viva `app.OpenFiles` 源码支持 filters 参数时设置 exe 过滤器），`清除` 恢复自动检测。`7z` 若缺少 `7z.dll` 或不支持 `Nsis` 显示黄色警告原因。
4. **存储与日志**：显示当前 `data\` 完整路径（只读文本 + `复制路径`），按钮：`打开配置目录`（用 §10.12 的 `explorer.exe` 封装打开 `data\`）、`用记事本打开 config.toml`（`exec.Command("notepad.exe", configPath)`，清晰直接）、`用记事本打开 apps.json`、显示各文件大小；日志保留天数输入框（默认 30）；`清理下载与检查缓存` 按钮（显示当前缓存占用大小，点击二次确认后清理 `data\state\release-notes\`、Release 列表缓存、残留已确认安全的 `.part` 临时文件——**绝不清理 `installed_dir`、`backup` 目录或基线文件**）。

**底部固定保存栏**：设置页底部固定 `保存设置`（有未保存改动时高亮/加小圆点提示“有未保存更改”）与 `放弃更改` 按钮。切换离开设置页时若有未保存修改，弹确认框询问“保存更改 / 放弃更改 / 继续编辑”。保存成功后立即重载代理 Transport、并发信号量、解包器路径覆盖，并 Toast“设置已保存到 config.toml（注释已保留）”。

### 11.2 线程模型与 `Delivery` 通信规范（按 v0.7.1 源码核实签名）

Viva 的核心铁律（违反会直接 panic 或数据竞争）：
1. **模型状态只在窗口线程读写**：所有页面绑定的 `model` 字段、`ui.Field`、表单状态、`open` 对话框指针状态都只能在窗口线程修改。
2. **worker goroutine 绝不直接碰 UI 值**：启动后台任务前，在窗口线程点击事件回调里**先把输入框当前文本读出来**存成普通 `string`（Viva 规范提醒：`TextField` 的取值器会初始化内部编辑器缓存，不能在 worker 里调），连同 `settings` 快照、`appEntry` 深拷贝值一起传给 worker。
3. **`Delivery` 的真实 API（源码 `app/delivery.go` 签名已核实）**：
   - 创建与绑定：在窗口线程外创建 `del := &app.Delivery{}`，放进主窗口的 `app.Config{Title: ..., Delivery: del, Invalidator: inv, ...}` 传给 `desktop.OpenWindow(a, cfg, ...)`（或 `desktop.Run`）。窗口打开时自动绑定到**该窗口的 `Invalidator`**（`delivery.go` `attachDelivery` 源码核实：投递后触发窗口 `wakeHandler` 排空队列并**自动重绘窗口**，所以 `del.Post` 闭包里只改普通 model 字段也会重绘）；一个 `Delivery` 只能绑定一个窗口，重复绑定另一个窗口会 panic。**注意区分**：`a.Delivery()`（`Application.Delivery()`）投递到应用事件循环但**不主动触发窗口重绘**，界面模型更新一律用窗口 `Config.Delivery`；窗口被 `Hide()` 隐藏期间 `del.Post` 闭包**仍会在窗口线程执行**（可见性门只跳过绘制），恢复 `Show()` 后绘制最新状态。
   - 离散事件：`del.Post(update func()) bool` —— 投递闭包到窗口线程执行，返回 `true` 表示已接受；**窗口已关闭、尚未绑定或队列已满（`PostLimit = 10000`）、投递 `nil` 时返回 `false`**（源码 `delivery.go:147` 已核实，比原文多一种队列满情况）。用于：任务创建、阶段切换、进入 `等待确认根目录`、成功、失败、取消、检查结果完成。
   - 高频进度快照：`slot := del.NewLatest()` 先注册一个有界槽位（**每个并发任务持有自己的一个 `slot`**，存于任务模型结构里，不随进度重建）；worker 推送进度时调 `del.PostLatest(slot, update func())`（**返回值为 void，不报错、不阻塞**；若该槽位在队列中已有未执行闭包，新快照替换旧闭包，队列里永远最多只有它的一份快照）。任务彻底结束时调用 `slot.Release()` 释放槽位。**源码核实更正**：`Release` 会**直接丢弃**该槽位仍在队列中未执行的快照闭包（不是“保留最后一次”）——所以终态/结果必须先走 `del.Post` 投递，再调 `slot.Release()` 清理快照槽（两者互不干扰，`Post` 队列项不挂在 `Latest` 上）。另：`viva vet` 含 `post-result` 规则，`del.Post(...)` 必须处理返回值（写 `if !del.Post(...) { ... }`），直接当语句丢弃返回值会被 vet 报错。
   - 源码机制说明：`Delivery` 本身不拥有 goroutine、timer 或 channel，内部用 `wake` 唤醒宿主事件循环批量 drain，不会把窗口线程饿死。

**可直接参考的入口与 worker 骨架**：

```go
package main

import (
	"log"

	"github.com/vivaui/viva/app"
	"github.com/vivaui/viva/ui"
	"github.com/vivaui/viva/ui/desktop"
)

type Model struct {
	Del         *app.Delivery
	Percent     int
	StatusText  string
	Downloading bool
	DoneCount   int
	slot        *app.Latest // 当前下载任务的进度槽位；非运行态可为 nil
}

func (m *Model) startDownload(url string, proxyMode string) {
	// 已在窗口线程执行。在这里把任务所需的参数全部拷贝为普通值。
	taskSlot := m.Del.NewLatest()
	m.slot = taskSlot
	m.Downloading = true
	m.StatusText = "排队中"
	go m.runDownloadWorker(url, proxyMode, taskSlot)
}

func (m *Model) runDownloadWorker(url, proxyMode string, slot *app.Latest) {
	defer slot.Release() // worker 结束兜底释放槽位

	// 1. 下载循环中：只发进度快照到 PostLatest（高频合并，不丢功能）
	for pct := 0; pct <= 100; pct += 5 {
		p := pct // 拷贝循环变量供闭包捕获
		m.Del.PostLatest(slot, func() {
			// 仅修改窗口线程的 model；若任务已被取消，可在 model 里判断 currentTaskID 一致才应用
			m.Percent = p
			m.StatusText = "下载中"
		})
		// ... 实际网络读取 ...
	}

	// 2. 完成事件：必须用 Post（离散事件，绝不走 PostLatest 被后续快照顶掉）
	if !m.Del.Post(func() {
		m.Downloading = false
		m.Percent = 100
		m.StatusText = "已完成"
		m.DoneCount++
		m.slot = nil
	}) {
		// 窗口已经关闭：直接退出 worker 即可，不做任何 UI 操作
		return
	}
}

func main() {
	m := &Model{}
	del := &app.Delivery{}
	m.Del = del
	cfg := app.Config{
		Title:    "GhStash",
		Width:    1120,
		Height:   720,
		Delivery: del,
	}
	if err := desktop.Run(cfg, ui.PageConfig{View: m.page}); err != nil {
		log.Fatal(err)
	}
}
```

4. `ui.Effect`（用于“测试匹配”对话框内联加载 Release）：
   - 以请求参数哈希（`repoURL + arch + keywords`）为 `key` 声明 `ui.Effect`。key 变化或弹窗关闭时，旧 Effect 的 context 会被取消。
   - Effect 异步拉 API 完成后用 `del.Post` 把结果写回一个按 key 区分的 `map[string]MatchResult` 模型字段（回写前检查当前表单 key 是否仍与该结果一致，防止慢响应覆盖新输入预览）。**只把 `ui.Effect` 用于对话框内预览这种生命周期跟随弹窗的短任务**；正式安装/更新任务必须跑在全局任务管理器的持久 worker goroutine 里，切页或关弹窗都不会取消它。
5. 延迟调度（**已按源码更正**）：任务管理器 worker 自身的退避/重试用 `time.Timer` + `select { case <-timer.C: ...; case <-ctx.Done(): ... }`（worker goroutine 中可响应取消）。**`ui.After(fn func())` 只是“本帧 paint 之后立即执行”**（用于把列表删除等结构性变更推迟到当前 paint 结束后，见下条；也可用于把原生文件对话框调出绘制回调），**不能传时间间隔**。窗口内需要延迟执行的 UI 动作（如搜索/配置重载防抖、懒加载模拟延迟）用 `time.AfterFunc(d, func() { del.Post(fn) })` 配合 `timer.Stop()` + `atomic.Bool` 取消守卫：既保证在窗口线程执行，又借窗口 Delivery 自动触发重绘。
6. **Box 与 Key 规则**：
   - `ui.Box` 只在单次绘制调用内有效，**绝不能存入结构体字段跨帧复用**（源码会 panic `a Box is used after its paint`）。需要在 `List` 行与表头间关联标识时用稳定的 `gfx.ID` 或持久整数 key。
   - `ui.List` 签名已核实：`func ui.List(state *ui.ListState, n int, row func(ui.ListRow)) ui.Box`（`n` 为当前筛选后的行数，只回调可见行）。通过 `state`（内嵌或包含选择/滚动状态）与行稳定标识保证过滤排序后选中与滚动不乱；为每个 `AppEntry` 维护一个持久递增整数 `uiKey`（不随排序位置改变），行回调中把当前条目的业务标识与 `row` 的事件配合处理（具体 `ListState`/`ListRow` 字段名用 `go doc github.com/vivaui/viva/ui.ListState` 查看）。
   - 删除列表项后修改切片长度等结构变更放在事件回调结束后的安全时机（如 `ui.After` 下一拍），避免在正在遍历该列表的回调中途改切片。
   - `ui.Modal` 的 `open *bool` 不能传 `nil`（源码 `panic("ui: Modal needs its open state")`），`title` 不能为空（源码 `panic("ui: Modal needs a title")`）。

### 11.3 主列表（`ui.List` 富行）与表头对齐实现

- `ui.Table` 只支持字符串单元格，所以不用它。用 `ui.List` 提供虚拟化（只实例化可见行）：
  - 外层容器垂直排列：`表头容器`（固定高度 34px，背景色 `surface-2`，5 列布局）+ `ui.List`（`Grow(1)` 填满剩余高度）。
  - **列宽对齐方案**：Viva 的 `ui.List` 行容器与表头若各自独立布局，横向比例容易不一致。最稳妥的对齐方法：给 5 列定**固定像素列宽 + 弹性列**规则，在行绘制回调里用当前列表可用宽度 `W` 计算列宽切片 `colWidths := computeColumns(W)`（纯函数：`软件` 占 26%（最小 170px）、`当前→最新` 固定 145px、`状态` 固定 150px、`安装目录` 占 24%（最小 150px）、`操作` 固定 138px，间距 12px；当 `W < 920` 时隐藏或收窄 `安装目录` 列到次要位置或缩小字体——原型 CSS 媒体查询在窄屏收起路径列，Go 里实现 `computeColumns` 返回每列宽度数组即可，表头和每一行都用同一个 `colWidths` 数组构建 `ui.Row` 并给子项显式宽度 `.Width(w)` 固定像素宽），保证表头和每一行严丝合缝对齐。
  - 行背景与选中态：外层包一个背景容器或 `ui.Box` 按选中态填充背景色，鼠标悬停显示浅底色；点击行选中 `model.selectedAppID` 并更新底部详情区。
  - 右键菜单：行上挂 `ui.ContextMenu`（与 `…` 按钮弹同一个菜单项构建函数），支持 Shift+F10 键盘唤起。
- `ui.Choice` 禁用坑（官方规范明确记录）：`ui.Choice` 的链式 `.Disabled()` 修饰不生效；需要禁用分段选择器（如检查中锁定某种模式）时，用 `if !disabled { ... } else { 静态文本 }` 条件声明，而不是 `.Disabled(true)`。

### 11.4 网格视图（紧凑卡片虚拟化）与性能边界

- 紧凑卡片目标宽 `122px`、固定高 `102px`、间距 `8px`（单卡面积约 `1.25 万 px²`，约为旧卡片 `260×206` 的 1/4），列数按可用宽度自适应换行。
- 用 `ui.List` 按行虚拟化承载多列紧凑卡片，卡片固定 `102px` 高，避免一次性声明所有卡片。
- `ui.Grid` **不做虚拟化**（会把所有卡片一次性声明出来）：
  - 个人软件量级在几十个到 300 个以内完全流畅（实测目标：300 张卡片切换筛选无卡顿）。
  - 若 `len(filtered) > 400`，自动切换为“分页/分段加载”或改用 `ui.List` 按行渲染（每行放一个包含 `cols` 张卡片的 `ui.Row`，行数 = `ceil(N/cols)`，列数 `cols` 由当前可用宽度 `/ minCardWidth` 算出，这样上千张卡片也能虚拟化）。**建议直接采用“`ui.List` + 每行 N 列卡片”的虚拟化网格实现**，兼顾原生 Grid 的自适应和 List 的虚拟化性能，代码量相差无几且彻底无性能上限担忧。底部详情区在网格模式下默认收起一行摘要的逻辑保持不变。

### 11.5 模态对话框（`ui.Modal`）行为与 Esc / 遮罩关闭配合（已按源码核实）

**v0.7.1 精确签名与返回语义**（`ui/facade.go`、`base/elements.go`）：

```go
type ModalSpec = base.ModalSpec // ui 包中是 base.ModalSpec 的别名
type ModalSpec struct {          // base 中的定义
    Description   string
    Width, Height float32
    NoClose       bool
    InitialFocus  gfx.ID
}
func ui.Modal(open *bool, title string, spec ui.ModalSpec, body, footer func()) bool
```

- Esc、点击遮罩层、点击右上角叉号都会**直接把 `*open` 置为 `false`**。`spec.NoClose = true` 只是不渲染右上角叉号，**不能禁用 Esc 和点遮罩关闭**。
- **`ui.Modal` 的返回值就是关闭钩子**：源码 `declareModal` 在 `dialog.Dismissed()` 为 true 的分支里执行 `*open = false; return true`——也就是说，**当本次绘制发生了 Esc/遮罩/叉号这类被动关闭时，`ui.Modal` 返回 `true`**；平时打开着或因为我们在按钮回调里主动设 `*open = false` 而关闭时，该返回值不用于标记被动关闭（按钮里主动关的自己处理完逻辑即可）。

这让我们不需要任何 `prevOpen` 跨帧状态比对，写法非常干净：

```go
// model 字段：modalTreeOpen bool

// body 与 footer 是普通闭包
closedByDismiss := ui.Modal(&m.modalTreeOpen, "选择程序根目录",
    ui.ModalSpec{Width: 960, Height: 680, Description: "确认解包后作为软件安装目录的程序根"},
    func() { m.renderRootTreeBody() },   // 目录树 + 文件预览 + 忽略项勾选
    func() {                            // 底部按钮右对齐排列
        if ui.Button("取消安装").Clicked() {
            // 用户明确点「取消安装」：执行真正的任务取消与临时目录清理
            m.cancelPendingRootTask() // 内部会把自己管理的 m.modalTreeOpen 设为 false
            m.modalTreeOpen = false
            return
        }
        if ui.Button("确认根目录并安装").Primary().Disabled(!m.treeSelectionValid()).Clicked() {
            m.confirmRootAndContinue() // 内部关闭弹窗、保存 root_rule 并恢复 worker
            m.modalTreeOpen = false
        }
    })

if closedByDismiss {
    // 只有 Esc / 点遮罩 / 点 X 被动关闭才会走到这里：
    // 根目录确认任务不取消，只是收起窗口，任务继续保持 waiting_root（不占并发名额）
    m.keepRootTaskWaitingAndToast()
}
```

> 注：按钮链式修饰方法名（如 `.Primary()`、`.Disabled(bool)`）以 `go doc github.com/vivaui/viva/ui.Button` 输出为准；`Modal` 返回值与开关行为已在 v0.7.1 源码核实。

**其他模态框的统一收尾规则**：
- **改名三选一、卸载确认、运行占用、回滚确认、非空目录冲突**：`closedByDismiss` 为 true（或点击 `取消`）时，统一清空对应的 `pendingAction` 上下文，不执行任何磁盘或配置变更——绝对安全。
- **添加/编辑软件对话框**：被动关闭直接丢弃未保存的表单草稿（内存中的原条目数据不动）。

**目录树组件 `ui.Tree`（源码签名核实）**：
- 签名：`ui.Tree(state *ui.TreeState, n int, Label func(i int) string, Content func(i int)) ui.Box`。
- `TreeState`（`base/tree.go`）内嵌 `ListState`，核心字段：`Node func(i int) TreeNode`（由 `ui.Tree` 包装器根据 Label/Content 填充或直接使用）、`RowHeight float32`、`Indent float32`。
- `TreeNode` 字段：`Depth int`、`Branch bool`（是否可展开的父节点）、`Expanded bool`、`Selected bool`、`Disabled bool`、`Loading bool`（在展开箭头处显示转圈，等待后台扫描目录子项返回后再填充子节点并置 false）、`Height float32`。
- 数据模型：维护一份**当前展开的可见节点扁平列表 `visibleNodes []*dirNode`**（`n = len(visibleNodes)`），这正是 `TreeState` 设计期望的“扁平化可见行”模型；展开回调时若子节点未加载则在后台 worker `os.ReadDir` 读取并设 `Loading = true`（`Loading=true` 时框架显示转圈并拒绝重复点击，源码 `ui/tree_paint.go` 核实），读完 `del.Post` 回窗口线程插入子节点并触发重绘。`os.ReadDir` 已按文件名排序且只读一层，2000 个节点的树遍历也只展开用户点开的分支，完全无性能压力。
- **声明与读取顺序铁律（Stage 0 踩坑实测验证）**：必须先声明 `ui.Tree(...)`，**之后**再调用 `m.tree.Toggled()`、`m.tree.Chosen()`！因为 `base.Tree` 在每次声明起始处执行 `state.toggled, state.chosen = -1, -1`（`base/tree.go:194`），而事件绘制 pass 在声明过程中写入新值——若在 `ui.Tree` 之前读 `Toggled()`，会读到上一个绘制 pass 残留的旧 `toggled`（实测曾因此第一帧误折叠总根）。同理 `ListState.Select(row)` 按上次声明的 `n` 做钳位（`base/list.go:185`），**树/列表尚未首次声明时 `n=0`，`Select(0)` 会被钳成 `-1`**；首次默认选中须在首次 `ui.Tree`/`ui.List` 声明之后设置（可用一次性标志位 `wantSelectRoot` 在声明后执行 `Select(0)`）。按钮自定义内容与无障碍名分离：给 `…` 按钮设长无障碍名时用 `ui.Button("更多操作 "+name).Children(func(){ ui.Text("…") })`，不要直接 `.Label(长名)`（否则可见标签也变长并被 `layout` 判为文字裁切）。

### 11.6 原生对话框、密钥、外部修改监听与 Markdown

- 目录与文件选择的精确签名（`app/system.go` 核实）：`app.OpenDirectory(options app.OpenDirectoryOptions) (string, error)`（Options 字段：`Title string`、`InitialDirectory string`）和 `app.OpenFiles(options app.OpenFileOptions) ([]string, error)`（Options 字段：`Title`、`Filters []app.FileFilter`、`AllowMultiple bool`；`Filters` 中 `FileFilter` 字段名用 `go doc github.com/vivaui/viva/app.FileFilter` 核对，不填过滤器默认全部文件）。
  在 `ui.After` 或按钮回调的非绘制上下文中调用（遵循 Viva 规范：不在绘制回调里弹原生模态框）。用户取消返回的错误用 `errors.Is(err, app.ErrCanceled)` 判断——**用户取消不报红错，静默返回即可**。
- 密钥读写（`app/secret.go` 精确签名已实测）：`app.StoreSecret(service, account string, secret []byte) error`（参数是 **`[]byte`**，非 string；长度 1–2048 字节，`app.MaxSecretSize`）、`app.LoadSecret(service, account string) ([]byte, error)`、`app.LoadSecretIfUnlocked(service, account string) ([]byte, error)`（启动读取优先用它，避免系统弹出解锁提示阻塞启动）、`app.DeleteSecret(service, account string) error`（删除不存在的条目返回 nil 不报错）。未找到时 `LoadSecret` 返回 `app.ErrSecretNotFound`（用 `errors.Is` 判断）。同步毫秒级，放在后台 goroutine 里调用后经窗口 `del.Post` 回写 UI；`app.NewDriver` 下会自动拦截走内存凭据存储，真机窗口下走 Windows 凭据管理器（Stage 0 已分别验证）。
- 外部配置热重载：按 §5.3 的接线骨架使用 `app.WatchDirectory`：在 `wake` 回调中通过 `del.Post` 投递回窗口线程，窗口线程调用 `watch.Changes(watchBuf)` 取 `DirectoryChanges{Names, Resync}` 并做防抖重载（不依赖 `OnWake`，因为 `app.Config.OnWake` 在每次按键和过渡帧也会触发）。退出时调用 `watch.Close()`。

### 11.7 托盘、关窗行为与退出流程

- 常驻组件：
  - 创建托盘状态图标：`a.AddStatusItem(app.StatusItemConfig{...})`（**方法挂在 `*app.Application` 上**；`Icon` 字段类型为 `app.StatusIcon{Size: 32, RGBA: ...（Size*Size*4 非预乘 RGBA 字节）, Template: false}`，`Tooltip string`，`OnClick func(app.StatusClick)`，`Menu func() []app.MenuItem`（每次打开菜单在事件循环线程重新求值，菜单项 `app.MenuItem{Title, OnSelect, Separator, Disabled, Checked, ID}`）；返回 `*app.StatusItem`，提供 `SetTooltip` / `SetIcon` / `Remove`；退出前务必 `Remove()`，不要在系统托盘留死图标。菜单 `OnSelect` 与 `OnClick` 均在事件循环线程执行，可直接操作窗口与 model）。
  - 关窗拦截（**已按 v0.7.1 源码逐行核实签名并真机验证**）：`app.Config.OnCloseRequest` 的真实类型是 **`func(allow func())`**（回调续体风格，不是 `func() bool`！定义在 `app/app.go:323`）。语义：调用 `allow()` 表示放行关闭（Windows 端实际是异步 `PostMessage(hwnd, wmAllowClose)`，因此以后异步调用也安全）；**不调用 `allow`** 则窗口保持打开。
    - **重要区分（源码 `internal/platform/windows/window_windows.go` 实测核实）**：用户点击右上角 `X` 发送的是 **`WM_CLOSE`**（会进入 `OnCloseRequest`）；而**程序主动调用 `window.Close()` 直接投递 `wmAllowClose`**（`nativeWindow.Close()`），**绕过 `OnCloseRequest`** 直接销毁窗口；`a.Quit()` 同样绕过 `OnCloseRequest` 并关闭所有窗口（含已隐藏的窗口）。因此“关窗到托盘”拦的是用户点 `X` 的 `WM_CLOSE`，退出菜单/`取消任务并退出` 走 `a.Quit()` 是正确的，不会自锁。
    - 没有活动任务时：`OnCloseRequest` 里直接调用 `allow()`（或不设置拦截分支）；窗口销毁后若无其他窗口，消息循环自动退出 `RunApplication`（`windows == 0` 触发退出），关窗即正常退出、不驻留托盘。
    - 有正在运行或等待用户的任务时：用户点击 `X` → `OnCloseRequest(allow)` **不调用 `allow`**（窗口保持打开且**不要先 `Hide()`**，否则 Modal 画在隐藏窗口上看不见），`OnCloseRequest` 本身在窗口线程同步执行，直接设置 `m.closeConfirmOpen = true` 并调用 `m.inv.Invalidate()`（`cfg.Invalidator` 需提前显式赋值，如 `inv := &app.Invalidator{}` 同时传给 `cfg.Invalidator`；`wmClose` 不自动重绘，不调 `Invalidate()`/`del.Post` 就不会画出 Modal！）。对话框文案列出当前正在运行的任务数和等待确认的任务数，三个按钮：
      1. `最小化到托盘继续`（执行 `window.Hide()`，任务继续在后台跑；完成或需要确认根目录时调 `app.SendNotification` 发系统通知并 Toast 预备，托盘图标 tooltip 更新为“ghstash - 3 个任务运行中”）。
      2. `取消任务并退出`（对所有可取消任务发送取消信号并等待最多 8 秒让它们完成清理；正处于 `swap` 目录交换临界区的任务不可打断，等其完成或回滚完毕（最多再等 5 秒）后再退出；若超时仍未退出交换，保持 journal 不删以便下次启动恢复——然后调用 `application.Quit()` 强制关闭退出）。注意源码事实：`Application.Quit()` 会直接关闭所有窗口，**绕过 `OnCloseRequest` 回调**，所以必须由我们自己先取消完任务再调 `Quit()`，不能依赖回调里做取消清理。
      3. `继续留在本工具`（关闭确认对话框，什么也不做）。
- 双击/单击托盘图标（状态项回调）或菜单 `显示主窗口`：调 `window.Show()` 与 `window.RequestAttention()` 把主窗口提到前台。
- 退出前收尾：关闭 `WatchDirectory` watcher、关闭 HTTP 空闲连接（`Transport.CloseIdleConnections()`）、清理本进程登记的 `%TEMP%\ghstash-extract-*` 中未被等待确认任务占用的临时目录（`waiting_root` 取消时一并清理）。

### 11.8 单实例实现（`app/singleinstance` 源码签名已核实）

`app/singleinstance/singleinstance.go` 中精确签名：

```go
func singleinstance.SingleInstance(id string, args []string, onLaunch func(Launch)) (claim *Instance, primary bool, err error)
func singleinstance.SingleInstanceWithOptions(id string, args []string, onLaunch func(Launch), options Options) (claim *Instance, primary bool, err error)
```

`Options` 含 `AllowForeground bool` 字段（允许正在运行的实例把窗口带到前台）。

接入方式（在 `main` 最早期、创建窗口之前执行）：
- `id` 用固定 GUID（如 `"ghstash-7c9e2d10-4f5a-4b8c-9d1e-20261229"`，同一用户命名空间隔离由框架处理）。
- `args` 传 `os.Args[1:]`；`onLaunch` 闭包捕获 `del`（`*app.Delivery`），内部只做 `del.Post(func() { /* 窗口线程：window 或 model 触发 Show + RequestAttention，或打开添加对话框并填入参数 */ })`（`onLaunch` 在独立 goroutine 调用，不能在里面直接改 UI）。
- 返回值处理：
  - `err != nil`：记录日志，仍可选择降级为普通启动（或提示单实例锁失败）。
  - `!primary`（本进程是第二实例，参数已成功交接给主实例）：**直接 `return` 结束 `main`**，不创建窗口。
  - `primary`（本进程是主实例）：`defer claim.Close()`（若 `claim` 提供 `Close()`，用 `go doc` 核对方法名；确保进程退出时释放命名管道句柄）。

### 11.9 Stage 0 源码复核与真机实测补充（2026-12-30 记录）

除上述已在正文原位更正的条目外，以下底层常量和实测结论可直接引用，代码已落在 `ghstash/internal/win32` 与 `ghstash/internal/config` 并通过本机测试：

- **Win32 COM 回收站（`IFileOperation`）**：`CLSID_FileOperation = {3AD05575-8857-4850-9277-11B85BDB8E09}`，`IID_IFileOperation = {947AAB5F-0A5C-4C13-B4D6-4BF7836FC9F8}`，`IID_IShellItem = {43826D1E-E718-42EE-BC55-A1E261C37BFE}`（均经微软 `win32metadata` 生成绑定与多源交叉核对）。`IUnknown` vtable 0=QueryInterface、1=AddRef、2=Release；`IFileOperation` 有效槽位：`SetOperationFlags=5`、`DeleteItem=18`、`PerformOperations=21`、`GetAnyOperationsAborted=22`；`SHCreateItemFromParsingName` 从 `shell32.dll` 动态调用，`CoCreateInstance`/`CoInitializeEx` 从 `ole32.dll` 动态调用（`x/sys/windows v0.50.0` 未封装 `CoCreateInstance`；注意 `windows.CoInitializeEx` 对 `S_FALSE(1)` 也返回非 nil `syscall.Errno(1)`，因此用原始 `SyscallN` 读原始 `HRESULT` 区分 `S_OK`/`S_FALSE`/`RPC_E_CHANGED_MODE(0x80010106)`）。`DeleteItem(item, nil)` 第 3 参为 `pfopsItem` 传 0（不是 3 个参数之外再加第 4 个）。用户在系统原生框选“否”时实测返回 `aborted=true` / `HRESULT_FROM_WIN32(ERROR_CANCELLED)`（`0x800704C7`）或 `E_ABORT`（`0x80004004`）——已用真实临时目录验证正常移入回收站路径。
- **Win32 快捷方式（`IShellLinkW` / `IPersistFile`）**：`CLSID_ShellLink = {00021401-0000-0000-C000-000000000046}`，`IID_IShellLinkW = {000214F9-0000-0000-C000-000000000046}`，`IID_IPersistFile = {0000010B-0000-0000-C000-000000000046}`。槽位：`IShellLinkW.GetPath=3`、`GetWorkingDirectory=8`、`SetWorkingDirectory=9`、`SetPath=20`（另有 `SetArguments=11`、`SetDescription=7`、`SetIconLocation=17`）；`IPersistFile` 需经 `IShellLinkW` 的 `QueryInterface` 获取，槽位 `Load=5`、`Save=6`（`Save(path, TRUE)`）。`WorkingDirectory` 创建与读回一致性已在本机测试通过；`KnownFolderPath(windows.FOLDERID_Desktop, 0)` 与 `FOLDERID_Programs` 实测解析到真实桌面与开始菜单 Programs 目录。
- **`go-toml/v2` `unstable` AST 复合节点偏移坑**：`Array` 节点的 `Raw` 是零值 `{Offset:0, Length:0}`，`InlineTable` 的 `Raw` 只覆盖 `{` 一个字符；**`KeyValue` 根节点的 `Raw` 精确覆盖 `[首键起始, 值字面量末尾)`**（`parseKeyval` 中 `p.rangeFrom(start, b)`，`b` 为值后剩余输入），不含行尾空格和注释。因此多行数组替换必须用末键结束位置跳过空白与 `=` 定位左边界、用 `expr.Raw` 末端定位右边界（`internal/config/toml_edit.go` `valueSpan` 已实现并覆盖多行数组+BOM+行尾注释单测）。
- **按钮变体方法存在性**：`v0.7.1` 中 `base.Box` 仍有 `.Primary()`、`.Secondary()`、`.Ghost()`、`.DangerOutline()`、`.Outline()`、`.Link()` 及 `.Small()` / `.XSmall()`、`.Disabled(cond bool)`（`Disabled` 必须传 bool 参数）；`.Small()` 设置的是按钮尺寸，不要用在 `ui.Text` 上（文本字号用 `.FontSize(12)`），避免 dev 构建属性检查 panic。`Modal` 在即时声明和 recording 两条路径下 dismiss 时均返回 `true`（`base/modal_scope.go:64` 与 `:161`）。
- **测试工具链**：
  - `app.NewDriver(desktop.Configure(ui.NewPage(ui.PageConfig{View: m.page, Theme: &m.theme}), cfg), nil)` 无需构建标签即可跑真实 painter/router/focus；`NewDriver` 内会调用 `config.attachDelivery()` 自动绑定 `cfg.Delivery`，后台经 `del.Post` 投递的结果通过 **`driver.Pump()`** 在窗口线程排空执行（Driver 测试测异步投递必须调 `Pump()`）。
  - `app.NewDriver` 下 `StoreSecret` 走内存凭据库（`driverStoreSecret`），**真窗下才走真实 Windows Credential Manager**；验证真实凭据、真实托盘、真实 `WM_CLOSE` 必须跑真窗自测（`cmd/spike -selftest` 已实现自动执行并输出 JSON 报告后自行关闭窗口，不向桌面遗留窗口或托盘死图标）。
  - 无头行协议：`go tool viva build -tags vivahead`（`headless/auto` 同时接管 `UseRunner` 与 `UseApplicationRunner`）+ `VIVA_HEADLESS=1` 运行后按 stdin 行命令驱动，`shot` 等带路径参数用**正斜杠路径**（反斜杠会被协议转义吃掉）。禁用按钮的普通 `click "按钮名"` 会因选择器过滤禁用项而报 `no control matches`；断言禁用应使用 `expect state button:名称 disabled` 和 `access press button:名称`（返回数据行 `refused` + 结束行 `ok`）。
  - **M4 完整 UI 集成实测补充（2026-12-30 源码与真机核实）**：
    - **`Tooltip` 与 `OverflowTooltip` 分工**：`Box.Tooltip` 在 `b.N().ID.IsZero()` 时直接 panic（仅允许控件或给了 `Hit` 的容器）；挂在 `ui.Text`/`ui.Icon` 上的悬停完整值提示一律用 `OverflowTooltip`（不要求 ID、不改变父行焦点与无障碍树）。`ui.Icon` 同样不能用 `Tooltip`。
    - **`*string` 文本框绑定与名称自动跟随**：`fieldOf` 以 `*string` 地址为键（`unsafe.Pointer(v)`）在 `TextField` 声明处把编辑器文本写入 `*v` 并对程序修改调用 `field.follow`；因此①绝不把局部变量或切片元素地址传给 `TextField`（必须传堆上长生命周期结构体的固定字段地址）；②在声明完 URL 与名称两个 `TextField` 后比较 `prevRepo/prevName` 快照即可准确区分「用户手改名称（锁定）」「仓库地址变更程序跟随（不锁定）」与「点恢复项目名（立即同步 `prev*` 快照防回写误判）」。
    - **`ui.List` 行无障碍名**：`List` 行以 `option` 角色暴露，`expect named` 要求 `ListState.Label` 非 nil（虚拟化网格行、历史行、文件行同理，仅设 `NoTypeahead=true` 不够）。
    - **`Modal`/`Menu` 保留式路由与入场时钟**：录制模式下 `Modal`/`Menu` 的 scope 绑定在 `open *bool` 的**指针地址**上，且未在新帧声明的旧路由可能被保留——每个对话框用独立 `bool` 字段地址且始终声明；测试中为不同场景重建 `Model` 必须配套新建 `Session` 或保持同一 Model 生命周期（最稳妥的离屏矩阵是每场景独立子进程，杜绝跨场景残留弹窗叠加）。`Modal` 入场透明度依赖动画时钟 `Advance` 推进：连续多次 `Paint()` 而时钟不动会让弹窗 alpha 停在 0（PNG 截图透明但 Hit/Text 几何已存在），因此离屏/测试推进帧必须在**每次绘制循环内** `Advance`（如每帧 100ms × 8 帧）并在截图测试里断言目标弹窗独有文案文本确实存在。
    - **菜单两个实测细节**：①`MenuItems` 默认最小宽 128px，带快捷键槽位的项会 `spill`，在共享菜单构建器里调 `menu.WidthRange(196, 340)`；②菜单高度略超窗口剩余空间触发内部滚动 `scroll.Offset>0` 时，`paintItem` 文字绘制比 `Hit` 多减一次 `scroll.Offset`（实测 `Text.Y` 比 `Hit.Y` 小 `scroll.Offset`），`CheckLayout` 会对此报 `spill`（Viva 自身也不对展开菜单跑 `CheckLayout`）；测试对展开菜单断言 `expect named` 并精确豁免菜单项文本的 `LayoutSpill`，其余问题零容忍。
    - **按钮与单选外观**：`VariantDanger` 是浅红底+红字的软危险色（`tintSemanticButton`），而 §11.1 要的是实心 `#c42b1c` 白字——用官方 `Box.ButtonRecipe` 基于 `style.VariantPrimary` 配方覆写 `Background`/`Foreground`/`Filled` 实现（悬停 `#a82418`，禁用回退 `t.Muted`）。默认按钮在 `.Primary().Disabled(true)` 下仍呈青绿底不够像禁用，本项目统一用 `actionButton` 让禁用主按钮回退为中性灰样式。`RadioBase` 默认 `f.Row().Center()`（内部 `Justify(Center)`），做原型式左对齐选项卡时需 `.FillWidth().Justify(ui.Start)`，且 `Column` 显式 `.Items(ui.Start)`。
    - **服务启动与临时目录实测坑（M4 抓出并修复）**：①窗口首帧早于后台 `Initialize` 时 `s.gh` 尚为 nil 会 panic——已在 `NewService` 构造时即用默认设置初始化网络三件套并用 `netMu` 保护热重载读写，补「未 Initialize 并发读取快照」回归测试；②`waitForUserDecision` 原把 `back_to_form` 当取消提前返回导致永远进不了打开编辑表单的 `case "back_to_form"`，已修正；③`InspectNonEmptyDir` `WalkDir` 把根目录本身计入 `DirCount`（off-by-one），已跳过根节点自身；④`InspectTree` 之前的非空子项数与摘要因此精确一致；⑤本机沙箱虚拟盘 `Z:\TEMP`（`TEMP`/`TMP` 默认指向处）对新生成的 `.exe` 有实时拦截/隔离（表现为 exe 启动退出码 2 零输出、测试 `.exe` 写入后目录遍历偶发丢失、测试进程中途静默退出），把 `TEMP`、`TMP`、`GOTMPDIR` 一起指到真实 NTFS `D:` 目录后 20/20 连跑与全量测试 100% 稳定通过。

---

## 12. 错误码体系、异常场景与日志诊断

### 12.1 结构化错误类型

所有业务层函数返回 Go `error`，底层包装为自定义 `*domain.AppError`：

```go
type AppError struct {
    Code      string // 如 "E_PROXY_TIMEOUT"，稳定不变，供 UI 映射文案与建议按钮
    Stage     string // 如 "check_release"、"download"、"extract_outer"、"swap"
    Message   string // 面向用户的中文简述（不含 Token、不含带密码代理地址）
    Cause     error  // 底层原始错误（写日志用，展示前必须脱敏）
    Retryable bool   // 是否适合直接点「重试」
    Action    string // UI 建议动作标识："open_settings_network" | "open_app_edit_advanced" | "open_tools_settings" | "configure_token" | "choose_root" | "close_process" | "retry" | "none"
}
```

### 12.2 核心错误码与处理策略表

| 错误码 | 触发场景 | 用户提示文案要点 | Retryable / 建议动作 |
|---|---|---|---|
| `E_REPO_URL_INVALID` | 地址不是合法 github.com 仓库 URL | 请填写 `https://github.com/所有者/仓库名`（也可直接粘贴 `所有者/仓库名`） | 否 / `none`（输入框即时校验标红） |
| `E_REPO_NOT_FOUND` | API 401/404 或返回 private=true | 仓库不存在、地址有误，或为私有仓库（当前仅支持公开仓库） | 否 / `configure_token`（若配了 Token 提示检查 Token 权限；若仓库是私有的明确告知不支持） |
| `E_REPO_MOVED` | API 返回 301 迁移到新 owner/repo | 仓库已迁移到 `<新地址>`，是否更新条目地址？ | 否（动作弹确认更新 `repo`） / 确认按钮 |
| `E_PROXY_TIMEOUT` / `E_NETWORK_UNREACHABLE` | 代理连接超时/拒绝、TLS 失败、DNS 失败 | 网络连接失败（阶段 xx）：`<脱敏原因>`。检查网络与代理客户端是否运行 | 是（网络瞬时错误内部先退避重试 2 次：1s、3s 后仍失败才报错） / `open_settings_network`（含 `测试连接` 入口） |
| `E_TLS_CERT` | 证书校验失败 | HTTPS 证书验证失败。请检查系统时间或代理是否开启了证书拦截 | 否（**不提供忽略证书按钮**） / `open_settings_network` |
| `E_RATE_LIMIT` | 403/429 且 `x-ratelimit-remaining: 0` 或 Retry-After 超限 | GitHub API 请求额度已用尽，预计 HH:mm 重置。配置 Token 可提升额度至 5000 次/小时 | 是（额度重置后） / `configure_token` |
| `E_SECONDARY_RATE_LIMIT` | 二级限流 403/429 重试 2 次仍失败 | 请求过于频繁触发 GitHub 限流保护，请稍后再试 | 是 / `retry`（按钮 60 秒内冷却） |
| `E_NO_RELEASE` | 仓库无 Release | 该仓库尚未发布任何 Release | 否 / `none` |
| `E_ONLY_PRERELEASE` | 有 Release 但全是预览版且未开启包含预览版 | 该仓库目前只有预览版（预发布）Release，可在「高级选项」开启“包含预览版” | 否 / `open_app_edit_advanced` |
| `E_NO_ASSET` | 硬排除后无候选（区分无当前架构/全是 Web Setup/包类型只用压缩包但无压缩包） | 未找到适合当前架构和包偏好设置的绿色安装包附件（详情列出排除统计） | 否 / `open_app_edit_advanced` |
| `E_ASSET_AMBIGUOUS` | 多个候选同分并列 | 有多个候选附件无法自动确定，请补充关键词或在测试匹配中选择 | 否 / `open_app_edit_advanced`（详情附候选快捷选用按钮） |
| `E_ASSET_DIGEST_MISMATCH` | 下载 SHA-256 与 GitHub `digest` 不一致 | 下载文件校验失败（SHA-256 不匹配），已删除临时文件。可能下载损坏或链接过期 | 是（重新获取 Release 信息后再下载） / `retry` |
| `E_DISK_SPACE` | 可用空间不足预算 | 磁盘空间不足：本次安装/备份预计需要 X GB，目标盘可用 Y GB | 否（换盘或清理后重试） / `open_app_edit`（改安装上级目录） |
| `E_EXTRACTOR_MISSING` | 核心 7z 缺失或不支持 Nsis / 锁定的工具未安装 | 未找到可用的解包工具 `<名称>`，请在设置「解包工具」中指定路径 | 否 / `open_tools_settings` |
| `E_ENCRYPTED_ARCHIVE` | 7z/innounp 提示需要密码或加密压缩流 | 该安装包已加密（带密码保护），本工具不支持解包加密包 | 否 / `none` |
| `E_EXTRACT_FAILED` | 所有允许解包器/兜底均失败 | 解包失败（尝试过的工具：innounp、7z）。该附件可能不是可直接解包的绿色载荷 | 是 / `retry`（附 `查看解包日志`） |
| `E_PAYLOAD_AMBIGUOUS` | 内层载荷多个候选且无记忆规则 | 安装包内包含多个组件安装包，请选择要安装的组件（选择后会记住） | 否 / 弹出内层载荷选择窗口 |
| `E_UNSAFE_ARCHIVE` | 解包产物含 `..` 路径逃逸或符号链接/重解析点 | 安全拦截：压缩包内包含异常路径或链接项，已拒绝安装，原版本未改动 | 否 / `none` |
| `E_WAITING_ROOT_RULE` | 更新时记忆根规则失效或有歧义 | 新版本目录结构与上次确认的不同，请重新确认程序根目录（旧版本未改动） | 否 / `choose_root`（任务转 `waiting_root` 非失败终态） |
| `E_TARGET_DIR_NONEMPTY` | 目标目录非空且非本工具管理 | 目标文件夹不为空且不是本工具创建的，请确认如何处理现有文件 | 否 / 非空目录冲突弹窗 |
| `E_APP_RUNNING` | 替换/卸载前检测到目录内进程运行 | 软件正在运行（列出进程名与 PID），请关闭后重试 | 是（关闭后点继续） / `close_process` |
| `E_DIR_LOCKED` | 目录改名因占用失败（重试后仍失败） | 无法替换文件夹：可能有程序、命令行窗口或资源管理器正在占用该目录。旧版本已保持原样 | 是 / `retry` |
| `E_SWAP_ROLLBACK_FAILED` | 交换失败且回滚补偿也失败（极罕见） | 替换异常且自动还原受阻。您的上一版本完整保存在 `<备份路径>`，重启本工具将自动修复 | 否 / 自动重启恢复提示 |
| `E_UNINSTALL_PARTIAL` / `E_RECYCLE_FAILED` | 回收站操作部分失败/被拒绝（非用户主动取消） | 部分文件未能移入回收站（可能被占用），条目已保留。请关闭占用程序后重试 | 是 / `retry` |
| `E_UNINSTALL_CANCELLED` | 用户在回收站原生确认框选否或中止 | 已取消卸载，所有本地文件保持不变 | 否（正常用户取消，不算红色失败刷历史，记录为“已取消”） / `none` |
| `E_PERMISSION_DENIED` | 写 `data\`、下载目录或目标目录权限不足 | 当前账户对目录 `<路径>` 没有写入权限。建议将安装位置改为个人目录（如 `D:\Apps`） | 否 / `open_app_edit` |
| `E_CONFIG_CONFLICT` | 界面保存时磁盘已被外部修改 | 配置文件已被外部修改，请确认合并或重新加载 | 否 / 弹冲突处理选择框 |
| `E_CONFIG_PARSE` | 外部手改 TOML/JSON 语法错误或未知字段 | 配置文件格式错误（`<文件>` 第 `<行>` 行：`<原因>`）。当前仍使用内存中的有效配置 | 否 / `open_config_dir` |

### 12.3 日志规范与脱敏

> **实现注记（2026-12-30 落盘实现已落地）**：日志器 `internal/app/filelog.go` 采用**同步短开短关**（每次追加写后立即关闭句柄）且**零常驻后台 goroutine / 定时器**，不阻碍杀毒、记事本或外部清理目录，也不影响 `Shutdown` 后 goroutine 收敛。含时间戳前缀的整条日志行压平换行并限制在 2 KB（2048 B）内。任务日志写入内容包含阶段起止、外部解包器完整命令行参数与退出码/耗时/stdout/stderr 尾部、带回清单、目录交换各步骤改名源/目标（通过 `SwapHooks` 记录）。`state.json` 的 `HistoryEntry` 新增可选 `task_id` 字段关联 `task-<taskid>.log`，历史详情优先读取对应落盘文件（突破内存 400 行截断限制），文件被清理或不存在时回退 `task_log`。超期清理在启动时执行（30 分钟节流），跳过仍登记为活跃的任务文件。

- 双日志：
  - 应用运行日志 `data\state\logs\app-YYYY-MM-DD.log`（INFO/WARN/ERROR，记录配置重载、工具发现、恢复事件、后台检查汇总；单行长度限制 2 KB，每天切换新文件，启动时清理 `mtime` 超过 `log_retention_days` 的旧 `app-*.log`）。
  - 单任务日志 `data\state\logs\task-<taskid>.log`（记录任务每个阶段起止时间、外部工具实际执行的参数列表——注意把代理密码和 Token 替换后再写、外部进程 stdout/stderr 环形缓冲尾部、复制/带回文件清单、目录改名每一步的源/目标/耗时/结果）。任务日志清理按同样保留天数执行（清理前确认没有活动任务正在写该文件）。
- **统一脱敏函数 `redact(s string)`**（写日志、写 `last_install_error`、显示在 UI 日志详情、复制诊断信息前全部过一遍）：
  - 将当前内存中的 GitHub Token 字符串（若长度 ≥ 8）全部替换为 `***TOKEN***`；同样替换代理密码字符串为 `***PASSWORD***`。
  - 正则替换 URL userinfo：`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+@` → `$1***@`（覆盖 `http://user:pass@host` 中的整段 userinfo）。
  - 正则替换 URL query 中的常见凭证参数（`(?i)(access_token|token|sig|signature|se|sp|sv)=([^&\s]+)` → `$1=***`——GitHub CDN 跳转链接带有 `?X-Amz-Signature=...` 等临时签名查询参数，日志里只保留路径不保留完整签名 query，既防泄露又避免单条日志几千字符）：
    - 对日志中的 URL 统一处理：解析出 `scheme://host/path`，query 参数仅保留非敏感的展示参数，签名类参数值替换为 `...`（如 `X-Amz-Signature=...`）。
  - 原始 HTTP `Authorization` 头永不写日志。

---

## 13. 安全设计清单（实现自查表）

| 风险面 | 必做防护 |
|---|---|
| 误运行安装器/恶意脚本 | 下载的安装包文件从不作为子进程或 ShellExecute 目标执行；子进程可执行路径严格限定为设置/检测确认的 `7z.exe`、`innounp.exe`、`dark.exe`（或 `wix.exe`）。 |
| 外部解包器卡死/输密码挂起/残留后台子进程 | 非交互参数（`7z -y`、innounp `-b`）+ stdin 接空设备 + 超时 context + 取消时终止 Job 整棵进程树 + 完成时关 Job 清理残留。 |
| 压缩包路径穿越（Zip Slip）与 NTFS ADS | 解压后独立 `WalkDir` 检查 `filepath.Rel` 不含 `..`、文件名段不含 `:` 与控制字符；发现任何重解析点/符号链接直接拒绝复制安装。 |
| Token 泄露到 CDN 或钓鱼域名 | Token 仅当 `Scheme=="https" && Hostname()=="api.github.com"` 时附加；`CheckRedirect` 跨域主动删除 `Authorization` 且禁止降级到 http；下载一律用公开 `browser_download_url`。 |
| 代理密码与密钥明文落盘 | `config.toml` 的 `proxy_url` 落盘前剥离密码；密码与 Token 只存 Windows Credential Manager；日志、错误提示、剪贴板诊断统一过 `redact()`。 |
| TLS 降级/证书绕过 | 强制 TLS 1.2+ 默认证书验证；绝不提供 `InsecureSkipVerify` 开关或“忽略证书错误继续”按钮。 |
| 更新把旧版软件弄坏 | 先在独立临时目录完整解包、人工/规则确认根目录、同盘构建好干净 `staging` 后才开始动旧目录；交换前写 journal，失败立即回滚，断电/崩溃重启自动恢复；默认保留最近 1 份隐藏备份支持手动回滚。 |
| 误删非本工具目录 / 工具自身 / 其他软件 | 卸载与自动清理分离：卸载走回收站 + 严格路径白名单 + 同级命名校验 + 不与其他条目路径重叠 + 排除 `<AppDir>` 与 `data\`；临时目录物理清理只接受固定前缀命名的精确路径且拒符号链接穿透。 |
| 回收站静默永久删除 | 只设 `FOF_ALLOWUNDO` 等安全 Flags，**不设** `FOF_NOCONFIRMATION` / `FOF_SILENT`；超容量时由 Windows 原生确认框询问，用户选否则完整中止卸载。 |
| 配置手改丢注释或被后台任务覆盖 | 后台下载/安装/检查只写 `state.json` 和基线文件，**绝不写 `config.toml` 和 `apps.json`**；用户界面写回走哈希冲突检测 + AST 局部替换（TOML）或按 id 合并（JSON）+ 原子写与 `.bak`。 |
| Markdown / Release 说明外部链接风险 | Release 说明用 Viva 纯 Go `ui/markdown` 组件渲染（不经 WebView/HTML 引擎执行脚本）；链接点击处理函数只放行 `https://`（或 `http://` 提示）且经 `app.OpenURL`（自带 scheme 白名单）打开，绝不在本机执行链接指向内容。 |

---

## 14. 测试计划与验收标准

### 14.1 纯逻辑单元测试（无头、跨平台可跑，目标核心包覆盖率 ≥ 80%）

| 包 | 必测用例 |
|---|---|
| `internal/github/matcher_test.go` | 架构别名识别（`x86_64`/`amd64`/`x64` 归 x64，`win32` 不误杀为 x86）；`app-64` 与 `app-arm64` 区分；`Web Setup`/`web-setup`/`*.blockmap`/`checksums` 硬排除；`x64` 不误匹配含 `86` 词；`archive_first`/`exe_first`/`archive_only` 优先级正确；`portable, x64\|amd64` 关键词 AND/OR 解析与空项处理；同分多候选判 `ambiguous`；全预览版识别。 |
| `internal/config/toml_edit_test.go` | CRLF/LF 保留；行尾 `# 注释` 保留；键上方多行注释保留；`[tools]` 段内修改不影响顶部注释；带 `#`、`"`、`\` 的路径字符串替换后值正确且注释不丢；多行数组值替换；新增不存在的键插到对应表段尾；新表不存在时末尾追加；UTF-8 BOM 保留；手改后新文本 `DisallowUnknownFields` 解码通过且其他键值逐一相等。 |
| `internal/config/store_test.go` | 外部修改哈希冲突检测；写前写后自写 hash 抑制；JSON 按 id 合并外部新增条目；解析失败保留 last-known-good；`.bak` 生成正确。 |
| `internal/extract/rootrule_test.go` | 版本号泛化：`1.2.3`→`*`、`v1.2`→`*`、`pot-3.0.7`→`pot-*`；**`app-64` 保持 `app-64` 不变**、`{app}` 不变、`Pot` 不变；含 `[` 目录名字面量匹配不误当通配符；总根模式应用 `top_ignores`、子目录模式不应用 `top_ignores`；`installed_main_exe` 排除卸载/WebView2 安装器正确推断。 |
| `internal/install/baseline_test.go` | 新增非二进制文件（`config.ini`、`data/foo.json`）被带回；修改过的 `.yaml` 被带回；未改动的文件不带回；新版的 `.dll`/`.exe`/`.asar` 即使被修改也不带回；`logs/x.log`、`GPUCache/*`、`Crashpad/*` 不带回；`preserve_extra_paths` 强制带回指定文件与目录；基线只含纯净包文件（不含带回的用户修改，保证二次更新仍带回）。 |
| `internal/install/journal_test.go` | 在临时目录模拟 §10.6.4 全部 6 种崩溃中间状态（构造对应目录和 journal 文件后调用恢复函数），断言每次恢复后 `target` 是完整可用的旧版本且状态一致，不丢目录。 |
| `internal/install/process_test.go`（纯路径比较部分） | `D:\Apps\Pot` 命中 `D:\Apps\Pot\a.exe`，不命中 `D:\Apps\Pot-2\b.exe` 和 `D:\Apps\Potx.exe`。 |
| `internal/netx/redact_test.go` | Token、代理密码、`http://u:p@host`、带 `X-Amz-Signature` 的长 URL 均被脱敏且无明文残留。 |
| `internal/tools/discover_test.go` | 构造假目录树测试 `.shim` 中 `path = ...` 解析（含正斜杠/反斜杠/相对路径/带空格路径）；`.shim` 损坏回退；PATH 顺序优先级；无 `7z.dll` 标记不支持完整模式。 |

### 14.2 Windows 本机集成测试（需真机跑，不写假断言）

1. **7z 类型识别实测**：用本机 PATH 第一个 7z（26.03）和 Scoop 7z（26.06）分别 `7z l -slt` 测：
   - 一个真 `.zip` → `Type = zip`；
   - 一个 7z 压缩包 → `Type = 7z`；
   - 一个真 Tauri/Electron NSIS 安装包 → `Type = Nsis` 且解压有 `-xr!*.nsis` 无 `[NSIS].nsis` 文件残留；
   - 一个 `.msi` → 验证输出的 `Type` 是 `Compound`（证明代码按 `Compound` 识别正确）。
2. **`innounp` 实测**：在干净 Inno Setup 安装器上跑 §9.3.2 参数组合，确认退出码 0、`{app}` 目录完整解出、输出 UTF-8 无 ANSI 颜色码；对加密 Inno 包确认 `-b` 下非交互快速失败返回码不挂起。
3. **`dark` 实测**：对一个 WiX Burn Bundle exe 跑 §9.3.3 参数，确认 `outRoot` 外**没有**多出 `.wxs` 垃圾文件；若有 `a0` 命名，按 `UX\manifest.xml` 映射后文件名变为真实 `.msi` 名称。
4. **Job Object 杀树测试**：构造一个测试脚本/子进程（测试自身 helper 二进制）启动子子进程后陷入睡眠；取消任务，断言子进程和孙进程都在 2 秒内退出，无孤儿残留。验证用户“启动”的软件在本工具关闭后仍存活。
5. **回收站与防永久删除测试**：对测试专用临时目录执行 `RecyclePaths` 正常移入回收站，可在 Windows 回收站里看到并还原；模拟调用设置安全 Flags 检查不含 `FOF_NOCONFIRMATION`。
6. **快捷方式测试**：在临时桌面路径/测试目录下用 COM 创建 `.lnk`，用 Shell COM 读回 `TargetPath` 与 `WorkingDirectory` 断言完全一致；验证 KnownFolderPath 返回的路径与系统实际桌面一致（含 OneDrive 重定向环境）。
7. **凭据管理器测试**：`SecretStore` 写入测试字符串 → 读取相等 → 删除后读取返回未找到；断言 `config.toml`、`apps.json`、`state.json` 文件内容中不包含该字符串。

### 14.3 Viva UI 测试与无头布局检查

- **静态检查**：每次提交跑 `go tool viva vet ./...`（检查 Viva 特有的声明式规则违规，如 Box 跨帧、条件声明 key 问题等）和 `go vet ./...`。
- **无窗口驱动测试（`app.NewDriver`）**：参考 Viva 自带 `AGENTS.md` 和测试示例编写 UI 测试：
  - 添加软件弹窗输入 `https://github.com/owner/repo` → 名称自动变 `repo` → 手动改成 `MyTool` → 再改 URL → 名称保持 `MyTool`（锁定生效）→ 点“恢复项目名” → 名称回到新仓库名且解锁。
  - 列表与网格切换：选中项、搜索词、筛选状态保持不变；点击卡片上的 `更新` 按钮只触发动作回调，不误触双击安装。
  - 改名三选一弹窗：初始确认按钮禁用；点选某项后才可点击；Esc 关闭不保存名称变更。
  - 根目录确认窗口：按 Esc 关闭窗口后，任务模型仍是 `waiting_root` 且任务保留；点 `取消安装` 关闭窗口后任务变为已取消且清理临时路径被调用（用 mock service 断言）。
- **无头渲染布局检查（`//go:build vivahead`）**：
  - 构建标签 `vivahead` + 环境变量 `VIVA_HEADLESS=1` 下跑测试，执行 Viva 提供的 `layout`（检查文字截断、控件重叠与溢出）、`expect named`（检查按钮/输入框有可访问名称，避免空标签 icon button）和 `shot`（输出截图供人工审查）。
  - 检查宽度矩阵：`920×650`（最小宽）、`1120×720`（默认）、`1600×900`（宽屏），中英文长名称、超长路径（200 字符）下 `layout` 无报错溢出（允许的省略号 ellipsis 除外，需按 Viva `layout` 白名单规则标记允许省略的文本节点）。
- **真机人工验收项（自动化测试替代不了）**：中文输入法（微软拼音）在仓库地址框、关键词框、搜索框的组合输入候选窗位置与上屏；125% / 150% DPI 缩放下文字清晰度与窗口重排；原生文件/目录选择框打开与取消；资源管理器最小化后关窗到托盘再恢复；托盘菜单退出；深/浅主题切换；Windows 原生回收站确认框交互。

### 14.4 真实 GitHub Release 样本端到端回归矩阵

从公开 GitHub 仓库挑真实 Release 资产做样本（测试时固定 tag，避免上游发新版导致测试漂移）：

| 样本类型 | 参考公开项目（以测试时实际资产为准，仅用于测试环境） | 验证点 |
|---|---|---|
| 单层 `.zip` 绿色包 | `BurntSushi/ripgrep`（Windows msvc zip，内层多套一层 `ripgrep-14.x.x-x86_64-pc-windows-msvc/` 外壳） | 外层目录泛化/确认子目录后安装目录下直接是 `rg.exe` 等，不多套一层版本目录；更新路径不变。 |
| 平铺 `.zip` | 常见直接平铺 exe 的 zip 小工具 | `root_pattern = "."` 或子目录识别正确，无需忽略清单。 |
| Tauri NSIS `.exe` | `pot-app/pot-desktop`、`clash-verge-rev/clash-verge-rev` | `7z` 一次解包无内层 7z；首次确认选总根 + 默认勾选 `$PLUGINSDIR`/`$TEMP`/卸载程序忽略 → 安装目录干净只有 `Pot.exe` 和 `resources\` 等；更新时规则自动复用不再弹窗；版本切换后 `%APPDATA%` 数据未被动。 |
| Electron NSIS `.exe` | `jgraph/drawio-desktop` 或 `drawio` Windows installer（electron-builder） | 两层解包只解 `app-64.7z` 不碰 `app-32.7z`（若同包有多架构）；安装目录直接含 `app.asar`/`resources` 与应用主程序；更新后旧 asar 无残留。 |
| Electron 便携 `.exe`（含 `useZip` 分支） | electron-builder 打包的 `*-portable.exe` | `payload_rule` 或 `$TEMP` 子目录候选高亮能定位真实程序目录，不把 `$PLUGINSDIR` 垃圾装进根目录。 |
| Inno Setup `.exe` | 常见使用 Inno Setup 的 GitHub 发行软件 | 正确路由 `innounp` 而非 `7z` 优先；`{app}` 根目录确认后内容干净落地。 |
| 同 Release 有 zip 和 NSIS | 同时发布 `App-x.y-z-win.zip` 和 `App-Setup-x.y-z.exe` 的仓库 | 默认 `archive_first` 选中 `.zip`；切到 `exe_first` 选中 `.exe`；切到 `archive_only` 且删掉 zip 规则时显示“只用压缩包”提示而不偷下 EXE。 |
| 异常样本 | 含多架构并列同名、无 Release、只有预览版、404/私有仓库（验证 404 文案）、大文件超限拦截 | 状态分类文案准确，`carried_files` 记录正确，失败时旧目录与版本号 100% 不变。 |
| 故障注入 | 下载到 50% 点取消；解包完成后替换前杀掉工具进程（模拟断电）；替换中途用脚本锁文件制造改名失败 | 取消后 `.ghstash-*` 临时文件清理干净、旧版可用；强杀后重启 journal 自动恢复旧版；改名失败自动回滚到原版本。 |

---

## 15. 分阶段实施计划（从验证到可日常自用）

按“先消除框架风险，再堆核心业务，最后接 UI 全流程”的顺序推进。每一阶段都有明确可演示的验收物，前阶段验收不过不进入下阶段大面积铺代码。

### Stage 0：技术验证 Spike（独立小切片，验证完即成为项目骨架）

**目标**：验证此前调研出的所有高风险点在用户这台真机上确实可行。
**内容**：
1. 初始化项目目录与 `go.mod`（锁定 `viva v0.7.1`、`go-toml/v2 v2.4.3`、`x/sys v0.50.0` + `tool` 指令）。`CGO_ENABLED=0` 下编译运行最小窗口。
2. 真窗测试：
   - 确认渲染后端（D3D11 正常初始化，无异常日志）、深/浅主题、125%/150% 缩放清晰度、微软拼音中文输入与候选框位置。
   - `ui.List` 富行（Badge、进度条、两个按钮、`…` 菜单）与 `ui.Choice` 列表/网格切换；模拟 500 条数据测试滚动帧率与键盘导航。
   - `ui.Modal` + 懒加载 `ui.Tree`（造一个 3000 目录的假树）：验证 Esc/点遮罩把 `open` 置 false 后触发“收起但任务保持 `waiting_root`”的收尾逻辑。
3. 并发投递压力测试：20 个 goroutine 每秒发 20 次进度快照（`PostLatest`）跑 10 秒，穿插用 `Post` 发 100 个离散完成事件。断言：窗口拖动无卡顿，**100 个离散完成事件 100% 收到不丢失**，关闭窗口后 `Post` 返回 false 时 worker 干净退出。
4. 原生能力小验证：
   - `app.StoreSecret` / `LoadSecret` / `DeleteSecret` 读写测试凭据。
   - `app.WatchDirectory` 监听临时目录下 TOML 文件的外部记事本修改（验证能收到“临时文件改名覆盖”事件并正确重载）。
   - `singleinstance` 启动两个 exe，第二个自动唤起第一个窗口。
   - 托盘 `AddStatusItem` + 有任务时关窗拦截显示 Modal（三按钮：`最小化到托盘继续` 真正 `Hide`、取消退出）。
   - 自写的 Win32 `IFileOperation` 移入回收站（含 `GetAnyOperationsAborted`）与 `IShellLinkW` 创建/读回/删除 `.lnk` 测试通过。
5. `toml_edit` 最小原型：对一份手写满注释的 `config.toml` 执行局部替换，断言只有目标值变了。

**通过门槛**：以上全部真机通过，`go tool viva vet` 无告警，`CGO_ENABLED=0` 构建出的独立 exe 双击无控制台黑框。若有任何 Viva 组件在真机存在阻断缺陷（例如 `ui.Tree` 中文选中异常或托盘回调异常），在此阶段小成本调整方案（例如换成自绘 `ui.List` 树）而不是带病往下写。

> **Stage 0 验收记录（2026-12-30 真机通过，进入 M1 门槛达成）**：
> - 项目骨架建在 `<repo-root>`（原初建路径 `<dev-workspace>\ghstash`，2026-12-30 上午已整体迁移至此；`go.mod` 锁定 `viva v0.7.1`、`go-toml/v2 v2.4.3`、`x/sys v0.50.0` 与 `tool github.com/vivaui/viva/cmd/viva`，`CGO_ENABLED=0`）。`go tool viva build` 输出 PE `Subsystem=2 (Windows GUI)`（stripped，约 8.25 MiB），双击无控制台黑框。
> - **真窗自动自测（`cmd/spike -selftest`，本机真实 D3D11 窗口）11/11 全部通过**（报告写入指定 JSON 后自动关闭窗口，无遗留窗口/托盘图标）：初始真帧绘制；深↔浅主题真实重绘；列表/网格切换保留搜索与选中；3000 模拟目录树懒加载（首屏 31 节点、展开 1 个分支后只实例化新增 100 个子节点，`Loading` 转圈状态正确）；根目录确认/取消按钮；**20 goroutine × 20 次/s 快照跑满 10s + 100 个离散 `Post` 事件：离散 100/100 收到、0 重复、0 被拒，窗口持续绘制数百帧**；真实 Windows 凭据管理器写入/读回相等/删除后 `ErrSecretNotFound`；`WatchDirectory` 捕获 `.tmp` 原子改名覆盖并防抖重载到最新值；真实第二进程经 `singleinstance` 参数交接并以 `primary=false` 退出；**真实 `PostMessage(WM_CLOSE)`（等价点 X）被拦截未关窗 → 最小化到托盘 `Hidden=true` → 隐藏期间 `del.Post` 闭包仍在窗口线程执行 → 托盘恢复显示**；窗口关闭后 `del.Post` 返回 `false`。
> - **Win32 集成测试（`internal/win32`）全过**：Job Object 超时与取消杀进程树连测 3 轮（孙进程 PID 经 `SYNCHRONIZE` 句柄验证已退出，无孤儿残留；加 `WaitDelay` 后取消清理 <0.5s）；`IFileOperation` 将临时目录移入真实 Windows 回收站（Flags 断言不含 `FOF_NOCONFIRMATION`/`FOF_SILENT`，未中止）；`IShellLinkW`/`IPersistFile` 创建、读回 Target 与 WorkingDirectory 一致、删除；Known Folder 解析正常。
> - **TOML 保注释局部写回（`internal/config`）单测全过**（CRLF/LF 混合、行尾与段头注释、特殊字符路径、多行数组、BOM、缺失键/表插入、点号带引号键名、未知字段/类型不符自检拒绝）且 Linux 交叉 `go vet` 通过。
> - **`app.NewDriver` 交互测试 8/8 通过**（500 行 `ui.List` 虚拟化只实例化可见行、键盘导航不触发安装、Esc 与遮罩 dismiss 保持 `waiting_root` 且 `Modal` 返回 `true`、`取消安装`/`确认根目录并安装` 分支、改名三选一初始确认无效与选择后生效、详情收进 `更多操作` 菜单、点 chevron 真实触发懒加载并经 `Delivery` 投递完成）。
> - **`vivahead` 无头行协议验收全过**：`920×650`、`1120×720`、`1600×900` 三档宽度以及根目录弹窗、浅色主题下 `expect layout clean` 均为 **0 problems**、`expect named` 通过；`key esc` 后文本确认 `waiting_root` 与 `被动收起 1 次`；改名三选一初始 `expect state ... disabled` 成立且 `access press` 被拒绝不保存。
> - `go vet ./...`、`go tool viva vet ./...` 均 0 告警。未自动化替代的人工项保留到 M5：微软拼音候选窗位置、125%/150% DPI 目视、物理鼠标拖窗流畅度。

### M1：配置、状态与网络核心层（纯后端，无 UI 依赖）

- 完成 `domain`、`config`（含 TOML AST 局部替换、原子写、`.bak`、Watch 集成与冲突合并接口）、`state`（含基线文件存储）、`secrets`、`netx`（三模式代理、脱敏）、`github`（API client、ETag、限流、重定向保护、Release 列表获取）、`matcher`（硬排除/优先级/关键词/评分）与 `download`（流式 `.part`、续传重试、SHA-256 与大小校验、取消）。
- 交付：配套完整单元测试全过；写一个命令行小测试程序（仅开发自测用，不进最终发布包或放 `cmd/devcheck`）对真实仓库执行 `CheckRepo` 并打印匹配结果与限额余量。

> **M1 验收记录（2026-12-30 真机与真实 GitHub 网络通过，进入 M2 门槛达成）**：
> - 代码位于 `<repo-root>`（原 `<dev-workspace>\ghstash` 已迁移至此；`CGO_ENABLED=0`；`go.mod` 精确锁定 `viva v0.7.1`、`go-toml/v2 v2.4.3`、`x/sys v0.50.0` 与 `x/net v0.64.0`——注意 `x/net v0.65.0` 会把 `x/sys` 抬到 `v0.51.0`，已选 `v0.64.0` 对齐 `x/sys v0.50.0`）。
> - 完成包：`domain`、`filex`（跨包共享 `MoveFileEx(MOVEFILE_REPLACE_EXISTING|MOVEFILE_WRITE_THROUGH)` 原子写 + `.bak` 轮换 + 真实写权限预检）、`config`（TOML AST 局部写回、`DecodeStrict` 一次性列出全部未知键名与行号、`config.toml`/`apps.json` last-known-good 与冲突 `baseHash`/自写 hash 抑制/按 id 合并/`Merge` 三方字段级合并、代理密码剥离转存、`DirectoryMonitor` 300ms 防抖 + 真实 `app.WatchDirectory` 集成）、`state`（`state.json` 默认 `list`/history 截断 200 条/损坏改名 `state.corrupt-*.json` 后先试 `.bak` 恢复且绝不碰 `apps.json`/更高 `schema_version` 拒绝覆盖、Release 列表与正文缓存、纯净基线与 `.backup.json` 成对交换、`TxJournal` 原子读写）、`secrets`（含真实 Windows 凭据管理器隔离测试 service 读写改删幂等与脱敏）、`netx`（三模式代理与热重载、三项 `ProbeThreeWay`、脱敏）、`github`（`CheckRelease`/`GetRepo`/`ListReleases`、ETag 304、限额熔断、匹配评分）与 `download`（`.ghstash-dl-<id8>` 目录内流式 `.part`、Range+ETag 续传、45s 空闲看门狗、SHA-256 或大小校验与如实标签）。
> - **单测与覆盖率（§14.1 ≥80% 全部达标）**：`domain` 87.7%、`config` 82.7%、`state` 80.3%、`secrets` 94.6%（真机凭据管理器测试）、`netx` 87.3%、`github` 83.1%、`download` 85.9%。`go vet ./...` 与 `go tool viva vet ./...` 均 0 告警；`go test ./...` 全绿（含 `win32` 回收站/快捷方式/Job 杀树、`cmd/spike` 8 个 `app.Driver` 测试与 `-tags vivahead`）；纯后端包与 `win32` stub Linux 交叉 `go vet` 通过。
> - **真实网络 `cmd/devcheck` 验收**：对 `BurntSushi/ripgrep`、`junegunn/fzf`、`pot-app/pot-desktop` 执行官方 API `CheckRelease` 全部成功（ripgrep 16.0.0 唯一命中 `x86_64-pc-windows-msvc.zip` 并携带 GitHub `digest`；fzf `v0.77.0` 唯一命中 `windows_amd64.zip`；pot-desktop 3.0.7 排除 6 个 `metadata` 后唯一命中标准 `pot_3.0.7_x64-setup.exe`）；ETag 304 全部 `NotModified=true` 并复用本地缓存（部分边缘节点响应头 `remaining` 读数波动 1，如实记录读数）；真实下载 ripgrep msvc zip 通过 GitHub `sha256` 严格校验 + 独立复算哈希一致 + 字节数精确一致；也实测验证了匿名限额耗尽时 `E_RATE_LIMIT` 0ms 熔断与公开网页 `releases.atom`/`expanded_assets` 兜底通道（`devcheck -web-fallback`，仅开发自测用，正式产品不依赖网页抓取）。
> - **M1 实测发现并已修复的框架/库/算法坑（代码与上述章节已同步勘误）**：
>   1. `exec.Command` 裸调用导致 `cmd.WaitDelay` 失效（仅 `exec.CommandContext` 激活 `c.ctxResult`/`timer`）：`win32.RunManaged` 改为 `exec.CommandContext(runCtx)` + `TerminateJobObject` + Toolhelp 快照级联杀树 + `WaitDelay=1s`，取消回收降至约 0.15s、零孤儿（见 §9.4）。
>   2. `os.ExpandEnv` 不展开 Windows `%VAR%`：新增 `domain.ExpandEnvString` 同时支持 `%VAR%` 与 `$VAR`，修正 `DefaultInstallRootDir`（此前默认根错误回退到 `Z:\TEMP`）与 `ValidateSettings` 的 `%WINDIR%`（见 §4.1）。
>   3. TOML 三处硬坑：§4.1 原模板 `log_retention_days` 放在 `[tools]` 后会被解析为 `tools.log_retention_days`（已移至 `[tools]` 前）；`toml_edit.go` 原先对缺失**根级**键会错误生成 `"[]"` 伪表头追加到子表后（已改为插入根级最后 KV 行尾或首个表头前，且未改动的 `%ENV%`/引号字面量完全不重写）；`time.AfterFunc` 的 `Reset` 不替换闭包捕获的旧防抖代次（改为每次 `Stop` 后新建 `AfterFunc` 闭包 + `gen` 代次与 `closed` 原子守卫）。
>   4. 下载器两处阻塞 bug：`runOneAttempt` 原先把正常 `io.EOF` 误当 `unexpected EOF` 触发越界 Range 重试；自定义 `RoundTripper`/`io.Pipe` 在 `cancelReq()` 时不自动关闭 `resp.Body` 导致 `Read` 永久挂起，以及空闲看门狗 `Timer` 未 `Reset`（改 `Ticker`）——均已修复并新增自定义非响应 ctx Body 等回归测试。
>   5. 真实样本匹配修正：硬排除 Tauri 更新器中间包 `*.nsis.zip` / `*.msi.zip`；`msvc` 构建优先于 `gnu`（+20）；`webview2` 特殊运行时修复变体降权（-30）（见 §7.1 / §7.2）。

### M2：解包工具链与流水线

- 完成 `tools`（PATH/注册表/Scoop `.shim`/手动覆盖发现 + 7z.dll 与 `7z i` 能力检测缓存）、`extract/runner`（Job Object、非交互 stdin、限长缓冲、超时取消）、`7z`/`innounp`/`dark` 适配器（含 `manifest.xml` `SourcePath→FilePath` 映射与目录隔离）、内层载荷策略（Electron 按架构单选、MSI 外层 CAB、载荷多选记忆接口）、`rootrule` 泛化匹配与映射、解包产物安全检查。
- 交付：对本机真实下载的 ripgrep zip、Tauri NSIS 包、Electron NSIS 包、Inno 包跑通“下载 → 解包 → 生成候选根列表 → 按模拟确认规则映射到临时目录”全流程，输出目录结构快照测试通过。

> **M2 验收记录（2026-12-30 本机真实工具与真实 GitHub 样本全量通过，进入 M3 门槛达成）**：
> - 新增 `internal/win32` 扩展（`RunManagedEx` 共享 Job 杀树并支持独立双路尾缓冲 + 逐行流式回调 + `Env` 注入；`DiskFreeSpace`、`SetHidden`、`LongPathDir` 长路径 `\\?\` 前缀支持）；新增 `internal/tools`（`.shim` 去引号/相对路径/UTF-8 BOM/GBK ANSI 解析、五级来源查找 `manual`/`path`/`scoop_env`/`registry_path`/`fixed`、注册表纯 Win32 API 读取不经 `reg.exe`、能力探测与线程安全 `StatusCache`）与 `internal/extract`（`runner.go` 非交互与加密/超时/取消/缺失分类、`sevenzip.go`、`inno.go`、`wixdark.go` 含 `wix.exe` 分支、`safeflags.go` 重解析点/ADS/逃逸/磁盘预算、`rootrule.go` 泛化与匹配、`mapcopy.go` 安全映射暂存与主程序推断、`pipeline.go` 路由与多层策略状态机）。
> - **本机真实工具检测全就绪**：`7z` 26.03（PATH 首个 `_common_bin\7z.exe`，同级 `7z.dll` 存在，支持 zip/7z/Nsis/Compound）、`innounp` 2.72.0（PATH Scoop shim 自动解析至 `apps\innounp\current\innounp.exe`）、`dark` 3.14.1.8722（Scoop shim 解析至 `apps\dark\current\dark.exe`）。
> - **单测、覆盖率与全仓库检查**：`tools` 包覆盖率 **84.9%**（`discover.go` 96.4%、`shim.go` 87.8%、`capabilities.go` 82.6%）；`extract` 核心逻辑 `rootrule.go` **88.4%**、`sevenzip.go` **84.5%**、`runner.go` **80.3%**、`pipeline.go` 离线 **79.1%**（含真包 E2E 驱动约 78.8%~80% 区间，OS 子进程适配代码由真机 E2E 直接覆盖）；`go vet ./...`、`go tool viva vet ./...`、`go test ./...`（未开 E2E 环境变量时纯离线秒级跑完）与 Linux 交叉 `go vet`（`tools`/`extract`/`win32`）全部 0 告警通过。真实目录联接（`mklink /J`）测试验证 `InspectTree` 返回 `E_UNSAFE_ARCHIVE` 且忽略顶层项时不穿透扫描。
> - **全真 GitHub Release 样本端到端回归（`GHSTASH_E2E_SAMPLES=1`，快照报告已归档 `ghstash/testdata/m2-real-snapshots.json`）**：5 个完整映射样本 + WiX `dark` 专项全部 PASS（含缓存哈希复核），且 5 个样本在保存 `RootRule` 后的二次模拟更新中 **100% 返回 `OutcomeAutoMapped` 自动复用零弹窗**：
>
>   | 样本 | 外层工具 / 包类型 | 探测 Type | 层数 | 确认根与规则 | 映射后主程序与落地结果 |
>   |---|---|---|---|---|---|
>   | `ripgrep-16.0.0-x86_64-pc-windows-msvc.zip`（1.70 MiB，SHA-256 校验） | `7z` / `zip` | `zip` | 1 | `ripgrep-16.0.0-x86_64-pc-windows-msvc` → `root_pattern="ripgrep-*"` | `rg.exe` 直接在安装根（不多套版本外壳），`main_exe=rg.exe` |
>   | `pot_3.0.7_x64-setup.exe`（Tauri NSIS，32.53 MiB，大小校验） | `7z`（`-tNsis`）/ `nsis` | `Nsis` | 1 | `.`（`root_pattern="."`），默认忽略 `$PLUGINSDIR`、`$TEMP`、`uninstall.exe` | `pot.exe` 在根，`$PLUGINSDIR` 插件与 `$TEMP` WebView2 安装器全部被干净剔除，`main_exe=pot.exe` |
>   | `draw.io-33.0.9-windows-installer.exe`（Electron NSIS，139.73 MiB，SHA-256 校验） | `7z`（外层 `-tNsis`）→ 内层 `7z` / `electron-nsis` | `Nsis`（经二次 `-tNsis` 确认） | 2 | 解开 `$PLUGINSDIR/app-64.7z` 到独立 L2，选 `.` → `root_pattern="."`、`payload_rule="$PLUGINSDIR/app-64.7z"` | 直接落地 `draw.io.exe`、`resources\` 等 74 个文件/目录（无 `$PLUGINSDIR`、无 `$_` 垃圾），`main_exe=draw.io.exe` |
>   | `mpv.net-v7.1.2.0-setup-x64.exe`（Inno Setup 6.1.0，36.26 MiB，SHA-256 校验） | `innounp`（`-x -b -y -o -u -q -d<dir>`）/ `inno` | 7z 按 PE 报错 → 走 Inno 首选路由 | 1 | `{app}` → `root_pattern="{app}"` | 直接落地 `mpvnet.exe`、`libmpv-2.dll` 等 25 项（无 `{app}` 外壳），`main_exe=mpvnet.exe` |
>   | 附加：`npp.8.9.9.1.Installer.x64.exe`（Notepad++，现代签名 NSIS 3 非 Inno） | `7z`（`-tNsis`）/ `nsis` | `Nsis`（经二次 `-tNsis` 确认） | 1 | `.` → `root_pattern="."`，默认忽略 `$PLUGINSDIR`、`uninstall.exe` | 根目录直接有 `notepad++.exe`（包内 `$APPDATA` 目录被 7z 显示为 `$_23_` 等，留待用户在确认窗口按需忽略） |
>
> - **§14.2 专项实测结论**：7z 对真 `.zip`→`Type=zip`、真实 `7z a` 生成 `.7z`→`Type=7z`、Pot NSIS→`Type=Nsis`、WiX 内层 `core.msi`→`Type=Compound`（无误找 `Msi` 格式名）；`dark` 对真实 WiX Burn Bundle `wix314.exe`（WiX 官方 3.14.1 Burn 安装器）真包解包，`outRoot` 外 0 个 `.wxs` 垃圾泄漏，`manifest.xml` 映射警告 0 条，外层 `AttachedContainer\data\` 找到 `core.msi`、`wix64.msi` 等真实 `.msi`，`Pipeline` 经 `.wixburn` 节名特征准确路由至 `dark`（因包内 8 个 SDK `.msi` 组件返回 `need_payload_choice` 符合设计）。加密 Inno 的 `-b` 非交互挂起保护由参数精确断言（必含 `-b`、stdin NUL、Job Object 超时杀树）与错误分类单测覆盖，未在本机自行编译带密码 Inno 样本。
> - **M2 真机实测发现并已同步写回正文勘误与代码规则的关键修正**：
>   1. **现代签名 NSIS 3 默认探测报 `Type=PE`**（draw.io、Notepad++）：`7z l -slt` 把 NSIS 藏在 `[0]` 子块里，直接 `7z x` 会拆出 PE 原始块。已改为 `.exe` 默认非 Nsis 时追加 `7z l -slt -tNsis` 二次只读探测，NSIS 外层解压统一走 `7z x -tNsis`，并兼容 `rc=1` Authenticode 尾部签名警告（不误判 `OpenFailed`）。
>   2. **嵌套 CAB `Type` 覆盖**：`7z l -slt` 对 PE 内嵌 CAB 在 `----------` 前先打 `--` 再打 `----` 并输出子块 `Type = Cab`；流式解析器已加头部锁定（遇 ≥4 横线或已读 `Type` 后的纯横线锁定外层 `Type`，文件 `Path` 只在 `----------` 之后收集）。
>   3. **WiX Bundle 二进制特征与 `manifest.xml` 真结构**：增加 PE 前 64 KiB `.wixburn` 8 字节节名识别；`MapWiXPayloadNames` 支持真实 `FilePath` 容器内相对子路径（如 `data\core.msi`，严格拒绝 `..`/盘符/ADS/控制字符并自动建子目录），`Packaging="external"` 联网外部依赖静默跳过不刷警告，重复执行幂等。
>   4. `matchSegment` 支持段内 `*` 通配（与 `ToRootPattern` 产出的 `pot-*` 自洽）且其他字符含 `[` 严格字面匹配；`matchGlobSegment` 外循环遍历文本修复末尾 `*` 回溯 bug；`ensureWorkRoot` 与内层 `L2` 改用 `os.MkdirTemp` 原子新建杜绝旧目录残留混入。

### M3：安装事务、基线带回、回滚与卸载

- 完成 `install` 包：任务管理器（信号量、per-app 锁、取消状态机、`waiting_root`/`waiting_process` 释放槽位）、空间与目录预检、进程占用检测、基线生成与自动带回 diff、目录交换 + journal + 启动恢复、单份备份与手动回滚（含基线成对交换）、`win32` 回收站与快捷方式与启动封装、卸载安全白名单与三入口清理、改名三选一迁移（同卷改名 + 跨卷复制进回收站）。
- 交付：纯后端集成测试覆盖 §14.1、§14.2 与故障注入测试；验证断电恢复矩阵全过。

> **M3 验收记录（2026-12-30 真机通过，进入 M4 门槛达成）**：
> - 新增 `internal/install` 完整后端事务包（不 import `ui`，全部通过接口/函数注入隔离外部副作用，`*config.Store` 直接实现 `AppRepository`）：
>   - `manager.go`（`DynamicSemaphore` 支持 1–3 动态调大立即放行、调小不中断运行中任务且新任务按新上限排队，支持 `ctx` 取消排队；`Manager` per-app 非阻塞 `TryLock` 重复写任务返回 `E_TASK_CONFLICT`；`waiting_user` 进入时归还全局并发槽位、`Resume` 重拿槽位、`swap` 临界区 `SetCanCancel(false)` 禁取消；离散事件 `OnEvent` 与高频进度快照 `OnProgress` 严格分流）；
>   - `space.go`/`precheck.go`（`GetDriveType` 拒绝 UNC/网络映射盘 `E_UNSUPPORTED_VOLUME`、可移动介质提示、盘符离线 `E_INSTALL_DRIVE_OFFLINE`、禁盘根/`WINDIR`/`AppDir`/`data` 三种重叠关系含 `EvalSymlinks` 真实路径复核、ProgramFiles 真实写权限预检不弹 UAC、更新永远写回已记录 `installed_dir`、非空目录 20 子项与 5s 限时统计、`removeOwnTempDir` 唯一物理删除护栏严格校验父目录与精确目录名且只删链接本身不穿透）；
>   - `baseline.go`（纯净基线上限 20 万条、`mtime` 2s 容差与 size 变化检测、二进制后缀/缓存日志目录段/卸载与锁文件名排除，`.json`/`.yaml`/`.dat`/`.ini` 配置保留、`preserve_extra_paths` 目录递归与段内 `*` 通配豁免后缀且拒绝逃逸、带回复制重试 2 次 500ms 失败报 `E_DIR_LOCKED` 指明文件、纯净基线在带回前生成永不被用户文件污染）；
>   - `process.go`/`process_windows.go`（Toolhelp32 快照 + `QueryFullProcessImageName` 全路径包含判断防兄弟前缀，终止前按 PID 重新查路径复核防 PID 复用误杀；`RunningAppsError` 结构化携带进程列表供弹窗渲染）；
>   - `tx.go`/`journal.go`（安装/更新/重装两步改名交换：每次改名前原子写 `journal`，步骤 A 5 次重试失败返回 `E_DIR_LOCKED` 并还原 `prevPurge`、步骤 B 失败立即 `backup` 改回 `target`、极端回滚失败 `rollback_failed=true` 保留现场与 journal 报 `E_SWAP_ROLLBACK_FAILED`、步骤 C 主程序校验失败自动回滚、步骤 D 先写纯净基线与 `state.json` 再标 `done` 最后清理；备份元数据含 release/asset 全套指纹且自动从 `state.json` 兜底读取旧记录；手动回滚成对交换目录与基线 `SwapRollbackBaselines`，再次回滚可完整撤销；启动恢复覆盖 `prepared`/`old_moved`/`new_placed`/`done`/`rollback_failed` 与 `kind=rollback`/`move` 全部分支，损坏或路径越界 journal 一律不删不改只挂 `UnsafeBanners`）；
>   - `uninstall.go`（`BuildUninstallPlan` 逐项路径与大小、>5% 卷容量软提示；`ValidateUninstallSafety` 白名单任一不过立即中止不删任何文件；回收站用户取消返回 `E_UNINSTALL_CANCELLED` 保留条目，部分残留返回 `E_UNINSTALL_PARTIAL` 列出残留并保留条目；全成功后基于最新磁盘按 id 合并删除 `apps.json` 并清理 `state`/基线/缓存且绝不碰 `%APPDATA%`；`UninstallRemoveEntryOnly` 仅移除条目保留全部本地文件）；
>   - `migrate.go`/`shortcuts.go`（改名三选一纯逻辑：取消路径修改只回退 `name`/`install_root_override` 保留其他表单修改；同卷 `os.Rename` 原子跨父目录移动 + journal + `.lnk` 跟随；跨卷完整复制含用户配置不做基线过滤 + 文件数与字节数核对 + 原子切入 + 最后旧目录入回收站、回收失败保留旧目录并明确提示；快捷方式同名冲突不覆盖非归属 `.lnk`、取消勾选移回收站、目录搬家更新 Target/WorkingDir）。
> - **测试与覆盖率**：`internal/install` 覆盖率 **81.9%**（§14.1 ≥80% 达标；`manager.go` 85.2%、`migrate.go` 82.9%、`uninstall.go` 82.2%、`process_windows.go` 83.8%）。覆盖 §14.1 `baseline_test.go`（全部指定带回与排除用例 + 二次更新纯净基线不污染）与 `journal_test.go`（全部 6 种崩溃中间状态矩阵 + 损坏/篡改 journal 不动现场），并额外完成：
>   - **7 个断电注入点**（`BeforeStepA` 到 `BeforeCleanup` 全链路钩子注入 `ErrSimulatePowerLoss`）真事务崩溃后启动恢复不变量验证（`target` 必存在且磁盘版本与 `state.json` 严格一致、恢复后可立即再次正常更新成功）；
>   - **Windows 真机集成测试**：真实 `win32.RecyclePaths`（`IFileOperation`）将安装目录/备份/快捷方式移入 Windows 回收站且个人配置目录完好；模拟用户点“否”与部分残留时 `apps.json` 条目 100% 保留；真实 `os.Open` 文件句柄无 DELETE 共享锁住旧目录触发步骤 A `E_DIR_LOCKED` 且旧版无损；复制测试二进制为不同路径真进程验证 `FindProcessesInDir` 不命中兄弟目录、`TerminateVerifiedProcesses` 目录不符拒绝杀；真 COM `IShellLinkW` 在临时目录验证快捷方式创建/读回/冲突不覆盖/取消勾选移回收站；同卷真实改名迁移与强制跨卷完整复制迁移（含回收失败保留旧目录）；M2 `extract` 真 7z 流水线 + M3 安装→带回更新→回滚全链路后端集成测试通过。
>   - 全仓库 `go vet ./...`、`go tool viva vet ./...`、离线全量 `go test ./...` 与纯后端 Linux 交叉 `go vet` 全部 0 告警通过。
> - **M3 测试抓出并已修复的生产边界 bug（已同步正文勘误）**：
>   1. **`keep_backup=false` 时旧 `backup` 残留导致步骤 A 改名失败**：用户关闭保留备份后磁盘仍留有上次 `backup` 非空目录，原代码只在 `keep_backup=true` 时才把旧 `backup` 移去 `prevPurge`，导致 `os.Rename(target, backup)` 在 Windows 报 `Access is denied`。已改为只要旧 `backup` 存在一律先腾位到 `prevPurge`（§10.6.3 步骤 1 已补充说明）。
>   2. `ExecuteInstallSwap` 旧版本备份元数据原完全依赖调用方传 `OldInstall`，漏传会丢 `BackupTag`；已加从 `state.json` 自动兜底读取旧记录。
>   3. `NormalizeExePath` 剥 `\\?\UNC\` 前缀时漏保留 UNC 双反斜杠 `\\`（导致与常规 UNC 路径比较不一致），已修正为 `\\?\UNC\` → `\\`。

### M4：完整 UI 集成与打磨

- 按 `ui-design.html` 视觉与交互规范实现三页签全部页面与所有对话框：
  - 软件列表（列表/网格、`main_view_mode` 持久化、摘要卡点击筛选、底部详情折叠/展开、`…` 菜单全项）。
  - 添加/编辑对话框（名称锁定与恢复项目名、最终路径实时预览、高级选项折叠、`测试匹配`、外部修改冲突提示、保存后目录变化三选一衔接）。
  - 根目录确认树窗口（Tauri/Electron/Inno 预览、顶层忽略动态显隐、落地预览、收起保留任务与 `去确认` 重开）。
  - 任务与日志页（活动任务卡、进度与阶段、去确认/取消、历史记录筛选、textview 日志与一键复制已脱敏诊断信息）。
  - 设置页（四卡片、测试连接三段结果、Token 与代理密码安全存储、解包工具检测与浏览指定、配置目录与编辑器打开按钮）。
  - 全局横幅（7z 缺失、配置外部语法错误保留旧配置、限额与崩溃恢复）、关窗任务确认与托盘、单实例唤起、深/浅主题。
- 交付：`go tool viva vet`、`app.NewDriver` 交互测试、`vivahead` 布局检查（三档窗口尺寸）全过；对照 `ui-design.html` 逐页人工走查一致。

> **M4 验收记录（2026-12-30 真机与离屏真实渲染全量通过，进入 M5 门槛达成）**：
> - **架构与工程结构（§3.1 依赖硬规则）**：
>   - 新增 `internal/app` 应用服务层（`service.go` / `checks.go` / `settings.go` / `tasks.go` / `view.go` / `ui_api.go` / `util.go` / `platform_shim.go`）：编排 `config`/`state`/`secrets`/`netx`/`github`/`download`/`tools`/`extract`/`install`/`win32`，**绝不 import `vivaui/viva/ui`**；worker 只更新服务内部线程安全状态，通过 `ServiceCallbacks{OnDiscrete, OnProgress}` 回调（支持 `SetCallbacks` 原子加锁替换）由 UI 桥接到窗口 `Delivery.Post` / `PostLatest`（每个 `taskID` 独立 `Latest` 槽，终态先 `Post` 刷新快照再 `Release`，全部处理 `Post` 返回值）。
>   - 新增 `internal/ui` Viva 界面层（`root.go` / `model.go` / `theme.go` / `backend.go` / `page_apps.go` / `page_tasks.go` / `page_settings.go` / `modal_app_edit.go` / `modal_tree.go` / `modal_confirm.go` / `modal_release.go` / `selftest.go` / `headless.go`）：定义 `Backend` 接口（由 `*app.Service` 完整实现并有编译期断言）供 UI 唯一调用；**UI 不直接 `exec.Command`、不直接写 `config.toml` / `apps.json`**，原生目录/文件选择器统一走 `ui.After` + `vapp.OpenDirectory` / `OpenFiles`（`.exe` 过滤器）且用户取消静默返回。`internal/ui` 仅依赖 `internal/app` 与 `internal/domain` 及 Viva 包。
>   - 新增正式入口 `cmd/ghstash/main.go`：`singleinstance.SingleInstanceWithOptions`（固定 GUID；显式自定义 `dataDir` 时附加目录哈希便于隔离测试，`AllowForeground: true`，`!primary` 直接退出、`del.Post` 回主窗口 `restoreFromTray`）、`data` 目录无写权限时打开阻断式说明窗（不静默退回 `%APPDATA%`）、`desktop.OpenWindow`（`1120×720`，最小 `920×650`，深/浅主题持久化 `state.ui.theme` 与 `main_view_mode`）。
> - **功能覆盖对照 §15 M4 清单全部落地**：
>   - **软件列表页**：搜索（含 `Ctrl+F` 快捷键 `RequestFocus` 聚焦）+ 状态下拉筛选 + `ui.Choice` 列表/网格切换（保持选中项/搜索词/筛选，`main_view_mode` 写入 `state.json`）；四宫格紧凑横向摘要筛选卡（44–46px 高、当前筛选高亮边框、点击切筛选，`需处理/异常` 严格按 4 类口径计数）；列表视图（34px `surf2` 表头 + `ui.List` 虚拟化富行，表头与行共用 `computeColumns` 纯函数列宽严丝合缝，名称锁定锁图标、等宽版本/路径省略、细边框徽标+进度条、左侧 2px 选中指示条、`…` 与 `ui.ContextMenu` 右键共用 `BuildAppMenuItems`）；网格视图（`ui.List` 每行 N 卡虚拟化紧凑小卡，目标宽 `122px`、固定 `102px` 等高卡、单卡面积约为旧卡片 1/4、选中仅改边框颜色与底色零位移）；底部详情区列表默认展开、网格默认一行摘要可展开，KV/校验方式/主程序/匹配资源/上级位置/带回文件/错误码与建议展示，`启动`/`打开目录` + `更多操作 ▾` 分层菜单；双空态（无条目引导含打开 `apps.json` 目录按钮、筛选无匹配一键清除筛选）。
>   - **添加/编辑软件弹窗**：URL 规范提示与名称自动跟随/手改锁定/小锁图标/`恢复项目名` 解锁；安装位置跟随全局或覆盖 + `浏览…` + 最终目标路径实时预览；高级选项折叠（预览版/架构/包优先级/解包器/包含与排除关键词/带回/额外保留路径/启动文件/便携 `PORTABLE_EXECUTABLE_DIR`/开始菜单与桌面快捷方式/备注）；资源匹配预览（`测试匹配` 点击触发不自动请求 API、异步 worker + `del.Post` 代次防慢响应覆盖、唯一命中/多候选同分单选建议关键词重测/无匹配提示、排除统计）；同名与目标目录冲突内联预检 + 服务层二次校验；保存后若已安装目录变化弹「改名三选一」（初始确认禁用、选项后才可点、`返回编辑` 回原草稿、Esc 不保存名称），移动文件夹在后台 worker 执行成功后写 `apps.json`；`apps.json` 外部冲突支持「合并并保存 / 重新加载磁盘版本」。`inject_portable_env` 已加入 `AppEntry` 并在 `LaunchApp` 时注入 `PORTABLE_EXECUTABLE_DIR`（`win32.LaunchApp` 支持 `extraEnv` 可选参数）。
>   - **根目录确认树窗口**：真实懒加载 `ui.Tree`（子分支 `Loading=true` 后台只读一层 `ListTreeChildren` 后 `del.Post` 插入，先声明后读 `Toggled`/`Chosen` 且 chevron 点击只展开不误选）；线性文件夹图标 + 右侧项数/exe 数；右侧直接文件列表（主程序候选/卸载程序/运行库安装器/动态库标签）与校验条；选中总根动态显示顶层忽略复选框、选中子目录切换说明盒；落地预览（前 18 项预览与空目录警告）与 `root_pattern`/`payload_rule`/忽略项数预览；`取消安装` 终止任务并触发临时目录清理，`确认根目录并安装` 投递选择恢复 worker 并把确认规则 Merge 写回 `apps.json`；Esc/遮罩/叉号被动收起仅 `open=false` + 提示 Toast（含 `ShowAction` 一键「去确认」/「撤销」的 Toast 动作），任务保持 `waiting_root` 不占并发名额。
>   - **运行占用 / 非空目录 / 内层载荷 / arm64 / 卸载 / 回滚 / Release / 其他确认弹窗**：运行占用进程表 + 二次确认勾选后才可点强制结束；非空目录前 20 子项与三种处理选择；内层组件单选（标运行库依赖警示）与 ARM64 用 x64 确认；卸载逐项路径大小与 `%APPDATA%` 保留说明、大体积原生确认提示、`仅移除条目（保留文件）` 二段确认；回滚当前/备份版本双卡片、备份大小、不可回滚原因禁用；Release 用 `ui/markdown` 渲染本地缓存正文并支持链接点击打开浏览器、立即更新；批量更新统一确认列表；设置未保存离页三选、外部冲突合并三选、简单确认框与候选详情只读可复制文本框；关窗三按钮确认（`最小化到托盘继续` / `取消任务并退出` 限时等取消与 swap 完成再 `a.Quit()` / `继续留在本工具`）。
>   - **任务与日志页**：活动任务卡（标题、状态徽章、按状态分层的去确认/去处理/取消按钮，`swap` 禁取消带 tooltip，`下载 → 校验 → 解包 → 确认/替换` 步骤条，`waiting_root` 黄色静态整条的进度条与不伪造百分比的进度展示，实时速度/字节数文本）；历史记录三种筛选（全部/仅失败与取消/仅安装更新）与重试按钮；底部结构化错误卡（错误码+阶段+建议）+ `textview` 只读可选复制日志视图（固定行高与增量 Revision）+ 一键复制已脱敏诊断信息与打开日志目录。检查成功不写历史、自动检查失败只更新徽章、手动检查失败写历史（`app` 测试断言通过）。
>   - **设置页**：四张卡片置于 `ui.Scroll` + **固定在视口底部的通栏 1px 分隔线保存栏**（脏状态检测、放弃更改、保存设置仅在有改动时点亮实心主按钮）；代理三模式（仅 `custom` 显示地址与独立可选密码框）、Token/代理密码 Secure 框不回显明文、保存后密码框清空并转存 Windows 凭据管理器、清除 Token 二次确认；`测试连接` 用未保存表单参数构建临时隔离 Transport 后台探测并经 `EvProbeDone` 回填三项带耗时与详情的 ✓/✗ 列表；三工具手动覆盖输入/`.exe` 浏览/清除/复制生效路径与 `重新检测` 异步刷新；`data\` 只读路径与复制、文件/基线大小统计、配置目录与记事本打开按钮、日志保留天数（1–365 校验）与缓存清理二次确认（只清 `release-notes`/`releases` 缓存文件不动基线/安装/备份，测试断言）。所有原生对话框取消不报错。
>   - **全局横幅、托盘、外部监听与主题**：按优先级排序且默认最多同时显示 2 条 + 折叠计数展开（`data` 写权限阻断、配置语法错误保留内存有效配置+打开所在目录/记事本+暂不提示、7z 缺失引导、启动崩溃恢复提示+查看日志、仅在遇到限额后出现的配额横幅+去配置 Token、监听降级手动重载提示）；顶栏青绿圆角网络状态胶囊（点击切设置页并滚动定位高亮网络卡片）与主题切换；`config.DirectoryMonitor`（300ms 防抖 + 自写回声过滤）监听外部修改并热重载 Transport/并发数/工具路径，设置页有未保存修改时提示外部冲突不覆盖草稿；托盘 `AddStatusItem`（自绘 32×32 线性箱图标 RGBA、实时任务数 tooltip、`显示主窗口`/`检查全部更新`/退出菜单、退出前 `Remove()` 无死图标），无任务点 X 直接退出不留托盘、有任务拦截 `WM_CLOSE` 弹三按钮确认。
> - **静态检查与测试（全部通过）**：
>   - `go vet ./...`、`go tool viva vet ./...`、`go vet -tags vivahead ./...` 全部 **0 告警**；纯后端包（`domain`/`config`/`state`/`netx`/`github`/`download`/`tools`/`extract`/`install`/`win32`）`GOOS=linux CGO_ENABLED=0 go vet` 交叉检查通过。
>   - **全仓库测试**：`CGO_ENABLED=0 go test ./...` 与 `CGO_ENABLED=0 go test -tags vivahead ./...` **16 个包全部通过**（测试环境 `TEMP`/`TMP`/`GOTMPDIR` 指向 D 盘真实 NTFS 目录，规避沙箱 `Z:\TEMP` 对 `.exe` 的拦截）。
>   - **`app.NewDriver` 真实交互测试（`internal/ui/driver_test.go` 9 个 Driver 测试 + 2 个纯逻辑测试全过）**：①添加弹窗真实键盘输入 URL → 自动名 → 手改 `MyTool` 锁定 → 改 URL 保持 → `恢复项目名` 解锁回新仓库名 → `仅保存` 写库；②列表/网格切换保持选中、搜索、筛选与 `main_view_mode` 持久化，点 `更新` 按钮精确触发 1 次更新回调不串扰，方向键导航不触发安装；③改名三选一初始禁用点击无效 → 选 `保留旧文件夹` 后可确认且不移动目录 → Esc 关闭不保存名称变更；④根目录弹窗 Esc 收起后任务仍 `waiting_root` 且不发取消 → `去确认` 重开 → 点 `取消安装` 后任务取消且 `CancelTaskForApp` 清理被调用；⑤确认根目录投递参数与真实 `DisclosureID` chevron 懒加载展开；⑥菜单分层与详情更多操作 Release/复制、网络定位高亮；⑦设置未保存切页三选与外部冲突合并保存；⑧关窗拦截最小化到托盘不取消任务、无任务直接放行；⑨worker `PostServiceEvent` 经 `del.Post` + `Pump` 真实弹 Toast。
>   - **`vivahead` 离屏真实渲染布局与命名检查（`internal/ui/headless_layout_test.go`）**：用 `headless.Open` 在真实 D3D11 + Windows 文本引擎下对 **35 个场景**（列表/网格/详情展开与收起、多条横幅优先级折叠与展开、7z 缺失、空态、菜单展开、任务日志、设置默认与自定义代理探测结果、表单各态、改名、根树总根/子目录懒加载、运行占用默认与二次确认、非空目录、内层载荷、卸载与仅移除条目、回滚、Release Markdown、批量更新、未保存、关窗确认、浅色主题三页）在 **`920×650`、`1120×720`、`1600×900` × 深浅两套主题** 下共 **210 个组合**，以独立子进程隔离全部通过 **`Expect("layout","clean")` 与 `Expect("named")`**（菜单展开态对框架内部 `scroll.Offset` 文本位移 quirk 精准豁免 `spill` 并对其余 `CheckLayout` 项零容忍）；每个弹窗场景额外断言弹窗独有内容文本在绘制快照中确实存在（防“弹窗未画只测背景页”假阳性）。
>   - **真实 GUI 窗口自测（`go tool viva build` 产物 `dist\ghstash.exe -selftest`，PE `Subsystem=2` Windows GUI 无控制台子系统，`CGO_ENABLED=0`）**：在真实 D3D11 桌面窗口与 Windows 事件循环上 **8/8 全部通过（耗时约 0.79s，退出码 0）**：初始化完成与首屏绘制（3 工具检测完成）、深↔浅主题真实重绘、表单名称自动跟随与真实 `apps.json` 落盘、`config.toml` 注释保留且无密钥明文、三页签导航、**真实托盘最小化 `Hide()` → 隐藏期间 `del.Post` 闭包仍执行 → 恢复显示 `Hidden=false`**、真实 `WM_CLOSE` 关窗退出且托盘图标移除、窗口销毁后 `del.Post` 返回 `false`。
>   - **服务层后端全链路测试（`internal/app`）**：用内存 `RoundTripper` 模拟 `api.github.com` Release 列表 + ETag 304 + 附件 CDN（无外部网络依赖）配合真实本机 `7z` 跑通「新建条目 → CheckApp 缓存正文/ETag → 下载与 SHA-256 校验 → 根确认会话目录懒加载与预览 → 确认子目录根安装并泛化 `Root-*` 规则写回 `apps.json` → 二次更新规则零弹窗复用并带回用户改过的配置与新增笔记 → 备份生成 → 本地回滚恢复原版本 → 移入回收站卸载移除条目」完整闭环；外加非空目录 `backup_dir` 与 `back_to_form` 路由、下载中取消清理临时目录、真实子进程占用强杀后继续更新且重建 staging 带回配置、下载失败恢复原预改名目录、卸载原生取消/部分残留、无备份回滚失败历史、`RunCheckAll` 并发互斥与取消、未 Initialize 并发快照安全、凭据不落 TOML 与冲突合并。`internal/app` 覆盖率 **80.2%**；§14.1 核心包覆盖率全部 ≥80%（`domain` 87.7%、`config` 82.7%、`state` 80.3%、`secrets` 94.6%、`netx` 87.0%、`github` 82.6%、`download` 85.9%、`tools` 84.9%、`install` 81.9%，`rootrule.go` 88.4%）。
>   - **对照 `ui-design.html` 视觉人工走查（基于离屏真实渲染 PNG 逐页审查）**：石墨/暖纸灰表面、青绿主色、细边框文字徽标、4px 圆角、1.5px 线性图标、紧凑摘要条、网格等高与选中零位移、详情常用动作分层、设置底部固定保存栏均与原型一致；走查中修正了 Radio 卡片文字居中（`RadioBase` 默认 Center）、软危险按钮改为规范实心 `#c42b1c` 白字、禁用主按钮青绿误导改为中性灰、菜单项宽度、根树弹窗高度压页脚等问题（详见 §11.9 M4 补充条目）。
> - **M4 测试与真窗抓出并已修复的生产 bug（已同步正文 §11.9 与相关章节）**：
>   1. **启动首帧空指针崩溃（真窗自测首跑抓出）**：`Initialize` 在后台 goroutine 执行前窗口首帧已调用 `NetworkStatusLabel` 读取尚未创建的 `s.gh` 导致 panic；改为 `NewService` 构造即用默认设置初始化网络三件套，`netMu` 保护热重载与读取，补未初始化并发读取回归测试。
>   2. **非空目录「返回修改安装位置」死路**：`waitForUserDecision` 把 `back_to_form` 与 `cancel` 一并提前返回 `context.Canceled`，使 `runInstallWorker` 永远走不到 `case "back_to_form"`；已修复并由场景测试验证发出 `edit_install_root` 事件且原目录不动。
>   3. **非空目录子项计数多算 1**：`InspectNonEmptyDir` 把被扫描目录自身计入 `DirCount`（1 个文件的目录显示 2 个子项），已跳过根节点自身。
>   4. **等待内层组件/arm64 的任务被误标为等待根目录**：`tasks.go` 原把 `payload`/`arm64_fallback` 会话的 `WaitKind` 统一写成 `root` 导致 UI 走错弹窗，已保留原会话种类并按类型显示「去选择 / 去确认」；`SessionKindArm64X64` 菜单与视图标签同步细化。
>   5. **卸载用户取消提示不友好**：回收站确认框点「否」原本被包成 `E_UNINSTALL_PARTIAL` 警告，现映射为 `info`「已取消卸载，本地文件与列表条目保持不变」，保留 `install` 已写入的 cancel 历史不重复写。
> - 保留至 M5 的人工目检项：微软拼音候选框位置与上屏手感、125%/150% DPI 缩放目视、真实物理鼠标拖窗流畅度、用户在资源管理器最小化状态下手动关窗到托盘体验。

### M5：验收加固与发布

- 执行 §14.4 真实 GitHub 样本端到端回归矩阵与故障注入测试。
- 连续运行稳定性：启动自动检查 + 多次批量检查 + 并发安装 3 个大包，检查内存无持续增长（无 goroutine 泄漏，任务结束后 goroutine 数回落到基线附近）。
- 图标资源与元数据打包（`go tool viva build` 生成带 `.ico` 图标、`windowsgui` 无控制台子系统的发布 exe）；编写一份简短的 `README.md` 用户说明（存放位置 `data\` 结构、纯解包不注册服务/文件关联说明、配置示例与常见问题）。

> **M5 验收记录（2026-12-30 本机自动化门控全部通过，M5 完成）**：
> - **真实 GitHub 样本抓取与哈希复核**：固定 tag 样本通过 `GHSTASH_M5_FETCH=1` 用 `netx` + `download.Downloader` 真实拉取并缓存到本地目录（后续矩阵测试由本地缓存 `RoundTripper` 回放真实 Release JSON 与资产字节流，支持 ETag 304 与 Range，测试过程不依赖外网稳定性，且每个包体均独立复算 SHA-256）：
>   - `BurntSushi/ripgrep` `16.0.0` → `ripgrep-16.0.0-x86_64-pc-windows-msvc.zip`（1,782,487 B，SHA-256 `f418ae83…3931`，与官方 digest 一致）
>   - `junegunn/fzf` `v0.77.0` → `fzf-0.77.0-windows_amd64.zip`（2,664,830 B，SHA-256 `1b2336e0…2dfc`，与官方 digest 一致）
>   - `pot-app/pot-desktop` `3.0.7` → `pot_3.0.7_x64-setup.exe`（34,105,974 B，作者未提供 digest 按大小校验并记录独立 SHA-256 `0a6ac530…bc56`）
>   - `jgraph/drawio-desktop` `v33.0.9` → `draw.io-33.0.9-windows-installer.exe`（146,514,816 B，SHA-256 `6f5ade63…3fb`）、`draw.io-arm64-33.0.9-windows-arm64-no-installer.exe`（129,021,344 B，SHA-256 `438e136f…9be`）、`draw.io-33.0.9-windows.zip`（183,701,726 B，SHA-256 `699fe8b0…6b`）均与官方 digest 一致
>   - `mpvnet-player/mpv.net` `v7.1.2.0` → `mpv.net-v7.1.2.0-setup-x64.exe`（38,021,649 B，SHA-256 `d9ad12a9…7be`）
>   - 样本清单与资产列表归档于 `ghstash/testdata/m5-acceptance/`（`m5-real-samples.json`、`m5-fetch-summary.txt`）。M2 的 Notepad++ NSIS 3 与 WiX Burn Bundle（`dark` → `.msi`）真实样本快照已归档 `ghstash/testdata/m2-real-snapshots.json`。
> - **§14.4 服务层端到端回归矩阵（`TestM5RealGitHubMatrix`，7/7 子测试 PASS，耗时约 40s）**：走完整 `Service` 安装/更新 worker（预检→检查→下载→解包→根/载荷确认→规则写回→干净暂存与带回→事务替换→快捷方式与状态更新→统一历史）：
>
>   | 子测试（样本） | 关键实测结果 | 结果 |
>   |---|---|---|
>   | 单层 zip 去外壳（`ripgrep`） | 确认 `ripgrep-16.0.0-x86_64-pc-windows-msvc` 子目录泛化出 `root_pattern="ripgrep-*"`，安装根直接含 `rg.exe` 不多套版本目录；二次更新 **0 次等待弹窗** 且路径不变 | PASS |
>   | 平铺 zip（`fzf`） | 选总根 `"."` 得到 `root_pattern="."`、忽略清单 0 项，安装根直接含 `fzf.exe` | PASS |
>   | Tauri NSIS（Pot 3.0.7） | 建议忽略含 `$PLUGINSDIR`；勾选 `$PLUGINSDIR`/`$TEMP`/`uninstall.exe` 后安装根干净只有 `pot.exe` 与资源，无插件/WebView2/卸载器混入；二次更新 **0 次等待弹窗** 且 `$PLUGINSDIR` 不复发 | PASS |
>   | Electron NSIS（draw.io 33.0.9） | 只解 `$PLUGINSDIR/app-64.7z`（不碰其他架构载荷），`payload_rule="$PLUGINSDIR/app-64.7z"` 持久化；安装根直接含 `draw.io.exe` 与 `resources/app.asar` 且无 `$PLUGINSDIR`；更新清除旧二进制标记残留、带回用户 `.txt`，**0 次等待弹窗** | PASS |
>   | Electron 便携 `no-installer.exe`（draw.io arm64 便携） | 该固定 Release 只提供 arm64 的便携 `no-installer.exe`，按资产真实架构以 `arch=arm64` 纯解包（绝不执行软件本体）；自动定位内层载荷 `payload_rule="$PLUGINSDIR/app-arm64.7z"`、`root_pattern="."`、主程序 `draw.io.exe` 落地，无 `$PLUGINSDIR`/`$TEMP` 混入；二次更新复用规则 **0 次等待弹窗**。`useZip`（`app-64.zip` 替代 `.7z`）与 `$TEMP` 子目录高亮分支由 `internal/extract/pipeline_test.go`、`rootrule_test.go` 专项单测覆盖并通过 | PASS |
>   | Inno Setup（mpv.net v7.1.2.0） | 路由 `innounp` 优先（`ConfirmedExtractor="innounp"`），建议根 `{app}` 泛化为 `root_pattern="{app}"`；安装根直接含 `mpvnet.exe` 不多套 `{app}` 目录；二次更新 **0 次等待弹窗** | PASS |
>   | 包优先级与异常矩阵综合 | `archive_first` 选 zip、`exe_first` 选 NSIS exe、`archive_only` 无 zip 报 `E_NO_ASSET` 且徽章/预览均提示「只用压缩包」绝不偷选 EXE；多架构同名正确选 x64；同分多候选报 `E_ASSET_AMBIGUOUS` 且状态「需选规则」主按钮「去设置」；空 Release 显示「无正式 Release」；仅预览版显示「仅有预览版」、开启包含预览版后命中 `v3.0.0-beta.1`；404 映射 `E_REPO_NOT_FOUND`、主按钮「查看原因」，手动失败写历史而自动失败不写历史；空间预算注入 `E_DISK_SPACE` 后失败写历史、旧 `v1` 版本与目录（含用户配置）100% 不变且临时目录清空，恢复预算后更新到 `v2` 成功并正确带回 `config.ini`/`mydata.json`、写入 `LastCarriedFiles` 与详情带回摘要 | PASS |
>
> - **故障注入矩阵（`GHSTASH_M5_FAULT=1`，全部 PASS，连续两轮通过）**：
>   - **下载 50% 取消（`TestM5FaultDownloadHalfCancel`）**：慢速流（约 3.2 MB/s）下载到 53.1%（6,684,672 / 12,583,270 B）调用 `CancelTask` 返回 `true`（不在 swap 临界区），任务写 `result=cancel` 历史并发出「已取消」事件，`.ghstash-dl-*` 清空，旧版 `v1` 磁盘 `VERSION.txt` 与 `state.json` 版本保持不变。
>   - **真实子进程硬杀模拟断电（`TestM5FaultProcessKillSwapRecovery`，4 个断电点全 PASS）**：独立子进程 `exec.Command` 启动后在 `prepared_beforeA` / `old_moved_beforeB` / `new_placed_afterB` / `stateCommitted_beforeCleanup` 四个 `SwapHooks` 点落盘就绪标记并永久阻塞，父进程 `Process.Kill()` 强杀（确保不执行任何 Go defer，残留 `tx-*.json` journal 恰好 1 份，事故现场分别呈现 `v1`、空目录、`v2`（未写状态）、`v2`）。随后在同一 `dataDir` 新建 `Service.Initialize` 重启恢复：全部恢复使磁盘 `VERSION.txt` 与 `state.json` `InstalledTag` 严格一致，journal 清零，并给出对应中文恢复提示（断电写状态前恢复时发出「检测到上次更新中断/写入状态前中断，已自动恢复原有版本」）。
>   - **锁文件制造改名失败自动回滚（`TestM5FaultLockedDirRenameRollback`）**：`os.Open`（无删除共享）锁住已装目录内 `locked.dat` 后发起 `v1→v2` 更新，更新返回 `level=error` 失败；释放句柄后核对 `InstalledTag` 仍为 `v1`、旧目录 `VERSION.txt`/`locked.dat` 内容完全未动、无 `.ghstash-dl-*`/`.ghstash-staging-*` 残留；随后立即重试更新一次成功到 `v2`。
> - **连续运行稳定性（`TestM5StabilityGoroutineAndMemory`，连续两轮独立运行均 PASS）**：12 个条目（3 个约 20 MiB 随机内容大包 + 9 个小包），开启 `AutoCheckOnLaunch` 启动自动检查 + 预热后测稳态基线，再跑 5 轮手动批量检查 + 1 轮自动检查路径 + 3 轮 `MaxParallelInstalls=3` 的并发 3 大包更新（每轮均严格核对 3 个任务 `EvTaskFinished` 均为 `success` 且 `CurVersion=="v1"`）：
>
>   | 采样点 | goroutines | HeapAlloc (MB) |
>   |---|---|---|
>   | 预热后稳态基线（GC + FreeOSMemory） | 2 | 61.42（首轮运行 61.41） |
>   | 6 轮批量检查后 | 2 | 61.75（首轮运行 61.77） |
>   | 并发 3 大包第 1 / 2 / 3 轮结束 | 2 / 2 / 2 | 61.46 / 61.51 / 61.52（首轮运行 61.45 / 61.51 / 61.52） |
>   | 收敛后最终 | **2**（较基线 **+0**，阈值 ≤ 基线+10） | **61.52**（较基线 +0.10 MB，远小于 +32 MB 阈值，第 3 轮与第 1 轮差仅 +0.06 MB） |
>   | `Shutdown` 后 | 2（测试框架主协程） | — |
>
> - **M5 加固测试抓出并已修复的生产 bug（全部有回归测试）**：
>   1. **并发安装共用上级目录时写权限探针互删误报 `E_PERMISSION_DENIED`**：`filex.TestDirWritable` 原来只用进程 PID 命名 `.write-test-<pid>`，同一进程 3 个并发任务对同一父目录做写权限预检时互相删除对方探针文件。已改为 `.write-test-<pid>-<8位随机hex>`（`O_CREATE|O_EXCL` 碰撞只换名重试绝不删他人文件），新增 32 并发 × 5 轮 `TestDirWritableConcurrentSameDir` 单测验证零失败零残留。
>   2. **冷启动秒点安装误报「未找到完整 7-Zip」**：`Service.SevenZipReady()` 在首次探测缓存尚未写入时返回默认 true，而 `runInstallWorker` 预检用 `ToolStatuses()` 占位快照（`Ready=false`）直接报错退出；加上 `SaveSettingsForm` 又并发触发一次 `RefreshToolsAsync`，启动后几百毫秒内点安装极易误报缺 7z。已改为预检发现 `!tp.SevenZipReady` 时先以任务上下文执行一次有界（20s）同步 `s.tools.Refresh` 再判定，并给 `StatusCache.Refresh` 加 `refreshMu` 串行化外部探测进程，原子替换缓存时不覆盖上次有效快照。
>   3. **错误/取消分支临时目录清理遗漏**：`runInstallWorker` 在空间预算超限返回分支只清了 staging，没清 `.ghstash-dl-*` 与解包 `workRoot`；arm64 回退取消、进程占用取消分支也缺完整清理或漏还原预检改名的非空目录（`.pre-ghstash-backup-*`）。已在 `runInstallWorker` 内加统一 `defer` 兜底清理（清理 `.ghstash-dl-<id8>`、`.ghstash-staging-<id8>`、`workRoot`，并在 `finalErr != nil` 时幂等执行 `restorePreRenamedDir`）并补齐空间超限分支 `cleanupCtx` 调用。
>   4. **长跑内存隐患：`logBufs` 按 taskID 永久累积**：原只限制单任务 400 行，任务 ID 维度不回收。已加 `logOrder` FIFO，内存日志缓冲最多保留最近 64 个任务（每个仍 ≤400 行且拼接输出 ≤64 KiB；已完成任务日志已写入 `state.json` 历史 `TaskLog`），新增边界单测覆盖。
>   5. **测试断言口径修正（不放宽真实标准，反而加严关键项）**：`assertNoGHTempDirsLeft` 原先禁止一切 `.ghstash-*`，把 `KeepBackup=true` 正常保留用于回滚的 `.ghstash-backup-<id8>` 误判为垃圾——改为严格清理 `.ghstash-dl-*`/`.ghstash-staging-*`/`.ghstash-extract-*`，回滚备份单独通过 `LastBackupDir` 白名单与故障回滚场景断言；压力测试原先只看任务从 `TaskSnapshots` 消失（失败消失也算 ok），已改为必须收到对应 `taskID` 的 `EvTaskFinished` 且 `Level=="success"`、`CurVersion=="v1"`。
> - **覆盖率（§14.1 ≥80% 全部达标）**：`domain` 87.7%、`config` 82.7%、`state` 80.3%、`secrets` 94.6%、`netx` 87.0%、`github` 82.6%、`download` 85.9%、`tools` **85.0%**、`install` **81.8%**，M4 新增的编排服务层 `internal/app` 覆盖率 **81.0%**（离线默认测试集口径）。
> - **全量静态与离线回归**：`gofmt -l` 无输出，`go vet ./...`、`go tool viva vet ./...`、`go vet -tags vivahead ./...` 全部 0 告警；纯后端包（含 `filex` 与 `win32` stub）Linux 交叉 `go vet` 通过；`CGO_ENABLED=0` 下 `go test ./...`（14 个测试包全 ok）与 `go test -tags vivahead ./...`（含 UI 交互 Driver 测试与 210 组合离屏真实渲染 `layout clean`+`named`）全部通过。
> - **图标、元数据、发布构建与 `README.md`**：
>   - 生成品牌图标 `assets/app.png`（256×256 4x 超采样抗锯齿，青绿 `#2a766f` 圆角底 + 白色包裹线性图形）与多尺寸 `assets/app.ico`（`winpkg.EncodeICO` 生成，`winpkg.LoadIcon` 校验通过）；运行时窗口图标与托盘图标通过 `internal/ui/icon.go` `//go:embed` 内嵌非预乘 RGBA 设置到 `app.Config.Icon` 与托盘 `StatusIcon`。
>   - `viva.toml` 配置 `[app] icon = "assets/app.ico"` 与 `[windows] publisher = "ghstash"`。`go tool viva build -o dist/ghstash.exe ./cmd/ghstash` 构建产物 **15,173,120 B（14.47 MiB）**，PE 解析确认 `Subsystem=2`（Windows GUI 无控制台子系统）、`.rsrc` 资源根同时含 `RT_ICON(3)`、`RT_GROUP_ICON(14)`、`RT_VERSION(16)`，UTF-16LE 版本字符串 `GhStash` / `0.1.0` / `ghstash` 均嵌入。
>   - 对发布版 `dist/ghstash.exe` 直接运行 `-selftest`：退出码 0，JSON 报告 `all_passed=true`（7 项检查全 ok：真实窗口 D3D11 绘制、深浅主题切换重绘、添加表单自动名与 `apps.json` 落盘、`config.toml` 注释保留且无明文密钥、三页签切换、托盘 Hide 期间 `del.Post` 执行并恢复显示、关窗后 `del.Post` 返回 false；另 `post_after_close_refused=true`、`tray_item_removed=true`，耗时 789ms），归档于 `testdata/m5-acceptance/m5-release-selftest.json`。
>   - 已编写 `ghstash/README.md`：纯解包不运行安装器、不注册服务/文件关联/卸载项、单实例与托盘关窗行为、构建方法、三工具依赖与五级查找顺序、便携 `data\` 目录结构与同级临时/备份目录说明、安装/根规则泛化/基线带回/回滚/回收站卸载机制、`config.toml` 与 `apps.json` 完整示例与字段说明、Windows 凭据管理器密钥安全、FAQ，以及离线/M5 门控测试命令与沙箱临时盘注意事项。
> - **环境受阻与人工项如实说明**：当前沙箱注入的 `HTTP_PROXY`/`HTTPS_PROXY`（曾指向 `127.0.0.1:56785`）访问 `api.github.com` 返回 `Bad Gateway`，直连 GitHub 在样本抓取阶段可用（曾间歇出现进程被外部终止 `-1`，切换有效网络通道/重试后完整抓取并哈希复核通过）；因此矩阵测试设计为真实资产落盘缓存后离线回放，消除外网漂移。剩余只能由人在物理桌面完成的目检项未冒称自动化通过：微软拼音输入法候选窗位置与中文上屏、125%/150% DPI 缩放目视清晰度、物理鼠标拖动窗口流畅度，以及普通非沙箱 Windows 桌面双击首启体验。


### M5 后增补与收口记录（2026-12-30，单体 EXE 直通 + 双日志落盘 + 门控离线复跑）

> 本段为 M5 完成后的增量改动与收口记录，同样属于定稿基线的一部分：

1. **新增「单体 EXE 直通（不解包）」模式（单软件高级选项）**
   - 取值与双向联动：包类型优先级新增 `exe_only`（「只选单体 EXE（不解包）」），解包器新增 `none`（「不解包（单体 EXE 直通）」）。两者**双向联动**：选任一侧自动同步另一侧；切回普通选项时包类型回 `""`（跟随全局）、解包器回 `auto`。
   - 数据层归一：`domain.NormalizeAppEntry` 与 `config.ValidateApps` 支持上述两个枚举值，并在手改 `apps.json` 只写一个字段时自动补齐另一个；显式非直通 `package_preference` 优先于残留 `extractor=none`（解包器归位 `auto`）。全局 `config.toml` 的 `package_preference` 不允许 `exe_only`（仅单软件可用，设置页下拉也未开放）。`AppEntry.EffectiveDirectExe()` 判断直通，`EffectivePackagePreference` 在直通时固定返回 `exe_only`。
   - 匹配规则：`MatchAssets` 在 `exe_only` 下只匹配 `.exe`，排除 `.zip`/`.7z`/`.msi` 并计入 `pkg_pref` 排除统计；`Web Setup`、`.blockmap` 等原有硬排除不变。仅压缩包无 EXE 时返回 `SubReason="exe_only_empty"`，列表详情与「测试匹配」均给出专属提示，绝不偷下压缩包。评分上 `portable` EXE 加分（+40），`setup`/`installer`/`install` 词 token 降权（-40）并在 `MatchPreviewResult.Warnings` 给出非阻断警告。
   - 安装执行（`internal/app/direct_exe.go` + `tasks.go`）：跳过 7z 能力预检与解包管线、免根目录确认；下载并做 SHA-256/大小校验后把 EXE 原样复制进干净 `.ghstash-staging-<id8>`（绝不运行），随后完全复用既有的纯净基线生成、基线对比用户非二进制文件带回、空间预算、进程占用检查与强杀二次确认、两步改名 + journal 原子交换、`SwapHooks` 状态落盘、快捷方式同步、回滚与回收站卸载。落地文件名默认 `<SanitizeDirName(name)>.exe`（保证上游资产名带版本号变化时启动路径不变），若 `launch_file` 指定了安装目录内相对 `.exe` 路径（如 `bin/tool.exe`）则按指定路径落地；非法路径（绝对路径、盘符、`..` 逃逸、非 `.exe`）在 `BuildAppEntryFromForm` 保存时直接拒绝。直通模式清空且不写 `RootRule`；从直通切回普通模式时 `PackagePreference` 恢复 `""`、`Extractor` 恢复 `auto`。缺 7z 时直通安装按钮仍启用，顶部 7z 缺失横幅文案同步说明直通不受影响。
   - 测试：`domain`/`config`/`github`/`app`/`ui` 新增定向测试；`TestDirectExeFullLifecycleWithout7z` 模拟缺 7z（断言外部工具进程调用增量 0）跑通安装→带回 `settings.ini`→更新 v2→手动启动→回滚 v1→无 EXE 专属提示→切回普通模式→非法 `LaunchFile` 拦截→卸载全链路；`TestDriverDirectExeDropdownLinkageAndSave` 用真实 Driver 鼠标点开两个下拉框验证双向联动与保存回显；`vivahead` 布局矩阵新增「添加软件弹窗_高级选项_单体EXE直通」场景，共 **36 场景 × 3 尺寸 × 2 主题 = 216 组合**全部 `layout clean` + `named` 通过。

2. **补齐 `data\state\logs\` 双日志落盘与 `log_retention_days` 清理（§12.3 落地）**
   - 新增 `internal/app/filelog.go` 与 `filelog_runner.go`：应用日志 `logs/app-YYYY-MM-DD.log`（启动初始化、事务恢复提示、外部配置热重载与语法错误、工具检测、批量检查汇总、安装/更新/回滚/卸载结果汇总）与单任务日志 `logs/task-<taskid>.log`（`appendTaskLog` 同步镜像全量任务行、外部解包器 `loggingRunner` 记录真实命令行参数/rc/耗时/stdout/stderr 尾部、`SwapHooks` 记录目录改名与状态提交步骤）。`OpenLogsDir()` 与设置页 `log_retention_days`（1–365 天，保存后热生效）现已具备真实消费者。
   - 安全性：统一经 `netx.Redactor` 脱敏（动态热更新当前 Token 与代理密码，Token 长度 <8 不字面替换），URL userinfo 整段替换、签名 query 参数脱敏，换行/控制字符压平，含前缀整行严格 ≤ 2 KB（UTF-8 边界安全截断）；`taskID` 文件名清洗拒绝路径分隔符与 `..`。
   - 资源与稳定性：短开短关零常驻句柄、零后台 goroutine；启动时清理 mtime 超过 `log_retention_days` 的旧日志（30 分钟节流），跳过活跃任务；`Shutdown` 关闭日志器。`HistoryEntry` 增加可选 `task_id`，`HistoryLog` 优先读完整落盘文件再回退内嵌 `TaskLog`。专项测试覆盖按天滚动、2 KB 整行上限、脱敏、超期清理跳过活跃任务、`Shutdown` 后无文件占用、`HistoryLog` 重启后从落盘文件读回超出内存 400 行上限的早期日志，以及真实 7z 安装产生含 `rc=0` 命令行与 swap 步骤的任务日志。

3. **仓库搬迁适配与 M5 门控离线复跑（2026-12-30 下午全绿）**
   - 仓库路径已迁至 `<repo-root>`；`internal/app/m5_real_samples_test.go` 的 `loadM5Manifest` 增加路径回退：当 `manifest.json` 中记录的旧绝对路径不存在时，按当前 `GHSTASH_M5_CACHE_DIR` 下的 `files/<key>/<asset>` 与 `releases/<basename>` 自动定位，保证缓存目录搬迁后无需重新抓取。
   - 清理 `dist/` 下遗留的 Stage 0 验证产物 `spike.exe` 与 `spike-headless.exe`，`dist/` 只保留正式 `ghstash.exe`（及其便携 `data/` 目录）。
   - 沙箱环境测试命令须同时设置 `CGO_ENABLED=0` 并将 `GOCACHE`、`GOTMPDIR`、`TEMP`、`TMP` 指向真实 NTFS 可写目录（如项目 `.gotmp\...`），规避沙箱对 RAMDISK `Z:\TEMP` 与默认用户 `go-build` 目录的访问拦截。
   - 复跑结果：M5 门控离线缓存回放 `TestM5RealGitHubMatrix`（7/7 子测试 PASS）、`TestM5Fault*`（下载 50% 取消、4 个断电点真实子进程硬杀 journal 恢复、锁文件改名失败回滚全部 PASS）、`TestM5StabilityGoroutineAndMemory`（接入落盘日志后 goroutine 基线 2 → 最终 2，HeapAlloc 稳定在 ~61.4→61.6 MB）全部通过；全仓库 `go vet ./...`、`go tool viva vet ./...` 与 `CGO_ENABLED=0 go test -tags vivahead ./...` 全绿。


4. **品牌定稿为 GhStash 并全面替换图标（2026-12-30，按全新工具处理）**
   - 命名与工程：品牌正式定为 `GhStash`；`go.mod` 模块改为 `github.com/qingyu910/ghstash`，`cmd/ghstash` 移至 `cmd/ghstash`，`viva.toml` 配置 `name="GhStash"`、`id="app.ghstash"`、`executable="ghstash"`、`package="./cmd/ghstash"`、`publisher="ghstash"`、`out="dist/ghstash.exe"`。按全新独立工具设计，**不保留任何旧 `ghstash` 兼容分支**（凭据 service 固定 `ghstash`、单实例新 GUID、临时目录前缀 `.ghstash-*` 精确单套白名单、环境变量 `GHSTASH_*`）。窗口标题、顶栏标题、托盘提示统一为 `GhStash`；`makeTrayStatusIcon` 兜底手绘图标配色同步为新品牌深岩蓝/冷白/青绿。
   - 图标：选用候选方案 10「雾蓝立体封箱」（深岩蓝圆角底 `#24333f` + 冷白顶面 `#eef3f5` + 雾蓝两侧 `#b7c7cf`/`#8ea4af` + 青绿封箱胶带 `#4fae9b`；候选对比页归档于外层目录 `ghstash-icon-options.html`）。原始矢量稿保存于 `assets/icon.svg`；Edge Skia 以 1024×1024 超采样渲染再 Lanczos 降采样为 256×256 PNG 写入 `assets/app.png` 与 `internal/ui/app_icon.png`，经 `winpkg.EncodeICO` 编码并通过 `LoadIcon` 回读校验生成 `assets/app.ico`（40,501 B，多尺寸最大 256px）。
   - 验证：`dist/ghstash.exe` 经 `go tool viva build` 构建（15,266,304 B），PE 解析确认 `Subsystem=2`（Windows GUI 无控制台）、资源根含 `RT_ICON(3)`/`RT_GROUP_ICON(14)`/`RT_VERSION(16)`，UTF-16LE 版本字符串 `GhStash`/`0.1.0`/`ghstash` 均嵌入；运行 `ghstash.exe -selftest` 退出码 0（`all_passed=true`）。全仓库 `go vet ./...`、`go tool viva vet ./...`、`CGO_ENABLED=0 go test ./...` 与 `go test -tags vivahead ./...`（含 216 组合离屏布局）全部通过。

## 附录 A：关键第三方 / Viva API 速查（按已调研的 `v0.7.1` 与 `v2.4.3` 源码记录，编码前用 `go doc` 复核签名）

| 能力 | 包与符号（已对照 v0.7.1 源码） | 关键备注 |
|---|---|---|
| 窗口入口 | `desktop.Run(config app.Config, page ui.PageConfig) error`（`ui/desktop`） | 传 `app.Config{Title, Width, Height, Delivery: del}` 与 `ui.PageConfig{View: m.page}`；窗口关闭后 `Run` 返回。 |
| 凭据管理 | `app.StoreSecret(service, account string, secret []byte) error`、`app.LoadSecret(service, account string) ([]byte, error)`、`app.DeleteSecret(service, account string) error`、`app.LoadSecretIfUnlocked` | Windows 凭据管理器；`*Async` 版本原生端仍同步执行，别当异步非阻塞用。 |
| 系统代理 | `app/proxy` 的 `SystemProxyContext(ctx context.Context, target *url.URL) (*url.URL, error)` | 注意第二个参数是 `*url.URL` 不是 string！走 WinHTTP，支持 PAC/WPAD 与静态代理；优先读环境变量代理；PAC 评估中不响应 ctx 取消，只能在 worker 调。 |
| 后台投递 UI | `del := &app.Delivery{}`；`del.Post(fn) bool`、`del.NewLatest() *Latest`、`del.PostLatest(slot, fn)`、`slot.Release()` | 离散事件用 `Post`；高频进度用每任务一个 `Latest` 槽位走 `PostLatest`（返回 void）；窗口关闭后 `Post` 返回 `false`。 |
| 外部目录监听 | `app.WatchDirectory(dir string, wake func()) (*app.DirectoryWatch, error)`；`watch.Changes(buf []string) DirectoryChanges`、`watch.Close()` | `DirectoryChanges{Names []string, Resync bool}`；`wake` 在后台 goroutine 调，不阻塞、不调 `Close`；在里面用 `del.Post` 回窗口线程读 `Changes` 比依赖 `OnWake` 干净（`OnWake` 每次按键也触发）。 |
| 单实例 | `singleinstance.SingleInstance(id, args, onLaunch)` / `SingleInstanceWithOptions(...)` 返回 `(claim *Instance, primary bool, err error)` | `!primary` 表示第二实例交接完成，`main` 直接退出；`onLaunch` 在独立 goroutine 跑，内部用 `del.Post` 回窗口线程唤起主窗口。 |
| 原生目录/文件选择 | `app.OpenDirectory(app.OpenDirectoryOptions{Title, InitialDirectory}) (string, error)`、`app.OpenFiles(app.OpenFileOptions{Title, Filters, AllowMultiple}) ([]string, error)` | 取消返回 `app.ErrCanceled`（`errors.Is` 判断）；在合适的非绘制上下文调用。 |
| 浏览器打开链接 | `app.OpenURL(target string) error` | 限制 `http`/`https`/`mailto` scheme；不可用于 exe。 |
| 禁用路径（陷阱） | `app.OpenPath(path string) error` | **拒绝目录、拒绝 `.exe`/`.lnk` 等扩展名**；打开目录用 `explorer.exe <dir>`，启动 exe 用受控 `exec.Command`。 |
| 列表 / 网格 / 树 | `ui.List(state *ui.ListState, n int, row func(ui.ListRow))`、`ui.Grid(minCell float32)`、`ui.Tree(state *ui.TreeState, n int, Label func(i int) string, Content func(i int))` | `List` 与 `Tree` 虚拟化（Tree 用扁平化可见节点切片 + `TreeNode{Depth, Branch, Expanded, Loading...}`）；`Grid` 非虚拟化（大数量用 `List` 分行套 Row 实现虚拟网格）。 |
| 表格（不用于主列表） | `ui.Table` / `TableSource` | `Cell(row, col) string` 只支持字符串，放不下按钮/进度条。 |
| 模态框 | `ui.Modal(open *bool, title string, spec ui.ModalSpec, body, footer func()) bool`（`ModalSpec` 为 `base.ModalSpec` 别名，字段 `Description`、`Width/Height float32`、`NoClose`、`InitialFocus`） | `open` 与 `title` 不可空/nil（否则 panic）；Esc/点遮罩/点叉号会置 `*open=false` 并让 `Modal` **本次返回 `true`**（被动关闭钩子），直接利用返回值写收尾逻辑。 |
| TOML 编解码 | `toml.NewDecoder(r).DisallowUnknownFields()`、`toml.Unmarshal`、`toml.Marshal` | 检查 `toml.StrictMissingError` 获取未知键详情。 |
| TOML AST 局部替换 | `github.com/pelletier/go-toml/v2/unstable`：`Parser.Reset`、`NextExpression`、`Error`、`Raw`、`Range{Offset,Length}`、`Node.Key()`、`Node.Value()` | **KeyValue 的 `Child()` 是 Value 不是 Key**；在 `NextExpression()` 前处理完当前节点或拷贝好偏移；按偏移从后往前替换。 |
| Windows KnownFolder | `windows.KnownFolderPath(windows.FOLDERID_Desktop / FOLDERID_Programs, windows.KF_FLAG_DEFAULT)` | 兼容 OneDrive 桌面重定向，免管理员建用户开始菜单快捷方式。 |
