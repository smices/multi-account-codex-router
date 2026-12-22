<script lang="ts">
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

  let {
    data,
    page,
    post,
    reload,
  }: {
    data: State;
    page: number;
    post: <T>(path: string, payload: object) => Promise<T>;
    reload: () => Promise<void>;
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
  let fleet = $state<Fleet>(),
    hub = $state<Hub>(),
    remoteError = $state(''),
    fetching = $state(false);
  let latest = $state(''),
    historyOpen = $state(false),
    examples = $state(false);
  let requestNumber = 0;
  const projects = $derived(
    extra && !data.projects.some((p) => p.id === extra?.id) ? [...data.projects, extra] : data.projects,
  );
  const activeProject = $derived(projects.find((p) => p.id === project));
  const machineName = (id: string) => hub?.machines.find((n) => n.id === id)?.name ?? 'Runner';
  const hapi = $derived(action.startsWith('hapi-'));
  const creating = $derived(
    !task && ['draft', 'run', 'queue', 'fleet', 'fleet-manual'].includes(action),
  );
  const local = $derived(['run', 'queue'].includes(action));
  const nodes = $derived((fleet?.nodes ?? []).filter((n) => n.online));
  const accountOptions = $derived(data.accounts.filter((a) => a.auth && !a.paused));
  const receipt = $derived(data.receipts.find((v) => v.id === latest) ?? data.receipts[0]);
  const visibleJobs = $derived((fleet?.jobs ?? []).filter((j) => examples || !j.offline));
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
      }
    } catch (e) {
      if (i === requestNumber) remoteError = explain(e);
    } finally {
      if (i === requestNumber) fetching = false;
    }
  }

  export function updateRemote() {
    if (fetching || dialog.open) return;
    if (
      page === 4 &&
      (examples ||
        fleet?.jobs?.some((j) => !['passed', 'blocked', 'rejected', 'failed'].includes(j.phase)))
    )
      void loadRemote(page);
  }
  export async function open(kind: string, row?: Task, dest = '', name = '') {
    if (dialog.open) return;
    task = kind === 'fleet' ? undefined : row;
    title = row?.title ?? '';
    accept = row?.accept ?? '';
    action = kind;
    project = row?.projectId || data.project || projects[0]?.id || '';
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
    if (kind === 'fleet-manual' && !fleet) void loadRemote(4);
  }
  async function pick() {
    pending = true;
    error = '';
    try {
      extra = await post<Project>('pick', {});
      project = extra.id;
    } catch (e) {
      error = explain(e);
    } finally {
      pending = false;
    }
  }
  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (pending || uncertain) return;
    pending = true;
    error = '';
    try {
      if (!plan) {
        title = title.trim().replace(/[\r\n\t]+/g, ' ');
        const payload = {
          action,
          project,
          task: task?.id ?? '',
          title: task && action !== 'draft' ? '' : title.trim().replace(/[\r\n\t]+/g, ' '),
          accept: (task && action !== 'draft') || hapi ? '' : accept.trim(),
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
      if (action === 'rehearse') examples = true;
      dialog.close();
      historyOpen = false;
      await reload();
      if (page === 4 || page === 5) void loadRemote(page);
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

{#if data.receipts.length && receipt}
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
{#if page === 4 || page === 5}
  <div class="controls-row remote-heading">
    <h2>{page === 4 ? (fleet?.service ?? '双机队列') : 'HAPI Runner'}</h2>
    <Button size="sm" variant="outline" disabled={fetching} onclick={() => loadRemote(page)}>
      <RefreshCw data-icon="inline-start" />{fetching ? '正在连接…' : '刷新连接'}
    </Button>
  </div>
  {#if remoteError}<p class="error" role="alert">{remoteError}</p>{/if}
{/if}
{#if page === 4 && fleet}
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
  <div class="controls-row work-actions">
    <Button onclick={() => open('fleet')}><Plus data-icon="inline-start" />双机任务</Button>
    <Button variant="outline" onclick={() => open('fleet-manual')}>手动分工</Button>
    <Button variant="outline" onclick={() => open('rehearse')}>
      <ShieldCheck data-icon="inline-start" />双机离线演练
    </Button>
  </div>
  <div class="toolbar">
    <h2>多机任务</h2>
    <label><input type="checkbox" bind:checked={examples} /> 显示演练</label>
  </div>
  <div class="panel">
    {#each visibleJobs as job (job.id)}
      <article class="remote-job">
        <div>
          <b>{job.title || '未命名任务'}</b>
          {#if job.offline}<Badge variant="outline">演练</Badge>{/if}
          <small>
            {job.id} · {#if job.base}{job.base} ·
            {/if}
            {job.developer || '待分配'} → {job.reviewer || '待分配'}
          </small>
          {#if job.reason}<p class="error">{job.reason}</p>{/if}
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
        {#each node.dirs ?? [] as dir (dir.id)}
          <div class="directory-row">
            <span>{dir.name}</span><Button
              variant="outline"
              size="sm"
              disabled={!node.online}
              onclick={() => open('hapi-spawn', undefined, dir.id, node.name + ' / ' + dir.name)}
            >
              <Plus data-icon="inline-start" />新会话
            </Button>
          </div>
        {:else}<p>{node.online ? '没有可用的授权目录' : '等待 Runner 上线'}</p>{/each}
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
        {#if title}<p>{title}</p>{/if}
        {#if accept}<small>验收条件 · {accept}</small>{/if}
        <p>{plan.summary}</p>
        {#if ['run', 'queue', 'retry', 'fleet', 'fleet-manual'].includes(action)}<small>
            将执行项目脚本并向已配置的模型服务发送任务上下文。{action.startsWith('fleet')
              ? '同时传送 Git 历史到两台机器。'
              : ''}
          </small>{/if}
        {#if action === 'cancel'}<small>取消后会移除任务描述和验收条件。已有工作区会保留。</small>{/if}
      </section>
      <small>计划只生效一次，两分钟后过期。关闭页面不会撤回已经提交的操作。</small>
    {:else}
      {#if targetName}<p>目标 · {targetName}</p>{/if}
      {#if task}<p>{task.project} · {task.id} · {task.title}</p>{/if}
      {#if creating || action === 'receive' || action === 'terminal'}
        <fieldset disabled={pending}>
          <legend>项目</legend>
          <div class="controls-row">
            <select aria-label="项目" required bind:value={project}>
              <option value="" disabled>选择 Git 项目</option>
              {#each projects as p (p.id)}<option value={p.id}>
                  {p.name} · {p.id.slice(0, 6)}
                </option>{/each}
            </select>
            {#if data.canPick}<Button type="button" variant="outline" onclick={pick}>
                <FolderOpen data-icon="inline-start" />选择目录
              </Button>{/if}
          </div>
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
              if (e.currentTarget.value === 'fleet-manual') void loadRemote(4);
            }}
          >
            <optgroup label="本机">
              <option value="draft">保存草稿 · 不调用模型</option>
              <option value="run">立即执行 · 独立工作区</option>
              <option value="queue">后台排队 · 本机调度器</option>
            </optgroup>
            <optgroup label="多机">
              <option value="fleet">常驻队列 · 自动分配两台机器</option>
              <option value="fleet-manual">自行选择开发机和审核机</option>
            </optgroup>
          </select>
        </label>
      {/if}
      {#if action === 'terminal'}
        <label>
          启动账号<select bind:value={dev}>
            <option value={0}>自动选择</option>{#each accountOptions as a (a.id)}<option value={a.id}>
                #{a.id} · {a.alias}
              </option>{/each}
          </select>
        </label>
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
      {:else if action === 'fleet-manual'}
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
      {#if creating || hapi || action === 'draft'}
        <label>
          任务描述<textarea
            required
            maxlength="500"
            rows="3"
            placeholder="说明需要完成的工作，不要填写凭据"
            bind:value={title}></textarea>
        </label>
        {#if !hapi}<label>
            验收条件<Input maxlength={500} placeholder="留空使用项目默认验收" bind:value={accept} />
          </label>{/if}
      {/if}
      {#if action === 'draft'}<small>只保存至本机加密库。之后可以从任务详情执行或排队。</small>
      {:else if action === 'rehearse'}<p>
          向两台已登记的机器发送合成示例仓库，验证开发与审核流程。不使用当前项目，不调用模型。
        </p>
      {:else if hapi}<small>只转发上方文字，不同步仓库。目标会话可以调用模型并按其授权操作文件。</small>
      {:else if action === 'fleet' || action === 'fleet-manual'}<small>
          向两台机器发送提交历史、执行仓库脚本并调用模型。{action === 'fleet-manual'
            ? '本机工作台需保持运行。'
            : '队列接收成功后由常驻节点接管。'}
        </small>
      {:else if local || action === 'retry'}<small>
          将运行项目脚本并发送任务上下文给配置的模型。请先确认项目可信。
        </small>{/if}
    {/if}
    {#if error}<p role="alert" class="error">{error}</p>{/if}
    <div class="controls-row dialog-actions">
      {#if plan && !uncertain}<Button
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
      {:else}<Button type="submit" disabled={pending || (!plan && creating && !activeProject)}>
          {pending ? '处理中…' : plan ? '确认' + labels[action] : '预览操作'}<ArrowRight
            data-icon="inline-end"
          />
        </Button>{/if}
    </div>
  </form>
</dialog>
