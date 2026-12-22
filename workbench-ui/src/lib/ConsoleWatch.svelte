<script lang="ts">
  import { onMount } from 'svelte';
  import { Eye, Maximize2, Minimize2, RefreshCw, ChevronRight } from '@lucide/svelte';
  import { Button } from '$lib/components/ui/button';
  import type { CodexOverview, WebTerminal } from './operations';
  import TerminalSurface from './TerminalSurface.svelte';
  import SessionConsole from './SessionConsole.svelte';

  let {
    token,
    target,
    tabs,
    overview,
    fetching,
    problem,
    onselect,
    refresh,
    reload,
  }: {
    token: string;
    target: string;
    tabs: WebTerminal[];
    overview?: CodexOverview;
    fetching: boolean;
    problem: string;
    onselect: (key: string) => void;
    refresh: () => void;
    reload: () => Promise<void>;
  } = $props();

  let expanded = $state(false);
  let viewer: HTMLElement;
  onMount(() => {
    if (window.matchMedia('(max-width: 820px)').matches || viewer.getBoundingClientRect().top < 0)
      viewer.scrollIntoView({ block: 'start' });
  });
  const tab = $derived(tabs.find((t) => 'terminal/' + t.id === target));
  const session = $derived(overview?.sessions.find((s) => 'session/' + s.id === target));
  const sources = $derived([
    ...tabs
      .filter((t) => !t.exited)
      .map((t) => ({
        key: 'terminal/' + t.id,
        label: t.project + ' · #' + t.account,
        id: t.id.slice(0, 8),
        source: 'Web 终端',
        activity: t.model || '终端画面',
      })),
    ...(overview?.sessions ?? [])
      .filter((s) => ['open', 'managed'].includes(s.phase) && !s.terminal)
      .map((s) => ({
        key: 'session/' + s.id,
        label: s.project + ' · #' + s.account,
        id: s.id.slice(0, 8),
        source: '会话记录',
        activity: s.progress.activity || s.source,
      })),
  ]);
  function choose(key: string) {
    expanded = false;
    onselect(key);
  }
</script>

<svelte:window
  onkeydown={(e) => {
    if (e.key === 'Escape' && expanded) expanded = false;
  }}
/>
<section class="watch" aria-label="只读控制台" bind:this={viewer}>
  <div class="tools">
    <strong><Eye size={17} />只读查看</strong>
    {#if target}
      <select aria-label="切换只读会话" value={target} onchange={(e) => choose(e.currentTarget.value)}>
        <option value="">查看全部已打开会话</option>
        {#if !sources.some((item) => item.key === target)}
          <option value={target}>
            {session?.project ?? tab?.project ?? '所选会话'} · {fetching && !session && !tab
              ? '正在核对'
              : '已结束或不可用'}
          </option>
        {/if}
        {#each sources as item (item.key)}
          <option value={item.key}>{item.label} · {item.id} · {item.source}</option>
        {/each}
      </select>
    {:else}
      <span>已打开 {sources.length} 个</span>
    {/if}
    <Button
      variant="outline"
      size="sm"
      disabled={fetching}
      onclick={refresh}
      aria-label="刷新已打开会话"
    >
      <RefreshCw size={15} />刷新列表
    </Button>
  </div>
  {#if problem}<p class="error" role="alert">{problem}</p>{/if}
  {#if overview?.detection_unavailable}
    <p class="error">暂时无法核对外部进程，只显示可以确认的来源。请稍后刷新列表。</p>
  {/if}
  {#if !target}
    <p class="hint">选择一个正在运行的终端或会话。查看不会发送按键、审批请求或中断指令。</p>
    <div class="panel sources">
      {#each sources as source (source.key)}
        <button class="source" onclick={() => choose(source.key)}>
          <span><b>{source.label}</b><small>{source.id} · {source.activity}</small></span>
          <span class="kind">{source.source} <ChevronRight size={16} /></span>
        </button>
      {:else}
        <p class="empty">
          {fetching ? '正在核对已打开的 Codex…' : '当前没有可以只读查看的会话。打开 Codex 后刷新列表。'}
        </p>
      {/each}
    </div>
  {:else if tab}
    <section class={['observer', { expanded }]} aria-label="Web 终端只读画面">
      <div class="terminal-bar">
        <b>{tab.project} · #{tab.account}</b>
        <button
          aria-label={expanded ? '退出全屏' : '全屏只读终端'}
          onclick={() => (expanded = !expanded)}
        >
          {#if expanded}<Minimize2 size={16} />{:else}<Maximize2 size={16} />{/if}
        </button>
      </div>
      {#key tab.id}<TerminalSurface {token} {tab} {reload} readOnly />{/key}
    </section>
  {:else if session}
    <div class="panel">
      {#key session.id}
        <SessionConsole {session} watchToken={token} revoked={() => void reload()} />
      {/key}
    </div>
  {:else if fetching && !overview}
    <p>正在核对会话…</p>
  {:else}
    <div class="panel missing">
      <p>所选会话已关闭，或本机暂时无法读取。请重新选择一个已打开的会话。</p>
      <Button variant="outline" onclick={() => choose('')}>查看已打开会话</Button>
    </div>
  {/if}
</section>

<style>
  .watch {
    scroll-margin-block-start: 10px;
    margin-block-start: 18px;
    min-width: 0;
  }
  .tools,
  .tools strong,
  .source,
  .kind,
  .terminal-bar,
  .terminal-bar button {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .tools {
    flex-wrap: wrap;
    margin-block-end: 14px;
    gap: 12px;
  }
  .tools strong {
    color: var(--brand);
    font-size: 14px;
  }
  .tools span {
    color: var(--secondary-ink);
    font-size: 13px;
  }
  .tools select {
    min-width: 0;
    max-width: 100%;
    flex: 1;
    height: 34px;
    background: white;
    padding-inline: 10px;
    border: 1px solid var(--hairline);
    border-radius: 8px;
    color: var(--ink);
    font-size: 13px;
  }
  .tools :global(button) {
    margin-inline-start: auto;
  }
  .hint {
    font-size: 13px;
  }
  .source {
    justify-content: space-between;
    text-align: start;
    width: 100%;
    padding: 14px 18px;
    font-size: 14px;
  }
  .source + .source {
    border-block-start: 1px solid var(--hairline);
  }
  .source:hover {
    background: var(--focus);
  }
  .source span:first-child {
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .source small {
    display: block;
    margin-block-start: 4px;
  }
  .kind {
    font-size: 13px;
    color: var(--secondary-ink);
    flex-shrink: 0;
  }
  .missing {
    padding: 10px 18px 22px;
  }
  .observer {
    display: flex;
    flex-direction: column;
    min-width: 0;
    height: max(350px, calc(100dvh - 275px));
    background: #101827;
    color: #eaf1fc;
    overflow: hidden;
    border-radius: 12px;
  }
  .observer.expanded {
    position: fixed;
    inset: 0;
    height: 100dvh;
    z-index: 40;
    border-radius: 0;
  }
  .terminal-bar {
    justify-content: space-between;
    background: #1d2940;
    padding-inline: 14px;
    font-size: 13px;
  }
  .terminal-bar b {
    overflow-wrap: anywhere;
  }
  .terminal-bar button {
    justify-content: center;
    width: 40px;
    height: 42px;
  }
  @media (max-width: 650px) {
    .tools select {
      flex: 0 0 100%;
      order: 1;
    }
    .observer:not(.expanded) {
      height: max(330px, calc(100dvh - 416px));
    }
    .source {
      padding: 12px;
    }
  }
</style>
