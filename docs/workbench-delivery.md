# 工作台构建与验收

[使用说明](workbench.md) · [会话与执行边界](workbench-contract.md)

## 发布路径

[前端源码](../workbench-ui/src/routes/+page.svelte)使用 SvelteKit、shadcn-svelte 和 Tailwind CSS。静态适配器生成内联页面。[打包脚本](../workbench-ui/scripts/embed.mjs)压缩为 `workbench-ui/embedded.html.gz`，由 [Go 资源包](../resources.go) 编入二进制。压缩包随源码提交，普通 Go 构建、源码安装和运行均无需 Node.js 或 npm。业务项目自身的测试依赖由项目决定。

仅编辑前端时才需要 Node.js 和 npm。从仓库根目录执行以下命令，提交前端源文件、依赖锁和更新后的压缩包。不要提交依赖目录或中间构建目录。

```sh
(cd workbench-ui && npm ci && npm run check && npm run build)
scripts/verify full
```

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

开发机进入 `workbench-ui` 执行 `npm ci`，回到仓库根目录运行 `./scripts/verify release`。需要本机 Chromium 或 Chrome，非标准安装位置可设置 `ROUTER_TEST_CHROME`。Playwright 仅用于开发验收。发布包的运行环境不需要 Node.js。命令会重建内嵌页面并比对构建前后的内容，如有差异，检查新产物后重新运行。

浏览器用临时任务库、合成会话和回环测试服务，覆盖配对、状态组合、分页、跨页删除预览、固定表头、键盘、工作流向导、恢复入口与窄屏。删除预览结束后核对全部合成会话仍在。另一组浏览器操作用测试替身连续确认两批删除，核对恰好清理四条合成记录及对应文件，保留活动子会话。Go 测试另外覆盖真实 Git 合并、审核后漂移、模拟节点、回执丢失和队列重启。

真实节点验收单独运行。先确认服务空闲和程序摘要一致，在示例仓库运行 `codex.sh workflow rehearse local --execute` 与 `codex.sh workflow rehearse fleet --execute`，按返回的编号核对 `workflow status ID`。检查开发与审核分机、两条分支汇合、阶段回执和最终验收。演练不验证真实模型质量、供应商额度或断电重启。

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
