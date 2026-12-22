<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { ArrowRight, Check, GitBranch, Layers, Plus, RefreshCw, X } from '@lucide/svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { labels, type State, type Workflow, type Project } from './operations';

  let {
    data,
    post,
    reload,
  }: {
    data: State;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
  } = $props();

  const modes: Record<string, [string, string]> = {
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
    unconfirmed: '待核对回执',
    candidate: '等待审核',
    skipped: '等待前序修复',
    passed: '已通过',
    blocked: '阻塞',
    failed: '失败',
    interrupted: '中断',
  };
  const stage: Record<string, string> = {
    develop: '开发与快验',
    review: '审核与完整验证',
    audit: '只读审计',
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
      : ['blocked', 'waiting', 'unconfirmed'].includes(w.phase)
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
  const active = $derived(rows.find((w) => w.id === current) ?? rows[0]);
  const nodes = $derived(data.workflowNodes ?? []);
  const accounts = $derived(data.accounts.filter((a) => a.auth && !a.paused));
  const live = $derived(active && ['running', 'waiting', 'queued'].includes(active.phase));
  const summary = (w: Workflow) =>
    w.jobs.filter((j) => j.phase === 'passed').length + ' / ' + w.jobs.length;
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
  let developer = $state(''),
    reviewer = $state(''),
    manual = $state(false),
    remoteRole = $state('review');
  type Goal = { goal: string; needs: number[]; key: number };
  let steps = $state<Goal[]>([]);
  let action = $state('workflow-submit'),
    plan = $state<{ id: string; summary: string }>(),
    pending = $state(false),
    problem = $state('');
  let fetching = $state(false),
    refreshError = $state('');
  export function focusWorkflow(id: string) {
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
  function template(value: string) {
    mode = value;
    if (mode === 'audit') place = 'local';
    limit = ['custom', 'parallel'].includes(mode) ? 2 : 1;
    if (!['single', 'audit'].includes(value) && steps.length < 2) add();
  }
  function add() {
    if (steps.length < 12) steps.push({ goal: '', needs: [], key: steps.length + 1 });
  }
  export function open() {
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
    template('single');
    modal.showModal();
  }
  async function focusPage() {
    await tick();
    modal.scrollTop = 0;
    modal.querySelector<HTMLElement>('h2')?.focus();
  }
  async function pick(path = false) {
    pending = true;
    problem = '';
    try {
      extra = await post<Project>(
        path ? 'project' : 'pick',
        path ? { path: directory.trim() } : {},
      );
      directory = '';
      project = extra.id;
    } catch (e) {
      problem = describe(e);
    } finally {
      pending = false;
    }
  }
  async function preview(payload: object) {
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
    action = kind;
    plan = undefined;
    problem = '';
    modal.showModal();
    await preview({ action, project: w.projectId, target: w.id, step });
  }
  async function submit(event: SubmitEvent) {
    event.preventDefault();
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
    if (page < 2) {
      page++;
      await focusPage();
      return;
    }
    if (remoteDev && remoteReview && developer === reviewer) {
      problem = '请为开发和审核选择不同的节点。';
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
    if (fetching || pending || modal?.open) return;
    fetching = true;
    try {
      await post('workflow-refresh', { id });
      refreshError = '';
      await reload();
    } catch (e) {
      refreshError = describe(e);
    } finally {
      fetching = false;
    }
  }
  onMount(() => {
    const timer = setInterval(() => {
      if (!document.hidden && active?.spec.executor === 'fleet' && live && !refreshError)
        void refreshRemote(active.id);
    }, 12000);
    return () => clearInterval(timer);
  });
</script>

<div class="controls-row filters" aria-label="筛选工作流">
  {#each tabs as t (t[0])}
    <button
      aria-pressed={tab === t[0]}
      onclick={() => {
        tab = t[0];
        current = '';
        refreshError = '';
      }}
    >
      {t[1]} <b>{all.filter((w) => t[0] === 'all' || group(w) === t[0]).length}</b>
    </button>
  {/each}
</div>
{#if !data.scheduler}<p class="notice">
    本机调度器未常驻。入队后可手动执行下一阶段，或在终端运行 <code>~/codex.sh local install</code>。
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
          aria-current={row.id === active.id ? 'true' : undefined}
          onclick={() => {
            current = row.id;
            refreshError = '';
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
            : modes[active.spec.mode]?.[0]}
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
      {#if active.reason}<div class="diagnosis">
          <b>{active.reason}</b>
          <p>
            {active.phase === 'unconfirmed'
              ? '请先核对回执，避免再次提交。'
              : active.phase === 'waiting'
                ? '资源恢复后会自动继续。'
                : active.compatible
                  ? '核对下方失败阶段和候选内容后再重试。'
                  : '版本已变化，请按最新基准新建工作流。'}
          </p>
        </div>{/if}
      {#if refreshError}<p class="error" role="alert">{refreshError}</p>{/if}
      {#if active.verified && active.phase === 'passed'}<p class="done">
          <Check size={16} />{active.spec.mode === 'audit' ? '只读审计已通过' : '联合验收通过'} · {active.sha?.slice(
            0,
            12,
          )} · {time(active.verified)}
        </p>{/if}
      <div class="controls-row actions">
        {#if active.spec.executor === 'fleet'}
          <Button
            variant="outline"
            size="sm"
            disabled={fetching}
            onclick={() => refreshRemote(active.id)}
          >
            <RefreshCw size={15} />{fetching ? '核对中…' : '刷新常驻节点回执'}
          </Button>
        {:else if live && !data.scheduler}
          <Button size="sm" onclick={() => operate(active, 'workflow-advance')}>
            执行下一阶段
          </Button>
        {/if}
        {#if active.phase === 'unconfirmed' && active.compatible}
          <Button size="sm" variant="outline" onclick={() => operate(active, 'workflow-resend')}>
            按原编号补送
          </Button>
        {/if}
        {#if active.phase === 'blocked' && active.compatible}<Button
            size="sm"
            onclick={() => operate(active, 'workflow-retry')}
          >
            重试未通过的步骤
          </Button>{/if}
        {#if active.phase === 'passed' && !active.spec.offline && active.spec.mode !== 'audit'}
          {#if active.imported}<span>已接收为 router/workflow-{active.id}</span>
          {:else}<Button size="sm" onclick={() => operate(active, 'workflow-receive')}>
              接收候选分支
            </Button>{/if}
        {/if}
      </div>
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
            {#if job.sha}<p>候选 {job.sha.slice(0, 12)} · 父提交 {job.parent?.slice(0, 12)}</p>{/if}
            {#if job.reason}<p class="attention">{job.reason}</p>{/if}
            {#if job.feedback?.length}
              <details open={job.revise}>
                <summary>{job.revise ? '待整改的审查意见' : '审查意见'}</summary>
                {#each job.feedback as note}<p>{note}</p>{/each}
              </details>
            {/if}
            {#if job.attempts?.length}
              <details>
                <summary>执行记录 · {job.attempts.length} 次</summary>
                {#each job.attempts as a (a.id)}
                  <p>
                    {time(a.at)} · {stage[a.stage]} · {status[a.status]}
                    {a.end !== undefined ? '· ' + (a.end - a.at) + ' 秒' : ''}
                    {a.tokens ? '· ' + a.tokens.toLocaleString() + ' Token' : ''}
                  </p>
                  {#if a.reason}<small>{a.reason}</small>{/if}
                {/each}
              </details>
            {/if}
            {#if active.phase === 'blocked' && job.phase === 'passed' && !active.spec.offline}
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
      <Button variant="outline" onclick={open}>打开向导</Button>{/if}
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
            : labels[action]}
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
    {#if problem}<p role="alert" class="error">{problem}</p>{/if}
    {#if plan}<p class="plan">{plan.summary}</p>
    {:else if creating}
      <small>第 {page + 1} 步，共 3 步 · {modes[mode][0]}</small>
      {#if page === 0}
        <label>
          项目<select required bind:value={project}>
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
              disabled={pending}
              onclick={() => pick()}
            >
              选择目录
            </Button>{/if}
          <Input aria-label="输入项目路径" placeholder="输入本机项目目录" bind:value={directory} />
          <Button
            type="button"
            variant="outline"
            disabled={pending || !directory.trim()}
            onclick={() => pick(true)}
          >
            使用路径
          </Button>
        </div>
        <label>
          工作流模板<select value={mode} onchange={(e) => template(e.currentTarget.value)}>
            {#each Object.entries(modes) as [key, v] (key)}<option value={key}>
                {v[0]}
              </option>{/each}
          </select>
        </label>
        <p>{modes[mode][1]}</p>
        <label class="check">
          <input type="checkbox" bind:checked={offline} />离线演练，仅用示例仓库，不调用模型
        </label>
      {:else if page === 1}
        {#if offline}<p>将使用合成目标和示例提交，当前项目内容不会传送给节点。</p>{/if}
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
            <Button type="button" variant="outline" onclick={add} disabled={steps.length >= 12}>
              <Plus />添加任务
            </Button>
            <Button
              type="button"
              variant="ghost"
              disabled={steps.length <= 2}
              onclick={() => steps.pop()}
            >
              移除最后一项
            </Button>
          </div>{/if}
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
                <option value={0}>自动选择，优先其他账号</option>{#each accounts as a (a.id)}<option
                    value={a.id}
                  >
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
    {:else if pending}<p role="status">正在核对当前工作流…</p>{/if}
    <div class="controls-row dialog-actions">
      {#if creating && (plan || page > 0)}
        <Button
          type="button"
          variant="outline"
          disabled={pending}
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
      {#if plan || creating}<Button type="submit" disabled={pending}>
          {pending
            ? '处理中…'
            : plan
              ? '确认' + labels[action]
              : page === 2
                ? '预览操作'
                : '下一步'}<ArrowRight size={16} />
        </Button>{/if}
    </div>
  </form>
</dialog>

<style>
  .filters {
    margin-block-end: 16px;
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
  .detail .done {
    color: var(--ok);
  }
  .detail .attention {
    color: var(--warn);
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
  input[type='checkbox'] {
    accent-color: var(--brand);
    width: 16px;
    height: 16px;
  }
  fieldset {
    min-inline-size: 0;
  }
  :is(button, summary, input, select):focus-visible {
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
