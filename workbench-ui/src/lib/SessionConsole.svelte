<script lang="ts">
  import { onMount, tick } from 'svelte';
  import { Button } from '$lib/components/ui/button';
  import {
    ArrowDown,
    GitCommitHorizontal,
    Maximize2,
    Minimize2,
    Plus,
    RefreshCw,
    SquareTerminal,
    Trash2,
    X,
  } from '@lucide/svelte';
  import { labels, phases, type CodexSession } from './operations';
  import { watchSession, type Stream, type Entry } from './session-watch';

  let {
    session,
    watchToken,
    revoked,
    post,
    open,
    remove,
  }: {
    session: CodexSession;
    watchToken?: string;
    revoked?: () => void;
    post?: <T>(path: string, payload: object) => Promise<T>;
    open?: (kind: string, row?: undefined, dest?: string, name?: string) => void;
    remove?: (items: CodexSession[]) => void;
  } = $props();
  let watcher: ReturnType<typeof watchSession> | undefined;
  let connection = $state('正在连接');
  const names: Record<string, string> = {
    user: '你',
    assistant: 'Codex',
    command: '命令',
    output: '输出',
    error: '错误',
    status: '进度',
    tool: '工具',
    change: '改动',
  };
  const count = (n?: number | null) => (n == null ? '未上报' : n.toLocaleString('zh-CN'));
  function date(at: number) {
    if (!at) return '';
    return new Date(at * 1000).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    });
  }
  let entries = $state<Entry[]>([]),
    following = $state(true),
    expanded = $state(false),
    truncated = $state(false);
  let problem = $state(''),
    pending = $state(false),
    commit = $state(''),
    loadingGit = $state(false),
    gitError = $state('');
  let log: HTMLDivElement;
  let cursor = $state(''),
    disposed = false;
  const turn = $derived(session.progress.turn);
  const elapsed = $derived(turn?.elapsed ?? session.progress.elapsed);
  const uncached = $derived(
    turn?.input != null && turn?.cached != null && turn.input >= turn.cached
      ? turn.input - turn.cached
      : undefined,
  );
  const latest = $derived.by(() => {
    for (let i = entries.length - 1; i >= 0; i--) {
      const line = entries[i];
      if (line.phase === 'started' || line.kind === 'user') break;
      if (line.kind === 'error' || line.phase === 'interrupted' || line.kind === 'assistant')
        return line;
    }
    return undefined;
  });
  const status = $derived(entries.at(-1)?.phase);
  const lastResult = $derived(
    latest?.kind === 'error' || latest?.phase === 'interrupted'
      ? '本轮异常'
      : latest?.phase === 'final' || latest?.phase === 'final_answer' || status === 'complete'
        ? '本轮答复'
        : '最近回复',
  );
  const target = $derived(session.project + ' · #' + session.account + ' · ' + session.id.slice(0, 8));
  function act(kind: string) {
    open?.(kind, undefined, session.id, target);
  }
  function end() {
    if (log) log.scrollTop = log.scrollHeight;
  }
  async function receive(data: Stream) {
    if (disposed) return;
    cursor = data.cursor;
    problem = '';
    const added = data.entries ?? [];
    if (data.reset || added.length) {
      const next = data.reset ? added : [...entries, ...added];
      truncated = (!data.reset && truncated) || data.truncated || next.length > 250;
      entries = next.slice(-250);
      await tick();
      if (following) end();
    }
  }
  async function update() {
    if (pending || disposed || document.hidden) return;
    if (watchToken) {
      watcher?.reconnect();
      return;
    }
    if (!post) return;
    pending = true;
    try {
      await receive(await post<Stream>('codex-console', { target: session.id, cursor }));
    } catch (err) {
      problem = err instanceof Error ? err.message : '读取会话失败，请刷新。';
    } finally {
      pending = false;
    }
  }
  async function git() {
    if (!post || watchToken) return;
    loadingGit = true;
    gitError = '';
    commit = '';
    try {
      commit = (await post<{ text: string }>('codex-git', { target: session.id })).text;
    } catch (err) {
      gitError = err instanceof Error ? err.message : '未能读取本地提交。';
    } finally {
      loadingGit = false;
    }
  }
  function toggle() {
    expanded = !expanded;
    if (following) void tick().then(end);
  }
  onMount(() => {
    if (watchToken) {
      watcher = watchSession(
        watchToken,
        session.id,
        receive,
        (text, err) => {
          connection = text;
          pending = text === '正在连接' || text === '重新连接中';
          problem = err ?? '';
        },
        () => {
          entries = [];
          revoked?.();
        },
      );
      return () => {
        disposed = true;
        watcher?.dispose();
      };
    }
    let timer: ReturnType<typeof setTimeout>;
    async function poll() {
      await update();
      if (!disposed)
        timer = setTimeout(poll, session.phase === 'managed' || session.phase === 'open' ? 1800 : 6000);
    }
    void poll();
    document.addEventListener('visibilitychange', update);
    return () => {
      disposed = true;
      clearTimeout(timer);
      document.removeEventListener('visibilitychange', update);
    };
  });
</script>

<svelte:window
  onkeydown={(e) => {
    if (expanded && e.key === 'Escape' && !document.querySelector('dialog[open]')) toggle();
  }}
/>
<div class={['console', { expanded }]}>
  <div class="heading">
    <span class="glyph"><SquareTerminal size={18} /></span>
    <div class="identity">
      <h2>{session.project} <span>· #{session.account}</span></h2>
      <small>
        {phases[session.status || session.phase]} · {session.id.slice(0, 8)} · {session.source}
      </small>
    </div>
    <Button variant="ghost" size="icon-sm" disabled={pending} aria-label="刷新控制台" onclick={update}>
      <RefreshCw size={16} />
    </Button>
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={expanded ? '退出全屏' : '全屏控制台'}
      onclick={toggle}
    >
      {#if expanded}<Minimize2 />{:else}<Maximize2 />{/if}
    </Button>
  </div>
  {#if watchToken}
    <p class="watch-status" role="status">
      <b>只读 · {connection}</b> 仅显示 Codex 写入本机的会话记录。未记录的终端菜单和审批弹窗请在原窗口查看。
    </p>
  {:else}
    <div class="buttons">
      {#if session.terminal}
        <Button size="sm" onclick={() => open?.('web-return', undefined, session.terminal)}>
          返回 Web 终端
        </Button>
      {:else if session.actions.includes('codex-resume')}
        <Button size="sm" onclick={() => act('web-resume')}>在终端接管</Button>
      {/if}
      {#each session.actions as op (op)}
        <Button
          size="sm"
          variant={op === 'codex-stop' ? 'destructive' : op === 'codex-resume' ? 'outline' : 'default'}
          onclick={() => act(op)}
        >
          {labels[op]}
        </Button>
      {/each}
      {#if session.actions.length}<Button size="sm" variant="outline" onclick={() => act('codex-new')}>
          <Plus />新会话
        </Button>{/if}
      <Button size="sm" variant="outline" disabled={loadingGit} onclick={git}>
        <GitCommitHorizontal />{loadingGit ? '读取中…' : '最近提交'}<span class="free">0 Token</span>
      </Button>
      <Button
        size="sm"
        variant="ghost"
        class="danger"
        disabled={!session.canDelete}
        title={session.deleteReason || '删除此会话'}
        onclick={() => remove?.([session])}
      >
        <Trash2 />删除
      </Button>
    </div>
    {#if session.actions.includes('codex-queue')}<p class="hint">
        可先追加指令。请在原终端退出 Codex，刷新确认空闲后再接管键盘。
      </p>
    {:else if !session.actions.length && !session.terminal && session.status === 'child-active'}
      <p class="hint">子会话仍在使用。当前只读，待子会话结束后刷新再接管。</p>
    {:else if !session.actions.length && !session.terminal && session.status === 'unknown' && session.deleteReason}
      <p class="hint">{session.deleteReason}。当前只能查看已有记录。</p>
    {:else if !session.actions.length && !session.terminal}<p class="hint">
        请检查原账号登录状态和项目目录。当前只能查看已有记录。
      </p>{/if}
    {#if gitError}<p class="hint error" role="alert">{gitError}</p>{/if}
    {#if commit}
      <section class="git-result">
        <div>
          <b>本地最新提交</b><small>读取当前 HEAD · 未联网或调用模型</small><Button
            size="icon-sm"
            variant="ghost"
            aria-label="关闭提交摘要"
            onclick={() => (commit = '')}
          >
            <X />
          </Button>
        </div>
        <pre>{commit}</pre>
      </section>
    {/if}
  {/if}
  <div class="facts">
    <div><small>本轮 Token</small><strong>{count(turn?.tokens)}</strong></div>
    <div>
      <small>本轮耗时</small><strong>
        {elapsed == null ? '未上报' : Math.round(elapsed * 10) / 10 + ' 秒'}
      </strong>
    </div>
    <div><small>模型</small><strong>{turn?.model || session.model || '未上报'}</strong></div>
    <div>
      <small>推理等级 / 速度档位</small><strong>
        {turn?.effort || '未上报'} / {turn?.speed || '未上报'}
      </strong>
    </div>
  </div>
  <details class="usage">
    <summary>
      输入 {count(turn?.input)} <span>含缓存 {count(turn?.cached)}</span> · 输出 {count(turn?.output)}
      <span class="more">用量明细</span>
    </summary>
    <div>
      未缓存输入 {count(uncached)} · 输出中推理 {count(turn?.reasoning)} · 模型请求 {count(
        turn?.requests,
      )} 次
    </div>
    <div>
      会话历史累计 {count(session.progress.tokens)} Token，包含本轮。缓存与推理已计入，不能重复相加。
    </div>
    {#if elapsed && turn?.output != null}<div>
        本轮平均输出 {(turn.output / elapsed).toFixed(1)} Token/秒，耗时含工具执行和等待。
      </div>{/if}
    {#if turn?.tokens == null}<div>记录中没有可靠的本轮用量，无法从会话累计推算。</div>{/if}
  </details>
  {#if problem}<p role="alert" class="hint error">{problem}</p>{/if}
  {#if latest}
    <section class={['result', { failed: lastResult === '本轮异常' }]}>
      <div><b>{lastResult}</b><small>{date(latest.at)}</small></div>
      <p>{latest.text}</p>
    </section>
  {:else if !problem}<p class="hint">
      {!cursor && pending
        ? '正在读取会话…'
        : status === 'complete'
          ? '本轮结束，记录里没有最终答复。'
          : '本轮尚未记录答复，请查看下方执行过程。'}
    </p>{/if}
  <div class="terminal">
    <div class="bar">
      <b>执行记录</b>
      {#if truncated}<span>最近片段</span>{/if}
      <label>
        <input
          type="checkbox"
          bind:checked={following}
          onchange={(e) => {
            if (e.currentTarget.checked) end();
          }}
        />跟随
      </label>
      <button
        type="button"
        onclick={() => {
          following = true;
          end();
        }}
      >
        <ArrowDown size={14} />最新
      </button>
    </div>
    <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard users must be able to scroll the log.) -->
    <div
      class="log"
      bind:this={log}
      role="log"
      aria-live="off"
      tabindex="0"
      aria-label="按时间排列的本机会话记录"
      onscroll={() => {
        if (log.scrollHeight - log.clientHeight - log.scrollTop > 60) following = false;
      }}
    >
      {#each entries as line, i (i)}
        <div class="entry" data-kind={line.kind}>
          <div class="mark"><time>{date(line.at)}</time><b>{names[line.kind] || '活动'}</b></div>
          <pre>{line.text}</pre>
        </div>
      {:else}
        <p>{pending ? '正在读取…' : '暂时没有可显示的记录。'}</p>
      {/each}
    </div>
  </div>
  <div class="notice">
    仅显示本地已记录的内容。长输出会截断，敏感信息可能无法全部识别，分享前请核对。
  </div>
</div>

<style>
  .watch-status {
    margin: 2px 18px 12px;
    font-size: 13px;
    line-height: 1.6;
  }
  .watch-status b {
    color: var(--brand);
    margin-inline-end: 6px;
  }
  .console {
    min-width: 0;
    container-type: inline-size;
    color: var(--ink);
    background: white;
  }
  .console.expanded {
    position: fixed;
    inset: 0;
    overflow: auto;
    z-index: 50;
    display: flex;
    flex-direction: column;
    padding-inline: clamp(0px, calc((100vw - 1400px) / 2), 8vw);
  }
  .heading,
  .buttons,
  .bar,
  .bar label,
  .bar button,
  .result > div,
  .git-result > div {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .heading {
    padding: 16px 18px 10px;
  }
  .glyph {
    border-radius: 8px;
    display: grid;
    place-items: center;
    background: var(--focus);
    color: var(--brand);
    width: 36px;
    height: 36px;
    flex-shrink: 0;
  }
  .identity {
    min-width: 0;
    flex: 1;
    overflow-wrap: anywhere;
  }
  h2 {
    margin: 0;
    font-size: 16px;
    line-height: 1.4;
  }
  h2 span,
  small,
  .hint,
  .usage,
  .notice {
    color: var(--secondary-ink);
  }
  .buttons {
    padding: 2px 18px 14px;
    flex-wrap: wrap;
    gap: 6px;
  }
  .buttons :global(.danger) {
    color: #b53e3e;
    margin-left: auto;
  }
  .free {
    color: var(--ok);
    font-size: 11px;
  }
  .facts {
    background: #f6f8fc;
    border-block: 1px solid var(--hairline);
    display: grid;
    grid-template-columns: 1fr 1fr 1.5fr 1.4fr;
    gap: 12px;
    padding: 12px 18px;
  }
  .facts strong {
    display: block;
    overflow-wrap: anywhere;
    font-size: 14px;
    font-variant-numeric: tabular-nums;
  }
  .facts div:first-child strong {
    color: #284ac2;
  }
  .usage,
  .hint,
  .notice {
    font-size: 12px;
    line-height: 1.7;
    padding: 9px 18px;
  }
  .usage summary {
    cursor: pointer;
    color: #253b59;
  }
  .usage span {
    color: var(--secondary-ink);
  }
  .usage .more {
    color: var(--brand);
    margin-left: 6px;
  }
  .hint.error {
    color: #b02b2b;
  }
  .result,
  .git-result {
    margin: 0 18px 12px;
    border-left: 3px solid #148769;
    padding: 10px 13px;
    background: #f0f9f6;
    border-radius: 0 7px 7px 0;
  }
  .result.failed {
    background: #fff4f2;
    border-color: #ce4545;
  }
  .result.failed b {
    color: #a73431;
  }
  .result > div,
  .git-result > div {
    font-size: 13px;
    color: #0b6955;
  }
  .result p,
  .git-result pre {
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    margin-top: 5px;
    max-height: 185px;
    overflow: auto;
    font-size: 14px;
    line-height: 1.7;
  }
  .git-result pre {
    font-size: 12px;
  }
  .git-result :global(button) {
    margin-left: auto;
  }
  .terminal {
    border-radius: 9px;
    background: #131e32;
    color: #e5edf7;
    margin: 0 18px;
    min-height: 215px;
    overflow: hidden;
    display: flex;
    flex-direction: column;
  }
  .expanded .terminal {
    flex: 1;
    min-height: 260px;
  }
  .bar {
    padding: 9px 14px;
    font-size: 12px;
    background: #202e47;
    color: #e1ebff;
  }
  .bar label {
    margin-left: auto;
    gap: 6px;
  }
  .bar button {
    cursor: pointer;
    color: #b4dcff;
    gap: 3px;
  }
  .log {
    height: clamp(270px, 43vh, 610px);
    overflow: auto;
    padding: 4px 15px 14px;
    scrollbar-color: #50607a #131e32;
    overscroll-behavior: contain;
  }
  .expanded .log {
    height: auto;
    flex: 1;
  }
  .entry {
    padding: 9px 0;
    line-height: 1.65;
    font-size: 13px;
  }
  .entry + .entry {
    border-top: 1px solid #293851;
  }
  .mark {
    display: flex;
    align-items: center;
    gap: 10px;
    font-size: 11px;
    color: #a4b8d4;
    font-variant-numeric: tabular-nums;
    margin-bottom: 3px;
  }
  .mark b {
    color: #93bbff;
  }
  [data-kind='user'] b {
    color: #e0b7ff;
  }
  [data-kind='assistant'] b,
  [data-kind='command'] b {
    color: #71ddc0;
  }
  [data-kind='error'] b,
  [data-kind='error'] pre {
    color: #ffb0a8;
  }
  .entry pre {
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    font-family: inherit;
  }
  [data-kind='command'] pre,
  [data-kind='output'] pre {
    font:
      12px/1.65 ui-monospace,
      SFMono-Regular,
      Menlo,
      monospace;
    color: #c9d7e9;
  }
  [data-kind='command'] pre {
    color: #a0efd0;
  }
  [data-kind='status'] {
    display: flex;
    gap: 8px;
    align-items: center;
    color: #b7cae6;
    font-size: 12px;
    padding: 7px 0;
  }
  [data-kind='status'] .mark {
    margin-bottom: 0;
  }
  @container (max-width:570px) {
    .facts {
      grid-template-columns: 1fr 1fr;
      padding: 10px 12px;
      gap: 6px;
    }
    .buttons,
    .heading,
    .hint,
    .usage,
    .notice {
      padding-inline: 12px;
    }
    .buttons :global(.danger) {
      margin-left: 0;
    }
    .terminal,
    .result,
    .git-result {
      margin-inline: 10px;
    }
    .bar {
      gap: 7px;
    }
  }
</style>
