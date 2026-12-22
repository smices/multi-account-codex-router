export type Entry = { at: number; kind: string; text: string; phase?: string };
export type Stream = { cursor: string; reset: boolean; truncated: boolean; entries: Entry[] | null };

type WatchReply = {
  id?: number;
  result?: { ok: boolean };
  error?: { code: number; message: string };
  method?: string;
  params?: Stream;
};

// A watch connection can only subscribe. Its cursor belongs to this one
// session and is discarded together with the rendered entries on unmount.
export function watchSession(
  token: string,
  target: string,
  receive: (output: Stream) => void,
  status: (text: string, problem?: string) => void,
  revoked: () => void,
) {
  let socket: WebSocket | undefined;
  let retry = 0,
    timeout = 0,
    attempts = 0;
  let cursor = '';
  let disposed = false;
  function detach() {
    window.clearTimeout(retry);
    window.clearTimeout(timeout);
    const old = socket;
    socket = undefined;
    old?.close();
  }
  function connect() {
    if (disposed) return;
    detach();
    status(attempts ? '重新连接中' : '正在连接');
    const ws = new WebSocket('ws://' + location.host + '/api/v1/terminal');
    socket = ws;
    timeout = window.setTimeout(() => ws.close(), 10000);
    ws.onopen = () => {
      if (socket !== ws) return;
      ws.send(
        JSON.stringify({
          jsonrpc: '2.0',
          id: 1,
          method: 'session.watch',
          params: { token, target, cursor },
        }),
      );
    };
    ws.onmessage = (event) => {
      if (socket !== ws) return;
      const msg: WatchReply = JSON.parse(event.data);
      if (msg.error) {
        detach();
        status('已停止跟随', msg.error.message);
        if (msg.error.code === -32001) revoked();
        return;
      }
      if (msg.id === 1 && msg.result?.ok) {
        window.clearTimeout(timeout);
        attempts = 0;
        status('已连接');
        return;
      }
      if (msg.method === 'session.output' && msg.params) {
        cursor = msg.params.cursor;
        receive(msg.params);
      }
    };
    ws.onclose = () => {
      if (socket !== ws) return;
      detach();
      if (++attempts > 3) {
        status('已断开', '无法继续接收输出。请点刷新控制台重新连接。');
        return;
      }
      status('重新连接中');
      retry = window.setTimeout(connect, 400 * 2 ** (attempts - 1));
    };
  }
  connect();
  return {
    reconnect() {
      attempts = 0;
      connect();
    },
    dispose() {
      disposed = true;
      detach();
    },
  };
}
