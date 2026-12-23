<script lang="ts">
  import ConsoleWatch from './ConsoleWatch.svelte';
  import CodexSessions from './CodexSessions.svelte';
  import type { CodexOverview, CodexSession } from './operations';
  import { tick } from 'svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import {
    Plus,
    X,
    FolderOpen,
    ArrowRight,
    RefreshCw,
    Network,
    Monitor,
    Send,
    ShieldCheck,
    History,
  } from '@lucide/svelte';
  import {
    labels,
    phases,
    type Task,
    type State,
    type Hub,
    type Fleet,
    type Project,
  } from './operations';

  import WebTerminals from './WebTerminals.svelte';

  let {
    token,
    focusedTab,
    showTerminal,
    data,
    page,
    post,
    reload,
    focusTask,
    showWorkflows,
  }: {
    token: string;
    focusedTab: string;
    showTerminal: (id: string) => void;
    data: State;
    page: number;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
    showWorkflows: () => void;
    focusTask: (key: string, project: string) => void;
  } = $props();
  let dialog: HTMLDialogElement;
  let action = $state(''),
    title = $state(''),
    accept = $state(''),
    project = $state(''),
    target = $state(''),
    targetName = $state('');
  let developer = $state(''),
    reviewer = $state(''),
    dev = $state(0),
    review = $state(0);
  let task = $state<Task>(),
    plan = $state<{ id: string; summary: string }>(),
    extra = $state<Project>();
  let error = $state(''),
    pending = $state(false),
    uncertain = $state(false);
  let sessionList = $state<CodexSessions>();
  let fleet = $state<Fleet>(),
    hub = $state<Hub>(),
    remoteError = $state(''),
    fetching = $state(false);
  let latest = $state(''),
    historyOpen = $state(false),
    examples = $state(false);
  let requestNumber = 0;
  type Dir = Project & { git?: boolean };
  let pathStack = $state<Dir[]>([]),
    folders = $state<Dir[]>([]),
    runner = $state(''),
    browsing = $state(false);
  function currentFolders(id: string, roots: Project[]): Dir[] {
    return runner === id ? folders : (roots ?? []);
  }
  async function browse(machine: string, stack: Dir[]) {
    if (browsing) return;
    if (!stack.length) {
      pathStack = [];
      runner = '';
      return;
    }
    browsing = true;
    remoteError = '';
    try {
      const result = await post<{ dirs: Dir[] }>('directories', { target: stack[stack.length - 1].id });
      runner = machine;
      folders = result.dirs;
      pathStack = stack;
    } catch (e) {
      remoteError = explain(e);
    } finally {
      browsing = false;
    }
  }

  let codex = $state<CodexOverview>();
  let gemini = $state(false);
  let directory = $state(''),
    phase = $state('cancelled'),
    mode = $state('parallel'),
    goals = $state('');
  const native = $derived(action.startsWith('codex-'));
  let removal = $state<CodexSession[]>([]);
  let model = $state(''),
    effort = $state(''),
    speed = $state('');
  const launch = $derived(action === 'terminal' || action === 'web-terminal');
  const configure = $derived(action === 'codex-resume' || action === 'codex-new');
  const origin = $derived(codex?.sessions.find((s) => s.id === target));
  let terminalModels = $state<CodexOverview['models']>();
  const models = $derived(
    launch ? (terminalModels?.[dev] ?? []) : (codex?.models?.[origin?.account ?? -1] ?? []),
  );
  const option = $derived(models.find((m) => m.id === model));
  let pendingTask = $state<{ id: string; project: string }>();
  $effect(() => {
    if (!pendingTask) return;
    const r = data.receipts.find((v) => v.id === pendingTask?.id);
    if (!r || r.phase === 'running') return;
    const key = r.message.match(/#(\d+)/)?.[1];
    if (r.phase === 'done' && key) focusTask(key, pendingTask.project);
    pendingTask = undefined;
  });
  async function remove(items: CodexSession[]) {
    if (!items.length || items.length > 100 || dialog.open) return;
    removal = items;
    await open('codex-delete', undefined, '', items.length + ' 条');
    await submit();
  }
  async function recover(job: Fleet['jobs'][number]) {
    const op = job.recovery?.action;
    if (op === 'refresh') {
      await loadRemote(4);
      return;
    }
    if (!op) return;
    await open(op);
    if (op === 'fleet') {
      project = projects.some((p) => p.id === job.projectId) ? (job.projectId ?? '') : '';
      title = job.goal && !job.goal.includes('…') ? job.goal : '';
    }
  }
  const batch = $derived(action === 'collaborate');
  let trackExecution = $state(true);
  const canTrack = $derived(
    data.encrypted && data.workflowNodes?.length === 2 &&
      (batch || action === 'fleet' || action === 'fleet-manual'),
  );
  const track = $derived(canTrack && trackExecution);

  const projects = $derived(
    extra && !data.projects.some((p) => p.id === extra?.id) ? [...data.projects, extra] : data.projects,
  );
  const activeProject = $derived(projects.find((p) => p.id === project));
  const machineName = (id: string) => hub?.machines.find((n) => n.id === id)?.name ?? 'Runner';
  const hapi = $derived(action.startsWith('hapi-'));
  const creating = $derived(
    !task && ['draft', 'run', 'queue', 'fleet', 'fleet-manual', 'collaborate'].includes(action),
  );
  const needsProject = $derived(
    creating || ['purge', 'receive', 'terminal', 'web-terminal', 'integrate'].includes(action),
  );
  const local = $derived(['run', 'queue'].includes(action));
  const nodes = $derived((fleet?.nodes ?? []).filter((n) => n.online));
  const accountOptions = $derived(data.accounts.filter((a) => a.auth && !a.paused));
  const receipt = $derived(data.receipts.find((v) => v.id === latest) ?? data.receipts[0]);
  const visibleJobs = $derived((fleet?.jobs ?? []).filter((j) => examples || !j.offline));
  const modeNames: Record<string, string> = {
    parallel: '并行开发',
    chain: '接力开发',
    serial: '依次开发',
  };
  const explain = (e: unknown) => (e instanceof Error ? e.message : '操作失败，请检查连接。');
  export async function loadRemote(section: number) {
    const i = ++requestNumber;
    remoteError = '';
    fetching = true;
    try {
      if (section === 4) {
        const result = await post<Fleet>('fleet', {});
        if (i === requestNumber) fleet = result;
      } else if (section === 5) {
        const result = await post<Hub>('hapi', {});
        if (i === requestNumber) hub = result;
      } else if (section === 6) {
        const result = await post<CodexOverview>('codex', {});
        if (i === requestNumber) codex = result;
      }
    } catch (e) {
      if (i === requestNumber) remoteError = explain(e);
    } finally {
      if (i === requestNumber) fetching = false;
    }
  }

  export function updateRemote() {
    if (fetching || dialog.open) return;
    if (page === 6 || (page === 7 && focusedTab.startsWith('watch:'))) void loadRemote(6);
    if (
      page === 4 &&
      (examples ||
        fleet?.jobs?.some((j) => !['passed', 'blocked', 'rejected', 'failed'].includes(j.phase)))
    )
      void loadRemote(page);
  }
  export async function open(kind: string, row?: Task, dest = '', name = '') {
    if (dialog.open) return;
    if (kind === 'web-watch') {
      const session = codex?.sessions.find((row) => row.id === dest);
      showTerminal(
        'watch:' + (session?.terminal ? 'terminal/' + session.terminal : dest ? 'session/' + dest : ''),
      );
      return;
    }
    if (kind === 'web-return') {
      showTerminal(dest);
      return;
    }
    task = kind === 'fleet' ? undefined : row;
    title = row?.title ?? '';
    accept = row?.accept ?? '';
    action = kind;
    model = effort = speed = '';
    if (kind !== 'codex-delete') removal = [];
    directory = goals = '';
    phase = 'cancelled';
    mode = 'parallel';
    trackExecution = true;
    gemini = false;
    project =
      (kind === 'purge'
        ? dest
        : kind === 'integrate' || kind === 'receive'
          ? fleet?.jobs.find((j) => (kind === 'integrate' ? j.batchId === dest : j.id === dest))
              ?.projectId
          : '') ||
      row?.projectId ||
      data.project ||
      projects[0]?.id ||
      '';
    if (kind === 'purge') dest = '';
    target = dest;
    targetName = name;
    dev = review = 0;
    developer = reviewer = '';
    plan = undefined;
    error = '';
    pending = false;
    uncertain = false;
    await tick();
    dialog.showModal();
    if (kind === 'terminal' || kind === 'web-terminal') {
      dev = accountOptions.find((a) => a.default)?.id ?? 0;
      terminalModels = undefined;
      try {
        terminalModels = await post<NonNullable<CodexOverview['models']>>('codex-models', {});
      } catch (e) {
        error = explain(e);
      }
    }
    if (['fleet-manual', 'collaborate'].includes(kind) && !fleet) void loadRemote(4);
  }
  async function pick(manual = false) {
    if (pending) return;
    pending = true;
    error = '';
    try {
      extra = manual
        ? await post<Project>('project', { path: directory.trim() })
        : await post<Project>('pick', {});
      directory = '';
      project = extra.id;
    } catch (e) {
      error = explain(e);
    } finally {
      pending = false;
    }
  }
  async function submit(e?: SubmitEvent) {
    e?.preventDefault();
    if (pending || uncertain) return;
    pending = true;
    error = '';
    try {
      if (!plan) {
        title = title.trim().replace(/[\r\n\t]+/g, ' ');
        if (needsProject && directory.trim()) throw new Error('请先点击“使用路径”，核对项目后再预览。');
        const steps = batch
          ? goals.split(/\r?\n/).map((v) => v.trim()).filter(Boolean)
          : [title];
        if (track && batch && steps.length < 2) throw new Error('请填写至少两项协作任务。');
        const payload = track ? {
          action: 'workflow-submit',
          project,
          workflow: {
            executor: 'fleet',
            mode: batch ? mode : 'parallel',
            limit: batch && mode === 'parallel' ? 2 : 1,
            developer: action === 'fleet' ? '' : developer,
            reviewer: action === 'fleet' ? '' : reviewer,
            rotate: batch,
            steps: steps.map((goal) => ({goal})),
          },
        } : action === 'web-resume'
            ? { action, target, settings: { model, effort, speed } }
            : action === 'web-terminal-stop' || action === 'web-terminal-close'
              ? { action, target }
              : action === 'codex-delete'
                ? { action, targets: removal.map((s) => s.id) }
                : {
                    settings: configure || launch ? { model, effort, speed } : undefined,
                    gemini: launch && gemini,
                    phase: action === 'purge' ? phase : '',
                    mode: batch ? mode : '',
                    goals: batch
                      ? goals
                          .split(/\r?\n/)
                          .map((v) => v.trim())
                          .filter(Boolean)
                      : [],
                    action,
                    project,
                    task: task?.id ?? '',
                    title:
                      batch || (task && action !== 'draft')
                        ? ''
                        : title.trim().replace(/[\r\n\t]+/g, ' '),
                    accept: batch || (task && action !== 'draft') || hapi ? '' : accept.trim(),
                    dev,
                    review,
                    developer,
                    reviewer,
                    target,
                  };
        plan = await post<{ id: string; summary: string }>('preview', payload);
        return;
      }
      const result = await post<{ id: string }>('confirm', { id: plan.id });
      latest = result.id;
      if (action === 'codex-delete') sessionList?.retireSelection(removal);
      if (action === 'carry' || action === 'recreate') pendingTask = { id: latest, project };
      if (action.endsWith('rehearse')) examples = true;
      dialog.close();
      historyOpen = false;
      if (action === 'web-terminal' || action === 'web-resume') showTerminal(result.id);
      await reload();
      if (track) showWorkflows();
      else if (page >= 4 && page <= 6) void loadRemote(page);
    } catch (e) {
      error = explain(e);
      if (plan) {
        uncertain = true;
        void reload();
      }
    } finally {
      pending = false;
    }
  }
</script>

{#if data.receipts.length && receipt && (page !== 7 || (receipt.id === latest && receipt.phase === 'error'))}
  <section class="activity-strip panel" aria-label="操作记录">
    <div class="controls-row">
      <Badge variant={receipt.phase === 'error' ? 'destructive' : 'secondary'}>
        {phases[receipt.phase]}
      </Badge>
      <b>{labels[receipt.action]}</b>
      <span role="status">{receipt.message}</span>
      <Button
        variant="ghost"
        size="sm"
        aria-expanded={historyOpen}
        onclick={() => (historyOpen = !historyOpen)}
      >
        <History data-icon="inline-start" />{historyOpen ? '收起' : '记录'}
      </Button>
    </div>
    {#if historyOpen}
      {#each data.receipts as item (item.id)}
        <div class="history-row">
          <strong>{labels[item.action]} · {phases[item.phase]}</strong><span>{item.message}</span>
        </div>
      {/each}
    {/if}
  </section>
{/if}
{#if page === 7 && focusedTab.startsWith('watch:')}
  <ConsoleWatch
    {token}
    {reload}
    tabs={data.terminals}
    target={focusedTab.slice(6)}
    overview={codex}
    {fetching}
    problem={remoteError}
    onselect={(key) => showTerminal('watch:' + key)}
    refresh={() => loadRemote(6)}
  />
{:else if page === 7}
  <WebTerminals
    tabs={data.terminals}
    {token}
    {focusedTab}
    {showTerminal}
    {open}
    {reload}
    canPick={data.canPick}
    starting={!!focusedTab &&
      latest === focusedTab &&
      (receipt?.id !== focusedTab || receipt?.phase === 'running')}
  />
{:else if page === 6}
  {#if !codex && fetching}<p role="status">正在读取本机会话…</p>{/if}
  {#if remoteError}<p class="error" role="alert">{remoteError}</p>{/if}
{:else if page === 4 || page === 5}
  <div class="controls-row remote-heading">
    <h2>{page === 4 ? (fleet?.service ?? '双机队列') : 'HAPI Runner'}</h2>
    <Button size="sm" variant="outline" disabled={fetching} onclick={() => loadRemote(page)}>
      <RefreshCw data-icon="inline-start" />{fetching ? '正在连接…' : '刷新连接'}
    </Button>
  </div>
  {#if remoteError}<p class="error" role="alert">{remoteError}</p>{/if}
{/if}
{#if codex && (page === 6 || (page === 7 && focusedTab.startsWith('watch:')))}
  <CodexSessions
    bind:this={sessionList}
    active={page === 6}
    overview={codex}
    {open}
    {remove}
    {post}
    focusId={receipt?.id === latest ? receipt?.session : ''}
  />
{:else if page === 4 && fleet}
  <div class="machine-grid">
    {#each fleet.nodes ?? [] as node (node.name)}
      <section class="panel detail">
        <h2><Monitor size={17} />{node.name}</h2>
        <div class="controls-row">
          <span class={node.online ? 'done' : 'attention'}>
            <i></i>
            {node.online ? (node.busy ? '忙碌' : '在线 · 空闲') : '离线'}
          </span>
          {#if node.load >= 0}<small>负载 {node.load.toFixed(2)}</small>{/if}
          <small>
            {node.quota < 0 ? '暂无额度快照' : '近期可用额度 ' + Math.round(node.quota) + '%'}
          </small>
        </div>
      </section>
    {:else}<p>未找到已登记的调度节点。</p>{/each}
  </div>
  <p>
    同项目协作会把 Git
    提交检出到独立工作区，开发和审核在不同机器上完成。所有子任务通过后，可联合验证，再接收候选分支。
  </p>
  <div class="controls-row work-actions">
    <Button variant="outline" onclick={showWorkflows}>查看工作流与实时控制台</Button>
    <Button onclick={() => open('collaborate')}><Network data-icon="inline-start" />同项目协作</Button>
    <Button variant="outline" onclick={() => open('fleet')}>
      <Plus data-icon="inline-start" />双机任务
    </Button>
    <Button variant="outline" onclick={() => open('fleet-manual')}>手动分工</Button>
    <Button variant="outline" onclick={() => open('parallel-rehearse')}>并行离线演练</Button>
    <Button variant="outline" onclick={() => open('rehearse')}>
      <ShieldCheck data-icon="inline-start" />双机离线演练
    </Button>
  </div>
  <div class="toolbar">
    <h2>多机任务</h2>
    <label><input type="checkbox" bind:checked={examples} /> 显示演练</label>
  </div>
  <div class="panel">
    {#each visibleJobs as job, index (job.id)}
      {#if job.batchId && job.batchId !== visibleJobs[index - 1]?.batchId}
        <div class="controls-row batch-heading">
          <b>{modeNames[job.mode ?? ''] ?? '协作批次'} · {job.batchId.slice(0, 8)}</b>
          {#if job.base}<small>基准 {job.base}</small>{/if}
          {#if job.integration?.reason}<span class="attention">{job.integration.reason}</span>{/if}
          {#if job.integration?.verified}<Badge variant="secondary">
              联合验证通过 · {job.integration.tree?.slice(0, 8)}
            </Badge>
          {:else if job.canIntegrate}<Button
              size="sm"
              variant="outline"
              onclick={() =>
                open('integrate', undefined, job.batchId, '批次 ' + job.batchId?.slice(0, 8))}
            >
              联合验证
            </Button>{/if}
        </div>
      {/if}
      <article class="remote-job" tabindex="-1" id={"fleet-"+job.id}>
        <div>
          <b>{job.title || '未命名任务'}</b>
          {#if job.offline}<Badge variant="outline">演练</Badge>{/if}
          <small>
            {(job.jobId || job.id).slice(0, 8)} · {#if job.base}{job.base} ·
            {/if}
            {job.developer || '待分配'} → {job.reviewer || '待分配'}
          </small>
          <small>
            {#if job.progress?.elapsed != null && job.progress.started}耗时 {Math.floor(
                job.progress.elapsed / 60,
              )} 分 {Math.floor(job.progress.elapsed % 60)} 秒 ·
            {/if}Token {job.progress?.tokens?.toLocaleString('zh-CN') ?? '未上报'}
            {#if job.progress?.updated}
              · 更新于 {new Date(job.progress.updated * 1000).toLocaleString('zh-CN')}{/if}
          </small>
          {#if job.recovery}
            <div class="diagnosis">
              <b>{job.recovery.title}</b>
              <p>{job.recovery.detail}</p>
              <p>{job.recovery.next}</p>
              {#if job.recovery.action}<Button size="sm" variant="outline" onclick={() => recover(job)}>
                  {job.recovery.label}
                </Button>{/if}
            </div>
          {:else if job.reason}<p class="error">{job.reason}</p>{/if}
        </div>
        <Badge variant="secondary">{phases[job.phase] ?? job.phase}</Badge>
        {#if job.canReceive}<Button
            variant="outline"
            size="sm"
            onclick={() => open('receive', undefined, job.id, job.title)}
          >
            接收候选分支
          </Button>{/if}
      </article>
    {:else}<div class="empty"><Network size={24} />暂无{examples ? '' : '正式'}多机任务</div>{/each}
  </div>
{:else if page === 5 && hub}
  <p>选择已在线的机器和目录启动 Codex，或将任务发给一个现有会话。只读取会话状态，不读取聊天正文。</p>
  <div class="machine-grid">
    {#each hub.machines ?? [] as node (node.id)}
      <section class="panel detail">
        <h2>
          <Monitor size={17} />{node.name}<Badge variant="outline">
            {node.online ? '在线' : '离线'}
          </Badge>
        </h2>
        {#if runner === node.id && pathStack.length}
          <div class="controls-row">
            <Button
              size="sm"
              variant="outline"
              disabled={browsing}
              onclick={() => browse(node.id, pathStack.slice(0, -1))}
            >
              上一级
            </Button>
            <small>{pathStack.map((d) => d.name).join(' / ')}</small>
          </div>
        {/if}
        {#each currentFolders(node.id, node.dirs) as dir (dir.id)}
          <div class="directory-row">
            <span>
              {dir.name}{#if dir.git}
                <Badge variant="outline">Git</Badge>{/if}
            </span>
            <Button
              size="sm"
              variant="ghost"
              disabled={!node.online || browsing}
              onclick={() => browse(node.id, [...(runner === node.id ? pathStack : []), dir])}
            >
              浏览
            </Button>
            <Button
              variant="outline"
              size="sm"
              disabled={!node.online}
              onclick={() =>
                open(
                  'hapi-spawn',
                  undefined,
                  dir.id,
                  node.name +
                    ' / ' +
                    [...(runner === node.id ? pathStack : []), dir].map((d) => d.name).join(' / '),
                )}
            >
              <Plus data-icon="inline-start" />新会话
            </Button>
          </div>
        {:else}<p>
            {node.online
              ? runner === node.id
                ? '没有可见子目录'
                : '没有可用的授权目录'
              : '等待 Runner 上线'}
          </p>{/each}
      </section>
    {:else}<p>没有可用的 HAPI 机器，请检查 Hub 与 Runner 的连接。</p>{/each}
  </div>
  <div class="toolbar"><h2>在线会话</h2></div>
  <div class="panel">
    {#each hub.peers ?? [] as peer (peer.id)}
      <article class="remote-job">
        <div>
          <b>{machineName(peer.machine)} · {peer.project}</b><small>会话 {peer.id.slice(0, 8)}</small>
        </div>
        <Badge variant="secondary">{peer.busy ? '忙碌' : '空闲'}</Badge>
        <Button
          size="sm"
          variant="outline"
          onclick={() =>
            open(
              'hapi-send',
              undefined,
              peer.id,
              machineName(peer.machine) + ' / ' + peer.project + ' · ' + peer.id.slice(0, 8),
            )}
        >
          <Send data-icon="inline-start" />转发任务
        </Button>
      </article>
    {:else}<div class="empty">暂无在线会话，请从上方目录新建。</div>{/each}
  </div>
{/if}

<dialog
  class="operation"
  bind:this={dialog}
  aria-labelledby="operation-title"
  oncancel={(e) => {
    if (pending) e.preventDefault();
  }}
>
  <form onsubmit={submit}>
    <div class="controls-row">
      <h2 id="operation-title">{plan ? '确认操作' : creating ? '新建任务' : labels[action]}</h2>
      <Button
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label="关闭"
        disabled={pending}
        onclick={() => dialog.close()}
      >
        <X />
      </Button>
    </div>
    {#if plan}
      <section class="plan">
        <strong>{labels[action]} {targetName}</strong>
        {#if batch}<p>{goals}</p>{:else if title}<p>{title}</p>{/if}
        {#if accept && !batch}<small>验收条件 · {accept}</small>{/if}
        <p>{plan.summary}</p>
        {#if ['run', 'queue', 'retry', 'fleet', 'fleet-manual', 'collaborate'].includes(action)}<small>
            将执行项目脚本并向已配置的模型服务发送任务上下文。{action.startsWith('fleet') || batch
              ? '同时传送 Git 历史到两台机器。'
              : ''}
          </small>{/if}
        {#if action === 'cancel'}<small>取消后会移除任务描述和验收条件。已有工作区会保留。</small>{/if}
      </section>
      <small>计划只生效一次，两分钟后过期。关闭页面不会撤回已经提交的操作。</small>
    {:else}
      {#if targetName}<p>目标 · {targetName}</p>{/if}
      {#if task}<p>{task.project} · {task.id} · {task.title}</p>{/if}
      {#if action === 'web-terminal-stop'}
        <p>结束进程会中止当前执行。若只想中断一轮，请返回终端按 Ctrl+C。</p>
      {:else if action === 'web-terminal-close'}
        <p>关闭标签会清除这台终端的屏幕缓存，保留 Codex 会话。</p>
      {:else if action === 'web-resume'}
        <p>使用原账号和项目恢复会话。连接后可直接输入指令和处理审批。</p>
      {/if}
      {#if action === 'codex-delete'}
        <p>只删除已选中的空闲本地会话。确认前会再次核对子会话和占用情况。</p>
        {#each removal as s (s.id)}<small>{s.project} · #{s.account} · {s.id.slice(0, 8)}</small>{/each}
      {/if}
      {#if needsProject}
        <fieldset disabled={pending}>
          <legend>项目</legend>
          <div class="controls-row">
            <select aria-label="项目" required bind:value={project}>
              <option value="" disabled>选择 Git 项目</option>
              {#each projects as p (p.id)}<option value={p.id}>
                  {p.name} · {p.id.slice(0, 6)}
                </option>{/each}
            </select>
            {#if data.canPick}<Button type="button" variant="outline" onclick={() => pick()}>
                <FolderOpen data-icon="inline-start" />选择目录
              </Button>{/if}
          </div>
          <div class="path-choice">
            <Input
              aria-label="本机项目目录"
              placeholder="输入绝对路径或 ~/ 开头的目录"
              autocomplete="off"
              bind:value={directory}
              onkeydown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  if (directory.trim()) void pick(true);
                }
              }}
            />
            <Button
              type="button"
              variant="outline"
              disabled={!directory.trim()}
              onclick={() => pick(true)}
            >
              使用路径
            </Button>
          </div>
          <small>可选择仓库内的子目录，工作台会自动定位 Git 根目录。</small>
        </fieldset>
      {/if}
      {#if creating}
        <label>
          执行方式
          <select
            bind:value={action}
            onchange={(e) => {
              developer = reviewer = '';
              dev = review = 0;
              if (['fleet-manual', 'collaborate'].includes(e.currentTarget.value)) void loadRemote(4);
            }}
          >
            <optgroup label="本机">
              <option value="draft">保存草稿 · 不调用模型</option>
              <option value="run">立即执行 · 独立工作区</option>
              <option value="queue">后台排队 · 本机调度器</option>
            </optgroup>
            <optgroup label="多机">
              <option value="collaborate">同项目协作 · 拆分多项工作</option>
              <option value="fleet">常驻队列 · 自动分配两台机器</option>
              <option value="fleet-manual">自行选择开发机和审核机</option>
            </optgroup>
          </select>
        </label>
      {/if}
      {#if launch}
        <label>
          启动账号<select
            bind:value={dev}
            onchange={() => {
              model = effort = speed = '';
            }}
          >
            <option value={0}>自动选择</option>{#each accountOptions as a (a.id)}<option value={a.id}>
                #{a.id} · {a.alias}
              </option>{/each}
          </select>
        </label>
        {#if data.canGemini}
          <div>
            <label class="optional">
              <input type="checkbox" bind:checked={gemini} /> 本次允许 Codex 咨询 Gemini
            </label><small>按需调用，调用时会将咨询内容发给 Google。请先核对待发送内容。</small>
          </div>
        {/if}
      {:else if local}
        <div class="roles">
          <label>
            开发账号<select bind:value={dev}>
              <option value={0}>自动选择</option>{#each accountOptions as a (a.id)}<option value={a.id}>
                  #{a.id} · {a.alias}
                </option>{/each}
            </select>
          </label>
          <label>
            审核账号<select bind:value={review}>
              <option value={0}>自动选择</option>{#each accountOptions as a (a.id)}<option value={a.id}>
                  #{a.id} · {a.alias}
                </option>{/each}
            </select>
          </label>
        </div>
      {:else if action === 'purge'}
        <label>
          仅清理所选项目<select bind:value={phase}>
            <option value="cancelled">已取消</option><option value="done">已完成</option><option
              value="all"
            >
              已取消和已完成
            </option>
          </select>
        </label>
        <small>将列出所有符合条件的任务编号，不受列表搜索条件限制。工作区和分支会保留。</small>
      {:else if action === 'fleet-manual' || batch}
        {#if batch}
          <label>
            协作方式<select bind:value={mode}>
              <option value="parallel">并行开发 · 同一基准，交叉审核</option><option value="chain">
                接力开发 · 每项基于上一项成果
              </option><option value="serial">依次执行 · 各项使用同一基准</option>
            </select>
          </label>
          <label>
            子任务与验收要求 · 每行一项<textarea
              required
              rows="4"
              maxlength="6012"
              placeholder={'完善接口并补齐单元测试\n实现界面并验证移动端布局'}
              bind:value={goals}></textarea>
          </label>
          <small>
            每批 2 至 12 项，每项最多 500 字。并行时两台机器轮换开发和审核，请尽量避免改动同一文件。
          </small>
        {/if}
        <div class="roles">
          <label>
            开发机<select required bind:value={developer}>
              <option value="">选择机器</option>{#each nodes as n (n.name)}<option
                  value={n.name}
                  disabled={n.name === reviewer}
                >
                  {n.name}
                </option>{/each}
            </select>
          </label>
          <label>
            审核机<select required bind:value={reviewer}>
              <option value="">选择机器</option>{#each nodes as n (n.name)}<option
                  value={n.name}
                  disabled={n.name === developer}
                >
                  {n.name}
                </option>{/each}
            </select>
          </label>
        </div>
        {#if fetching || remoteError || nodes.length < 2}<small>
            {fetching ? '正在查询多机状态…' : remoteError || '需要两台在线的已登记机器'}
          </small>{/if}
      {/if}
      {#if hapi && data.tasks.some((t) => t.title)}
        <label>
          从本机任务填入描述（可选）
          <select
            onchange={(e) => {
              const row = data.tasks.find((t) => t.id === e.currentTarget.value);
              title = row ? row.title + (row.accept ? ' · 验收：' + row.accept : '') : '';
            }}
          >
            <option value="">手动填写</option>
            {#each data.tasks.filter((t) => t.title) as t (t.id)}<option value={t.id}>
                {t.project} · {t.title}
              </option>{/each}
          </select>
        </label>
      {/if}
      {#if configure || action === 'web-resume' || (launch && dev > 0)}
        {#if configure}<p>
            {action === 'codex-new'
              ? '同目录、同账号，只读运行，不带旧对话。适合简短查询。'
              : '在原工作区继续。会发送原会话上下文，长对话可能消耗较多 Token。'}
          </p>{/if}
        <label>
          本次模型
          <select
            bind:value={model}
            onchange={() => {
              effort = '';
              speed = '';
            }}
          >
            <option value="">沿用配置</option>
            {#each models as m (m.id)}<option value={m.id}>{m.id}</option>{/each}
          </select>
        </label>
        <div class="roles">
          <label>
            推理等级<select disabled={!option?.efforts.length} bind:value={effort}>
              <option value="">沿用配置</option>
              {#each option?.efforts ?? [] as e (e)}<option value={e}>{e}</option>{/each}
            </select>
          </label>
          <label>
            速度档位<select disabled={!option?.speeds.length} bind:value={speed}>
              <option value="">沿用配置</option>
              {#each option?.speeds ?? [] as s (s)}<option value={s}>
                  {s === 'fast' ? '快速' : s === 'ultrafast' ? '极速' : '标准'} · {s}
                </option>{/each}
            </select>
          </label>
        </div>
        <small>
          {!models.length
            ? '本机未找到这个账号的可选模型，请在终端启动一次 Codex 刷新模型列表。'
            : !option
              ? '选择模型后可调整该模型支持的推理等级和速度。'
              : !option.speeds.length
                ? '此模型没有公布可选的加速档位。'
                : '仅对本次启动生效。加速可能额外消耗额度。'}
        </small>
      {:else if launch}<small>选择具体的账号可设置模型、推理等级和速度。</small>
      {:else if action === 'codex-queue'}
        <p>
          追加指令沿用原终端的模型、推理等级和速度。要调整设置，可另开「新会话」，或退出原终端后接管。
        </p>
      {/if}
      {#if (creating && !batch) || hapi || action === 'draft' || configure || action === 'codex-queue'}
        <label>
          {native ? '本轮指令' : '任务描述'}<textarea
            required
            maxlength="500"
            rows="3"
            placeholder="说明需要完成的工作，不要填写凭据"
            bind:value={title}></textarea>
        </label>
        {#if !hapi && !native}<label>
            验收条件<Input maxlength={500} placeholder="留空使用项目默认验收" bind:value={accept} />
          </label>{/if}
      {/if}
      {#if action === 'draft'}<small>只保存至本机加密库。之后可以从任务详情执行或排队。</small>
      {:else if action.endsWith('rehearse')}<p>
          向两台已登记的机器发送合成示例仓库，验证开发与审核流程。不使用当前项目，不调用模型。
        </p>
      {:else if hapi}<small>只转发上方文字，不同步仓库。目标会话可以调用模型并按其授权操作文件。</small>
      {:else if action === 'fleet' || action === 'fleet-manual' || batch}
        {#if canTrack}
          <label class="controls-row">
            <input type="checkbox" bind:checked={trackExecution} />
            通过常驻双机工作流执行，支持实时控制台、回放和联合验收
          </label>
        {/if}
        <small>
          向两台机器发送提交历史、执行仓库脚本并调用模型。{!track && (action === 'fleet-manual' || batch)
            ? '本机工作台需保持运行。'
            : '队列接收成功后由常驻节点接管。'}
        </small>
      {:else if local || action === 'retry'}<small>
          将运行项目脚本并发送任务上下文给配置的模型。请先确认项目可信。
        </small>{/if}
    {/if}
    {#if error}<p role="alert" class="error">{error}</p>{/if}
    <div class="controls-row dialog-actions">
      {#if plan && !uncertain && action !== 'codex-delete'}<Button
          type="button"
          disabled={pending}
          variant="outline"
          onclick={() => {
            plan = undefined;
            error = '';
          }}
        >
          返回修改
        </Button>{/if}
      {#if uncertain}<Button type="button" onclick={() => dialog.close()}>查看操作记录</Button>
      {:else}<Button
          type="submit"
          variant={plan &&
          ['delete', 'purge', 'cleanup', 'codex-stop', 'web-terminal-stop', 'codex-delete'].includes(
            action,
          )
            ? 'destructive'
            : 'default'}
          disabled={pending || (!plan && needsProject && !activeProject)}
        >
          {pending ? '处理中…' : plan ? '确认' + labels[action] : '预览操作'}<ArrowRight
            data-icon="inline-end"
          />
        </Button>{/if}
    </div>
  </form>
</dialog>
