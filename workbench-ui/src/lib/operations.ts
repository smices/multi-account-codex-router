export type Task = {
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
  advice: string;
  actions: string[] | null;
};
export type Project = { id: string; name: string };
export type Receipt = { id: string; action: string; phase: string; message: string };
export type State = {
  service: string;
  encrypted: boolean;
  scheduler: boolean;
  project: string;
  canPick: boolean;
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
    offline: boolean;
    canReceive: boolean;
  }[];
};
export type Hub = {
  machines: { id: string; name: string; online: boolean; dirs: Project[] }[];
  peers: { id: string; machine: string; project: string; busy: boolean }[];
};
export const labels: Record<string, string> = {
  terminal: '启动 Codex',
  draft: '保存草稿',
  run: '立即执行',
  queue: '后台排队',
  pause: '暂停',
  cancel: '取消任务',
  retry: '继续执行',
  recreate: '按最新提交建草稿',
  done: '标记完成',
  inspect: '查看验收摘要',
  fleet: '自动分配双机',
  'fleet-manual': '指定开发和审核机',
  receive: '接收候选分支',
  rehearse: '双机离线演练',
  'hapi-spawn': '新建 Codex 会话',
  'hapi-send': '转发到会话',
};
export const phases: Record<string, string> = {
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
