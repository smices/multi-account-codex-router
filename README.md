# Multi-Account Codex Router

在一台机器上管理多个 Codex / ChatGPT 登录账号，可共用 Skills、Agents、Plugins 和规则，也可保留账号自己的配置。

认证、session 和额度仍各自隔离，因此可以在账号额度不足时切换到另一个账号，而不会出现不同账号拥有不同能力配置的问题。

直接运行 `~/codex.sh`，或以 `~/codex.sh -a 3` 指定账号。每个终端可以独立启动。`~/codex.sh tui` 打开账号选择器，`~/codex.sh workbench` 打开本机工作台。[查看工作台用法和画面](docs/workbench.md)。

## 安装

可直接运行适合当前系统和架构的 `codex-router` 单文件程序。执行 `codex-router tui` 打开账号选择器，执行 `codex-router -a 3` 指定账号。运行 Router 无需 Node.js、npm、Go、Python、uv 或虚拟环境。启动模型仍需要 Codex CLI。源码安装需要 Git 和 Go 1.24 或更新版本。

```bash
git clone https://github.com/smices/multi-account-codex-router.git
cd multi-account-codex-router
./install.sh
```

安装器会：

- 使用 Go 构建 `.router-core`，编译成功后原子替换程序。共享预设与随附 Skills 编译进同一文件。
- 将 `~/codex.sh` 链接到仓库中的启动脚本。
- 如果 `~/codex.sh` 已存在且不是本仓库的链接，先询问是否替换；确认后备份为 `~/codex.sh.pre-router-backup.<timestamp>`。

推荐直接运行 `~/codex.sh`，脚本的 shebang 会选择 Bash；也可显式运行 `bash ~/codex.sh`。Bash 和 Zsh 中的 `. ~/codex.sh` 会转交给子 Bash 执行，保留当前 shell 的选项和工作目录，并返回路由器的退出状态。

首次安装且没有共享预设时才初始化。重新安装保留已有共享配置和个人规则。程序更新使用 `--program-only`，不替换启动链接和本机配置。

`codex.sh` 只负责兼容现有的 Bash、Zsh 启动方式。账号、TUI、任务、加密存储、调度器和 SSH 执行节点使用同一个 Go 程序。单文件安装可将程序放到 `~/.local/bin/codex-router`，升级时替换该文件。`update` 适用于源码安装。Git 工作区、远程调度、持久会话及项目验证仍需相应外部工具。

`codex.sh dashboard` 按真实任务和演练分别汇总。在 Git 根目录执行 `codex.sh project` 识别常见测试和构建入口，检查建议脚本后使用预览生成的确认命令。只新建 `scripts/verify`，不覆盖现有入口。自动识别可能遗漏自定义步骤，请核对测试发现数量、依赖安装和离线运行条件。复杂工程需要提供项目专用 `scripts/agent-setup`。

## 首次启用

安装完成后执行：

```bash
~/codex.sh account add
```

全新机器上，路由器会自动创建 `~/.codex-router`、`account-1`、`shared` 与配置文件，然后打开设备登录流程。登录成功后，首个账号会自动成为直接运行 `codex` 时的默认账号。

新增账号会使用最小的未占用 ID；已有账号目录会保留原 ID，账号列表按 ID 升序保存。

如果机器上已有 `~/.codex`，该命令会将其迁移到 `account-1`，统一共享配置，并将默认 `codex` 认证链接到该账号。原默认认证和 session 会保留为 `.default-backup*` 备份，而不会被静默删除。

## 常用命令

Global options

| 选项 | 说明 |
| --- | --- |
| `-a <id>` | 强制指定本次运行账号（绕过默认/轮换） |
| `-q` | 启动 Codex 时隐藏路由提示；管理命令无效 |
| `-v` / `--verbose` | 启动 Codex 时输出路由诊断；管理命令无效 |
| `help` / `-h` / `--help` | 常用入口和分组索引。用 `help all` 展开全部命令 |
| `--` | 后续参数交给原生 Codex，例如 `codex.sh -- review` |

Account management

| 命令 | 说明 |
| --- | --- |
| `codex.sh account list` | 查看账号列表 |
| `codex.sh account add` | 添加账号 |
| `codex.sh account retry 2` | 重新登录账号 2 |
| `codex.sh account remove 2` | 移除账号 2 的路由登记和对应默认链接，保留本地认证与会话 |
| `codex.sh account default 3` | 设置账号 3 为默认账号 |
| `codex.sh account rename 2 quota-account-b` | 设置账号 2 的本地名称 |
| `codex.sh account sync-shared --preview` | 查看共享配置冲突和确认摘要 |
| `codex.sh account isolate-models` | 预览旧版共享模型缓存链接 |
| `codex.sh workbench --read-only` | 用只读码查看任务和工作流 |
| `codex.sh workflow storage` | 统计本机工作流与任务工作区占用 |
| `codex.sh config apply` | 补齐缺失的预设文件和链接，保留本机版本 |
| `codex.sh config status` | 只读检查 preset 文件、受管字段和账号共享链接 |
| `codex.sh update` | 快进更新程序并预览共享配置差异 |
| `codex.sh update ui` | 仅安装当前程序所在工作副本已经构建的前端包，并通知本机工作台热加载 |
| `codex.sh ui status` | 查看界面运行版本、重启后版本和上一版 |
| `codex.sh ui reload` | 重新校验和加载本机已登记的界面 |
| `codex.sh ui rollback` | 切换到上一版界面 |
| `codex.sh ui builtin` | 恢复程序内置页面 |
| `codex.sh -p efficient` | 日常默认模式：GPT-6.1 Sol xhigh + GPT-6 Luna xhigh |
| `codex.sh -p quality` | 高质量模式：GPT-6 Astra medium + GPT-6 Luna xhigh |

Session & routing

| 命令 | 说明 |
| --- | --- |
| `codex.sh status` | 查看账号身份与额度 |
| `codex.sh -a 2 status` | 强制使用账号 2 查看状态 |
| `codex.sh resume <SESSION_ID>` | 恢复会话 |
| `codex.sh -a 2 resume <SESSION_ID>` | 强制用账号 2 恢复会话 |
| `codex.sh -p quality resume <SESSION_ID>` | 使用 quality profile，按会话原账号恢复 |
| `codex.sh help exec` | 显示 Codex 原生命令帮助，无需账号 |

### 命令行帮助

```sh
~/codex.sh help
~/codex.sh help all
~/codex.sh help workbench
~/codex.sh help tasks add
~/codex.sh tasks add --help
~/codex.sh account remove --help
```

上面的两种 `tasks add` 帮助写法显示同一页用法和示例。管理命令的帮助在本机生成，不要求登录，也不会执行所查的操作。`help exec` 和 `-- --help` 分别查看 Codex 原生子命令和完整帮助。

`-a` 可用于启动 Codex、恢复原生会话、`status`、`run`、`retry`、`review`、`doctor`、`resume-task` 和 `tui`。路由器的 `update` 更新本仓库；升级 Codex CLI 请直接运行 `codex update`。登录使用 `account add` / `account retry`，路由器不提供 `login` 子命令。

`account remove <id>` 同时清除该账号的会话路由缓存，以及默认 Codex 目录中精确指向该账号的认证、会话软链接。账号目录中的数据和共享配置保留，也不会注销远端登录；保留的目录仍占用原 ID。移除默认账号后，可用 `account default <id>` 选择其他账号，否则路由器按轮换选择；直接运行 `codex` 可能需要重新选择默认账号或登录。

不指定 `-a` 时，路由器优先使用通过 `account default` 设置的默认账号；若未配置默认账号，则按账号间轮换。`resume` 会尝试定位 session 原本所在的账号。

提示信息会显示本次路由来源，例如：
- `default account`：使用了默认账号
- `forced`：使用 `-a`
- `round-robin`：按轮询回退
- `session`：使用 `resume` 对应的原账号

`status` 会显示账号邮箱、套餐和实时额度窗口；查询期间会显示单行加载状态。`-a <id> status` 只查询指定账号。仅认证失效或未登录时提示 `account retry <id>`；超时、连接和协议失败应先检查对应错误，API key 登录可能不提供订阅额度。

路由器选项 `-a`、`-q`、`-v` 放在 Codex 命令或参数之前；从第一个 Codex 参数开始，后续参数原样转发，例如 `codex.sh -a 2 exec --help` 和 `codex.sh -q exec -a never "任务"`。

Codex 原生的 `-a` 表示审批策略。交互启动时可用 `codex.sh -- -a never` 传入；`-p` / `--profile` 也是 Codex 原生参数，已有的自定义 profile 仍可使用，由 Codex 校验。`codex.sh -- --help` 显示 Codex 顶层帮助；`codex.sh exec --help` 和 `codex.sh help exec` 可直接读取帮助，不进行账号选择。

账号隔离和默认账号链接依赖各账号的 `auth.json`，因此路由器在登录、状态查询和启动 Codex 时指定 `cli_auth_credentials_store="file"`。管理员若强制其他认证存储策略，需要先解决策略冲突。

## 工程命令

### 账号选择器

执行 `~/codex.sh tui`，或用 `~/codex.sh -a 3 tui` 定位到指定账号。启动仅检查本机登记与认证文件，不联网查询额度。用上下键选择账号，回车后按 Y 交给原生 Codex。退出 Codex 后直接返回原终端。临时选择不会改变默认账号。

| 操作 | 按键 |
|---|---|
| 添加账号、重新登录选中账号 | `A`、`L` |
| 查询当前账号、并行查询全部有认证文件的账号 | `r`、`Shift+R` |
| 修改别名、暂停或恢复、设置默认、查询全部额度 | `M` 或 `Tab` |
| 将选中账号设为默认 | `D` |
| 取消确认、退出 | `Esc`、`Q` |

主、次额度从服务返回的实际窗口读取。重置时间按本地时区显示。未查询、待登录、额度耗尽和服务不可用分别显示。关闭图标可设置 `CODEX_ROUTER_EMOJI=0`，关闭颜色用 `NO_COLOR=1`。最低窗口为 38 列、11 行。

`tui --classic`、`panel` 和交互式 `console` 兼容入口统一打开账号选择器。`console --once` 保留任务快照。移除登记和共享同步使用明确的 `account remove ID`、`account sync-shared` 命令。

### 本机 Web 工作台

在项目目录执行 `~/codex.sh workbench`，在浏览器输入本机终端显示的 **6 位一次性数字码**。

- **Web 控制台** → **新建 Web 终端**。选项目和账号，按需选模型、推理等级和速度。确认后在浏览器直接操作 Codex CLI，查看输出、使用命令菜单、审批和中断。切页或断线不结束进程。停止工作台会结束它托管的交互终端。
- **本地 Codex** → **在终端接管**。恢复空闲会话，沿用原项目和账号。外部终端仍占用时可追加指令。这里还可查看答复、命令输出、本轮用量，查询最近提交或批量删除空闲会话。
- **任务** 可新建、处理阻塞或清理已结束的任务。**多机调度 → 同项目协作** 支持并行开发、接力和联合验证。**HAPI** 可向在线会话转发任务或在授权目录启动 Codex。

本机已安装并登录 agy 时，执行 `~/codex.sh --gemini` 或 `~/codex.sh -a 3 --gemini` 可为这次会话提供 Gemini 咨询工具。默认关闭。调用会将咨询内容发送给 Google。

Go 程序自带可直接使用的工作台，安装和运行无需 Node.js。在可信源码目录执行 `(cd workbench-ui && npm run update:ui)` 即可构建并热加载本机界面。日常前端更新无需签名密钥、提交、发版或重编 Go。查看 [工作台用法](docs/workbench.md) 和 [构建及验收](docs/workbench-delivery.md)。可用 `~/codex.sh router-version` 查询当前 Router 二进制摘要，`--version` 仍交给 Codex。

### 本机持久会话

使用 `deck new` 创建持久会话。标题保存在本机，避免填写凭据。用 Ctrl+Q 脱离会话，用 `deck list` 和 `deck attach ID` 接回终端。关闭终端窗口后 tmux 可以继续运行。电脑休眠时执行会暂停，重启后不保证进程还在。

- 默认共享当前目录中的文件。并行修改不同功能建议指定 `--worktree NAME`，由 [Agent Deck 工作区功能](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/worktrees.md) 创建分支和目录。未提交内容不会随 Git 提交检出。请仅在可信仓库使用，初始化脚本、文件复制规则和 Git 钩子可能执行。创建后会校验仓库和基准，失败时保留现场。
- 用 `deck doctor` 检查、用 `deck install --apply` 或 `deck upgrade --apply` 安装或升级 [Agent Deck](https://github.com/asheshgoplani/agent-deck)。需要 tmux 和 Router 启动链接或单文件安装入口。安装和升级使用 [Homebrew](https://formulae.brew.sh/formula/agent-deck)，完成后检查版本、参数和启动链接。无需在执行节点安装额外会话工具。
- Router 通过上游 CLI 的独立配置档调用本机启动脚本，保留账号选择与暂停规则。列表只返回匹配该启动命令的会话摘要。此入口禁用 Agent Deck 使用遥测，不开启 Web 服务，也不接管 HAPI 会话。Codex 的模型请求仍受所选账号和供应商的数据处理方式约束。

```bash
codex.sh deck doctor
codex.sh deck install --apply
codex.sh deck new --attach -- "处理回归测试"
codex.sh deck new --worktree tests --attach -- "独立开发"
codex.sh deck list
codex.sh deck attach ID
codex.sh deck upgrade --apply
```

### 账号可用性

`codex.sh account pause ID` 暂停本机 Router 对该账号的新路由，`codex.sh account enable ID` 恢复。暂停期间自动选择跳过该账号，明确指定它或恢复它的会话会停止并提示。暂停不会注销、修改默认认证链接或中断已运行的会话。直接运行原生 Codex、其他机器和集群节点的本地凭据不受此开关控制。

### 共享 Skills

- `codex.sh skills list [关键词]` 浏览和筛选本机共享目录中的顶层条目。隐藏目录和系统 Skills 不参与管理。
- `skills check` 检查各登记账号的共享链接。`skills link` 仅补齐缺失链接，遇到现有独立目录或其他链接会保留。`account sync-shared` 对其他共享项也只补缺失链接。
- `skills disable NAME` 将条目移到相邻停用目录，`skills enable NAME` 恢复。符号链接只移动链接本身。所有已链接的本机账号都会受影响，其他来源的同名 Skill 可能仍可用。
- `skills install NAME` 将程序内置的 Skill 复制到共享目录。已有同名项时保留原内容。
- `skills repair NAME DIR` 将失效链接改到含有 SKILL.md 的同名目录。`skills repair-all DIR` 预览父目录内的同名匹配项，明确加 `--apply` 后才修改。旧链接逐项备份，未匹配项保留。若原盘只是暂时未挂载，建议先恢复挂载。

修改后请在新会话确认加载结果。同步集群程序不包含账号数据、凭据和个人 Skills。

### 本机队列与新任务加密

首次执行 `codex.sh vault enable`，在终端输入两次独立密码。已启用的机器可以运行 `codex.sh vault unlock` 解锁。密码至少 6 个字符，建议使用较长且不重复的密码，遗失后无法找回。无需钥匙串。在本机解锁一次后，各终端和调度器共享内存中的密钥。运行 `codex.sh vault lock` 锁定。锁定前先暂停正在运行的任务。登出图形会话、重启或密钥进程退出后需要再次解锁。关闭终端、锁屏和睡眠不会主动锁库。

新建的本机任务和本机保存的新多机批次状态使用 SQLite 存放密文。Go 进程通过 PBKDF2-HMAC-SHA256、随机盐和 60 万次迭代派生 AES-256-GCM 密钥，每次写入使用随机 nonce，记录标识参与认证。`codex.sh vault status` 查看状态，`codex.sh vault check` 校验数据库及记录。SQLite 结构、记录数量和大小仍可见。已解锁期间，同一系统用户启动的程序可以访问任务。旧任务、账号及节点登记、SSH 和 Codex 凭据、工作区文件、Git 包、远端队列和终端历史不在此保护范围内。

- 在带有可执行 `scripts/verify` 的 Git 项目运行 `codex.sh local wizard`，后台模式可连续添加多项。每项有独立工作区，依序执行。可通过 `tasks` 和 `local enqueue` 暂停、取消、检查和重新入队。旧任务沿用原流程。
- `codex.sh local install` 安装用户级 macOS 调度器。服务从用户主目录启动同一程序的私有副本，避免启动依赖外接卷。源码更新会同步这个副本。登录后自动运行，锁定时等待解锁。也可运行 `local serve` 或 `local once`。用 `local status` 查看任务，用 `local enqueue ID --execute` 授权本机执行。
- 自动分配会检查本机负载、内存压力和账号额度，跳过暂停及已耗尽的账号。优先让另一个账号独立只读审核。单账号时以独立进程复审。执行会将任务上下文发送到已有模型服务。保存草稿和普通看板不会调用模型。
- 中断后仅对已明确入队、检查点仍匹配的任务自动重试一次。执行可能重新调用模型。工作区发生未确认变更时需要人工核对。任务运行期间防止空闲休眠，合盖、强制睡眠或关机期间仍会暂停。本机任务不会自动转交其他机器。

### 多机常驻队列与恢复

在项目根目录执行 `codex.sh fleet wizard`。提交前会显示基准版本和外发范围。确认后等待“已持久化”提示，再断开控制端。每次提交一项，可连续提交。原有的前台批次仍由发起端负责，关闭控制端前应使用常驻队列。两种模式不会自动互转。

- 首次部署先完成下方的节点登记和程序同步。执行 `codex.sh fleet install PRIMARY --apply` 将在指定节点生成专用密钥、在第二台登记只允许探测和执行任务的强制命令，并安装用户级 launchd 启动项。两台机器需要互通，控制端需已核对两端的主机密钥。队列保存任务描述、Git 历史和结果包，仅提交可共享的可信工程。
- 空闲节点按可用额度与每核负载分配开发和独立审核。实时查询取两个额度窗口的较小余量，未知额度降权，暂停、额度耗尽、认证异常或离线时等待。演练跳过模型服务。任务运行时临时申请防空闲休眠，结束后释放，不修改系统电源策略。
- 调度进程退出后由 launchd 重启。主机重启后需登录调度用户，磁盘加密仍需解锁。已有阶段回执会复用，未写入回执的工作可能重跑。临时通信失败最多三次尝试。版本变化、验证失败和审核驳回需要人工处理。自动恢复不覆盖手动终止、断电期间或系统强制休眠期间的运行。
- `codex.sh fleet status` 查进度，`codex.sh fleet rehearse` 提交合成仓库演练。正式候选通过后，在基准相同的仓库执行 `codex.sh fleet receive ID`，创建本地候选分支，不切换、不合并、不推送。命令行提交可指定 `--id` 和 16 位十六进制编号以识别重发。
- 自动模式需要在线的两台执行节点。控制端与节点分别使用自己的凭据。任务数据在对应节点保留，目前没有定时清理。使用云端模型时，代码和提示词可能发送给供应商。

### 可重复工程验收

在干净的 Git 工作区执行 `codex.sh acceptance quick` 或 `codex.sh acceptance full`。临时仓库仅检出 HEAD，按顺序执行可选的 `scripts/agent-setup` 和必需的 `scripts/verify quick|full`。入口必须是受 Git 管理的可执行文件。每步均校验提交和未忽略文件，单步超时 20 分钟。验收使用临时 HOME 和精简环境，仍以本机用户权限执行，仅用于可信项目。依赖版本、服务及测试数据由项目锁文件和准备脚本管理。

`codex.sh acceptance status` 只认当前仓库当前提交的记录。快速检查不会代替完整检查。证据只保存阶段、提交、模式、时间及结果，不保存脚本输出。

### 多机向导

运行 `codex.sh cluster wizard`。调度运行在控制端前台，必须保持该终端和 SSH 网络可用。HAPI 继续提供远程会话和目录浏览。批次走专用 SSH 连接，不通过 HAPI Relay 传送任务。两套登录状态相互独立。

如果控制端和节点的 Git 版本不同，可将控制端 Router 私有目录中的 `cluster/git-runtime` 符号链接指向可信的独立 Git 安装目录。该目录需包含 `bin/git`、`libexec/git-core` 和 `share/git-core/templates`。通过 `codex.sh` 启动的 `cluster`、`fleet`、`workflow` 和 `workbench` 会使用这份 Git。用 `codex.sh cluster status` 核对实际版本。移除该链接即可恢复终端默认值。直接启动 Codex 和 `-a` 选账号的环境保持不变。

1. **多机健康检查** 对照控制端的 Router 文件摘要和 Git、Node.js、npm 和 Codex 版本。RTK、OpenCode、HAPI、uv 按需同步。登录标志仅做预检，不能保证额度或服务可用。
2. **新增执行节点** 适用于已有 Git、Node.js、npm、Codex、HAPI 工作目录和 SSH 登录的 Apple Silicon Mac。核对主机指纹后登记专用公钥。仅信任自己控制的节点和控制端。强制入口禁止普通交互式 Shell 和转发，但允许安装调度代码、运行项目脚本和启动模型，必须像保护远程执行权限一样保护私钥。
3. **同步依赖向导** 选择一台或全部节点，核对版本后确认。使用独立的调度安装目录。可同步 Router 和同平台已签名的 RTK、OpenCode、HAPI、uv 单文件程序。不会覆盖原有系统程序、全局配置、账号或凭据。Git、Codex 版本不匹配时停止。Node.js 和 npm 不参与 Router 版本对齐，具体项目可能仍需要它们，防止无意改变系统运行环境。不同节点独立更新，若局部失败可修复后重跑。
4. **双机离线演练** 使用合成仓库和固定断言检查传输、检出、候选提交、审核与测试流程。需要两台节点在线，不向模型发送内容。
5. **新建多机任务** 选择开发机、审核机和模式，填写各项要求与验收条件，每项回车，留空结束，最后逐项确认。串行固定角色、依次执行。并行最多同时两项、交替开发与审核，每台设备一次只处理一个阶段。串行和并行都从同一提交独立检出。选择「顺序依赖」或命令行 `--mode chain` 可逐项继承上一项已通过的提交，前项未通过时停止后续任务。
6. **查看批次进度** 查看本地记录。**导入已审核候选** 只接收通过完整验证及独立审查的版本，核对摘要与父提交后创建本地分支，不切换、合并或推送。中断和失败后保留记录及任务目录。每个批次由文件锁防止重复启动，控制端每 15 秒更新心跳。仅在原控制端版本和基准未变时使用「恢复中断批次」。恢复会复用完整候选包，缺少结果的阶段可能重新调用模型。已通过或已驳回的项不会重派。

7. **整改与复审** 选择「允许一次整改」或添加 `--rework 1`。驳回且有具体意见时，开发机接收经过过滤的意见，基于候选整改，审核机重新检查新提交。过滤无法保证识别所有敏感信息。
8. **批次联合验证** 在临时目录合并已通过的分支并运行完整检查。遇到冲突即停止。验证证据绑定各候选提交和合并后的 Git 树。不会自动修改业务工作区、发布或推送。

实际任务使用目标机的默认 Codex 凭据。可选择经 OpenCode 调用 DeepSeek，需在审核机单独配置供应商和有效模型 ID。没有授权时停止，不回退到其他供应商。每批最多 12 项，要求干净的 Git 工作区及可执行的 `scripts/verify`。若有 `scripts/agent-setup`，会在两端按项目约定执行，否则自动使用根目录的 `uv.lock` 及根目录和常见子目录的 `package-lock.json` 运行 `uv sync --locked` 与 `npm ci --ignore-scripts`。安装依赖可能联网。复杂仓库应在项目准备脚本中固定依赖。开发阶段执行 quick，审核阶段核对同一候选提交并执行 full。

**数据边界**　正式任务通过 Git Bundle 传送 HEAD 可达历史和候选版本，每包上限 512 MiB。私有历史、任务描述与代码会进入目标节点，模型可能向其供应商发送上下文。仅对允许共享且受信任的仓库使用。节点项目脚本使用精简环境和临时 HOME。macOS 上通过 sandbox-exec 限制写入，验证阶段禁用网络，依赖准备允许联网。其他平台仅精简环境。该限制只覆盖节点项目脚本和批次联合验证，无法隔离所有模型、Git 操作和本地命令。任务目录在 HAPI 工作区下可见。批次记录、描述和候选包保留在控制端本地。受限数据请先完成网络和推理隔离。

```bash
codex.sh cluster status
codex.sh cluster sync                 # 只检查
codex.sh cluster sync --apply
codex.sh cluster rehearse --mode parallel
codex.sh cluster dispatch --mode serial "任务一" "任务二"  # 只预览，执行需 --execute
codex.sh cluster history
codex.sh cluster resume BATCH --execute
codex.sh cluster integrate BATCH --execute
```

### 隔离执行与恢复

```bash
codex.sh tasks add "补充导出测试" --accept "空数据和多时区用例通过"
codex.sh run 1
codex.sh run 1 --execute --rounds 2 --timeout 1800
codex.sh tasks show 1
codex.sh worktree inspect 1
codex.sh gate --task 1 --release
```

任务编号以实际输出为准。也可用 `codex.sh run "简短任务" --execute` 创建并执行。省略 `--execute` 时只预览。执行前需要干净的原工作区，以及基准提交中受版本管理且可执行的 `scripts/verify`。依赖须提前准备好，路由器不会自动安装依赖或复制原工作区的隐藏文件。

执行锁按任务区分。每个任务使用独立分支与 Git worktree，固定执行账号。写入阶段使用 workspace-write，审查阶段使用新的只读 Codex 进程。流程依次执行修改、快速验证、结构化审查和完整验证。检查失败可进入下一轮，超过时限、缺失有效审查、没有进展或基准改变时暂停处理。默认最多 2 轮、总时限 1800 秒。可用 `--tokens N` 在每次模型调用结束后核对报告的输入与输出用量，单次调用可能超出预算。达到阈值或没有可用报告会停止后续调用。

- `tasks pause ID` 和 `tasks cancel ID` 可在另一终端提出暂停或取消请求。取消不会删除工作区。用 `tasks history` 查看历史，`tasks delete ID` 或 `tasks purge cancelled|done|all` 先预览，追加 `--confirm` 后删除所选项目记录并保留分支与工作区。
- `retry ID --execute` 在原任务工作区继续，重新校验当前改动。意外关机后若文件已变化，请先查看差异，确认后使用 `tasks checkpoint ID` 记录新摘要。恢复不重放旧会话和外部操作。
- `worktree create ID`、`worktree list`、`worktree inspect ID` 用于手动管理任务目录。`worktree cleanup ID --confirm` 只移除已完成或取消且没有修改、未跟踪或忽略文件的工作区，保留分支。
- `review --structured` 调用只读模型检查当前未提交变更。无效结果、明确失败或 critical/high 问题会阻止通过。`gate` 执行快速验证，`gate --release` 要求完整验证和与当前内容匹配的结构化审查。任何门禁均不会执行发布、推送或合并。通过后请在任务工作区内检查并交付改动。
- `hooks list|test|doctor` 静态检查共享配置、重复项和可执行文件，复杂 Shell 命令需要人工核对。`hooks sync` 仅显式补齐缺失的链接。`security doctor` 检查账号权限设置，`context doctor` 估算仓库指令链大小。原生同名命令可经 `codex.sh -- doctor` 调用。

**信任边界**　工作区隔离便于保护未提交改动。项目验证脚本及其调用的测试以当前系统用户权限运行，可能执行本次修改的代码。仅对可信项目启用。模型调用可能发送项目内容，严格离线场景需另行配置本地模型和网络隔离。任务描述、验收条件与进度仅保存在本地，模型执行不会自动建立跨机器队列。

### 诊断和工作区检查

- `codex.sh doctor` 检查下一次普通启动会使用的账号，支持 `-a ID doctor`。只检查本地授权文件是否存在，不读取凭据内容或判断在线额度。
- `codex.sh doctor --all` 检查全部登记账号，报告共享链接差异、配置解析错误和高权限配置。检查本身不会切换账号。
- `codex.sh doctor --all --sync-hooks` 仅在审核过共享 `hooks.json` 后使用。显式补齐缺失链接，不修改信任状态。遇到独立文件或失效链接时停止，保留原配置。新增账号需要重新执行检查。
- `codex.sh runners` 使用本机 HAPI 设置连接 Hub，逐个验证工作区目录浏览。只支持 HTTPS 或回环 HTTP，不跟随重定向。输出短摘要和计数。首次确认全部预期机器与目录在线后，用 `codex.sh runners --save-baseline` 保存本地摘要基线。后续检查可发现整机离线、目录丢失或浏览失败，异常返回非零，且不会用异常结果覆盖基线。检查不启动模型，也不代表会话授权可用。

### 验证和审查

在可信 Git 仓库内使用 `codex.sh verify` 或 `codex.sh verify full`。路由器从工作区根目录执行项目提供的 `scripts/verify quick` 或 `scripts/verify full`，沿用项目退出码。缺少可执行入口会明确失败。脚本以当前用户权限执行，使用前请审查项目脚本。

`codex.sh review` 在单独进程中调用原生 Codex 审查，默认使用只读沙箱、禁用交互审批并审查未提交变更。可指定 `review --base main` 或 `review --commit SHA`。此命令可能向当前模型提供方发送代码和上下文。

### 本地任务检查点

```bash
codex.sh tasks add "检查导出功能的边界条件"
codex.sh tasks
codex.sh tasks update 1 "补充空结果的测试"
codex.sh resume-task 1
codex.sh resume-task 1 --run
codex.sh tasks done 1
codex.sh metrics
```

任务编号以工作区为单位。仅填写可保存到本机的简短描述，避免写入凭据、私密数据和聊天原文。更新时记录当前分支摘要和提交。预览只读，分支或提交变化后需要核对并更新检查点。显式传入 `--run` 会在干净的工作区启动一次新 Codex 会话，把任务描述作为提示交给模型，不会自动恢复旧聊天或重放工具操作。

本地任务和统计文件权限为 0600。完成任务时移除描述。统计包括本地任务轮次、模型报告的用量、待交付数量，以及直接调用 verify 和原生 review 的次数、退出结果和耗时。审查进程成功退出仍可能报告问题。

## 共享配置与隔离边界

以下是可通过链接复用的配置。已有的独立文件可以保留。

- `skills`、`agents`、`plugins`、`rules`
- `AGENTS.md` 与按需读取的 `RTK.md`
- `config.toml` 与相关本地设置

以下内容保持在各自账号目录中，绝不共享：

- `auth.json` 登录凭据
- `sessions` 会话记录
- ChatGPT 套餐、模型权限、工作区权限和额度

日常启动和 `account sync-shared` 保留已有个人文件。先运行 `account sync-shared --preview` 核对差异。确实要把列出的冲突项改为共享时，执行 `account sync-shared --apply DIGEST`，使用刚才预览的摘要。适用的冲突文件会先保存为 `.shared-backup*`。个人 `AGENTS.md` 和指向其他位置的链接保留。首次从个人目录建立共享副本时，只复制普通文件和目录，含有个人链接的原目录继续独立使用。仓库级指令仍由各项目管理。

模型缓存按账号读取。旧安装先运行 `account isolate-models` 核对。确认后追加 `--execute`，只解除指向原共享模型缓存的账号链接，不删除共享文件或复制其他账号的权限数据。

## 仓库内共享 Skills

`shared-skills/` 用于存放可跨账号、跨电脑复用的 Skill 源码，每个 Skill 独立成目录，以 `SKILL.md` 为入口。

- [jbotcoder](shared-skills/jbotcoder/SKILL.md) 用于在 Codex 对话中安排本机或双机工作流。控制端运行一次 `~/codex.sh skills install jbotcoder`，在项目里新开 Codex 会话后输入 `$jbotcoder` 和任务要求。

  ```text
  $jbotcoder 双机并行修复导出和列表分页，各自补测试，交叉审核。先给我看分工，不派单。
  $jbotcoder 按刚才的计划执行，验收通过后接收本地候选分支，不合并、不推送。
  $jbotcoder 查看本项目的工作流进度，列出阻塞原因、处理建议和已报告用量。
  ```

  正式双机派单会向登记节点传输任务要求和当前提交可达的 Git 历史，并调用配置的模型。只需在控制端安装这项 Skill。执行节点需已配对，并具备可用的 Codex 登录和项目工具链。自动生成的候选与合并提交使用 `JBotCoder` 署名，个人 Git 配置保持不变。更多操作见[工作流说明](docs/workbench.md#工作流与恢复中心)。

- [install-office-2024-ltsc](shared-skills/install-office-2024-ltsc/SKILL.md)：在 macOS 上安装、激活和验证 Office LTSC 2024 的 Word、Excel、PowerPoint，排除自动更新组件。后续版本另建 Skill，保留这一版。

- [webauto](shared-skills/webauto/SKILL.md) 是统一网页自动化入口。Lightpanda 用于普通网页读取，Obscura 按需用于公开单页截图，ego-lite 用于高级交互、登录和视觉验收。

按需使用 `~/codex.sh skills install NAME` 安装。更新 Router 程序不会自动替换已安装的 Skill。

## 可移植 Astra/Sol/Luna preset

新设备只需 clone 仓库并运行 `./install.sh`。安装后 preset 自动生效；也可以随时运行：

```bash
codex.sh config apply
codex.sh config status
```

程序内置共享指令、RTK 说明、两个推理 Profile、模型配置和两份 Agent 定义。安装器检查 Go、Codex CLI 和 RTK Token Killer。缺少 Codex 或 RTK 时可选择使用对应的官方安装器。非交互环境需要显式传入 `--force` 才会自动安装缺失组件。

已有共享预设会保留。以下选项允许安装缺失工具并备份替换已有启动链接，仍保留共享预设。

```bash
./install.sh --force
```

既有 `config.toml` 中非受管的 MCP、插件和其他设置会保留，现有 Skills、plugins 和 rules 目录也不会被清空。

默认受管字段固定为：主模型 `gpt-6.1-sol` / `xhigh`、默认子代理 `gpt-6-luna` / `xhigh`，以及 `luna-worker` 和 `sol-general` 的描述与 TOML 文件。`sol-general` 固定为 `gpt-6.1-sol` / `xhigh`，`luna-worker` 固定为 `gpt-6-luna` / `xhigh`。高质量模式的主模型为 `gpt-6-astra` / `medium`。`presets/sol-luna/AGENTS.md` 是完整共享指令的仓库源文件，覆盖按需加载 Skills/MCP/RTK、输出压缩、重试与等待熔断，以及 Astra/Sol/Luna 调度。

模式通过 Codex 原生 Profile 在启动时选择，不改写共享默认配置：

```bash
codex.sh               # 默认 GPT-6.1 Sol xhigh + GPT-6 Luna xhigh
codex.sh -p efficient  # 与默认相同，日常任务
codex.sh -p quality    # GPT-6 Astra medium + GPT-6 Luna xhigh，高质量任务
```

不传 `-p` 时与 `efficient` 相同。主代理按所选模式承担规划和验收；Luna 无法使用或经过两种不同尝试仍无实质进展时，由 `sol-general` 接管并向主代理回报。已移除 `ultra` profile；更新时会备份旧文件并移除其共享链接。本次显式选择推理档位：Astra `medium`、Sol 6.1 `xhigh`、Luna `xhigh`，不沿用模型默认档位。最新 Luna 的模型 ID 为 `gpt-6-luna`；已用官方模型说明及本机 Codex `model/list` 核验这三个模型与对应档位，未来更新需重新核验。

模型分工依据[官方模型说明](https://learn.chatgpt.com/docs/models)；认证存储与额度查询分别依据[官方认证文档](https://learn.chatgpt.com/docs/auth#credential-storage)和[app-server 协议](https://learn.chatgpt.com/docs/app-server)。模型和推理级别的实际可用性仍取决于账号与工作区授权。

仓库里的 `presets/sol-luna/AGENTS.md` 是通用模板。本机共享 `AGENTS.md` 由本机维护。各账号已有的独立指令会保留，业务仓库的 `AGENTS.md` 不在路由器配置管理范围内。共享配置与模板不同可运行 `config preview` 逐项查看。`config status` 仍严格核对受管 TOML 字段。

- `config preview` 显示保留的差异和校验码。根据预览中的文件名和校验码逐项处理。
- `config adopt FILE DIGEST` 校验本机和目标版本，备份后仅采用所选文件。主 TOML 使用受管字段合并，其他文件按完整文件替换。
- `config restore FILE` 获取恢复校验码，再追加该校验码执行恢复。备份或本机版本变化后停止。恢复也会备份当前版本。

## 更新其他电脑

首次安装更新命令前，在各电脑的仓库目录运行：

```bash
git pull --ff-only
./install.sh --force
```

以后使用：

```bash
~/codex.sh update
```

更新命令要求 Git 工作区干净且位于有 upstream 的分支，快进拉取后执行新版安装器并检查共享配置。保留本机配置、账号认证和 session；本地修改或分支分叉时停止，由你处理后再更新。它更新程序与仓库模板，不升级已安装的 Codex CLI。代码发布到上游后，其他电脑才能拉取对应版本。

## 让直接运行 `codex` 使用某个账号

```bash
~/codex.sh account default 3
codex
```

该命令会让默认 `~/.codex` 使用账号 3 的认证和 session，并接入共享配置。旧的默认认证文件会备份为 `auth.json.default-backup*`。

路由器默认先按 `account default` 决定账号，不满足时才轮换。若要固定本次运行某账号，请使用 `~/codex.sh -a 3`。

## 工作流与恢复

在「工作流」选中任务，打开[实时控制台与执行回放](docs/workbench.md#实时控制台与执行回放)查看开发、审核、命令输出和联合验收。也可从「新建巡检」设置[定时巡检与自动修复](docs/workbench.md#定时巡检与自动修复)。默认每 30 分钟核对远端分支，可同时检查 GitHub 新增 Issue。没有变化时跳过，自动推送需要在创建规则时单独勾选。

在项目中说「联合开发」，或运行 `codex.sh workflow joint "业务目标"`，可[预览聚合仓库和双机分工](docs/workbench.md#联合开发)。默认由本机终审，工作台或 JSON 计划还可[选择离线接管或指定独立账号](docs/workbench.md#选择终审位置)。确认后才派单。

在「工作流」创建单任务、只读审计、并行开发、依次开发、接力或自定义依赖。默认由本机调度。混合执行可以在本机开发、远端审核，或交换分工。常驻双机模式收到派单回执后，控制端可离线。条件、示例和接收步骤见[工作流使用说明](docs/workbench.md#工作流与恢复中心)。

「恢复中心」汇总待处理任务、工作流和等待原因。点「检查多机」获取远端状态。「本地 Codex」支持按状态多选，再按结果和删除资格筛选。清理时可勾选「已完成且可删除」，逐页选择并核对预览。

## 开发与验证

```bash
./scripts/verify quick
./scripts/verify full
mkdir -p dist
CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o dist/codex-router ./cmd/router-core
dist/codex-router --help
```

`quick` 运行脚本语法检查、差异检查及 Go 测试。`full` 另检查 `go vet` 和格式。发布前可按[工作台构建与验收](docs/workbench-delivery.md)运行 `./scripts/verify release`，额外检查内置页面和本机构建包的浏览器交互。项目自带的验证脚本或可选 Skill 可能需要自己的语言运行时。历史版本回归见 `tests/legacy/README.md`。

## 卸载

```bash
rm ~/codex.sh
```

此命令只移除启动链接，保留程序、用户数据和已安装的常驻服务。
