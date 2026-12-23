<script lang="ts">
  import '../app.css';
  import { onMount, tick } from 'svelte';
  import { Button } from '$lib/components/ui/button';
  import { Input } from '$lib/components/ui/input';
  import { Badge } from '$lib/components/ui/badge';
  import {
    Boxes,
    ListChecks,
    Users,
    Puzzle,
    Monitor,
    RefreshCw,
    LogOut,
    ArrowRight,
    ChevronRight,
    ShieldCheck,
    Terminal,
    Eye,
    PanelsTopLeft,
    CircleAlert,
    CircleCheck,
    Layers,
    Activity,
    Search,
    Copy,
    Check,
    GitCommitHorizontal,
    X,
  } from '@lucide/svelte';

  import RecoveryCenter from '$lib/RecoveryCenter.svelte';
  import WorkflowPanel from '$lib/WorkflowPanel.svelte';
  import Controls from '$lib/Controls.svelte';
  import WorkflowConsole from '$lib/WorkflowConsole.svelte';
  import TaskAttempts from '$lib/TaskAttempts.svelte';
  import ProgressView from '$lib/ProgressView.svelte';
  import { labels, type State } from '$lib/operations';
  import { Network, Radio, Plus, History } from '@lucide/svelte';
  let controls = $state<Controls>()!;
  let workflows = $state<WorkflowPanel>();
  const pages = [
    { label: '任务', icon: ListChecks },
    { label: '账号', icon: Users },
    { label: 'Skills', icon: Puzzle },
    { label: '本机环境', icon: Monitor },
    { label: '多机调度', icon: Network },
    { label: 'HAPI', icon: Radio },
    { label: '本地 Codex', icon: PanelsTopLeft },
    { label: 'Web 控制台', icon: Terminal },
    { label: '工作流', icon: Layers },
    { label: '恢复中心', icon: CircleAlert },
  ];
  const groups = [
    { id: 'all', label: '全部任务', icon: Layers },
    { id: 'running', label: '执行与排队', icon: Activity },
    { id: 'attention', label: '需要处理', icon: CircleAlert },
    { id: 'done', label: '已通过或完成', icon: CircleCheck },
  ];
  let code = $state(''),
    token = $state(''),
    message = $state(''),
    busy = $state(false);
  let data = $state<State | null>(null);
  let page = $state(0),
    filter = $state('all'),
    query = $state(''),
    current = $state(''),
    copied = $state('');
  let updated = $state('');
  const matches = (value: string) => value.toLowerCase().includes(query.trim().toLowerCase());
  const visible = $derived((data?.tasks ?? []).filter((t) => t.group !== 'cancelled'));
  const history = $derived((data?.tasks ?? []).filter((t) => t.history));
  const tasks = $derived(
    (data?.tasks ?? []).filter(
      (t) =>
        (filter === 'history'
          ? t.history
          : t.group !== 'cancelled' && (filter === 'all' || filter === t.group)) &&
        matches([t.project, t.title, t.id, t.phase].join(' ')),
    ),
  );
  const selected = $derived(tasks.find((t) => t.id === current) ?? tasks[0]);
  let consoleTask = $state('');
  const watchedTask = $derived(consoleTask ? data?.tasks.find((t) => t.consoleTarget === consoleTask) : undefined);
  const taskPhase = $derived(watchedTask?.group === 'running' ? 'running' : (watchedTask?.phase ?? ''));
  const accounts = $derived((data?.accounts ?? []).filter((a) => matches(a.alias + ' #' + a.id)));
  let taskDetail: HTMLElement | undefined = $state();
  const help = $derived(selected?.recovery);
  const skills = $derived(
    (data?.skills ?? []).filter((s) => matches(s.name + ' ' + s.kind + ' ' + s.status)),
  );
  let focusedTab = $state('');
  let interactiveTab = $state('');
  const watching = $derived(page === 7 && focusedTab.startsWith('watch:'));
  function showTerminal(id: string) {
    if (!id.startsWith('watch:')) interactiveTab = id;
    focusedTab = id;
    navigate(7);
  }
  function navigate(i: number) {
    consoleTask = '';
    page = i;
    if (i >= 4 && i <= 6) void controls.loadRemote(i);
    if (i === 7 && focusedTab.startsWith('watch:')) void controls.loadRemote(6);
    query = '';
    filter = 'all';
    current = '';
    copied = '';
  }
  function focusTask(key: string, project: string) {
    query = '';
    filter = 'all';
    current = (data?.project === project ? '本项目' : project.slice(0, 6)) + '-' + key;
  }
  function clearSession(reason: string) {
    token = '';
    focusedTab = '';
    interactiveTab = '';
    code = '';
    data = null;
    message = reason;
    busy = false;
    navigate(0);
  }
  async function post<T>(path: string, payload: object): Promise<T> {
    const active = token;
    let r: Response;
    try {
      r = await fetch('/api/v1/' + path, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ' + active },
        body: JSON.stringify(payload),
        signal: AbortSignal.timeout(115000),
      });
    } catch {
      throw new Error('未收到工作台回执。请先刷新并核对目标状态，避免重复提交。');
    }
    if (active !== token) throw new Error('已断开');
    if (r.status === 401) clearSession('授权已失效，请重新配对。');
    const body = await r.json().catch(() => null);
    if (!r.ok || !body) throw new Error(body?.error ?? '无法完成操作，请刷新后检查授权和连接。');
    return body;
  }
  async function refresh() {
    if (!token || busy) return;
    const active = token;
    busy = true;
    try {
      const r = await fetch('/api/v1/state', {
        headers: { Authorization: 'Bearer ' + active },
        signal: AbortSignal.timeout(12000),
      });
      if (r.status === 401 || r.status === 423) {
        if (active === token) clearSession('配对已失效，请重新连接。');
        return;
      }
      if (!r.ok) throw new Error();
      const next: State = await r.json();
      if (active !== token) return;
      const completed = next.receipts.some(
        (r) =>
          r.phase !== 'running' &&
          data?.receipts.some((old) => old.id === r.id && old.phase === 'running'),
      );
      data = next;
      if (completed && page >= 4 && page <= 6) void controls.loadRemote(page);
      updated = new Date().toLocaleTimeString('zh-CN', { hour12: false });
      message = '';
    } catch {
      if (active === token) {
        if (data) message = '工作台暂时无法连接，正在恢复。';
        else clearSession('连接已断开。请检查工作台和任务库状态，重新配对。');
      }
    } finally {
      if (active === token) busy = false;
    }
  }
  async function pair(e: SubmitEvent) {
    e.preventDefault();
    if (busy) return;
    busy = true;
    try {
      const r = await fetch('/api/v1/pair', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ code: code.trim() }),
      });
      if (!r.ok) {
        message =
          r.status === 423
            ? '任务库已锁定。请在本机终端解锁后重试。'
            : '配对码错误或已过期。请再次运行 workbench 获取新码。';
        return;
      }
      token = (await r.json()).token;
      code = '';
      busy = false;
      await refresh();
    } catch {
      message = '本机服务不可达，请检查启动终端。';
    } finally {
      busy = false;
    }
  }
  function logout() {
    const auth = 'Bearer ' + token;
    clearSession('已断开。再次运行 workbench 可获取新配对码。');
    void fetch('/api/v1/logout', { method: 'POST', headers: { Authorization: auth } }).catch(
      () => {},
    );
  }
  async function copy(command: string) {
    try {
      await navigator.clipboard.writeText(command);
      copied = command;
      setTimeout(() => (copied = ''), 1800);
    } catch {
      message = '请手动复制终端命令。';
    }
  }
  onMount(() => {
    let ticks = 0,
      remoteTicks = 0;
    const id = setInterval(() => {
      if (
        !document.hidden &&
        data &&
        !data.readOnly &&
        (page === 4 || page === 6 || watching) &&
        ++remoteTicks >= (page === 6 ? 2 : 4)
      ) {
        remoteTicks = 0;
        controls.updateRemote();
      }
      if (
        !document.hidden &&
        (data?.receipts.some((r) => r.phase === 'running') ||
          ++ticks >=
            (data?.readOnly || page === 8 || visible.some((t) => t.group === 'running') ? 2 : 5))
      ) {
        ticks = 0;
        void refresh();
      }
    }, 2000);
    return () => clearInterval(id);
  });
</script>

<svelte:head>
  <title>Codex Router · 本机工作台</title><meta name="robots" content="noindex" />
</svelte:head>
<svelte:document
  onvisibilitychange={() => {
    if (!document.hidden) void refresh();
  }}
/>
<svelte:window onpagehide={() => clearSession('')} />

{#snippet brand()}
  <div class="brand"><span><Boxes size={22} /></span>Codex Router</div>
{/snippet}
{#snippet command(text: string)}
  <div class="command">
    <code>{text}</code><Button
      variant="ghost"
      size="icon-sm"
      aria-label={'复制 ' + text}
      onclick={() => copy(text)}
    >
      {#if copied === text}<Check />{:else}<Copy />{/if}
    </Button>
  </div>
{/snippet}

{#if !data}
  <main class="gate">
    <div class="pair">
      {@render brand()}
      <h1>连接本机工作台</h1>
      <p>输入启动终端里的 6 位数字配对码，两分钟内有效。</p>
      <form onsubmit={pair}>
        <label for="pair">配对码</label>
        <Input
          id="pair"
          name="code"
          bind:value={code}
          required
          inputmode="numeric"
          pattern={'[0-9]{6}'}
          maxlength={6}
          autocomplete="one-time-code"
          spellcheck="false"
          placeholder="6 位数字"
        />
        <Button type="submit" disabled={busy || !/^[0-9]{6}$/.test(code.trim())}>
          {busy ? '连接中…' : '连接工作台'}
          <ArrowRight data-icon="inline-end" />
        </Button>
      </form>
      {#if message}<p class="error" role="alert">{message}</p>{/if}
      <small><ShieldCheck size={16} /> 仅限本机。只读码可看任务，控制码还可操作 Codex 终端。</small>
    </div>
  </main>
{:else if data.readOnly}
  <main class="workspace viewer">
    <header>
      <Badge variant="outline"><Eye size={15} />只读</Badge>
      <small>更新于 {updated}</small>
      <Button variant="outline" size="sm" disabled={busy} onclick={() => void refresh()}>
        <RefreshCw data-icon="inline-start" />刷新
      </Button>
      <Button
        variant="ghost"
        size="icon-sm"
        onclick={logout}
        title="断开连接"
        aria-label="断开连接"
      >
        <LogOut />
      </Button>
    </header>
    <section class="content">
      <h1>工作流看板</h1>
      {#if message}<p class="error" role="alert">{message}</p>{/if}
      <WorkflowPanel {data} {post} reload={refresh} {token} />
      <h2>本机任务 <Badge variant="secondary">{data.tasks.length}</Badge></h2>
      <div class="panel">
        {#each data.tasks as task (task.projectId + '-' + task.id)}
          <article>
            <h3>{task.title} <Badge variant="outline">{task.phase}</Badge></h3>
            <small>{task.project} · {task.id}</small>
            {#if task.progress?.activity}<p>{task.progress.activity}</p>{/if}
            {#if task.reason}<p>{task.reason}</p>{/if}
            {#if task.advice}<p>{task.advice}</p>{/if}
          </article>
        {:else}
          <p>暂时没有本机任务。</p>
        {/each}
      </div>
    </section>
  </main>
{:else}
  <div class="shell">
    <aside>
      {@render brand()}
      <div class="nav-label">工作空间</div>
      <nav>
        {#each [0, 8, 7, 6, 9, 4, 5, 1, 2, 3].map((i) => ({ p: pages[i], i })) as { p, i } (i)}
          <button
            class={{ active: page === i }}
            aria-current={page === i ? 'page' : undefined}
            onclick={() => navigate(i)}
          >
            <p.icon size={18} />{p.label}
            {#if i < 3}<span>
                {[visible.length, data.accounts.length, data.skills.length][i]}
              </span>{/if}
          </button>
        {/each}
      </nav>
      <div class="foot"><i></i> 本机已连接 <Badge variant="outline">已配对</Badge></div>
    </aside>
    <main class="workspace">
      <header>
        <span class="crumb">工作台 <ChevronRight size={15} /> {pages[page].label}</span>
        <small>更新于 {updated}</small>
        <Button
          variant="outline"
          size="sm"
          disabled={busy}
          onclick={() => {
            void refresh();
            if (page >= 4 && page <= 6) void controls.loadRemote(page);
            if (watching) void controls.loadRemote(6);
          }}
        >
          <RefreshCw data-icon="inline-start" />刷新
        </Button>
        <Button
          variant="ghost"
          size="icon-sm"
          onclick={logout}
          title="断开连接"
          aria-label="断开连接"
        >
          <LogOut />
        </Button>
      </header>
      <section class="content">
        <div class="title">
          <h1>
            {[
              '任务总览',
              '本机账号',
              '共享 Skills',
              '本机环境',
              '多机调度',
              'HAPI 协作',
              '本地 Codex 会话',
              'Web 控制台',
              '工作流',
              '恢复中心',
            ][page]}
          </h1>
          <div class="controls-row">
            {#if page === 0}
              <span><Monitor size={15} />{data.service}</span>
              <Button variant="outline" onclick={() => navigate(7)}>
                <Terminal data-icon="inline-start" />Web 控制台
              </Button>
              <Button variant="outline" onclick={() => navigate(6)}>接管会话</Button>
              <Button variant="outline" onclick={() => navigate(8)}>工作流</Button>
              <Button onclick={() => controls.open('draft')}>
                <Plus data-icon="inline-start" />新建任务
              </Button>
            {:else if page === 8}
              <Button onclick={() => workflows?.open()}>
                <Plus data-icon="inline-start" />新建工作流
              </Button>
            {:else if watching}
              <Button variant="outline" onclick={() => navigate(6)}>本地会话</Button>
              <Button variant="outline" onclick={() => showTerminal(interactiveTab)}>
                <Terminal data-icon="inline-start" />返回交互终端
              </Button>
            {:else if page === 7 || page === 6}
              {#if page === 7}
                <Button variant="outline" onclick={() => showTerminal('watch:')}>
                  <Eye data-icon="inline-start" />只读查看
                </Button>
                <Button variant="outline" onclick={() => navigate(6)}>接管本地会话</Button>
              {:else}
                <Button variant="outline" onclick={() => navigate(7)}>Web 控制台</Button>
              {/if}
              <Button onclick={() => controls.open('web-terminal')}>
                <Plus data-icon="inline-start" />新建 Web 终端
              </Button>
            {/if}
          </div>
        </div>
        {#if message}<p role="alert" class="error">{message}</p>{/if}
        {#key token}<Controls
            bind:this={controls}
            {data}
            {page}
            {post}
            {focusTask}
            {focusedTab}
            {showTerminal}
            showWorkflows={() => navigate(8)}
            {token}
            reload={refresh}
          />{/key}
        {#if page === 0}
          {#if data.workflows?.some((w) => ['blocked', 'unconfirmed', 'waiting'].includes(w.phase))}
            <div class="controls-row diagnosis">
              <b>
                有 {data.workflows.filter((w) =>
                  ['blocked', 'unconfirmed', 'waiting'].includes(w.phase),
                ).length} 个工作流需要核对
              </b>
              <Button variant="outline" size="sm" onclick={() => navigate(8)}>查看工作流</Button>
            </div>
          {/if}
          {#if watchedTask && !data.readOnly}
            {#key consoleTask}
              <WorkflowConsole
                {token}
                taskTarget={consoleTask}
                workflow={{
                  id: watchedTask.id, phase: taskPhase, project: watchedTask.project, projectId: watchedTask.projectId,
                  base: watchedTask.base, created: watchedTask.progress?.started ?? 0,
                  updated: watchedTask.progress?.updated ?? 0, compatible: true,
                  spec: { executor: 'local', mode: 'single', limit: 1, offline: false, steps: [{goal: watchedTask.title}] },
                  jobs: [{phase: taskPhase, progress: watchedTask.progress, tokens: watchedTask.progress?.tokens ?? undefined}],
                }}
                step={1}
                readOnly={false}
                close={() => (consoleTask = '')}
                onEnded={() => { if (taskPhase === 'running') void refresh(); }}
              />
            {/key}
          {/if}
          <div class="stats">
            {#each groups as group (group.id)}
              <button
                class={{ chosen: filter === group.id }}
                aria-pressed={filter === group.id}
                onclick={() => {
                  filter = group.id;
                  current = '';
                }}
              >
                <span class={'symbol ' + group.id}><group.icon size={19} /></span>
                <span>
                  {group.label}<strong>
                    {group.id === 'all'
                      ? visible.length
                      : data.tasks.filter((t) => t.group === group.id).length}
                  </strong>
                </span>
              </button>
            {/each}
          </div>
        {/if}
        {#if page < 3}
          <div class="toolbar">
            <div class="controls-row">
              <h2>
                {page === 0 && filter === 'history'
                  ? '任务历史'
                  : ['任务列表', '账号列表', 'Skills 列表'][page]}
              </h2>
              {#if page === 0}
                <Button
                  size="sm"
                  variant={filter === 'history' ? 'secondary' : 'outline'}
                  aria-pressed={filter === 'history'}
                  onclick={() => {
                    filter = filter === 'history' ? 'all' : 'history';
                    current = '';
                    query = '';
                  }}
                >
                  <History data-icon="inline-start" />{filter === 'history'
                    ? '返回任务'
                    : '历史记录 · ' + history.length}
                </Button>
                {#if filter === 'history' && history.length}<Button
                    size="sm"
                    variant="outline"
                    onclick={() => controls.open('purge', undefined, selected?.projectId)}
                  >
                    批量清理
                  </Button>{/if}
              {/if}
            </div>
            <div class="search">
              <Search size={16} />
              <Input
                aria-label="筛选列表"
                placeholder={['搜索任务或项目', '搜索编号或别名', '搜索名称或状态'][page]}
                bind:value={query}
              />
              {#if query}<Button
                  variant="ghost"
                  size="icon-xs"
                  aria-label="清除搜索"
                  onclick={() => (query = '')}
                >
                  <X />
                </Button>{/if}
            </div>
          </div>
        {/if}
        {#if page === 0}
          <div class="split">
            <div class="panel">
              <div class="line heading">
                <span>任务 / 项目</span><span>状态</span><span>开发 → 审查</span>
              </div>
              {#each tasks as t (t.id)}
                <button
                  class={['line task', { chosen: selected === t }]}
                  aria-pressed={selected === t}
                  onclick={() => {
                    current = t.id;
                    if (window.matchMedia('(max-width: 1100px)').matches) {
                      requestAnimationFrame(() => taskDetail?.scrollIntoView({ block: 'start' }));
                    }
                  }}
                >
                  <span>
                    <b>
                      {t.title || (t.group === 'cancelled' ? '已取消的任务' : '未命名任务')}
                    </b><small>
                      {t.project} · {t.id}
                    </small>
                    {#if t.recovery && t.group === 'attention'}
                      <small class="blocker">{t.recovery.title}</small>
                      {#if t.recovery.cause && t.recovery.cause !== t.recovery.title}
                        <small class="last-failure">上次失败 · {t.recovery.cause}</small>
                      {/if}
                      <small class="next-step">下一步 · {t.recovery.label}</small>
                    {:else if t.group === 'attention' && t.reason}
                      <small class="blocker">{t.reason}</small>
                      {#if t.advice}<small class="next-step">{t.advice}</small>{/if}
                    {/if}
                  </span>
                  <span class={'status ' + t.group}><i></i>{t.phase}</span>
                  <span>{t.developer} → {t.reviewer}</span>
                </button>
              {:else}
                <div class="empty">
                  <ListChecks size={28} />{filter === 'history'
                    ? '没有匹配的历史记录'
                    : visible.length
                      ? '没有匹配的任务'
                      : '还没有本机任务'}
                </div>
              {/each}
            </div>
            <section class="panel detail" bind:this={taskDetail}>
              {#if selected}
                <h2>任务详情 <Badge variant="secondary">{selected.phase}</Badge></h2>
                <h3>{selected.title || selected.phase + ' · ' + selected.id}</h3>
                {#if help}
                  <div class="diagnosis recovery">
                    <b>{help.title}</b>
                    {#if help.cause}
                      {#if help.cause !== help.title}
                        <p><strong>上次失败</strong>　{help.cause}</p>
                      {/if}
                      {#if help.changes}<p>{help.changes}</p>{/if}
                    {:else if help.detail}<p>{help.detail}</p>{/if}
                    <p><strong>下一步</strong>　{help.next}</p>
                    <Button
                      size="sm"
                      onclick={() =>
                        help.action === 'accounts'
                          ? navigate(1)
                          : help.action === 'refresh'
                            ? refresh()
                            : controls.open(help.action, selected)}
                    >
                      {help.label}
                    </Button>
                  </div>
                {:else if selected.reason || selected.advice}
                  <div
                    class={[
                      'diagnosis',
                      {
                        neutral:
                          selected.group !== 'attention' && !selected.actions?.includes('recreate'),
                      },
                    ]}
                  >
                    {#if selected.reason}<b>{selected.reason}</b>{/if}
                    {#if selected.advice}<p>{selected.advice}</p>{/if}
                  </div>
                {/if}
                <div class="controls-row actions">
                  {#each (selected.actions ?? []).filter((op) => op !== selected.recovery?.action) as op, index (op)}
                    <Button
                      size="sm"
                      variant={op === 'delete'
                        ? 'destructive'
                        : op === 'cancel'
                          ? 'outline'
                          : !selected.recovery && index === 0
                            ? 'default'
                            : 'outline'}
                      onclick={() => controls.open(op, selected)}
                    >
                      {op === 'draft' ? '编辑草稿' : (labels[op] ?? op)}
                    </Button>
                  {/each}
                  {#if selected.title && !selected.history && selected.group !== 'running' && selected.group !== 'done'}
                    <Button
                      size="sm"
                      variant="outline"
                      onclick={() => controls.open('fleet', selected)}
                    >
                      复制到双机
                    </Button>
                  {/if}
                </div>
                <dl>
                  <dt>项目</dt>
                  <dd>{selected.project}</dd>
                  <dt>开发账号</dt>
                  <dd>{selected.developer}</dd>
                  <dt>审查账号</dt>
                  <dd>{selected.reviewer}</dd>
                  <dt>基准版本</dt>
                  <dd><GitCommitHorizontal size={16} />{selected.base || '未记录'}</dd>
                </dl>
                {#if selected.waitingReason}<p class="diagnosis">
                    <b>等待调度</b>　{selected.waitingReason}
                  </p>{/if}
                {#if selected.consoleTarget && !data.readOnly && (selected.group === 'running' || selected.progress?.started)}
                  <Button variant="outline" size="sm" onclick={() => {
                    consoleTask = selected.consoleTarget ?? '';
                    tick().then(() => document.querySelector('.workflow-console')?.scrollIntoView({block:'start'}));
                  }}><Terminal size={15}/>{selected.group === 'running' ? '实时控制台' : '执行回放'}</Button>
                {/if}
                <ProgressView progress={selected.progress} />
                <TaskAttempts task={selected} />
                <h4>验收条件</h4>
                <p>{selected.accept || '未填写单独的验收条件'}</p>
              {:else}
                <h2><Terminal size={17} /> 本机任务向导</h2>
                <p>
                  先保存草稿，或选择开发和审核账号直接执行。两台机器可以自动分工，也可手动指定。
                </p>
                <Button variant="outline" onclick={() => navigate(6)}>接管会话</Button>
                <Button onclick={() => controls.open('draft')}>创建第一项任务</Button>
              {/if}
            </section>
          </div>
        {:else if page === 1}
          <div class="panel">
            {#each accounts as a (a.id)}
              <div class="line account">
                <b>#{a.id}　{a.alias}</b><span>{a.default ? '默认账号' : '普通账号'}</span><Badge
                  variant="outline"
                >
                  {a.paused ? '已暂停' : a.auth ? '有认证文件' : '待登录'}
                </Badge>
              </div>
            {:else}<div class="empty">没有匹配的账号</div>{/each}
          </div>
          <p>认证文件存在不代表登录有效。在终端选择账号、登录或按需查询额度。</p>
          {@render command('~/codex.sh tui')}
        {:else if page === 2}
          {#if data.skillsError}<p class="error">无法读取 Skills 目录，请检查权限。</p>{/if}
          <div class="panel">
            {#each skills as s (s.name)}
              <div class="line account">
                <b>{s.name}</b><span>{s.kind}</span><Badge
                  variant={s.status === '失效链接' ? 'destructive' : 'secondary'}
                >
                  {s.status}
                </Badge>
              </div>
            {:else}<div class="empty">没有匹配的 Skills</div>{/each}
          </div>
        {:else if page === 9}
          <RecoveryCenter
            {data}
            {post}
            reload={refresh}
            onTask={async (id) => {
              navigate(0);
              current = id;
              await tick();
              taskDetail?.scrollIntoView({ block: 'nearest' });
            }}
            onWorkflow={async (id) => {
              navigate(8);
              await tick();
              workflows?.focusWorkflow(id);
            }}
            onFleet={async (id) => {
              page = 4;
              query = '';
              await controls.loadRemote(4);
              await tick();
              document.getElementById('fleet-' + id)?.focus();
            }}
          />
        {:else if page === 8}
          <WorkflowPanel bind:this={workflows} {data} {post} reload={refresh} {token} />
        {:else if page === 3}
          <section class="panel detail" bind:this={taskDetail}>
            <h2><Monitor size={18} /> 本机服务</h2>
            <dl>
              <dt>调度器</dt>
              <dd>{data.scheduler ? '常驻运行' : '未常驻'}</dd>
              <dt>新任务加密</dt>
              <dd>{data.encrypted ? '已启用' : '未启用'}</dd>
              <dt>工作台</dt>
              <dd>仅本机 · 操作前预览</dd>
            </dl>
            <h4>本地多开</h4>
            <p>在不同终端运行 Codex。普通终端的聊天和输入不会出现在这里。</p>
            {@render command('~/codex.sh')}
          </section>
        {/if}
      </section>
    </main>
  </div>
{/if}

<style>
  .viewer header small {
    margin-right: auto;
  }
  .viewer h2 {
    margin: 28px 0 12px;
  }
  .viewer article,
  .viewer .panel > p {
    padding: 16px 20px;
    overflow-wrap: anywhere;
  }
  .viewer article + article {
    border-top: 1px solid var(--hairline);
  }
  .viewer article p {
    margin-top: 6px;
    font-size: 14px;
  }
</style>
