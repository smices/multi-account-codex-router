<script lang="ts">
  import { Button } from '$lib/components/ui/button';
  import { Maximize2, Minimize2, Plus, SquareTerminal, X, Square } from '@lucide/svelte';
  import type { WebTerminal } from './operations';
  import TerminalSurface from './TerminalSurface.svelte';

  let {
    tabs,
    token,
    focusedTab,
    showTerminal,
    open,
    reload,
    canPick,
    starting,
  }: {
    tabs: WebTerminal[];
    token: string;
    focusedTab: string;
    showTerminal: (id: string) => void;
    open: (kind: string, row?: undefined, dest?: string, name?: string) => void;
    reload: () => Promise<void>;
    canPick: boolean;
    starting: boolean;
  } = $props();

  let expanded = $state(false);
  const tab = $derived(tabs.find((t) => t.id === focusedTab) ?? (starting ? undefined : tabs.at(-1)));
  function label(t: WebTerminal) {
    return t.project + ' · #' + t.account;
  }
  function end(t: WebTerminal) {
    open(t.exited ? 'web-terminal-close' : 'web-terminal-stop', undefined, t.id, label(t));
  }
</script>

{#if tab}
  <section class={['console', { expanded }]} aria-label="Codex 交互终端">
    <div class="bar">
      <div class="tabs" aria-label="终端列表" role="group">
        {#each tabs as item, index (item.id)}
          <button
            class={{ chosen: tab.id === item.id }}
            aria-pressed={tab.id === item.id}
            title={label(item) + ' · ' + new Date(item.started * 1000).toLocaleTimeString('zh-CN')}
            onclick={() => showTerminal(item.id)}
          >
            <i class={{ off: item.exited }}></i>
            <span>{index + 1}　{label(item)}</span>
          </button>
        {/each}
      </div>
      <button aria-label="添加终端" title="添加终端" onclick={() => open('web-terminal')}>
        <Plus size={17} />
      </button>
      <button
        aria-label={expanded ? '退出全屏' : '全屏'}
        title={expanded ? '退出全屏' : '全屏'}
        onclick={() => (expanded = !expanded)}
      >
        {#if expanded}<Minimize2 size={16} />{:else}<Maximize2 size={16} />{/if}
      </button>
      <button class="end" onclick={() => end(tab)}>
        {#if tab.exited}<X size={15} />关闭标签{:else}<Square size={13} />结束终端{/if}
      </button>
    </div>
    {#key tab.id}
      <TerminalSurface {token} {tab} {reload} />
    {/key}
  </section>
  {#if !expanded}
    <div class="after">
      <span>离开页面后，Codex 仍在本机运行。结束终端会停止当前进程。</span>
      {#if canPick}<Button variant="ghost" size="sm" onclick={() => open('terminal')}>
          在 Mac 终端另开
        </Button>{/if}
    </div>
  {/if}
{:else}
  <section class="welcome">
    <SquareTerminal size={36} strokeWidth={1.5} />
    {#if starting}
      <h2>正在启动 Codex CLI…</h2>
    {:else}
      <h2>在浏览器里操作 Codex CLI</h2>
      <p>
        选择项目和账号，直接输入指令、查看执行结果并处理审批。<br />要继续旧对话，请点「接管本地会话」。
      </p>
      <div>
        <Button onclick={() => open('web-terminal')}><Plus size={16} />选择项目并启动</Button>
        {#if canPick}<Button variant="outline" onclick={() => open('terminal')}>
            在 Mac 终端另开
          </Button>{/if}
      </div>
    {/if}
  </section>
{/if}

<style>
  .console,
  .welcome {
    margin-top: 20px;
    border-radius: 12px;
    overflow: hidden;
  }
  .console {
    display: flex;
    flex-direction: column;
    min-width: 0;
    background: #101827;
    color: #eaf1fc;
    height: clamp(380px, calc(100dvh - 254px), 1200px);
    box-shadow: 0 3px 10px #182f5512;
  }
  .expanded {
    position: fixed;
    inset: 0;
    height: 100dvh;
    z-index: 40;
    border-radius: 0;
    margin: 0;
  }
  .bar,
  .tabs,
  .bar button,
  .after,
  .welcome div {
    display: flex;
    align-items: center;
  }
  .bar {
    padding: 0 8px;
    background: #1d2940;
    gap: 4px;
    flex: none;
  }
  .bar button {
    flex: none;
    font-size: 13px;
    gap: 8px;
    padding: 0 10px;
    height: 44px;
    color: #c5d1e4;
    white-space: nowrap;
  }
  .bar button:hover {
    background: #2c3b57;
    color: white;
  }
  .bar button.end {
    color: #ffb7af;
  }
  .tabs {
    min-width: 0;
    overflow-x: auto;
    margin-right: auto;
    scrollbar-width: thin;
    scrollbar-color: #54637b #1d2940;
  }
  .tabs button {
    padding: 0 16px;
  }
  .tabs span {
    max-width: 32ch;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .tabs .chosen {
    color: white;
    background: #101827;
    box-shadow: inset 0 2px #91acff;
  }
  i {
    border-radius: 50%;
    width: 7px;
    height: 7px;
    background: #58d5ae;
  }
  i.off {
    background: #9dacc3;
  }
  .after {
    font-size: 13px;
    color: var(--secondary-ink);
    justify-content: space-between;
    margin-top: 10px;
    gap: 8px;
    flex-wrap: wrap;
  }
  .welcome {
    background: white;
    border: 1px solid var(--hairline);
    padding: clamp(36px, 10vh, 100px) 20px;
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
    gap: 16px;
  }
  .welcome > :global(svg) {
    color: var(--brand);
  }
  .welcome h2 {
    font-size: 20px;
  }
  .welcome p {
    color: var(--secondary-ink);
    font-size: 14px;
    line-height: 1.9;
  }
  .welcome div {
    gap: 12px;
    flex-wrap: wrap;
    justify-content: center;
    margin-top: 6px;
  }
  @media (max-width: 820px) {
    .console:not(.expanded) {
      height: max(315px, calc(100dvh - 350px));
    }
    .bar {
      padding: 0 4px;
      gap: 0;
    }
    .bar button {
      padding: 0 7px;
      font-size: 12px;
    }
    .tabs span {
      max-width: 32vw;
    }
  }
</style>
