<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { ArrowRight, Check, GitBranch, Layers, Plus, RefreshCw, ScrollText, X } from '@lucide/svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import {
    labels,
    type State,
    type Workflow,
    type WorkflowCheck,
    type Project,
  } from './operations';
  import MonitorPanel from './MonitorPanel.svelte';
  import WorkflowConsole from './WorkflowConsole.svelte';

  let {
    data,
    post,
    reload,
    token,
  }: {
    data: State;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
    token?: string;
  } = $props();

  const modes: Record<string, [string, string]> = {
    joint: ['联合开发', '自动识别关联仓库，双机分工开发与审核，可选择本机终审或离线接管。'],
    single: ['开发与验收', '开发、快速验证、独立审查和完整验收。'],
    audit: ['只读审计', '在本机审核原提交并运行完整验证，不创建候选分支。'],
    parallel: ['并行开发', '各任务从同一提交开始，独立审核后一起验证。'],
    serial: ['依次执行', '各任务使用同一提交，上一项通过后才开始下一项。'],
    chain: ['接力开发', '每项检出上一项通过审核的代码，然后继续。'],
    custom: ['自定义依赖', '每项可选多个前序任务，全部通过后合并它们的成果。'],
  };
  const status: Record<string, string> = {
    queued: '等待执行',
    running: '执行中',
    waiting: '等待资源',
    paused: '已暂停',
    cancelled: '已取消',
    unconfirmed: '待核对回执',
    candidate: '等待审核',
    skipped: '等待前序修复',
    passed: '已通过',
    blocked: '阻塞',
    failed: '失败',
    interrupted: '中断',
    final_pending: '等待最终复核',
    final_running: '最终复核中',
    final_blocked: '最终复核未通过',
  };
  const stage: Record<string, string> = {
    develop: '开发与快验',
    review: '审核与完整验证',
    audit: '只读审计',
    final: '本机终审',
  };
  const checkStatus: Record<WorkflowCheck['status'], string> = {
    passed: '通过',
    failed: '未通过',
    unverified: '未核验',
  };
  const locations: Record<string, string> = {
    local: '本机',
    hybrid: '本机与远端',
    fleet: '常驻双机',
  };
  const tabs = [
    ['all', '全部'],
    ['active', '执行与排队'],
    ['attention', '需要处理'],
    ['passed', '已通过'],
  ];
  const group = (w: Workflow) =>
    w.phase === 'passed'
      ? 'passed'
      : ['blocked', 'final_blocked', 'waiting', 'unconfirmed', 'paused', 'cancelled'].includes(w.phase)
        ? 'attention'
        : 'active';
  const time = (t: number) =>
    new Date(t * 1000).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    });
  const describe = (e: unknown) =>
    e instanceof Error ? e.message : '操作未完成，请刷新状态再试。';
  const all = $derived(data.workflows ?? []);
  let tab = $state('all'),
    current = $state('');
  const rows = $derived(all.filter((w) => tab === 'all' || group(w) === tab));
  let consoleWorkflowId = $state('');
  let consoleStep = $state<number>();
  const consoleWorkflow = $derived(all.find((w) => w.id === consoleWorkflowId));
  // Keep actions on the watched job even when a new job arrives or a status filter changes.
  const active = $derived(consoleWorkflow ?? rows.find((w) => w.id === current) ?? rows[0]);
  const nodes = $derived(data.workflowNodes ?? []);
  const accounts = $derived(data.accounts.filter((a) => a.auth && !a.paused));
  const live = $derived(
    active && ['running', 'waiting', 'queued', 'final_pending', 'final_running'].includes(active.phase),
  );
  const autoRefresh = $derived(live || active?.phase === 'unconfirmed');
  const canPause = $derived(
    !data.readOnly &&
      !!active &&
      ['running', 'waiting', 'queued'].includes(active.phase) &&
      !active.pending,
  );
  const canResume = $derived(!data.readOnly && active?.phase === 'paused' && active.compatible);
  const canCancel = $derived(
    !data.readOnly &&
      !!active &&
      ['running', 'waiting', 'queued', 'paused', 'blocked', 'unconfirmed', 'final_pending', 'final_blocked'].includes(active.phase) &&
      !active.pending,
  );
  const canDelete = $derived(
    !data.readOnly && !!active && ['blocked', 'final_blocked', 'cancelled', 'passed'].includes(active.phase),
  );
  const canUpgrade = $derived(
    !data.readOnly &&
      !!active &&
      !active.compatible &&
      (active.upgradePendingFinal ||
        ['queued', 'waiting', 'paused', 'blocked'].includes(active.phase)),
  );
  const summary = (w: Workflow) =>
    w.jobs.filter((j) => j.phase === 'passed').length + ' / ' + w.jobs.length;
  const isTerminal = (w: Workflow) =>
    ['passed', 'blocked', 'final_blocked', 'failed', 'cancelled', 'interrupted'].includes(w.phase);
  function showConsole(workflow: Workflow, step?: number) {
    current = workflow.id;
    consoleWorkflowId = workflow.id;
    consoleStep = step;
    void tick().then(() => detail?.querySelector('.workflow-console')?.scrollIntoView({ block: 'start' }));
  }
  function closeConsole() {
    consoleWorkflowId = '';
    consoleStep = undefined;
  }
  const role = (host?: string, id?: number) => host || (id ? '本机 #' + id : '待分配');
  let modal: HTMLDialogElement;
  let page = $state(0),
    mode = $state('single'),
    place = $state('local'),
    offline = $state(false);
  let project = $state(''),
    directory = $state(''),
    extra = $state<Project>();
  const projects = $derived(
    extra && !data.projects.some((p) => p.id === extra?.id)
      ? [...data.projects, extra]
      : data.projects,
  );
  let limit = $state(1),
    dev = $state(0),
    review = $state(0),
    distinct = $state(false);
  let finalMode = $state<'strict' | 'auto' | 'assigned'>('strict');
  let finalAccount = $state(0);
  let finalModel = $state('');
  let finalAccounts = $state<number[]>([]);
  let accountRequest = 0;
  let accountMessage = $state('');
  let developer = $state(''),
    reviewer = $state(''),
    manual = $state(false),
    remoteRole = $state('review');
  type JointRepo = {
    omitted?: string[];
    modules?: { name: string; base: string }[];
    name: string;
    base: string;
    verify: string;
    readOnly: boolean;
    problem?: string;
  };
  let jointProjectId = $state(''),
    jointAggregate = $state(false),
    jointRepos = $state<JointRepo[]>([]),
    jointLoading = $state(false),
    jointRequest = $state(0),
    jointError = $state(''),
    jointScope = $state<'all' | 'selected'>('all'),
    selectedRepos = $state<string[]>([]);
  type Goal = { goal: string; needs: number[]; key: number; criteriaText: string };
  let steps = $state<Goal[]>([]);
  let templateChosen = false;
  let immediateReview = $state(false);
  let action = $state('workflow-submit'),
    plan = $state<{ id: string; summary: string }>(),
    pending = $state(false),
    problem = $state('');
  let fetching = $state(false),
    fetchingId = $state('');
  let refreshState = $state<
    Record<string, { lastSuccess?: number; nextRetry?: number; failures: number; error?: string }>
  >({});
  export function focusWorkflow(id: string) {
    closeConsole();
    tab = 'all';
    current = id;
  }
  const creating = $derived(action === 'workflow-submit');
  const multiple = $derived(!['single', 'audit'].includes(mode));
  const localDev = $derived(
    mode !== 'audit' && (place === 'local' || (place === 'hybrid' && remoteRole === 'review')),
  );
  const localReview = $derived(
    place === 'local' || (place === 'hybrid' && remoteRole === 'develop'),
  );
  const remoteDev = $derived(
    place === 'hybrid' ? remoteRole === 'develop' : place === 'fleet' && manual,
  );
  const remoteReview = $derived(
    place === 'hybrid' ? remoteRole === 'review' : place === 'fleet' && manual,
  );
  let detail = $state<HTMLElement>();
  async function loadFinalAccounts() {
    const request = ++accountRequest;
    finalAccounts = [];
    finalAccount = 0;
    accountMessage = '';
    if (finalMode === 'strict' || !developer || !reviewer || reviewer === developer) return;
    accountMessage = '正在核对节点登录…';
    try {
      const ids = await post<number[]>('joint-accounts', { developer, reviewer });
      if (request !== accountRequest) return;
      finalAccounts = ids;
      accountMessage = ids.length
        ? '执行前会重新检查独立登录和资源状态。'
        : '审核节点没有独立账号。可使用严格模式，或为审核节点配置其他登录。';
    } catch (e) {
      if (request === accountRequest) accountMessage = describe(e);
    }
  }
  function template(value: string) {
    accountRequest++;
    finalMode = 'strict';
    finalAccounts = [];
    finalAccount = 0;
    finalModel = '';
    accountMessage = '';
    mode = value;
    if (mode === 'joint') {
      place = 'fleet';
      manual = true;
      offline = false;
      limit = 1;
      if (steps.length < 1) add();
      steps = steps.slice(0, 1);
      developer = nodes[0] ?? '';
      reviewer = nodes.find((node) => node !== developer) ?? '';
      return;
    }
    if (mode === 'audit') place = 'local';
    limit = ['custom', 'parallel'].includes(mode) ? 2 : 1;
    if (!['single', 'audit'].includes(value) && steps.length < 2) add();
  }
  function add() {
    if (steps.length < 12)
      steps.push({ goal: '', needs: [], key: steps.length + 1, criteriaText: '' });
  }
  export function open() {
    if (data.readOnly) return;
    page = 0;
    plan = undefined;
    problem = '';
    action = 'workflow-submit';
    place = 'local';
    offline = false;
    project = data.project || projects[0]?.id || '';
    directory = '';
    developer = reviewer = '';
    dev = review = 0;
    manual = distinct = false;
    remoteRole = 'review';
    steps = [];
    add();
    templateChosen = false;
    template('single');
    modal.showModal();
    jointError = '';
    jointScope = 'all';
    selectedRepos = [];
    if (project && jointProjectId === project) {
      if (jointAggregate) template('joint');
    } else if (project) void discoverProject(project);
  }
  async function focusPage() {
    await tick();
    modal.scrollTop = 0;
    modal.querySelector<HTMLElement>('h2')?.focus();
  }
  async function pick(path = false) {
    if (data.readOnly) return;
    pending = true;
    problem = '';
    try {
      extra = await post<Project>(
        path ? 'project' : 'pick',
        path ? { path: directory.trim() } : {},
      );
      directory = '';
      chooseProject(extra.id);
    } catch (e) {
      problem = describe(e);
    } finally {
      pending = false;
    }
  }
  async function discoverProject(id: string) {
    if (!id || jointProjectId === id) return;
    const request = ++jointRequest;
    jointLoading = true;
    jointError = '';
    jointProjectId = '';
    jointAggregate = false;
    jointRepos = [];
    jointScope = 'all';
    selectedRepos = [];
    try {
      const discovery = await post<{ aggregate: boolean; repos: JointRepo[] }>('joint-discover', {
        project: id,
      });
      if (project !== id || request !== jointRequest) return;
      jointProjectId = id;
      jointAggregate = discovery.aggregate;
      jointRepos = discovery.repos ?? [];
      if (page !== 0 || offline || templateChosen) return;
      if (discovery.aggregate) template('joint');
      else if (mode === 'joint') template('single');
    } catch (e) {
      if (project === id && request === jointRequest) jointError = describe(e);
    } finally {
      if (request === jointRequest) {
        jointLoading = false;
      }
    }
  }
  function chooseProject(id: string) {
    templateChosen = false;
    project = id;
    jointProjectId = '';
    jointError = '';
    jointRepos = [];
    jointAggregate = false;
    jointScope = 'all';
    selectedRepos = [];
    if (projects.find((candidate) => candidate.id === id)?.aggregate) template('joint');
    void discoverProject(id);
  }
  function chooseScope(value: 'all' | 'selected') {
    jointScope = value;
    if (value === 'selected' && selectedRepos.length === 0)
      selectedRepos = jointRepos.map((repo) => repo.name);
  }
  async function preview(payload: object) {
    if (data.readOnly) return;
    pending = true;
    problem = '';
    try {
      plan = await post('preview', payload);
      await focusPage();
    } catch (e) {
      problem = describe(e);
    } finally {
      pending = false;
    }
  }
  async function operate(w: Workflow, kind: string, step = 0) {
    if (data.readOnly || pending) return;
    action = kind;
    immediateReview = kind === 'workflow-advance' && !!w.spec.joint;
    plan = undefined;
    problem = '';
    modal.showModal();
    await preview({ action, project: w.projectId, target: w.id, step });
  }
  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (data.readOnly) {
      problem = '当前角色为只读查看，不能确认工作流操作。';
      return;
    }
    if (pending) return;
    if (plan) {
      const id = plan.id;
      pending = true;
      problem = '';
      try {
        await post('confirm', { id });
        modal.close();
        if (creating) focusWorkflow('');
        await reload();
      } catch (e) {
        problem = describe(e);
        plan = undefined;
        if (creating) page = 2;
      } finally {
        pending = false;
      }
      return;
    }
    if (!creating) return;
    problem = '';
    if (directory.trim()) {
      problem = '请先点「使用路径」确认项目，或清空目录输入框。';
      return;
    }
    if (page === 1) {
      const issue = (multiple ? steps : steps.slice(0, 1))
        .map((step, i) => {
          const reason = criteriaProblem(step.criteriaText);
          return reason ? `第 ${i + 1} 项：${reason}` : '';
        })
        .find(Boolean);
      if (issue) {
        problem = issue;
        return;
      }
    }
    if (page < 2) {
      if (page === 0 && !offline && project && jointProjectId !== project) {
        if (jointLoading) return;
        await discoverProject(project);
        if (jointProjectId !== project && (mode === 'joint' || projects.find((p) => p.id === project)?.aggregate)) {
          if (jointError) problem = jointError;
          return;
        }
      }
      if (mode === 'joint' && (jointLoading || jointError || !jointRepos.length)) {
        problem = jointLoading
          ? '正在识别项目中的 Git 仓库，请稍后再试。'
          : jointError || '未检测到可联合开发的 Git 仓库。';
        return;
      }
      page++;
      await focusPage();
      return;
    }
    if (remoteDev && remoteReview && developer === reviewer) {
      problem = '请为开发和审核选择不同的节点。';
      return;
    }
    if (mode === 'joint' && (!developer || !reviewer || developer === reviewer)) {
      problem = '联合开发需要选择两台不同的开发和审查节点。';
      return;
    }
    if (mode === 'joint' && jointScope === 'selected' && !selectedRepos.length) {
      problem = '请至少选择一个仓库，或切换为全部自动识别仓库。';
      return;
    }
    if (mode === 'joint') {
      if (finalMode === 'assigned' && !finalAccounts.includes(finalAccount)) {
        problem = '请选择一个与开发、审核登录均不同的终审账号。';
        return;
      }
      await preview({
        action,
        project,
        workflow: {
          joint: true,
          executor: 'fleet',
          mode: 'parallel',
          limit: 1,
          steps: [
            {
              goal: steps[0]?.goal.trim().replace(/[\r\n\t]+/g, ' ') ?? '',
              criteria: criteriaLines(steps[0]?.criteriaText ?? ''),
            },
          ],
          developer,
          reviewer,
          selected: jointScope === 'selected' ? selectedRepos : undefined,
          finalPolicy: finalMode === 'strict' ? undefined : {
            mode: finalMode,
            node: reviewer,
            account: finalAccount,
            model: finalModel.trim() || undefined,
          },
        },
      });
      return;
    }
    await preview({
      action,
      project,
      workflow: {
        mode: mode === 'single' ? 'parallel' : mode,
        executor: place,
        offline,
        limit,
        steps: (multiple ? steps : steps.slice(0, 1)).map((v, i) => ({
          goal: offline ? '离线演练 ' + (i + 1) : v.goal.trim().replace(/[\r\n\t]+/g, ' '),
          needs: mode === 'custom' ? v.needs : [],
          criteria: criteriaLines(v.criteriaText),
        })),
        dev: localDev && !offline ? dev : 0,
        review: localReview && !offline ? review : 0,
        distinct: localDev && localReview && !offline && distinct,
        developer: remoteDev ? developer : '',
        reviewer: remoteReview ? reviewer : '',
      },
    });
  }
  async function refreshRemote(id: string) {
    if (data.readOnly || fetching || pending || modal?.open) return;
    fetching = true;
    fetchingId = id;
    let refreshSucceeded = false;
    try {
      await post('workflow-refresh', { id });
      refreshSucceeded = true;
      refreshState[id] = {
        lastSuccess: Date.now(),
        nextRetry: Date.now() + 12_000,
        failures: 0,
      };
    } catch (e) {
      const failures = (refreshState[id]?.failures ?? 0) + 1;
      const delay = Math.min(12_000 * 2 ** (failures - 1), 120_000);
      refreshState[id] = {
        ...refreshState[id],
        failures,
        error: describe(e),
        nextRetry: Date.now() + delay,
      };
    } finally {
      fetching = false;
      fetchingId = '';
    }
    if (refreshSucceeded) await reload();
  }
  onMount(() => {
    const timer = setInterval(() => {
      if (
        document.hidden ||
        data.readOnly ||
        pending ||
        modal?.open ||
        active?.spec.executor !== 'fleet' ||
        !autoRefresh
      )
        return;
      const nextRetry = refreshState[active.id]?.nextRetry ?? 0;
      if (Date.now() >= nextRetry) void refreshRemote(active.id);
    }, 1000);
    return () => clearInterval(timer);
  });
  function criteriaLines(value: string) {
    return value
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter(Boolean);
  }
  function criteriaProblem(value: string) {
    const lines = criteriaLines(value);
    if (lines.length > 10) return '每项任务最多填写 10 条验收标准。';
    if (lines.some((line) => [...line].length > 240)) return '每条验收标准最多 240 字。';
    if (new Set(lines).size !== lines.length) return '验收标准不能重复。';
    return '';
  }
  function formatBytes(value: number) {
    if (value < 1024) return `${value} B`;
    if (value < 1024 ** 2) return `${(value / 1024).toFixed(1)} KB`;
    if (value < 1024 ** 3) return `${(value / 1024 ** 2).toFixed(1)} MB`;
    return `${(value / 1024 ** 3).toFixed(1)} GB`;
  }
  function reviewFindings(job: Workflow['jobs'][number]) {
    if (job.findings?.length) return job.findings;
    return (job.feedback ?? []).map((detail) => ({ severity: 'review', detail }));
  }
  function verification(repo: JointRepo) {
    return repo.verify || (repo.readOnly ? '无独立验证，由使用方项目检查' : '未配置');
  }
  function criterionCheck(job: Workflow['jobs'][number], criterion: string) {
    return job.checks?.find(
      (item) => item.criterion === criterion && (!job.sha || item.sha === job.sha),
    );
  }
  function historicalFindings(
    job: Workflow['jobs'][number],
    attempt: NonNullable<Workflow['jobs'][number]['attempts']>[number],
    index: number,
  ) {
    const findings = attempt.review ?? [];
    if (index !== (job.attempts?.length ?? 0) - 1) return findings;
    const current = reviewFindings(job);
    return findings.filter(
      (finding) =>
        !current.some(
          (current) =>
            current.detail === finding.detail &&
            (current.severity === finding.severity || current.severity === 'review'),
        ),
    );
  }
  function historicalChecks(
    job: Workflow['jobs'][number],
    attempt: NonNullable<Workflow['jobs'][number]['attempts']>[number],
    index: number,
  ) {
    const checks = attempt.checks ?? [];
    if (index !== (job.attempts?.length ?? 0) - 1) return checks;
    return checks.filter(
      (check) =>
        !job.checks?.some(
          (current) =>
            current.criterion === check.criterion &&
            current.sha === check.sha &&
            current.status === check.status &&
            current.evidence === check.evidence,
        ),
    );
  }
</script>

{#if !data.readOnly}
  <MonitorPanel {data} {post} {reload} focus={focusWorkflow} />
{/if}
<div class="controls-row filters" aria-label="筛选工作流">
  {#each tabs as t (t[0])}
    <button
      aria-pressed={tab === t[0]}
      onclick={() => {
        closeConsole();
        tab = t[0];
        current = '';
      }}
    >
      {t[1]} <b>{all.filter((w) => t[0] === 'all' || group(w) === t[0]).length}</b>
    </button>
  {/each}
</div>
{#if !data.readOnly && !data.scheduler && active?.spec.executor !== 'fleet' && (!active || live)}<p
    class="notice"
  >
    本机调度器未常驻。入队后可手动执行下一阶段，或在终端运行 <code>~/codex.sh local install</code>。
  </p>{/if}
{#if data.readOnly}<p class="notice" role="status">
    当前角色为只读查看。工作流详情和审查证据仍可查看，所有更改与回执刷新操作均已停用。
  </p>{/if}
{#if data.workflowError}<p role="alert" class="error">
    工作流记录读取失败，请核对任务库解锁状态并刷新。
  </p>{/if}
{#if active}
  <div class="wf-grid">
    <div class="panel wf-list" aria-label="工作流列表">
      {#each rows as row (row.id)}
        <button
          class={{ chosen: row.id === active.id }}
          data-workflow-id={row.id}
          aria-current={row.id === active.id ? 'true' : undefined}
          onclick={() => {
            current = row.id;
            closeConsole();
            if (window.matchMedia('(max-width: 900px)').matches)
              detail?.scrollIntoView({ block: 'start' });
          }}
        >
          <span>
            <b>{row.project}</b><b
              class={{ attention: group(row) === 'attention', done: row.phase === 'passed' }}
            >
              {status[row.phase] || row.phase}
            </b>
          </span>
          <span>{row.spec.steps[0].goal}</span>
          <small>
            {locations[row.spec.executor]} · {summary(row)} 项通过 · {time(row.created)}
          </small>
        </button>
      {/each}
    </div>
    <section class="panel detail" bind:this={detail}>
      <div class="controls-row">
        <h2>
          <GitBranch size={18} />{active.project} · {active.spec.offline
            ? '离线演练'
            : active.spec.joint ? '联合开发' : modes[active.spec.mode]?.[0]}
        </h2>
        <b class={{ done: active.phase === 'passed', attention: group(active) === 'attention' }}>
          {status[active.phase] || active.phase}
        </b>
      </div>
      <p>
        {locations[active.spec.executor]} · {summary(active)} 项通过 · 并发上限 {active.spec.limit}
      </p>
      <small>
        工作流 {active.id} · 基准 {active.base.slice(0, 10)} · 更新于 {time(active.updated)}
      </small>
      {#if active.reason && !active.final}<div class="diagnosis">
          <b>{active.reason}</b>
          <p>
            {active.phase === 'unconfirmed'
              ? '先刷新回执。未送达时可补送，或选择取消工作流核实后撤销。'
              : active.phase === 'waiting'
                ? '资源恢复后会自动继续。'
                : active.compatible
                  ? '核对下方失败阶段和候选内容后再重试。'
                  : '当前运行版本不兼容。可预览升级操作；已通过步骤会保留。'}
          </p>
        </div>{/if}
      {#if active.pending === 'pause'}<p class="notice" role="status">
          暂停请求已排队，将在当前安全阶段结束后生效。
        </p>{/if}
      {#if active.pending === 'cancel'}<p class="notice" role="status">
          取消请求已排队，将在当前安全阶段结束后生效。
        </p>{/if}
      {#if active.phase === 'paused'}<p class="notice" role="status">
          工作流已暂停。{active.compatible
            ? '恢复后会从尚未通过的安全阶段继续。'
            : '先升级到当前兼容版本，再手动恢复。'}
        </p>{/if}
      {#if active.phase === 'cancelled'}<p class="notice" role="status">
          工作流已取消，不会继续执行；可删除记录及其工作流数据。
        </p>{/if}
      {#if !active.compatible && active.phase !== 'unconfirmed' && active.phase !== 'cancelled' && active.phase !== 'passed'}<p
          class="attention"
        >
          此工作流由其他版本创建；升级预览会说明版本重绑和保留的已通过步骤。
        </p>{/if}
      {#if active.storageBytes !== undefined && canDelete}<small>
          本机可清理的 Git 包约 {formatBytes(active.storageBytes)}。
        </small>{/if}
      {#if active.spec.executor === 'fleet' && !active.withdrawn && !data.readOnly && (!active.final || !!active.spec.finalPolicy)}
        <p class="refresh-meta" aria-live="polite">
          {#if fetchingId === active.id}正在核对常驻节点回执…
          {:else if refreshState[active.id]?.error}
            {refreshState[active.id].error}
            {#if refreshState[active.id].lastSuccess}
              · 最近成功 {time(Math.floor(refreshState[active.id].lastSuccess! / 1000))}
            {/if}
            {#if autoRefresh}· 下次自动重试 {time(
                Math.floor((refreshState[active.id].nextRetry ?? 0) / 1000),
              )}{:else}· 请手动刷新回执{/if}
          {:else if refreshState[active.id]?.lastSuccess}
            最近一次回执核对 {time(Math.floor(refreshState[active.id].lastSuccess! / 1000))}
            {#if autoRefresh}· 下次自动核对 {time(
                Math.floor((refreshState[active.id].nextRetry ?? 0) / 1000),
              )}{/if}
          {:else if autoRefresh}等待自动核对常驻节点回执{:else}当前为上次同步的快照，可手动刷新回执。{/if}
        </p>
      {/if}
      {#if active.verified && active.phase === 'passed'}<p class="done">
          <Check size={16} />{active.spec.mode === 'audit' ? '只读审计已通过' : '联合验收通过'} · {active.sha?.slice(
            0,
            12,
          )} · {time(active.verified)}
        </p>{/if}
      {#if active.spec.finalPolicy}
        <p>常驻调度 · {active.spec.finalPolicy.mode === 'auto' ? '本机优先，离线 10 分钟后接管' : '指定终审'} · {active.spec.finalPolicy.node}
          · {active.spec.finalPolicy.account ? '#' + active.spec.finalPolicy.account : '自动选独立账号'}
          · {active.spec.finalPolicy.model || '默认模型'}</p>
      {/if}
      {#if active.spec.joint && active.final}
        <section class="joint-final" aria-label={active.spec.finalPolicy ? "独立终审" : "本机独立终审"}>
          <h3>{active.spec.finalPolicy ? '独立终审' : '本机独立终审'} · {status[active.final.phase] || active.final.phase}</h3>
          {#if active.final.node}
            <p>执行位置 · {active.final.node} {active.final.account ? '#' + active.final.account : ''} · {active.final.model || '默认模型'}</p>
          {/if}
          {#if active.reason || active.final.reason}
            <p class="attention">{active.reason || active.final.reason}</p>
          {/if}
          {#if !data.readOnly && active.canAdvanceFinal && !active.pending && active.compatible && active.phase === 'final_pending'}
            <p>恢复正常后会自动终审。也可只为这次终审放行内存警告。内存压力严重或 CPU 过载时仍会等待。</p>
            <Button size="sm" disabled={pending} onclick={() => operate(active, 'workflow-advance')}>
              立即终审
            </Button>
          {/if}
          <p>
            {#if active.final.sha}提交 {active.final.sha.slice(0, 12)} · {/if}
            {#if active.final.round !== undefined}第 {active.final.round} 轮 · {/if}
            {active.final.tokens?.toLocaleString() ?? '未上报'} Token
          </p>
          {#if active.final.started && active.final.ended && active.final.ended >= active.final.started}
            <small>本轮终审用时 {active.final.ended - active.final.started} 秒</small>
          {/if}
          {#each active.final.checks ?? [] as check (check.criterion)}
            <p>{checkStatus[check.status]} · {check.criterion} · {check.evidence}</p>
          {/each}
          {#if active.final.branches && Object.keys(active.final.branches).length}
            <div class="joint-branches">
              {#each Object.entries(active.final.branches) as [name, sha] (name)}
                <small>{name} · router/workflow-{active.id} · {sha.slice(0, 12)}</small>
              {/each}
            </div>
          {/if}
          {#each active.final.feedback ?? [] as feedback, index (index)}<p>{feedback}</p>{/each}
        </section>
      {/if}
      {#if active.spec.joint && active.spec.plan?.repos?.length}
        <section class="joint-repos" aria-label="联合开发仓库范围">
          <h3>识别到的仓库</h3>
          <p>
            {active.spec.plan.aggregate ? '聚合项目' : '单 Git 项目'} · 开发 {active.spec.developer || '待分配'} · 审查 {active.spec.reviewer || '待分配'}
          </p>
          {#each active.spec.plan.repos as repo (repo.name)}
            <div class="joint-repo">
              <b>{repo.name}</b>
              {#if active.final?.files && !repo.readOnly}
                <small>{active.final.files[repo.name] ?? 0} 个文件有改动 · 完整验证通过</small>
              {/if}
              <span>{repo.readOnly ? '只读' : '可写'}</span>
              <small>基准 {repo.base || '未上报'}</small>
              <small>验证 {verification(repo)}</small>
              {#if repo.omitted?.length}<small>排除本机技能链接 {repo.omitted.join("、")}</small>{/if}
              {#each repo.modules ?? [] as mod (mod.name)}
                <small>只读子模块 {mod.name} · {mod.base.slice(0, 12)}</small>
              {/each}
              {#if repo.problem}<p class="attention">{repo.problem}</p>{/if}
            </div>
          {/each}
        </section>
      {/if}
      <div class="controls-row actions">
        <Button variant="outline" size="sm" onclick={() => showConsole(active)}>
          <ScrollText size={15} />{isTerminal(active) ? '执行回放' : '实时控制台'}
        </Button>
        {#if active.spec.executor === 'fleet' && !active.withdrawn && !data.readOnly && (!active.final || !!active.spec.finalPolicy)}
          <Button
            variant="outline"
            size="sm"
            disabled={fetching}
            onclick={() => refreshRemote(active.id)}
          >
            <RefreshCw size={15} />{fetchingId === active.id ? '核对中…' : '刷新常驻节点回执'}
          </Button>
        {:else if !data.readOnly && live && active.spec.executor !== 'fleet' && !active.pending && active.compatible && !data.scheduler}
          <Button size="sm" onclick={() => operate(active, 'workflow-advance')}>
            执行下一阶段
          </Button>
        {/if}
        {#if !data.readOnly && active.phase === 'unconfirmed' && active.compatible}
          <Button size="sm" variant="outline" onclick={() => operate(active, 'workflow-resend')}>
            按原编号补送
          </Button>
        {/if}
        {#if !data.readOnly && active.phase === 'blocked' && active.compatible && !active.spec.joint}<Button
            size="sm"
            onclick={() => operate(active, 'workflow-retry')}
          >
            重试未通过的步骤
          </Button>{/if}
        {#if !data.readOnly && active.phase === 'final_blocked' && active.compatible}<Button
            size="sm"
            onclick={() => operate(active, 'workflow-retry')}
          >
            重试最终复核
          </Button>{/if}
        {#if !data.readOnly && active.phase === 'passed' && !active.spec.offline && active.spec.mode !== 'audit'}
          {#if active.imported}<span>已接收为 router/workflow-{active.id}</span>
          {:else}<Button size="sm" onclick={() => operate(active, 'workflow-receive')}>
              接收候选分支
            </Button>{/if}
        {/if}
        {#if canPause}
          <Button size="sm" variant="outline" onclick={() => operate(active, 'workflow-pause')}>
            请求暂停
          </Button>
        {/if}
        {#if canResume}
          <Button size="sm" onclick={() => operate(active, 'workflow-resume')}>恢复工作流</Button>
        {/if}
        {#if canCancel}
          <Button
            size="sm"
            variant="destructive"
            onclick={() => operate(active, 'workflow-cancel')}
          >
            取消工作流
          </Button>
        {/if}
        {#if canUpgrade}
          <Button size="sm" variant="outline" onclick={() => operate(active, 'workflow-upgrade')}>
            升级到当前版本
          </Button>
        {/if}
        {#if canDelete}
          <Button
            size="sm"
            variant="destructive"
            onclick={() => operate(active, 'workflow-delete')}
          >
            删除工作流{#if active.storageBytes !== undefined}
              · {formatBytes(active.storageBytes)}{/if}
          </Button>
        {/if}
      </div>
      {#if consoleWorkflow}
        {#key consoleWorkflow.id}
          <WorkflowConsole
            {token}
            workflow={consoleWorkflow}
            step={consoleStep}
            readOnly={!!data.readOnly}
            close={closeConsole}
            onEnded={() => {
              const watching = consoleWorkflow;
              if (!watching || isTerminal(watching)) return;
              if (watching.spec.executor === 'fleet') void refreshRemote(watching.id);
              else void reload();
            }}
          />
        {/key}
      {/if}
      <ol>
        {#each active.jobs as job, i (active.id + '-' + i)}
          <li>
            <div class="controls-row">
              <h3>{i + 1}. {active.spec.steps[i].goal}</h3>
              <b class={{ done: job.phase === 'passed', attention: job.phase === 'blocked' }}>
                {job.phase === 'queued' &&
                (active.spec.steps[i].needs?.some((n) => active.jobs[n - 1].phase !== 'passed') ||
                  (active.spec.mode === 'serial' && i > 0 && active.jobs[i - 1].phase !== 'passed'))
                  ? '等待前序'
                  : status[job.phase] || job.phase}
              </b>
              <Button
                variant="outline"
                size="sm"
                aria-label={`打开第 ${i + 1} 项${isTerminal(active) ? '执行回放' : '实时控制台'}`}
                onclick={() => showConsole(active, i + 1)}
              >
                {isTerminal(active) ? '查看执行回放' : '查看实时输出'}
              </Button>
            </div>
            {#if active.spec.steps[i].needs?.length}<small>
                依赖第 {active.spec.steps[i].needs?.join('、')} 项 ·
              </small>{/if}
            <small>
              {active.spec.mode === 'audit'
                ? '只读审计'
                : active.spec.offline && active.spec.executor === 'local'
                  ? '本机演练'
                  : role(job.developer, job.dev) + ' → ' + role(job.reviewer, job.review)} · {job.tokens?.toLocaleString() ??
                '未上报'} Token
            </small>
            {#if job.progress}
              <p class="progress" role="status">
                当前进度：{stage[job.progress.stage ?? ''] ||
                  job.progress.stage ||
                  status[job.phase] ||
                  job.phase}
                {#if job.progress.activity}
                  · {job.progress.activity}{/if}
                {#if job.progress.round}
                  · 第 {job.progress.round} 轮{/if}
                {#if job.progress.elapsed !== undefined}
                  · 已运行 {job.progress.elapsed} 秒{/if}
                {#if job.progress.updated}
                  · 更新于 {time(job.progress.updated)}{/if}
              </p>
              {#if job.progress.events?.length}
                <details>
                  <summary>最近进度记录</summary>
                  {#each job.progress.events.slice(-3) as event (event.at + '-' + event.text)}
                    <p>{time(event.at)} · {event.text}</p>
                  {/each}
                </details>
              {/if}
            {/if}
            {#if job.sha}<p>候选 {job.sha.slice(0, 12)} · 父提交 {job.parent?.slice(0, 12)}</p>{/if}
            {#if job.reason}<p class="attention">{job.reason}</p>{/if}
            {#if active.spec.steps[i].criteria?.length || job.checks?.length}
              <details open={job.phase === 'running' || job.phase === 'blocked'}>
                <summary>验收标准与核验结果</summary>
                {#each active.spec.steps[i].criteria ?? [] as criterion (criterion)}
                  <div class="evidence-row">
                    <b>{criterion}</b>
                    <span>
                      {criterionCheck(job, criterion)
                        ? checkStatus[criterionCheck(job, criterion)!.status]
                        : '未核验'}
                    </span>
                    {#if criterionCheck(job, criterion)?.evidence}<p>
                        {criterionCheck(job, criterion)?.evidence}
                      </p>{/if}
                    {#if criterionCheck(job, criterion)?.sha}<small>
                        检查提交 {criterionCheck(job, criterion)?.sha.slice(0, 12)}
                      </small>{/if}
                  </div>
                {/each}
                {#if !active.spec.steps[i].criteria?.length}
                  {#each job.checks ?? [] as check (check.sha + check.criterion)}
                    <div class="evidence-row">
                      <b>{check.criterion}</b><span>{checkStatus[check.status]}</span>
                      <p>{check.evidence}</p>
                      <small>检查提交 {check.sha.slice(0, 12)}</small>
                    </div>
                  {/each}
                {/if}
              </details>
            {/if}
            {#if job.findings?.length || job.feedback?.length}
              <details open={job.revise}>
                <summary>{job.revise ? '待整改的审查意见' : '审查意见'}</summary>
                {#each reviewFindings(job) as finding, findingIndex (finding.severity + '-' + findingIndex)}
                  <p><b>{finding.severity}</b> · {finding.detail}</p>
                {/each}
              </details>
            {/if}
            {#if job.attempts?.length}
              <details>
                <summary>执行记录 · {job.attempts.length} 次</summary>
                {#each job.attempts as a, attemptIndex (a.id)}
                  <p>
                    {time(a.at)} · {stage[a.stage] || a.stage} · {status[a.status] || a.status}
                    {a.end !== undefined ? '· ' + (a.end - a.at) + ' 秒' : ''}
                    {a.tokens ? '· ' + a.tokens.toLocaleString() + ' Token' : ''}
                  </p>
                  {#if a.reason}<small>{a.reason}</small>{/if}
                  {#if a.sha}<small>检查提交 {a.sha.slice(0, 12)}</small>{/if}
                  {#if historicalChecks(job, a, attemptIndex).length}
                    <div class="attempt-evidence">
                      {#each historicalChecks(job, a, attemptIndex) as check (check.sha + check.criterion)}
                        <p>
                          <b>{checkStatus[check.status]}</b> · {check.criterion} · {check.evidence}
                          <small>提交 {check.sha.slice(0, 12)}</small>
                        </p>
                      {/each}
                    </div>
                  {/if}
                  {#if historicalFindings(job, a, attemptIndex).length}
                    <div class="attempt-evidence">
                      <b>本次审查发现</b>
                      {#each historicalFindings(job, a, attemptIndex) as finding, findingIndex (finding.severity + '-' + findingIndex)}
                        <p><b>{finding.severity}</b> · {finding.detail}</p>
                      {/each}
                    </div>
                  {/if}
                {/each}
              </details>
            {/if}
            {#if !data.readOnly && active.phase === 'blocked' && job.phase === 'passed' && !active.spec.offline && !active.spec.joint}
              <Button
                variant="outline"
                size="sm"
                onclick={() => operate(active, 'workflow-receive', i + 1)}
              >
                单独接收第 {i + 1} 项
              </Button>
            {/if}
          </li>
        {/each}
      </ol>
    </section>
  </div>
{:else}
  <section class="panel empty">
    <Layers size={26} />
    {#if all.length}<h2>没有符合筛选的工作流</h2>
      <Button variant="outline" onclick={() => (tab = 'all')}>显示全部</Button>
    {:else}<h2>创建第一个工作流</h2>
      <p>从一项本机开发开始，或用离线示例演练并行开发、审核与联合验收。</p>
      {#if data.readOnly}<small>只读角色无法创建工作流。</small>
      {:else}<Button variant="outline" onclick={open}>打开向导</Button>{/if}{/if}
  </section>
{/if}

<dialog
  class="operation"
  bind:this={modal}
  aria-labelledby="wf-title"
  oncancel={(e) => {
    if (pending) e.preventDefault();
  }}
>
  <form onsubmit={submit}>
    <div class="controls-row">
      <h2 tabindex="-1" id="wf-title">
        {plan
          ? '确认操作'
          : creating
            ? ['选择项目和模板', '填写任务与依赖', '分配执行资源'][page]
            : immediateReview && action === 'workflow-advance' ? '立即终审' : labels[action]}
      </h2>
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label="关闭工作流向导"
        disabled={pending}
        onclick={() => modal.close()}
      >
        <X />
      </Button>
    </div>
    <fieldset class="dialog-fields" disabled={data.readOnly}>
      {#if problem}<p role="alert" class="error">{problem}</p>{/if}
      {#if plan}<p class="plan">{plan.summary}</p>
      {:else if creating}
        <small>第 {page + 1} 步，共 3 步 · {modes[mode][0]}</small>
        {#if page === 0}
          <label>
            项目<select required value={project} onchange={(event) => chooseProject(event.currentTarget.value)}>
              <option value="" disabled>选择 Git 项目</option>
              {#each projects as p (p.id)}<option value={p.id}>
                  {p.name} · {p.id.slice(0, 6)}
                </option>{/each}
            </select>
          </label>
          <div class="controls-row">
            {#if data.canPick}<Button
                type="button"
                variant="outline"
                disabled={pending || data.readOnly}
                onclick={() => pick()}
              >
                选择目录
              </Button>{/if}
            <Input
              aria-label="输入项目路径"
              placeholder="输入本机项目目录"
              bind:value={directory}
            />
            <Button
              type="button"
              variant="outline"
              disabled={pending || data.readOnly || !directory.trim()}
              onclick={() => pick(true)}
            >
              使用路径
            </Button>
          </div>
          <label>
            工作流模板<select value={mode} onchange={(e) => {
              templateChosen = true;
              template(e.currentTarget.value);
            }}>
              {#each Object.entries(modes) as [key, v] (key)}<option value={key}>
                  {v[0]}
                </option>{/each}
            </select>
          </label>
          {#if jointAggregate}<p class="notice">已识别为聚合项目，默认使用联合开发。</p>{/if}
          {#if jointLoading}<p role="status">正在识别项目中的 Git 仓库…</p>{/if}
          <p>{modes[mode][1]}</p>
          {#if mode !== 'joint'}<label class="check">
            <input type="checkbox" bind:checked={offline} />离线演练，仅用示例仓库，不调用模型
          </label>{/if}
        {:else if page === 1}
          {#if offline}<p>将使用合成目标和示例提交，当前项目内容不会传送给节点。</p>{/if}
          {#if mode === 'joint'}
            <p>先选择范围并填写目标。本机将重新核对仓库，确认后才发送代码快照。</p>
            {#if jointLoading}<p role="status">正在读取仓库基准和验证命令…</p>
            {:else if jointError}<p role="alert" class="error">{jointError}</p>
              <Button type="button" variant="outline" onclick={() => discoverProject(project)}>
                重新识别仓库
              </Button>
            {:else if !jointRepos.length}<p class="attention">尚未检测到仓库。请返回项目选择后重新识别。</p>{/if}
            {#if jointRepos.length}
              <fieldset class="joint-scope">
                <legend>仓库范围</legend>
                <label class="check">
                  <input
                    type="radio"
                    name="joint-scope"
                    checked={jointScope === 'all'}
                    onchange={() => chooseScope('all')}
                  />全部自动识别仓库
                </label>
                <label class="check">
                  <input
                    type="radio"
                    name="joint-scope"
                    checked={jointScope === 'selected'}
                    onchange={() => chooseScope('selected')}
                  />只使用勾选的仓库
                </label>
                {#if jointScope === 'selected'}
                  {#each jointRepos as repo (repo.name)}
                    <label class="check joint-scope-item">
                      <input type="checkbox" value={repo.name} bind:group={selectedRepos} />
                      <span>
                        <b>{repo.name}</b> · {repo.readOnly ? '只读' : '可写'} · 基准 {repo.base || '未上报'}
                        <small>验证 {verification(repo)}{repo.problem ? ' · ' + repo.problem : ''}</small>
                      </span>
                    </label>
                  {/each}
                {:else}
                  <div class="joint-repos">
                    {#each jointRepos as repo (repo.name)}
                      <div class="joint-repo">
                        <b>{repo.name}</b>
                        <span>{repo.readOnly ? '只读' : '可写'}</span>
                        <small>基准 {repo.base || '未上报'}</small>
                        <small>验证 {verification(repo)}</small>
              {#if repo.omitted?.length}<small>排除本机技能链接 {repo.omitted.join("、")}</small>{/if}
              {#each repo.modules ?? [] as mod (mod.name)}
                <small>只读子模块 {mod.name} · {mod.base.slice(0, 12)}</small>
              {/each}
                        {#if repo.problem}<p class="attention">{repo.problem}</p>{/if}
                      </div>
                    {/each}
                  </div>
                {/if}
              </fieldset>
            {/if}
          {/if}
          {#each multiple ? steps : steps.slice(0, 1) as step, i (step.key)}
            <fieldset>
              {#if offline}<legend>演练任务 {i + 1}</legend>
              {:else}<label>
                  任务 {i + 1} · 目标及验收要求<textarea
                    rows="2"
                    required
                    maxlength="500"
                    bind:value={step.goal}></textarea>
                </label>{/if}
              <label>
                结构化验收标准（选填，每行一条）<textarea
                  rows="3"
                  maxlength="4809"
                  aria-describedby={'criteria-help-' + step.key}
                  aria-invalid={!!criteriaProblem(step.criteriaText)}
                  bind:value={step.criteriaText}></textarea>
              </label>
              <small id={'criteria-help-' + step.key}>
                最多 10 条，每条最多 240 字；运行后会显示逐条核验状态与证据。
              </small>
              {#if criteriaProblem(step.criteriaText)}
                <p class="error">{criteriaProblem(step.criteriaText)}</p>
              {/if}
              {#if i > 0 && mode === 'custom'}
                <div class="controls-row">
                  <span>依赖</span>
                  {#each steps.slice(0, i) as prior (prior.key)}
                    <label class="check">
                      <input type="checkbox" value={prior.key} bind:group={step.needs} />第 {prior.key}
                      项
                    </label>
                  {/each}
                </div>
              {/if}
            </fieldset>
          {/each}
          {#if multiple}<div class="controls-row">
              <Button
                type="button"
                variant="outline"
                onclick={add}
                disabled={data.readOnly || steps.length >= 12}
              >
                <Plus />添加任务
              </Button>
              <Button
                type="button"
                variant="ghost"
                disabled={data.readOnly || steps.length <= 2}
                onclick={() => steps.pop()}
              >
                移除最后一项
              </Button>
            </div>{/if}
        {:else}
          {#if mode === 'joint'}
            <p>开发与审查交给两台不同的节点。终审通过后，仍需单独接收候选分支。</p>
            {#if nodes.length < 2}<p class="error">需要至少两台已登记的常驻节点才能联合开发。</p>{/if}
            <label>
              开发节点<select required bind:value={developer} onchange={() => queueMicrotask(loadFinalAccounts)}>
                <option value="">选择开发节点</option>{#each nodes as node (node)}<option value={node}>{node}</option>{/each}
              </select>
            </label>
            <label>
              审查节点<select required bind:value={reviewer} onchange={() => queueMicrotask(loadFinalAccounts)}>
                <option value="">选择审查节点</option>{#each nodes as node (node)}<option value={node}>{node}</option>{/each}
              </select>
            </label>

            <label>
              终审策略<select bind:value={finalMode} onchange={() => queueMicrotask(loadFinalAccounts)}>
                <option value="strict">严格 · 只在本机终审</option>
                <option value="auto">自动 · 本机离线 10 分钟后接管</option>
                <option value="assigned">指定 · 直接由审核节点的独立账号终审</option>
              </select>
            </label>
            {#if finalMode === 'strict'}
              <small>本机关机时，双机会保留已审核的候选，等本机上线并解锁后继续。</small>
            {:else}
              <div class="joint-final">
                <b>终审节点 · {reviewer || '请选择审核节点'}</b>
                <p>{finalMode === 'auto'
                  ? '常驻调度器优先等待本机。心跳中断满 10 分钟后，审核节点可使用其他登录完成终审。'
                  : '双机审核通过后直接交给指定账号，本机离线时也可继续。'}</p>
                <label>
                  终审账号<select bind:value={finalAccount}>
                    <option value={0} disabled={finalMode === 'assigned'}>
                      {finalMode === 'auto' ? '自动选择独立账号' : '请选择账号'}
                    </option>
                    {#each finalAccounts as id (id)}
                      <option value={id}>#{id}</option>
                    {/each}
                  </select>
                </label>
                <small role="status">{accountMessage}</small>
                <Button type="button" variant="outline" size="sm" onclick={loadFinalAccounts}>重新检查账号</Button>
                <label>
                  节点终审模型<input bind:value={finalModel} placeholder="留空使用账号默认模型" maxlength={80} />
                </label>
                <small>只允许使用与开发、审核均不同的登录。如果无法确认独立账号，节点会等待。已开始的终审不会自动转交。</small>
              </div>
            {/if}
          {:else}
          {#if mode !== 'audit'}
            <label>
              执行位置<select
                bind:value={place}
                onchange={() => {
                  developer = reviewer = '';
                  limit = Math.min(limit, 2);
                }}
              >
                <option value="local">本机</option><option value="hybrid" disabled={!nodes.length}>
                  本机与远端分工
                </option>
                <option value="fleet" disabled={nodes.length !== 2}>常驻双机队列</option>
              </select>
            </label>
            {#if !nodes.length}<small>
                可直接在本机运行。需要跨机时，先在多机调度中登记节点。
              </small>{/if}
          {/if}
          {#if place === 'fleet'}
            <p>
              常驻节点确认后可关闭控制端。{offline
                ? '只发送示例仓库。'
                : '将传送 Git 提交历史，使用两台节点各自的默认账号。'}
            </p>
            <label class="check">
              <input type="checkbox" bind:checked={manual} />指定开发机和审核机
            </label>
          {:else if place === 'hybrid'}
            <label>
              分工<select bind:value={remoteRole}>
                <option value="review">本机开发，远端审核</option><option value="develop">
                  远端开发，本机审核
                </option>
              </select>
            </label>
            <small>由本机队列调度，请保持本机运行。</small>
          {/if}
          {#if remoteDev}<label>
              开发机<select required bind:value={developer}>
                <option value="">选择机器</option>{#each nodes as n (n)}<option value={n}>
                    {n}
                  </option>{/each}
              </select>
            </label>{/if}
          {#if remoteReview}<label>
              审核机<select required bind:value={reviewer}>
                <option value="">选择机器</option>{#each nodes as n (n)}<option value={n}>
                    {n}
                  </option>{/each}
              </select>
            </label>{/if}
          {#if !offline}
            {#if localDev}<label>
                开发账号<select bind:value={dev}>
                  <option value={0}>按实时额度自动选择</option>{#each accounts as a (a.id)}<option
                      value={a.id}
                    >
                      #{a.id} · {a.alias}
                    </option>{/each}
                </select>
              </label>{/if}
            {#if localReview}<label>
                审核账号<select bind:value={review}>
                  <option value={0}>
                    自动选择，优先其他账号
                  </option>{#each accounts as a (a.id)}<option value={a.id}>
                      #{a.id} · {a.alias}
                    </option>{/each}
                </select>
              </label>{/if}
            {#if localDev && localReview}<label class="check">
                <input type="checkbox" bind:checked={distinct} />必须用不同账号审核，资源不足时等待
              </label>{/if}
          {/if}
          {#if multiple && ['parallel', 'custom'].includes(mode)}
            <label>
              并发上限<select bind:value={limit}>
                {#each place === 'fleet' ? [1, 2] : [1, 2, 3, 4] as n (n)}<option value={n}>
                    {n} 项
                  </option>{/each}
              </select>
            </label>
          {/if}
          {/if}
        {/if}
      {:else if pending}<p role="status">正在核对当前工作流…</p>{/if}
      <div class="controls-row dialog-actions">
        {#if creating && (plan || page > 0)}
          <Button
            type="button"
            variant="outline"
            disabled={pending || data.readOnly}
            onclick={() => {
              if (plan) plan = undefined;
              else page--;
              problem = '';
              void focusPage();
            }}
          >
            上一步
          </Button>
        {/if}
        {#if plan || (creating && !data.readOnly)}<Button
            type="submit"
            disabled={pending || data.readOnly || (creating && page === 0 && !offline && jointLoading) || (creating && mode === 'joint' && page === 2 && (nodes.length < 2 || jointLoading || !!jointError || !jointRepos.length))}
          >
            {pending
              ? '处理中…'
              : plan
                ? '确认' + (immediateReview && action === 'workflow-advance' ? '立即终审' : labels[action])
                : page === 2
                  ? '预览操作'
                  : '下一步'}<ArrowRight size={16} />
          </Button>{/if}
      </div>
    </fieldset>
  </form>
</dialog>

<style>
  .filters {
    margin-block-end: 16px;
  }
  .actions {
    flex-wrap: wrap;
  }
  .filters button {
    padding: 8px 14px;
    background: var(--background);
    border-radius: var(--radius);
    border: 1px solid var(--hairline);
  }
  .filters button[aria-pressed='true'],
  .wf-list button.chosen {
    background: var(--focus);
    color: var(--brand);
    border-color: var(--brand);
  }
  .wf-grid {
    display: grid;
    gap: 18px;
    grid-template-columns: minmax(260px, 1fr) minmax(0, 2fr);
    align-items: start;
  }
  .wf-grid,
  .notice,
  .operation {
    overflow-wrap: anywhere;
    font-variant-numeric: tabular-nums;
  }
  .wf-list {
    max-block-size: 72svh;
    overflow: auto;
  }
  .wf-list button {
    display: grid;
    gap: 6px;
    text-align: start;
    inline-size: 100%;
    padding: 16px;
    border-inline-start: 3px solid transparent;
    border-block-end: 1px solid var(--hairline);
  }
  .wf-list span:first-child {
    display: flex;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
  }
  .wf-list span:nth-child(2) {
    color: var(--ink);
  }
  .notice {
    padding: 12px 16px;
    background: var(--background);
    border: 1px solid var(--hairline);
    border-radius: var(--radius);
    margin-block-end: 14px;
  }
  .empty {
    display: grid;
    justify-items: center;
    gap: 14px;
  }
  ol {
    margin-block-start: 22px;
  }
  li {
    padding-block: 16px;
    border-block-start: 1px solid var(--hairline);
  }
  li h3 {
    flex: 1;
    min-width: min(13em, 100%);
    font-size: 14px;
    margin: 0;
  }
  summary {
    cursor: pointer;
    color: var(--brand);
    padding-block: 6px;
  }
  .refresh-meta,
  .progress {
    overflow-wrap: anywhere;
    margin-block: 8px;
  }
  .evidence-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 6px 12px;
    padding-block: 10px;
    border-block-start: 1px solid var(--hairline);
  }
  .evidence-row b {
    overflow-wrap: anywhere;
  }
  .evidence-row p,
  .evidence-row small {
    grid-column: 1 / -1;
    margin: 0;
    overflow-wrap: anywhere;
  }
  .attempt-evidence {
    padding-inline-start: 12px;
    border-inline-start: 2px solid var(--hairline);
    overflow-wrap: anywhere;
  }
  .attempt-evidence p {
    display: grid;
    gap: 4px;
  }
  .detail .done {
    color: var(--ok);
  }
  .detail .attention {
    color: var(--warn);
  }
  .joint-repos,
  .joint-final {
    display: grid;
    gap: 8px;
    margin-block: 16px;
    padding: 14px;
    border: 1px solid var(--hairline);
    border-radius: var(--radius);
  }
  .joint-final :global(button) {
    margin-block: 8px;
  }
  .joint-repos h3,
  .joint-final h3 {
    margin: 0;
    font-size: 14px;
  }
  .joint-repo {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: 4px 12px;
    padding-block: 8px;
    border-block-start: 1px solid var(--hairline);
  }
  .joint-repo small,
  .joint-repo p {
    grid-column: 1 / -1;
    overflow-wrap: anywhere;
  }
  .joint-branches {
    display: grid;
    gap: 5px;
  }
  .joint-scope {
    display: grid;
    gap: 6px;
    padding: 12px;
    border: 1px solid var(--hairline);
    border-radius: var(--radius);
  }
  .joint-scope-item {
    align-items: flex-start !important;
  }
  .joint-scope-item span {
    display: grid;
    gap: 4px;
    overflow-wrap: anywhere;
  }
  .operation {
    overscroll-behavior: contain;
  }
  .operation .check {
    display: flex;
    flex-direction: row;
    align-items: center;
    gap: 8px;
    min-block-size: 32px;
  }
  input[type='checkbox'],
  input[type='radio'] {
    accent-color: var(--brand);
    width: 16px;
    height: 16px;
  }
  fieldset {
    min-inline-size: 0;
  }
  .dialog-fields {
    border: 0;
    margin: 0;
    padding: 0;
  }
  :is(button, summary, input, select, textarea):focus-visible {
    outline: 2px solid var(--brand);
    outline-offset: 2px;
  }
  .wf-list button:focus-visible {
    outline-offset: -3px;
  }
  @media (max-width: 900px) {
    .wf-grid {
      grid-template-columns: minmax(0, 1fr);
    }
    .wf-list {
      max-block-size: 45svh;
    }
  }
  @media (max-width: 600px) {
    .operation form {
      padding: 16px;
    }
    .operation :is(select, textarea) {
      font-size: 16px;
    }
  }
</style>
