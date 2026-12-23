<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { Activity, ArrowDown, Eye, RefreshCw, X } from '@lucide/svelte';
  import { Button } from '$lib/components/ui/button';
  import type { Workflow } from './operations';

  type WorkflowOutput = {
    seq: number;
    at: number;
    step: number;
    stage: string;
    attempt: string;
    kind: string;
    text: string;
    tokens?: number;
    input?: number;
    output?: number;
    model?: string;
    effort?: string;
    speed?: string;
    node?: string;
    truncated?: boolean;
  };
  type WatchMessage = {
    id?: number;
    result?: { ok: boolean };
    error?: { code: number; message: string };
    method?: string;
    params?: {
      after?: number;
      entries?: WorkflowOutput[];
      truncated?: boolean;
      done?: boolean;
      reset?: boolean;
    };
  };

  let {
    token,
    workflow,
    step,
    taskTarget,
    readOnly,
    close,
    onEnded,
  }: {
    token?: string;
    workflow: Workflow;
    step?: number;
    taskTarget?: string;
    readOnly: boolean;
    close: () => void;
    onEnded?: () => void;
  } = $props();

  const stageLabels: Record<string, string> = {
    develop: '开发',
    review: '审核',
    audit: '审计',
    integrate: '联合验收',
    final: '本机终审',
  };
  const kindLabels: Record<string, string> = {
    status: '状态',
    command: '命令',
    output: '输出',
    assistant: '助手',
    tool: '工具',
    error: '错误',
    file: '文件',
    diff: '差异',
    usage: '用量',
    model: '模型',
    review: '审核',
    check: '核验',
  };
  const phaseLabels: Record<string, string> = {
    queued: '等待执行',
    running: '执行中',
    waiting: '等待资源',
    paused: '已暂停',
    candidate: '等待审核',
    passed: '已通过',
    blocked: '阻塞',
    failed: '失败',
    interrupted: '中断',
    cancelled: '已取消',
    skipped: '等待前序',
    unconfirmed: '待核对回执',
  };
  const terminal = $derived(
    taskTarget
      ? workflow.phase !== 'running'
      : ['passed', 'blocked', 'failed', 'cancelled', 'interrupted', 'paused'].includes(workflow.phase),
  );
  const modeTitle = $derived(
    taskTarget ? (terminal ? '任务执行回放' : '任务实时控制台') : terminal ? '执行回放' : '实时控制台',
  );
  let entries = $state.raw<WorkflowOutput[]>([]);
  let currentStatus = $state('');
  let problem = $state('');
  let done = $state(false);
  let truncated = $state(false);
  let after = 0;
  let reconnects = 0;
  let socket: WebSocket | undefined;
  let retryTimer = 0;
  let watchTimeout = 0;
  let disposed = false;
  let stopped = $state(false);
  let scrollArea: HTMLElement | undefined = $state();
  let following = $state(true);
  let unseen = $state(0);
  let pageBefore = $state<number>();
  let search = $state('');
  let kindFilter = $state('all');
  let stageFilter = $state('all');
  let now = $state(Date.now());

  const scopedEntries = $derived(
    entries.filter((entry) => step === undefined || entry.step === step),
  );
  const availableKinds = $derived(
    [...new Set(scopedEntries.map((entry) => entry.kind))].sort((a, b) =>
      (kindLabels[a] ?? a).localeCompare(kindLabels[b] ?? b, 'zh-CN'),
    ),
  );
  const availableStages = $derived(
    [...new Set(scopedEntries.map((entry) => entry.stage))].sort((a, b) =>
      (stageLabels[a] ?? a).localeCompare(stageLabels[b] ?? b, 'zh-CN'),
    ),
  );
  const filteredEntries = $derived(scopedEntries.filter((entry) => matches(entry)));
  const pageEntries = $derived.by(() => {
    const boundary = pageBefore;
    const eligible = boundary === undefined
      ? filteredEntries
      : filteredEntries.filter((entry) => entry.seq < boundary);
    return eligible.slice(-100);
  });
  const hasOlder = $derived(
    pageEntries.length === 100 &&
      filteredEntries.some((entry) => entry.seq < (pageEntries[0]?.seq ?? Infinity)),
  );
  const hasNewer = $derived.by(() => {
    const boundary = pageBefore;
    return boundary !== undefined && filteredEntries.some((entry) => entry.seq >= boundary);
  });
  const filteredCount = $derived(filteredEntries.length);
  const panels = $derived.by(() => {
    const count = Math.max(workflow.spec.steps?.length ?? 0, workflow.jobs?.length ?? 0);
    const numbers =
      step === undefined ? [...Array.from({ length: count }, (_, i) => i + 1), 0] : [step];
    return numbers.filter((number) => number > 0 || entries.some((entry) => entry.step === 0)).map((number) => {
      const job = number > 0 ? workflow.jobs[number - 1] : undefined;
      const allOutput = entries.filter((entry) => entry.step === number);
      const latest = allOutput.at(-1);
      return {
        number,
        goal: number === 0 ? '联合验收' : workflow.spec.steps[number - 1]?.goal || `第 ${number} 项`,
        phase: job?.phase ?? (number === 0 ? workflow.phase : 'queued'),
        stage: latest?.stage ?? job?.progress?.stage,
        node: latest?.node || (workflow.spec.executor !== 'fleet' ? '本机' : ''),
        elapsed: job?.progress?.elapsed,
        output: pageEntries.filter((entry) => entry.step === number),
      };
    });
  });
  const workflowElapsed = $derived.by(() => {
    const end = terminal ? workflow.updated : Math.floor(now / 1000);
    return Math.max(0, end - workflow.created);
  });

  function matches(entry: WorkflowOutput) {
    const needle = search.trim().toLocaleLowerCase();
    return (
      (kindFilter === 'all' || entry.kind === kindFilter) &&
      (stageFilter === 'all' || entry.stage === stageFilter) &&
      (!needle ||
        [entry.text, entry.node, entry.stage, entry.kind, entry.model, entry.effort, entry.attempt]
          .filter(Boolean)
          .join(' ')
          .toLocaleLowerCase()
          .includes(needle))
    );
  }
  function timestamp(value: number) {
    return new Date(value * 1000).toLocaleTimeString('zh-CN', {
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    });
  }
  function duration(seconds: number) {
    const minutes = Math.floor(seconds / 60);
    const rest = seconds % 60;
    return minutes ? `${minutes} 分 ${rest} 秒` : `${rest} 秒`;
  }
  function label(value?: string, labels: Record<string, string> = {}) {
    return value ? labels[value] || value : '未报告';
  }
  function detach() {
    window.clearTimeout(retryTimer);
    window.clearTimeout(watchTimeout);
    const old = socket;
    socket = undefined;
    old?.close();
  }
  function retry(reason: string) {
    detach();
    if (disposed || stopped || done) return;
    reconnects += 1;
    problem = reason;
    currentStatus = `连接中断，${Math.min(2 ** Math.min(reconnects - 1, 3), 8)} 秒后重试`;
    retryTimer = window.setTimeout(connect, Math.min(1000 * 2 ** (reconnects - 1), 8000));
  }
  function receive(params: NonNullable<WatchMessage['params']>) {
    if (params.reset) {
      after = 0;
      entries = [];
      pageBefore = undefined;
      unseen = 0;
      truncated = true;
    }
    const seen = new Set<number>();
    const received = (params.entries ?? [])
      .filter((entry) => {
        if (
          !entry ||
          !Number.isInteger(entry.seq) ||
          entry.seq <= after ||
          !Number.isFinite(entry.at) ||
          seen.has(entry.seq)
        )
          return false;
        seen.add(entry.seq);
        return true;
      })
      .sort((a, b) => a.seq - b.seq);
    if (received.length) {
      for (const entry of received) after = Math.max(after, entry.seq);
      const safe = received.map((entry) => {
        const rawText = typeof entry.text === 'string' ? entry.text : String(entry.text ?? '');
        const clipped = rawText.length > 12_000;
        if (clipped) truncated = true;
        return {
          ...entry,
          text: clipped ? rawText.slice(0, 12_000) + '\n[本条输出已截断]' : rawText,
          truncated: entry.truncated || clipped,
        };
      });
      const combined = [...entries, ...safe];
      if (combined.length > 4096) truncated = true;
      entries = combined.slice(-4096);
      if (!following) unseen += safe.length;
    }
    if (params.truncated) truncated = true;
    if (params.done) {
      done = true;
      currentStatus = '输出已结束';
      problem = '';
      detach();
      onEnded?.();
    }
  }
  function connect() {
    if (disposed || stopped || done || readOnly || !token) return;
    detach();
    currentStatus = reconnects ? '正在重新连接' : '正在连接';
    problem = '';
    try {
      const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
      const ws = new WebSocket(`${scheme}//${location.host}/api/v1/terminal`);
      socket = ws;
      watchTimeout = window.setTimeout(() => ws.close(), 10_000);
      ws.onopen = () => {
        if (socket !== ws) return;
        ws.send(
          JSON.stringify({
            jsonrpc: '2.0',
            id: 1,
            method: taskTarget ? 'task.watch' : 'workflow.watch',
            params: { token, target: taskTarget ?? workflow.id, after },
          }),
        );
      };
      ws.onmessage = (event) => {
        if (socket !== ws) return;
        let message: WatchMessage;
        try {
          message = JSON.parse(String(event.data)) as WatchMessage;
        } catch {
          stopped = true;
          currentStatus = '无法读取控制台消息';
          problem = '收到格式错误的监控消息。';
          detach();
          return;
        }
        if (message.error) {
          if (message.error.code === -32003) {
            retry(message.error.message || '服务暂时不可用');
            return;
          }
          stopped = true;
          detach();
          currentStatus =
            message.error.code === -32001
              ? '监控凭证已失效'
              : message.error.code === -32004
                ? '工作流记录不可用'
                : '无法连接控制台';
          problem = message.error.message;
          return;
        }
        if (message.id === 1 && message.result?.ok) {
          window.clearTimeout(watchTimeout);
          reconnects = 0;
          currentStatus = '已连接';
          return;
        }
        if (message.method === 'workflow.output' && message.params) receive(message.params);
      };
      ws.onerror = () => {
        if (socket === ws) retry('WebSocket 连接发生错误');
      };
      ws.onclose = () => {
        if (socket !== ws) return;
        retry('连接已断开');
      };
    } catch (error) {
      retry(error instanceof Error ? error.message : '无法创建控制台连接');
    }
  }
  async function goToBottom() {
    following = true;
    unseen = 0;
    pageBefore = undefined;
    await tick();
    scrollArea?.scrollTo({ top: scrollArea.scrollHeight, behavior: 'smooth' });
  }
  function showOlder() {
    const first = pageEntries[0];
    if (!first) return;
    following = false;
    pageBefore = first.seq;
  }
  function showNewer() {
    if (!pageEntries.length) return;
    const lastIndex = filteredEntries.findIndex((entry) => entry.seq === pageEntries.at(-1)?.seq);
    const nextIndex = lastIndex + 100;
    pageBefore =
      nextIndex >= filteredEntries.length - 1 ? undefined : filteredEntries[nextIndex + 1]?.seq;
    if (pageBefore === undefined) {
      following = true;
      unseen = 0;
    }
  }
  function resetPage() {
    pageBefore = undefined;
    following = true;
    unseen = 0;
  }
  function onScroll() {
    if (!scrollArea) return;
    const atBottom = scrollArea.scrollHeight - scrollArea.scrollTop - scrollArea.clientHeight < 40;
    if (atBottom) {
      following = true;
      unseen = 0;
    } else {
      following = false;
    }
  }

  // A retried or resumed workflow keeps the same ID and sequence numbers.
  let wasTerminal = false;
  $effect(() => {
    const stoppedBefore = wasTerminal;
    wasTerminal = terminal;
    if (stoppedBefore && !terminal && done && token && !readOnly) {
      done = false;
      reconnects = 0;
      connect();
    }
  });

  onMount(() => {
    const timer = window.setInterval(() => (now = Date.now()), 1000);
    if (readOnly) {
      currentStatus = '只读角色未开放实时连接';
      problem = '当前角色没有 workflow.watch 权限。';
    } else if (!token) {
      currentStatus = '尚未建立监控连接';
      problem = '请重新连接工作台后再查看执行输出。';
    } else {
      connect();
    }
    return () => {
      disposed = true;
      window.clearInterval(timer);
      detach();
    };
  });

  $effect(() => {
    pageEntries.at(-1)?.seq;
    if (!following || !scrollArea) return;
    void tick().then(() => scrollArea?.scrollTo({ top: scrollArea.scrollHeight }));
  });
</script>

<section class="workflow-console" aria-label={modeTitle}>
  <div class="console-heading">
    <div class="title">
      <Activity size={17} />
      <div>
        <h3>{modeTitle}</h3>
        <small>{workflow.project} · {taskTarget ? '任务' : '工作流'} {workflow.id}</small>
      </div>
    </div>
    <div class="heading-actions">
      <span class={['connection', { live: currentStatus === '已连接' }]} role="status">
        <span aria-hidden="true"></span>{currentStatus || '准备连接'}
      </span>
      {#if stopped || (problem && !done)}
        <Button variant="outline" size="sm" disabled={readOnly || !token} onclick={() => {
          stopped = false;
          done = false;
          reconnects = 0;
          connect();
        }}>
          <RefreshCw size={14} />重新连接
        </Button>
      {/if}
      <Button variant="ghost" size="icon-sm" aria-label="关闭执行控制台" onclick={close}>
        <X size={16} />
      </Button>
    </div>
  </div>
  <div class="summary">
    <span>{done && !terminal ? '正在核对结果' : (phaseLabels[workflow.phase] ?? workflow.phase)}</span>
    {#if workflow.created > 0}<span>{taskTarget ? '任务' : '工作流'}时长 {duration(workflowElapsed)}</span>{/if}
    <span>{filteredCount.toLocaleString()} 条输出</span>
    {#if entries.length}<span>最新序号 #{entries.at(-1)?.seq}</span>{/if}
  </div>
  {#if problem}<p class="problem" role="status">{problem}</p>{/if}
  {#if truncated}<p class="truncated" role="status">部分较早输出不可用或已从缓冲区移除；可在当前保留的记录中翻页查看。</p>{/if}
  <div class="filters" aria-label="筛选执行输出">
    <label>
      搜索
      <input
        aria-label="搜索执行输出"
        placeholder="文本、节点或模型"
        bind:value={search}
        oninput={resetPage}
      />
    </label>
    <label>
      阶段
      <select aria-label="按阶段筛选" bind:value={stageFilter} onchange={resetPage}>
        <option value="all">全部阶段</option>
        {#each availableStages as value (value)}<option value={value}>{label(value, stageLabels)}</option>{/each}
      </select>
    </label>
    <label>
      类型
      <select aria-label="按类型筛选" bind:value={kindFilter} onchange={resetPage}>
        <option value="all">全部类型</option>
        {#each availableKinds as value (value)}<option value={value}>{label(value, kindLabels)}</option>{/each}
      </select>
    </label>
    <span class="filter-count">{filteredCount} / {entries.length}</span>
  </div>
  <div class="scroll-region" bind:this={scrollArea} onscroll={onScroll}>
    <div class="step-panels">
      {#each panels as panel (`${workflow.id}-${panel.number}`)}
        <section class="step-panel" aria-label={panel.number === 0 ? '联合验收输出' : `第 ${panel.number} 项输出`}>
          <header>
            <div class="step-heading">
              <b>{panel.number === 0 ? '联合验收' : `第 ${panel.number} 项`}</b>
              {#if panel.number !== 0}<span>{panel.goal}</span>{/if}
            </div>
            <small class="step-meta">
              {phaseLabels[panel.phase] ?? panel.phase}
              ·
              {panel.stage ? label(panel.stage, stageLabels) : '等待阶段'}
              · {panel.node || '节点未报告'}
              · {panel.elapsed !== undefined ? `已运行 ${duration(panel.elapsed)}` : `${panel.output.length} 条记录`}
            </small>
          </header>
          {#if panel.output.length}
            <ol class="entries">
              {#each panel.output as entry (entry.seq)}
                <li class={entry.kind === 'error' ? 'error-entry' : undefined}>
                  <div class="entry-meta">
                    <time datetime={new Date(entry.at * 1000).toISOString()}>{timestamp(entry.at)}</time>
                    <span>{label(entry.kind, kindLabels)}</span>
                    <span>{label(entry.stage, stageLabels)}</span>
                    {#if entry.node}<span>{entry.node}</span>{/if}
                    {#if entry.attempt}<span>尝试 {entry.attempt}</span>{/if}
                  </div>
                  {#if entry.model || entry.effort || entry.tokens !== undefined || entry.speed}
                    <div class="usage">
                      {#if entry.model}<span>模型 {entry.model}</span>{/if}
                      {#if entry.effort}<span>推理 {entry.effort}</span>{/if}
                      {#if entry.tokens !== undefined}<span>Token {entry.tokens.toLocaleString()}</span>{/if}
                      {#if entry.input !== undefined}<span>输入 {entry.input.toLocaleString()}</span>{/if}
                      {#if entry.output !== undefined}<span>输出 {entry.output.toLocaleString()}</span>{/if}
                      {#if entry.speed}<span>{entry.speed}</span>{/if}
                    </div>
                  {/if}
                  {#if entry.truncated}<small class="entry-truncated">本条输出已截断</small>{/if}
                  <pre>{entry.text}</pre>
                </li>
              {/each}
            </ol>
          {:else}
            <p class="empty-output">
              {search || kindFilter !== 'all' || stageFilter !== 'all'
                ? '没有匹配的输出。'
                : panel.output.length === 0 && entries.length === 0 && terminal
                  ? '尚无可回放输出；此工作流可能来自不含结构化记录的旧版本。'
                  : panel.output.length === 0 && entries.length === 0
                    ? '等待执行节点发送输出…'
                    : '此步骤暂时没有输出。'}
            </p>
          {/if}
        </section>
      {/each}
    </div>
  </div>
  <div class="console-footer">
    <span>{done ? '实时订阅已结束' : following ? '正在跟随最新输出' : '已暂停自动跟随'}</span>
    <span>当前页 {pageEntries.length} 条 · 最多显示 100 条</span>
    {#if hasNewer}
      <Button variant="outline" size="sm" onclick={showNewer}>查看较新输出</Button>
    {/if}
    {#if hasOlder}
      <Button variant="outline" size="sm" onclick={showOlder}>查看较早输出</Button>
    {/if}
    {#if !following || unseen > 0}
      <Button variant="outline" size="sm" onclick={goToBottom}>
        <ArrowDown size={14} />回到最新{unseen ? ` · ${unseen} 条新内容` : ''}
      </Button>
    {/if}
  </div>
</section>

<style>
  .workflow-console {
    display: grid;
    gap: 12px;
    margin-block: 16px 20px;
    scroll-margin-top: 78px;
    padding: 14px;
    border: 1px solid var(--hairline);
    border-radius: 12px;
    background: var(--panel, white);
    min-width: 0;
  }
  .console-heading,
  .title,
  .heading-actions,
  .summary,
  .filters,
  .step-heading,
  .step-meta,
  .entry-meta,
  .usage,
  .console-footer {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .console-heading {
    justify-content: space-between;
    flex-wrap: wrap;
  }
  .title {
    color: var(--brand);
  }
  .title h3 {
    margin: 0;
    color: var(--ink);
    font-size: 15px;
  }
  .title small,
  .step-meta,
  .filter-count,
  .console-footer {
    color: var(--secondary-ink);
    font-size: 12px;
  }
  .heading-actions {
    flex-wrap: wrap;
  }
  .connection {
    color: var(--secondary-ink);
    font-size: 12px;
  }
  .connection span {
    display: inline-block;
    width: 8px;
    height: 8px;
    margin-inline-end: 6px;
    border-radius: 50%;
    background: #a5adba;
  }
  .connection.live span {
    background: #16884a;
    box-shadow: 0 0 0 3px rgb(22 136 74 / 14%);
  }
  .summary {
    flex-wrap: wrap;
    color: var(--secondary-ink);
    font-size: 12px;
  }
  .summary span + span::before {
    content: '·';
    margin-inline-end: 8px;
    color: var(--hairline);
  }
  .problem,
  .truncated {
    margin: 0;
    padding: 8px 10px;
    border-radius: 7px;
    color: var(--secondary-ink);
    background: var(--muted, #f3f5f7);
    font-size: 12px;
    overflow-wrap: anywhere;
  }
  .truncated {
    color: #805900;
    background: #fff7df;
  }
  .filters {
    flex-wrap: wrap;
  }
  .filters label {
    display: grid;
    gap: 4px;
    color: var(--secondary-ink);
    font-size: 11px;
  }
  .filters input,
  .filters select {
    min-width: 130px;
    height: 32px;
    padding: 0 8px;
    border: 1px solid var(--hairline);
    border-radius: 7px;
    color: var(--ink);
    background: white;
    font: inherit;
  }
  .filters input {
    min-width: min(230px, 62vw);
  }
  .filter-count {
    margin-inline-start: auto;
  }
  .scroll-region {
    max-height: min(65vh, 620px);
    overflow: auto;
    overscroll-behavior: contain;
    border: 1px solid var(--hairline);
    border-radius: 9px;
    background: #111827;
  }
  .step-panels {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    align-items: start;
    gap: 1px;
    background: #344154;
  }
  .step-panel {
    min-width: 0;
    min-height: 180px;
    color: #e8edf5;
    background: #111827;
  }
  .step-panel:last-child:nth-child(odd) {
    grid-column: 1 / -1;
  }
  .step-panel > header {
    position: sticky;
    inset-block-start: 0;
    z-index: 1;
    display: grid;
    gap: 4px;
    padding: 10px 12px;
    background: #1d293a;
    border-block-end: 1px solid #344154;
  }
  .step-heading {
    align-items: baseline;
    min-width: 0;
    font-size: 12px;
  }
  .step-heading b {
    flex: 0 0 auto;
    color: #a6c6ff;
  }
  .step-heading span {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .step-meta {
    flex-wrap: wrap;
    color: #a9b6c8;
  }
  .entries {
    display: grid;
    gap: 0;
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .entries li {
    min-width: 0;
    padding: 10px 12px;
    border-block-end: 1px solid #29374a;
  }
  .entries li.error-entry {
    background: #3b2028;
  }
  .entry-meta,
  .usage {
    flex-wrap: wrap;
    color: #a9b6c8;
    font-size: 10px;
  }
  .entry-meta span {
    border: 1px solid #42516a;
    border-radius: 999px;
    padding: 1px 6px;
  }
  .usage {
    margin-block-start: 6px;
    color: #b8d7c7;
  }
  .entry-truncated {
    display: inline-block;
    margin-block-start: 5px;
    color: #ffd480;
    font-size: 11px;
  }
  .entries pre {
    margin: 7px 0 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    word-break: break-word;
    color: #edf3fb;
    font: 12px/1.55 ui-monospace, SFMono-Regular, Menlo, monospace;
  }
  .empty-output {
    margin: 0;
    padding: 20px 12px;
    color: #a9b6c8;
    font-size: 12px;
  }
  .console-footer {
    justify-content: space-between;
    flex-wrap: wrap;
  }
  @media (max-width: 700px) {
    .workflow-console {
      padding: 10px;
    }
    .title {
      align-items: flex-start;
      overflow-wrap: anywhere;
    }
    .title :global(svg) {
      flex-shrink: 0;
    }
    .heading-actions {
      justify-content: space-between;
      width: 100%;
    }
    .step-panels {
      grid-template-columns: minmax(0, 1fr);
    }
    .filters label,
    .filters input,
    .filters select {
      min-width: 0;
      width: 100%;
    }
    .filters label:first-child {
      flex: 1 1 100%;
    }
    .filters label {
      flex: 1 1 calc(50% - 8px);
    }
    .filter-count {
      width: 100%;
      margin-inline-start: 0;
    }
  }
</style>
