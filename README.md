<div align="center">
  <p><a href="https://github.com/the-shop/mitnc/blob/v1.1/LICENSE"><img src="https://img.shields.io/badge/License-MITNC--1.1-red.svg" alt="License: MITNC-1.1"></a></p>
  <img src="assets/app.png" width="112" height="112" alt="GhStash 图标">
  <h1>GhStash</h1>
  <p><strong>Windows 下的 GitHub Release 绿色软件管理器 —— 只解包，不运行安装器</strong></p>
  <p>从公开 GitHub 仓库的 Releases 安装、更新、回滚和卸载绿色软件，干干净净放进独立文件夹。</p>
</div>

---

## ✨ 为什么用它

很多好用的 Windows 软件只在 GitHub 发 Release，装起来麻烦、更新全靠手动下载覆盖。GhStash 把它变成一个轻量、便携的绿色软件仓库管理器：

- **绝不运行安装器**：不把 `Setup.exe` 静默跑一遍，也不调 `msiexec`。只用外部解包工具（7-Zip / innounp / dark）把文件提取出来，像绿色便携软件一样用。
- **不写系统垃圾**：不注册 Windows 服务、不写卸载注册表项、不做文件/协议关联、不写开机自启。配置与状态全部放在程序旁的 `data\` 文件夹里，**不写 `%APPDATA%`**。
- **单文件 EXE 直通**：有些仓库直接发裸的免安装 `.exe`，可以在高级选项选「**只选单体 EXE（不解包）**」，解包器自动联动为「不解包」，下载校验后原样落地、不需要 7-Zip。
- **更新不丢配置，也不污染新包**：更新时自动生成纯净基线，对比安装后你新增或修改的配置文件（`.ini`/`.json`/`.yaml` 等）自动带回新目录；二进制与缓存目录绝不带回。
- **断电级安全替换**：两步目录改名 + 事务 Journal，替换中途崩溃或断电，下次启动自动恢复可用版本；默认保留上一版隐藏备份，随时一键「回滚」（目录与基线成对互换，可再次回滚撤销）。
- **程序根目录只认一次**：首次安装多层嵌套包（如 Electron NSIS 只解 `app-64.7z`、Inno 取 `{app}`）时在可视化目录树里确认一次程序根，工具自动泛化出 `root_pattern` 写回配置，后续更新零弹窗。
- **卸载进回收站**：卸载默认通过 `IFileOperation` 把安装目录、同级备份和本工具创建的快捷方式移入 Windows 回收站（可还原），绝不碰 `%APPDATA%` 里的个人数据。

## 📸 界面预览

| 深色 · 列表视图 | 深色 · 网格视图 |
|---|---|
| ![列表视图](docs/screenshots/01-list-dark.png) | ![网格视图](docs/screenshots/02-grid-dark.png) |

| 浅色主题 | 选择程序根目录（可折叠忽略项） |
|---|---|
| ![浅色网格](docs/screenshots/03-grid-light.png) | ![根目录确认](docs/screenshots/04-modal-root.png) |

| 添加软件（高级选项） | 任务与日志 |
|---|---|
| ![添加软件](docs/screenshots/05-modal-add.png) | ![任务与日志](docs/screenshots/06-tasks.png) |

设置页（安装与更新、网络与 GitHub、解包工具、存储与日志）：

![设置页](docs/screenshots/07-settings.png)

添加软件（单体 EXE 直通，免 7-Zip）：

![单体 EXE 直通](docs/screenshots/08-modal-direct-exe.png)

## 🚀 快速开始

1. **环境要求**：Windows 10 / 11（x64 或 ARM64），普通用户权限即可。
2. **下载或编译**得到 `ghstash.exe`，放在一个**当前账户可写**的文件夹里（例如 `D:\Tools\ghstash\ghstash.exe`；不要放进 `C:\Program Files` 等需要管理员权限的目录）。
3. 双击运行，进入「设置 → 安装与更新」把默认上级目录（例如 `D:\Apps`）改为你想存放绿色软件的位置并保存。
4. 点「+ 添加软件」粘贴公开仓库地址（如 `https://github.com/BurntSushi/ripgrep`），也可以直接粘贴 `BurntSushi/ripgrep`，然后点「安装」。

### 外部解包工具依赖

GhStash 只调用以下三个命令行工具解包文件，**绝不运行它们解出的任何安装程序**：

| 工具 | 用途 | 是否必需 |
|---|---|---|
| [`7z.exe`](https://7-zip.org/)（完整版 7-Zip） | zip / 7z / NSIS（含 `-tNsis` 识别）/ MSI 解包与包类型识别；**同目录必须有 `7z.dll` 且 `7z i` 支持 `Nsis`** | **核心必需**（仅纯 Inno 或单体 EXE 直通模式可不用） |
| `innounp.exe` | Inno Setup 安装包解包（只解 `{app}` 等文件） | 处理 Inno 包时需要 |
| `dark.exe`（WiX 3.x） | WiX Burn Bundle（`.wixburn` 节特征）外层解包 | 遇到 WiX Bundle 时需要 |

查找顺序（高优先级在前）：
1. 「设置 → 解包工具」里手动指定的路径（或 `config.toml` 的 `[tools]`）；
2. 当前进程 `PATH`（自动解析 Scoop `.shim` 为真实 exe）；
3. `SCOOP` 环境变量指向的 Scoop 目录；
4. 注册表用户/系统 `Environment` 的 `Path` 补充项。

> 没有 7-Zip 时，浏览列表和「检查更新」照常可用；使用单体 EXE 直通模式的软件也能正常安装/更新。

## 🔨 从源码编译

- **依赖**：Go `1.27+`、Windows 10/11。纯 Go 实现（`CGO_ENABLED=0`），不需要 gcc / cgo。
- GUI 框架：[Viva `v0.7.1`](https://github.com/vivaui/viva)（版本已在 `go.mod` 锁定，`viva` 构建工具通过 `go tool viva` 调用，无需全局安装）。

仓库根目录提供了一个 **GBK 编码的批处理脚本 `build.cmd`**，双击或命令行调用均可：

```bat
build.cmd            rem 编译发布版到 dist\ghstash.exe（双击运行默认就是它）
build.cmd build      rem 同上
build.cmd vet        rem 运行 go vet 与 go tool viva vet 静态检查
build.cmd test       rem 运行全量离线单元测试 + vivahead 离屏 UI 布局检查
build.cmd selftest   rem 编译并运行真窗自测（独立临时目录，不污染正式配置）
build.cmd all        rem vet + test + build + selftest 一次全跑
build.cmd clean      rem 清理 dist 和本地 .cache 缓存目录
```

也可以直接用原生命令：

```bash
# 发布构建（自动嵌入 assets/app.ico 图标、版本信息，Windows GUI 子系统无黑框）
set CGO_ENABLED=0
go tool viva build -o dist/ghstash.exe ./cmd/ghstash

# 离线测试
set CGO_ENABLED=0
go test ./...
go test -tags vivahead ./internal/ui -run TestHeadlessLayoutMatrix -v
```

### 目录结构速览

```text
ghstash/
├─ build.cmd              # GBK 编码的一键编译/测试/自检脚本
├─ viva.toml              # Viva 打包配置（应用名、图标、输出路径）
├─ assets/                # 品牌图标（icon.svg / app.ico / app.png）
├─ cmd/
│  ├─ ghstash/            # 正式入口（单实例、托盘唤起、自测开关）
│  └─ devcheck/           # 开发调试 CLI（测试 Release 匹配与网页兜底）
├─ internal/
│  ├─ app/                # 应用服务层：任务编排、状态机、日志落盘、单体直通（不依赖 UI 包）
│  ├─ config/             # TOML 保注释 AST 局部写回、apps.json 哈希冲突与合并、目录监听
│  ├─ domain/             # 纯领域类型、枚举、结构化错误码与路径安全常量
│  ├─ download/           # 流式 .part 下载、Range 续传、SHA-256 / 大小校验、看门狗
│  ├─ extract/            # 7z / innounp / dark 适配、NSIS/Electron 多层载荷、root_pattern 泛化
│  ├─ github/             # GitHub Releases API、ETag 304、限流熔断、附件匹配打分
│  ├─ install/            # 目录预检、基线带回、进程占用、两步改名交换 + Journal、回滚、卸载、迁移
│  ├─ netx/               # 三模式代理（system / direct / custom）、统一脱敏
│  ├─ secrets/            # Windows 凭据管理器读写（Token、代理密码）
│  ├─ state/              # state.json、纯净基线、Release 缓存、事务 Journal 读写
│  ├─ tools/              # 外部解包器发现、Scoop shim 解析、7z.dll/Nsis 能力探测缓存
│  ├─ ui/                 # Viva 界面（列表/网格、表单、根目录树、任务日志、设置、弹窗）
│  └─ win32/              # Job Object、IFileOperation 回收站、IShellLinkW 快捷方式、启动与目录打开
└─ docs/
   ├─ DEVELOPMENT.md      # 详细设计文档与各阶段验收记录
   ├─ ui-design.html      # 离线可交互高保真原型
   ├─ screenshots/        # README 展示截图
   └─ prototype-screenshots/ # 早期原型参考图
```

## ⚙️ 数据与配置放在哪

`ghstash.exe` 所在目录的 `data\` 下（完全便携，搬家即整个目录搬走）：

```text
data\
├─ config.toml                  # 全局设置（支持中文注释，界面修改只局部替换改动行，注释不丢）
├─ apps.json                    # 软件列表、关键词、已确认的根目录规则
└─ state\
   ├─ state.json                # 安装事实、检查缓存（ETag）、上一版备份指针、界面偏好、历史记录（最多 200 条）
   ├─ baselines\<ID>.json       # 纯净基线清单（用于下次更新自动带回用户配置）
   ├─ releases\<ID>.json        # 缓存的 Release 列表
   ├─ release-notes\<ID>.md     # 缓存的 Release 说明正文
   └─ logs\                     # 落盘运行日志（app-日期.log）与单任务日志（task-ID.log），按保留天数自动清理
```

大型临时文件与备份不放进软件目录内部，而是放在**同级**（保证同卷秒级原子改名）：
- 下载暂存：`<父目录>\.ghstash-dl-<ID前8位>\`
- 新包暂存：`<父目录>\.ghstash-staging-<ID前8位>\`
- 上一版隐藏备份：`<父目录>\.ghstash-backup-<ID前8位>\`
- 崩溃恢复 journal：`data\state\tx-<ID前8位>.json`

### 密钥与隐私

- **GitHub Token** 和**代理密码只存在 Windows 凭据管理器**（service 名为 `ghstash`），绝不写入 `config.toml`、`apps.json`、`state.json` 或任何日志。粘贴带 `http://user:pass@host` 的代理地址时也会自动剥离密码转存凭据管理器。
- Token 只附加到发往 `api.github.com` 的请求；跳转到 CDN 下载附件时不携带 Token；所有落盘日志、错误详情和一键复制的诊断信息都会经过脱敏处理。
- 匿名 GitHub API 限额是每 IP 每小时 60 次，检查较多触发限额时填入一个公开仓库只读用途的 Token（无需特殊 scope）即可提升到 5000 次/小时。

## 📚 更多文档

- 详细设计与实现规范、错误码表、安全设计清单、分阶段验收记录：[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)
- 离线交互原型（浏览器直接打开）：[docs/ui-design.html](docs/ui-design.html)

## ⚠️ 使用须知

- **回滚只恢复安装目录文件**：不会回滚存放在 `%APPDATA%` / `%LOCALAPPDATA%` 里的软件配置数据。
- **软件本身与 GitHub 第三方仓库的关系**：本工具只访问官方 `github.com` 链接获取公开 Release，不提供、不托管任何第三方软件，也不对第三方软件的安全性或使用许可负责。

## 📄 许可证

本项目采用 **[MIT + No Capture License（MITNC-1.1）](https://github.com/the-shop/mitnc/blob/v1.1/LICENSE)**，完整官方原文见根目录 [LICENSE](LICENSE)（仅将版权行替换为本项目作者 `Copyright (c) 2026 Qingyu`）。

- **`NC` = No Capture（禁止知识捕获），不是 NonCommercial（非商业）**：对普通个人、公司、研究者和开源社区来说，使用、复制、修改、再分发乃至**商用与转售完全免费**，与 MIT 一致。
- **针对谁限制**：禁止符合协议 §2(a) 定义的 **Excluded Party**（利用公开第三方作品训练通用大模型、同时对公众实施非对称研究限制或非对称 VIP 阉割访问的 AI 实验室及其关联集团，以及为该类模型提供特定托管/分发的中间方）抓取、摄入、训练、蒸馏、评估或商业使用本作品。
- **正常用 AI 助手不受影响**：协议 §2(d) 明确允许非排除方用户把自己工作流中的代码发给自己使用的任意第三方 AI 服务做会话级推理（该服务不得留存或用于训练）。
- **善意纠正与恢复机制**：若被排除主体公开、可验证地连续纠正相关行为满 30 天，可自动恢复后续授权。
- **协议性质提醒**：`MITNC-1.1` 属于 **Source-Available（源码可得）** 许可证，因针对特定主体排除授权而不符合 OSI 开源定义（OSD §5），GitHub 会将其识别显示为 `Other`。与 GPL/AGPL 强 copyleft 或仅允许 OSI 许可证的分发渠道不兼容。第三方依赖（如 GUI 框架 [Viva](https://github.com/vivaui/viva)，Apache-2.0）保留其原上游许可证声明，本许可证仅覆盖本项目作者的原创代码与资源。

本工具通过命令行调用第三方解包工具（7-Zip、innounp、WiX dark），**仓库不分发它们的二进制文件**；其各自版权归原项目所有（7-Zip 主体为 LGPL/BSD，innounp 为 GPL，WiX 为 MS-RL，请自行查阅对应许可证）。
