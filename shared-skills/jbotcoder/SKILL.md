---
name: jbotcoder
description: 通过 Codex Router 在当前 Git 项目编排本机、混合或常驻双机工作流。用于要求 Router 派单、两台 mini 分工开发、交叉审核、接力、跟踪工作流、重试或接收候选的请求。普通代码修改和一般 Git 操作无需调用。
---

# JBotCoder

在控制端的目标仓库运行 `~/codex.sh`。用 Router 工作流协调真实节点，不能用同一会话的子智能体替代双机派单。收到节点分配的单项开发或审核任务时，按该项职责完成工作，避免递归派单。

- **查看进度**　直接跳到下方「跟踪与接收」。只查询时不建单、不重试。
- **只看方案**　给出项目、基准、步骤、文件分工、验收条件和执行位置，停在预览。只给技能名时，询问要完成的目标。
- **离线演练**　按需使用 `~/codex.sh workflow rehearse local` 或 `~/codex.sh workflow rehearse fleet`，执行时加 `--execute`。只用示例仓库，不调用模型，不能作为真实交付。
- **正式派单**　根据下面的规则生成计划，用户不需要手写 JSON。

## 编排与派单

1. 核对当前 Git 项目、HEAD 和工作区。正式派单需要干净的工作区和已跟踪、可执行的 `scripts/verify`，能处理 `quick` 和 `full`。缺少条件时说明具体阻塞，保留用户改动。任务库锁定时让用户在本机终端用 `~/codex.sh vault unlock` 解锁，不索取密码。
2. 默认用 `executor: local`。双机选 `fleet`，先用 `~/codex.sh cluster status` 和 `~/codex.sh fleet status` 核对节点版本、在线和忙闲。单项由一台开发、另一台审核。两机同时开发时安排两项独立任务，`limit` 设为 2，省略固定角色，交给调度器分配并交叉审核。用户要求本机和一台远端协作时用 `hybrid`，只指定 `developer` 或 `reviewer` 中的一个已登记节点。无需输入 SSH 地址。
3. 独立步骤用 `parallel` 并写明各自可改文件和可验证结果。后一步要用前一步产物时选 `chain`，复杂分叉用 `custom` 和从 1 开始引用前序步骤的 `needs`。把共享文件交给单一步骤。验证入口和依赖锁文件受保护，相关改动要单独安排。

以下示例展示正式双机计划，按实际项目替换目标和验收条件。

```json
{
  "executor": "fleet",
  "mode": "parallel",
  "limit": 2,
  "offline": false,
  "steps": [
    {"goal": "只修改导出模块与对应测试，修复空结果报错", "criteria": ["空结果仅导出表头", "已有数据正常导出"]},
    {"goal": "只修改列表模块与对应测试，修复筛选后页码越界", "criteria": ["筛选后返回第一页", "清空筛选恢复全部数据"]}
  ]
}
```

把计划写入仓库外仅本人可读的临时文件，用变量 `plan` 保存文件路径。用 `~/codex.sh workflow submit "$plan"` 预览。正式执行会调用模型，跨机还会传输任务要求及 HEAD 可达的 Git 历史。核对范围和现有授权，缺少必要授权时先确认。获准后用同一计划执行 `~/codex.sh workflow submit "$plan" --execute`，记录工作流编号并清理临时文件。仅在常驻队列确认接收后告知用户控制端可以离线。

## 跟踪与接收

- 没有编号时用 `~/codex.sh workflow status` 列出记录，先核对目标项目与工作流编号。用 `~/codex.sh workflow status ID --summary` 查看分工、进度、耗时和 Token。需要分析阻塞、审核证据或提交时，读取 `~/codex.sh workflow status ID` 的 JSON，仅展示必要字段。缺失用量标为未报告。
- 派单未确认时按原编号核对，必要时预览 `~/codex.sh workflow resend ID`。阻塞时先说明失败步骤、原因和处理办法。经授权用 `~/codex.sh workflow retry ID` 预览后加 `--execute`，让被退回的步骤整改再审核。避免重复建单或反复调用同一失败任务。
- 要求交付时跟踪至终态。核对整体 `passed`、联合验收、候选提交与条件证据。在原项目预览 `~/codex.sh workflow receive ID`，按授权加 `--execute` 创建本地候选分支。检查差异，按项目要求在隔离检出目录复测。分别说明已入队、已验收、已接收、已合入或已推送到哪一步。接收不会自动合并或推送。
