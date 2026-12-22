<script lang="ts">
  import { onMount } from 'svelte';
  import { CornerDownLeft, ArrowUp, ArrowDown, Keyboard, X } from '@lucide/svelte';
  import '@xterm/xterm/css/xterm.css';
  import type { Terminal } from '@xterm/xterm';
  import type { WebTerminal } from './operations';
  import { terminalStream, type Connection } from './terminal-stream';

  let {
    token,
    tab,
    reload,
    readOnly = false,
  }: { readOnly?: boolean; token: string; tab: WebTerminal; reload: () => Promise<void> } = $props();
  let host: HTMLDivElement;
  let term: Terminal | undefined;
  let stream: ReturnType<typeof terminalStream> | undefined;
  let phase = $state<Connection>('connecting');
  let note = $state(''),
    warning = $state('');
  const labels: Record<Connection, string> = {
    connecting: '连接中',
    connected: '已连接',
    retrying: '重连中',
    offline: '已断开',
    exited: '已退出',
    invalid: '连接失效',
  };
  const live = $derived(!readOnly && phase === 'connected' && !tab.exited);
  let composing = $state(false),
    draft = $state('');
  function press(text: string) {
    if (!live) return;
    stream?.input(text);
    if (matchMedia('(pointer:fine)').matches) term?.focus();
  }
  function paste() {
    if (!live || !term || !draft.trim()) return;
    term.paste(draft);
    draft = '';
    composing = false;
    term.focus();
  }

  onMount(() => {
    let cancelled = false,
      raf = 0;
    let observer: ResizeObserver | undefined;
    async function mount() {
      const [{ Terminal }, { FitAddon }] = await Promise.all([
        import('@xterm/xterm'),
        import('@xterm/addon-fit'),
      ]);
      if (cancelled) return;
      const xterm = new Terminal({
        cursorBlink: !readOnly,
        disableStdin: readOnly,
        scrollback: 6000,
        scrollOnUserInput: true,
        allowProposedApi: false,
        fontFamily: 'Menlo, Consolas, "Liberation Mono", monospace',
        fontSize: host.clientWidth < 540 ? 12 : 14,
        lineHeight: 1.23,
        theme: {
          background: '#101827',
          foreground: '#dce6f7',
          cursor: '#a9c4ff',
          selectionBackground: '#435a82',
          green: '#5bd4af',
          brightGreen: '#84e3c5',
          blue: '#8eafff',
          brightBlue: '#a6bfff',
          red: '#ff918b',
          brightRed: '#ffb4ac',
          yellow: '#f7d17d',
          cyan: '#73d6e1',
          black: '#36465d',
          brightBlack: '#93a6c3',
        },
      });
      term = xterm;
      const fit = new FitAddon();
      xterm.loadAddon(fit);
      xterm.open(host);
      function size() {
        if (!host.clientWidth || !host.clientHeight) return;
        xterm.options.fontSize = host.clientWidth < 540 ? 12 : 14;
        const next = fit.proposeDimensions();
        if (next)
          xterm.resize(Math.min(500, Math.max(20, next.cols)), Math.min(200, Math.max(5, next.rows)));
      }
      size();
      observer = new ResizeObserver(() => {
        cancelAnimationFrame(raf);
        raf = requestAnimationFrame(size);
      });
      observer.observe(host);
      stream = terminalStream(
        xterm,
        tab.id,
        token,
        (state, detail) => {
          phase = state;
          note = detail ?? '';
          if (state === 'exited' || state === 'invalid') void reload();
          if (
            !readOnly &&
            state === 'connected' &&
            matchMedia('(pointer:fine)').matches &&
            !document.querySelector('dialog[open]')
          )
            xterm.focus();
        },
        (message) => (warning = message),
        readOnly,
      );
    }
    void mount().catch(() => {
      phase = 'invalid';
      note = '终端加载失败，请刷新工作台。';
    });
    return () => {
      cancelled = true;
      cancelAnimationFrame(raf);
      observer?.disconnect();
      stream?.dispose();
      term?.dispose();
    };
  });
</script>

<div class="screen" bind:this={host}></div>
{#if warning}
  <div class="notice" role="alert">
    {warning}<button onclick={() => (warning = '')} aria-label="关闭提醒"><X size={15} /></button>
  </div>
{/if}
{#if composing && live}
  <form
    class="compose"
    onsubmit={(e) => {
      e.preventDefault();
      paste();
    }}
  >
    <textarea
      aria-label="要粘贴到 Codex 的文字"
      rows="2"
      maxlength="12000"
      autocomplete="off"
      placeholder="输入后粘贴到 CLI，再按 Enter 提交"
      bind:value={draft}></textarea>
    <button disabled={!draft.trim()}>粘贴到终端</button>
  </form>
{/if}
<div class="bottom">
  <span class={['state', { live }]} role="status">
    <i></i>{labels[phase]}{note ? ' · ' + note : ''}
  </span>
  {#if phase === 'offline'}<button onclick={() => stream?.reconnect()}>重新连接</button>{/if}
  {#if readOnly}<span>只读 · 仅接收终端输出</span>
  {:else if phase === 'connected' || phase === 'retrying' || phase === 'connecting'}
    <div class="keys" role="group" aria-label="终端快捷键">
      <button
        disabled={!live}
        aria-label="辅助输入"
        aria-pressed={composing}
        title="辅助输入"
        onclick={() => (composing = !composing)}
      >
        <Keyboard size={16} />
      </button>
      <button disabled={!live} title="打开 Codex 命令菜单" onclick={() => press('/')}>/</button>
      <button disabled={!live} onclick={() => press('\x1b')}>Esc</button>
      <button disabled={!live} onclick={() => press('\t')}>Tab</button>
      <button disabled={!live} aria-label="向上" onclick={() => press('\x1b[A')}>
        <ArrowUp size={14} />
      </button>
      <button disabled={!live} aria-label="向下" onclick={() => press('\x1b[B')}>
        <ArrowDown size={14} />
      </button>
      <button disabled={!live} title="发送 Ctrl+C" onclick={() => press('\x03')}>Ctrl+C</button>
      <button disabled={!live} onclick={() => press('\r')}><CornerDownLeft size={13} />Enter</button>
    </div>
  {/if}
</div>

<style>
  .screen {
    flex: 1 1 0;
    min-height: 0;
    min-width: 0;
    overflow: hidden;
    margin: 12px 6px 8px 14px;
  }
  .screen :global(.xterm) {
    height: 100%;
    padding: 0;
  }
  .screen :global(.xterm-viewport) {
    background-color: #101827;
    overscroll-behavior: contain;
    scrollbar-color: #4a607e #101827;
  }
  .bottom,
  .state,
  .keys,
  button,
  .notice,
  .compose {
    display: flex;
    align-items: center;
  }
  .bottom {
    border-top: 1px solid #2b384d;
    justify-content: space-between;
    gap: 8px;
    padding: 8px 14px;
    background: #162237;
    flex-wrap: wrap;
    font-size: 12px;
    color: #c3d1e9;
  }
  .state {
    gap: 7px;
  }
  i {
    width: 6px;
    height: 6px;
    border-radius: 50%;
    background: currentColor;
  }
  .live {
    color: #78dfc1;
  }
  .keys {
    gap: 6px;
    flex-wrap: wrap;
  }
  button {
    justify-content: center;
    border: 1px solid #3d506d;
    color: #dde7fa;
    background: #22324b;
    border-radius: 6px;
    gap: 5px;
    min-height: 29px;
    min-width: 32px;
    padding: 0 8px;
    font:
      500 12px Menlo,
      monospace;
  }
  button:hover:not(:disabled),
  button[aria-pressed='true'] {
    border-color: #91acff;
    background: #324d75;
  }
  .notice {
    color: #ffdb94;
    justify-content: space-between;
    font-size: 13px;
  }
  .notice,
  .compose {
    padding: 8px 14px;
    gap: 10px;
  }
  .compose textarea {
    border-radius: 6px;
    border: 1px solid #586d8e;
    flex: 1;
    min-width: 0;
    color: white;
    background: #1c2b44;
    padding: 6px;
    font-size: 16px;
    resize: none;
  }
  @media (max-width: 660px) {
    .screen {
      margin: 10px 3px 6px 7px;
    }
    .bottom {
      padding: 8px;
    }
    .keys {
      gap: 4px;
      width: 100%;
    }
    button {
      flex: auto;
      min-height: 34px;
      min-width: 27px;
      padding: 0 5px;
    }
  }
</style>
