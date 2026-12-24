export type Recovery = {
  cause?: string;
  changes?: string;
  title: string;
  detail: string;
  next: string;
  action: string;
  label: string;
};
export type ModelOption = { id: string; efforts: string[]; speeds: string[] };
export type Turn = {
  tokens?: number;
  input?: number;
  cached?: number;
  output?: number;
  reasoning?: number;
  elapsed?: number;
  requests?: number;
  model?: string;
  effort?: string;
  speed?: string;
};
export type Progress = {
  turn?: Turn;
  changes?: string;
  started?: number;
  updated?: number;
  elapsed?: number;
  round?: number;
  tokens?: number | null;
  input?: number | null;
  output?: number | null;
  activity?: string;
  events?: { at: number; text: string }[];
};
export type WebTerminal = {
  id: string;
  account: number;
  project: string;
  source: string;
  model: string;
  started: number;
  exited: boolean;
};
export type CodexSession = {
  terminal?: string;
  id: string;
  account: number;
  project: string;
  source: string;
  model: string;
  canDelete: boolean;
  deleteReason: string;
  phase: string;
  status: string;
  result: string;
  created: number;
  updated: number;
  duration?: number | null;
  actions: string[];
  progress: Progress;
};
export type CodexSessionFilterOptions = {
  projects: string[];
  models: string[];
  accounts: number[];
};
export type CodexOverview = {
  sessions: CodexSession[];
  total: number;
  offset: number;
  nextOffset: number | null;
  filters: CodexSessionFilterOptions;
  models?: Record<number, ModelOption[]>;
  unavailable: number;
  detection_unavailable?: boolean;
};
export type Task = {
  consoleTarget?: string;
  waitingReason?: string;
  attempts?: {
    id: number;
    started: number;
    updated: number;
    finished?: number;
    stage: string;
    outcome: string;
    developer: number;
    reviewer: number;
    tokens?: number;
    input?: number;
    output?: number;
    evidence: { round: number; quick?: string; review?: string; full?: string }[];
    changes?: { added: number; changed: number; deleted: number };
    failure?: { stage: string; kind: string; code?: number };
  }[];
  history: boolean;
  progress: Progress;
  id: string;
  project: string;
  projectId: string;
  title: string;
  phase: string;
  group: string;
  developer: string;
  reviewer: string;
  base: string;
  accept: string;
  reason: string;
  recovery?: Recovery;
  advice: string;
  actions: string[] | null;
};
export type Project = { id: string; name: string; aggregate?: boolean };
export type Receipt = {
  id: string;
  action: string;
  phase: string;
  message: string;
  session?: string;
};
export type WorkflowEvent = {
  stage: string;
  at: number;
  end?: number;
  status: string;
  id: string;
  tokens?: number;
  reason?: string;
  sha?: string;
  review?: { severity: string; detail: string }[];
  checks?: WorkflowCheck[];
};
export type WorkflowCheck = {
  criterion: string;
  sha: string;
  status: 'passed' | 'failed' | 'unverified';
  evidence: string;
};
export type WorkflowJob = {
  feedback?: string[];
  findings?: { severity: string; detail: string }[];
  checks?: WorkflowCheck[];
  revise?: boolean;
  phase: string;
  reason?: string;
  attempts?: WorkflowEvent[];
  sha?: string;
  parent?: string;
  tokens?: number;
  developer?: string;
  reviewer?: string;
  dev?: number;
  review?: number;
  progress?: Progress & { attempt?: number; stage?: string };
};
export type Workflow = {
  id: string;
  project: string;
  projectId: string;
  phase: string;
  pending?: 'pause' | 'cancel';
  withdrawn?: boolean;
  reason?: string;
  created: number;
  updated: number;
  sha?: string;
  base: string;
  verified?: number;
  storageBytes?: number;
  imported?: boolean;
  compatible: boolean;
  upgradePendingFinal?: boolean;
  canAdvanceFinal?: boolean;
  final?: {
    node?: string;
    model?: string;
    account?: number;
    phase: string;
    reason?: string;
    sha?: string;
    round?: number;
    tokens?: number;
    branches?: Record<string, string>;
    files?: Record<string, number>;
    started?: number;
    ended?: number;
    checks?: WorkflowCheck[];
    feedback?: string[];
  };
  spec: {
    executor: string;
    mode: string;
    limit: number;
    offline?: boolean;
    joint?: boolean;
    finalPolicy?: { mode: 'auto' | 'assigned'; node: string; account: number; model?: string };
    developer?: string;
    reviewer?: string;
    plan?: {
      aggregate: boolean;
      repos: {
        name: string;
        base: string;
        verify: string;
        readOnly: boolean;
        problem?: string;
        omitted?: string[];
    modules?: { name: string; base: string }[];
      }[];
    };
    steps: { goal: string; needs?: number[]; criteria?: string[] }[];
  };
  jobs: WorkflowJob[];
};
export type MonitorRule = {
  id: string; project: string; projectId: string; active: string; lastRun: string;
  next: number; checked: number; paused: boolean; status: string;
  spec: { goal: string; branch: string; minutes: number; executor: string; issues: boolean; push: boolean };
};
export type State = {
  monitors?: MonitorRule[];
  monitorError?: boolean;
  readOnly?: boolean;
  workflows?: Workflow[];
  workflowNodes?: string[];
  workflowError?: boolean;
  terminals: WebTerminal[];
  service: string;
  encrypted: boolean;
  scheduler: boolean;
  project: string;
  canPick: boolean;
  canGemini: boolean;
  projects: Project[];
  receipts: Receipt[];
  accounts: { id: number; alias: string; default: boolean; paused: boolean; auth: boolean }[];
  skills: { name: string; status: string; kind: string }[];
  skillsError: boolean;
  tasks: Task[];
};
export type Fleet = {
  service: string;
  nodes: { name: string; online: boolean; busy: boolean; load: number; quota: number }[];
  jobs: {
    id: string;
    title: string;
    phase: string;
    developer: string;
    reviewer: string;
    base: string;
    reason: string;
    recovery?: Recovery;
    offline: boolean;
    canReceive: boolean;
    batchId?: string;
    jobId?: string;
    mode?: string;
    projectId?: string;
    goal?: string;
    stage?: string;
    progress?: Progress & { attempt?: number; stage?: string };
    canIntegrate?: boolean;
    integration?: { verified: boolean; tree: string; verifiedAt: number; reason?: string };
  }[];
};
export type Hub = {
  machines: { id: string; name: string; online: boolean; dirs: Project[] }[];
  peers: { id: string; machine: string; project: string; busy: boolean }[];
};
export const labels: Record<string, string> = {
  'monitor-add': '新建定时巡检',
  'monitor-pause': '暂停巡检',
  'monitor-resume': '恢复巡检',
  'monitor-delete': '删除巡检规则',
  'monitor-check': '立即检查',
  'workflow-submit': '提交工作流',
  'workflow-resend': '按原编号补送',
  'workflow-retry': '重试工作流',
  'workflow-advance': '执行下一阶段',
  'workflow-receive': '接收候选分支',
  'workflow-pause': '暂停工作流',
  'workflow-resume': '恢复工作流',
  'workflow-cancel': '取消工作流',
  'workflow-delete': '删除工作流',
  'workflow-upgrade': '升级工作流版本',
  terminal: '在 Mac 终端打开',
  'web-terminal': '新建 Web 终端',
  'web-resume': '在终端接管',
  'web-terminal-stop': '结束终端',
  'web-terminal-close': '关闭标签',
  delete: '删除记录',
  cleanup: '清理工作区',
  purge: '批量清理',
  collaborate: '同项目协作',
  integrate: '联合验证',
  'parallel-rehearse': '并行离线演练',
  'codex-queue': '追加指令',
  'codex-resume': '继续一轮',
  'codex-stop': '停止本轮',
  'codex-delete': '删除会话',
  'codex-new': '新会话',
  carry: '保留改动创建新任务',
  checkpoint: '核对并接管改动',
  draft: '保存草稿',
  run: '立即执行',
  queue: '后台排队',
  pause: '暂停',
  cancel: '取消任务',
  retry: '继续执行',
  recreate: '仅复制需求到新草稿',
  done: '标记完成',
  inspect: '查看改动与验收',
  fleet: '自动分配双机',
  'fleet-manual': '指定开发和审核机',
  receive: '接收候选分支',
  rehearse: '双机离线演练',
  'hapi-spawn': '新建 Codex 会话',
  'hapi-send': '转发到会话',
};
export const phases: Record<string, string> = {
  managed: '工作台执行中',
  open: '已打开',
  idle: '可接管',
  'child-active': '子会话使用中',
  unknown: '占用未知',
  queued: '排队中',
  waiting: '等待资源',
  candidate: '待审核',
  auditing: '审核中',
  starting: '启动中',
  developing: '开发中',
  reviewing: '审核中',
  passed: '审核通过',
  rejected: '审核驳回',
  blocked: '阻塞',
  retry: '等待重试',
  failed: '失败',
  running: '执行中',
  done: '已完成',
  error: '未完成',
};
