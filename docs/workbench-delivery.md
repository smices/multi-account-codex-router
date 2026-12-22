# 工作台构建与验收

[使用说明](workbench.md) · [会话与执行边界](workbench-contract.md)

## 本机前端更新

首次使用这套命令需要包含加载器的 Go 程序。前端开发机在 `workbench-ui` 中运行 `npm ci` 准备依赖。之后可在可信源代码目录直接构建并更新，保存过的本地修改也会包含在内。

```sh
(cd workbench-ui && npm run check && npm run update:ui)
./codex.sh ui status
```

[前端源码](../workbench-ui/src/routes/+page.svelte)使用 SvelteKit、shadcn-svelte 和 Tailwind CSS。[打包脚本](../workbench-ui/scripts/embed.mjs)将内联页面和依赖许可压缩为 `workbench-ui/build/workbench.ui`。单独执行 `npm run build` 只生成构建产物，保持正在使用的页面和内置页面不变。`npm run update:ui` 在构建成功后调用 `../codex.sh update ui`。只安装已构建的包、切换版本和运行工作台均无需 Node.js。

[Go 加载器](../cmd/router-core/ui_assets.go)只读取程序所在工作副本的固定构建位置。安装时检查文件类型、所有者、写权限、包格式、API 版本、大小和 SHA-256。压缩包上限为 4 MiB，解压页面上限为 12 MiB。只有显式安装才登记新包，启动和 `ui reload` 都不会扫描下载目录、当前项目或远程地址。仅在自己信任的工作副本中执行构建和安装。摘要用于发现损坏或与本机登记不符的替换，无法认证外部发布者，也无法防止同一系统用户同时改写程序、登记和包。

安装后的压缩包和版本登记保存在 Router 的用户私有目录。通常只保留当前与上一版的引用，以便重启和回滚。Go 在启动或热加载时校验、解压到内存，并同时切换页面和脚本安全策略。正常请求直接使用内存中的页面。磁盘上仍需要压缩包，工作副本的构建目录可以在安装成功后清理。

[本机控制命令](../cmd/router-core/ui_command.go)通过工作台私有 Unix 套接字通知运行中的服务，浏览器没有安装入口。运行 `./codex.sh ui status` 能区分运行版本和下次启动版本。如果现有进程尚不支持热加载，先保留任务，待空闲时再用带加载器的程序启动工作台。

## 更新内置页面

[Go 资源包](../resources.go)仍带有 `workbench-ui/embedded.html.gz`，便于单文件安装、首次启动和故障恢复。仅在有意更新这一基线时才运行以下命令，并单独检查压缩包差异。

```sh
(cd workbench-ui && npm run build:embedded)
./scripts/verify release
```

前端构建目录和依赖目录不提交。涉及不兼容的接口变化时，一并更新加载器和打包脚本的 API 版本，验证新程序的内置页面能独立工作。

## 实现入口

| 功能 | 源码 |
|---|---|
| 命令分发和原生启动 | [dispatch.go](../cmd/router-core/dispatch.go)、[accounts.go](../cmd/router-core/accounts.go) |
| 单页账号选择器和额度摘要 | [picker.go](../cmd/router-core/picker.go)、[picker_view.go](../cmd/router-core/picker_view.go) |
| 本机浏览器配对、状态和进程控制 | [workbench.go](../cmd/router-core/workbench.go) |
| 操作预览、一次确认与跨项目执行 | [web_actions.go](../cmd/router-core/web_actions.go) |
| 本机任务、双机队列与 HAPI | [web_local.go](../cmd/router-core/web_local.go)、[web_fleet.go](../cmd/router-core/web_fleet.go)、[web_hapi.go](../cmd/router-core/web_hapi.go) |
| 交互终端 | [会话启动和管理](../cmd/router-core/web_terminal.go)、[Go PTY](../cmd/router-core/web_pty.go)、[WebSocket 与 JSON-RPC](../cmd/router-core/web_socket.go)、[浏览器增量收发](../workbench-ui/src/lib/terminal-stream.ts) |
| 本机会话列表与控制 | [web_codex.go](../cmd/router-core/web_codex.go)、[web_codex_control.go](../cmd/router-core/web_codex_control.go) |
| 进度、历史与协作批次 | [web_progress.go](../cmd/router-core/web_progress.go)、[task_history.go](../cmd/router-core/task_history.go)、[web_batch.go](../cmd/router-core/web_batch.go) |
| 可选的 Gemini 工具 | [gemini.go](../cmd/router-core/gemini.go)、[gemini_session.go](../cmd/router-core/gemini_session.go) |
| 独立 CLI 向导 | [panel.go](../cmd/router-core/panel.go)、[cluster_wizard.go](../cmd/router-core/cluster_wizard.go) |

## 发布前复测

开发机进入 `workbench-ui` 执行 `npm ci`，回到仓库根目录运行 `./scripts/verify release`。需要本机 Chromium 或 Chrome，非标准安装位置可设置 `ROUTER_TEST_CHROME`。Playwright 仅用于开发验收。发布包的运行环境不需要 Node.js。命令检查普通前端构建未改动内置页面，再分别用内置页面和新生成的本机资源包运行浏览器验收。

浏览器用临时任务库、合成会话和回环测试服务，覆盖配对、状态组合、分页、跨页删除预览、固定表头、键盘、工作流向导、恢复入口与窄屏。删除预览结束后核对全部合成会话仍在。另一组浏览器操作用测试替身连续确认两批删除，核对恰好清理四条合成记录及对应文件，保留活动子会话。Go 测试另外覆盖真实 Git 合并、审核后漂移、模拟节点、回执丢失和队列重启。

发布前复测在本机完成，包含只读权限、工作流控制、审核证据、远端状态刷新、并发竞态检测和终端退出压力测试。竞态检测需要本机 C 编译工具链。测试使用合成数据，不会调用模型或部署程序。

真实节点验收单独运行。先确认服务空闲和程序摘要一致，在示例仓库运行 `codex.sh workflow rehearse local --execute` 与 `codex.sh workflow rehearse fleet --execute`，按返回的编号核对 `workflow status ID`。检查开发与审核分机、两条分支汇合、阶段回执和最终验收。演练不验证真实模型质量、供应商额度或断电重启。

## 用 Router 仓库做真实双机开发

先运行 `./codex.sh cluster status --build` 核对两台开发机的 Go、Node.js 和 npm 版本。使用常驻双机队列的并行模式，并发上限设为 2。把不同的文件分给两个步骤，同时核对开发和审查是否互换了机器。运行 `./codex.sh workflow status ID --summary` 查看各步分工、历次尝试、Token 和耗时。没有回执的用量标为“未报告”。即使模型运行成功后补丁被内容检查拦截，节点也会返回测得的用量和时间，拦截的补丁留在节点。用 `workflow status ID` 查看每次成功执行 Codex 的毫秒时间戳 `codexStartedMs` 和 `codexEndedMs`。它们表示 CLI 进程的时间范围，包含读取代码和调用工具的时间。跨机对比依赖时钟同步。缺失时间戳时不能用整个步骤的耗时推断模型调用并发。

在项目根目录运行 `go mod download` 和 `go mod verify` 准备控制端缓存。用 `./codex.sh cluster prepare-go` 预览依赖标识和大小，确认所有登记节点都可以接收这些依赖的源码后，再加 `--apply`。传输仅从本机模块缓存中选取 `go.sum` 对应的文件。节点按 `go.mod` 与 `go.sum` 的组合标识匹配私有包，依赖变更后需重新准备。回执校验包的传输完整性，实际依赖的校验和由准备脚本复核。未命中时保留原有的项目准备方式。

在 macOS 节点沙箱内，`scripts/agent-setup` 把 Go 模块下载到本次检出的私有目录。验证阶段关闭模块代理、复核校验和、编译测试程序并运行能在断网环境执行的测试。审核和联合验证还会执行静态检查。验证结束后移除本次模块缓存。这个阶段无法运行监听端口、创建外部临时目录和嵌套沙箱的测试。

控制端接收候选后，在每份候选和合并结果的独立检出目录中安装锁定的前端构建依赖，分别运行 `./scripts/verify release`。核实每步的 Git 提交、开发与审核回执及逐项验收证据，再决定是否合入项目。仅通过节点检查尚未完成本仓库的发布前复测。

## 回归检查

| 场景 | 预期 |
|---|---|
| 多开 | 默认账号和指定账号的三个终端并存，单独输入和退出，保留原生参数、默认账号与退出码 |
| 账号 | 添加、重新登录、改名、设默认、暂停和恢复分别核对。暂停或缺少认证时不能误开其他账号 |
| 额度 | 单个和批量查询区分认证失效、耗尽、无数据和网络失败，按实际窗口显示重置时间 |
| 入口 | 数字键、全局搜索、经典模式和面板别名不能回到高级菜单。快照和显式向导仍可调用 |
| 本机配对 | 不允许非本机 Host、跨站请求、失效配对码、未经授权的查询或任意命令。锁库、退出和新配对会撤销访问 |
| 单文件 | 从不含 Node.js、npm 和 pnpm 的 PATH 启动，浏览器完成配对、搜索、筛选、切换页面和断开，全程无外部资源请求 |
| 多机 | 先确认服务空闲，校验三机 Router 摘要一致，再用合成仓库执行并行演练和独立开发审核 |
| 任务操作 | 隔离任务库中测试新建、编辑、跨项目操作、过期基准复制、暂停和取消。重复确认只产生一次执行 |
| HAPI | 使用模拟机器和会话核对发送目标、默认权限、送达异常和已失效目录。真实环境只在明确授权后发送任务 |
| 候选接收 | 拒绝演练、未通过审核和基准不匹配的候选。导入通过的候选时保持当前分支不变 |
