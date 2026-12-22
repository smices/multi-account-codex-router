import type { Terminal } from '@xterm/xterm';

type Output = { next: number; reset: boolean; data?: string; done: boolean; code: number };
type Reply = {
  id?: number;
  result?: { ok: boolean };
  method?: string;
  params?: Output;
  error?: { code: number; message: string };
};

export type Connection = 'connecting' | 'connected' | 'retrying' | 'offline' | 'exited' | 'invalid';

// Keep the screen and its byte cursor together. A socket belongs to one tab.
// Acknowledgements are never used to retransmit keyboard input or approvals.
export function terminalStream(
  term: Terminal,
  target: string,
  token: string,
  status: (state: Connection, detail?: string) => void,
  warn: (detail: string) => void,
  readOnly = false,
) {
  let socket: WebSocket | undefined;
  let offset = 0,
    attempts = 0,
    serial = 0,
    retryTimer = 0;
  let disposed = false,
    ended = false,
    ready = false;
  let attached = 0;
  const inputs = new Set<number>();

  function request(method: string, params: object) {
    const id = ++serial;
    socket!.send(JSON.stringify({ jsonrpc: '2.0', id, method: 'terminal.' + method, params }));
    return id;
  }
  function resize() {
    if (!readOnly && ready && socket?.readyState === WebSocket.OPEN)
      request('resize', { cols: term.cols, rows: term.rows });
  }
  function input(data: string) {
    if (readOnly || !data || !ready || socket?.readyState !== WebSocket.OPEN) return;
    if (data.length > 65536 || socket.bufferedAmount > 256 * 1024 || inputs.size > 128) {
      warn('输入过长或发送过快，本次未发送。请分段输入。');
      return;
    }
    // Bound the UTF-8 and JSON-escaped frame sizes, preserving surrogate pairs.
    for (let i = 0; i < data.length;) {
      let end = Math.min(data.length, i + 4096);
      if (end < data.length && /[\uD800-\uDBFF]/.test(data[end - 1])) end--;
      inputs.add(request('input', { data: data.slice(i, end) }));
      i = end;
    }
  }
  function connect() {
    if (disposed || ended) return;
    window.clearTimeout(retryTimer);
    ready = false;
    status(attempts ? 'retrying' : 'connecting');
    const ws = new WebSocket('ws://' + location.host + '/api/v1/terminal');
    socket = ws;
    const deadline = window.setTimeout(() => ws.close(), 6500);
    ws.onopen = () => {
      if (!disposed && socket === ws)
        attached = request(readOnly ? 'watch' : 'attach', { token, target, after: offset });
    };
    ws.onmessage = (e) => {
      if (disposed || socket !== ws || ended) return;
      const msg: Reply = JSON.parse(e.data);
      if (msg.id) inputs.delete(msg.id);
      if (msg.error) {
        if (msg.id === attached || [-32001, -32004].includes(msg.error.code)) {
          ended = true;
          ready = false;
          status('invalid', msg.error.message);
          ws.close();
        } else warn(msg.error.message);
        return;
      }
      if (msg.id === attached && msg.result?.ok) {
        window.clearTimeout(deadline);
        attempts = 0;
        ready = true;
        status('connected');
        resize();
        return;
      }
      if (!ready || msg.method !== 'terminal.output' || !msg.params) return;
      const frame = msg.params;
      const bytes = Uint8Array.from(atob(frame.data ?? ''), (char) => char.charCodeAt(0));
      if (frame.reset) {
        term.reset();
        warn('较早的屏幕内容已超出缓存。会话记录中可查看历史结果。');
      } else if (offset + bytes.length !== frame.next) {
        ws.close();
        return;
      }
      // xterm queues partial escape sequences and UTF-8 bytes across writes.
      // It owns this buffer across reconnects; never replace the DOM per update.
      term.write(bytes);
      offset = frame.next;
      if (frame.done) {
        ended = true;
        ready = false;
        status('exited', '退出码 ' + frame.code);
      }
    };
    ws.onclose = () => {
      window.clearTimeout(deadline);
      if (disposed || socket !== ws || ended) return;
      ready = false;
      if (inputs.size) warn('断线前有输入未确认。请查看屏幕后再决定是否重发。');
      inputs.clear();
      if (++attempts > 3) {
        status('offline');
        return;
      }
      status('retrying');
      retryTimer = window.setTimeout(connect, 400 * 2 ** (attempts - 1));
    };
  }
  const keys = readOnly ? undefined : term.onData(input);
  const sizes = readOnly ? undefined : term.onResize(resize);
  connect();
  return {
    input,
    reconnect() {
      attempts = 0;
      connect();
    },
    dispose() {
      disposed = true;
      ready = false;
      keys?.dispose();
      sizes?.dispose();
      window.clearTimeout(retryTimer);
      socket?.close();
    },
  };
}
