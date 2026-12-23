package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// One socket subscribes to one existing PTY. Launch, resume and stop still
// require the workbench preview/confirm path. Never put a token in the URL.
type terminalRPC struct {
	Version string          `json:"jsonrpc"`
	ID      *int64          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func parseTerminalJSON(data []byte, into any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(into) == nil && d.Decode(new(any)) == io.EOF
}

func readTerminalRPC(ctx context.Context, c *websocket.Conn) (terminalRPC, error) {
	kind, data, err := c.Read(ctx)
	if err != nil {
		return terminalRPC{}, err
	}
	var req terminalRPC
	if kind != websocket.MessageText || !parseTerminalJSON(data, &req) || req.Version != "2.0" || req.ID == nil || *req.ID < 1 || req.Method == "" {
		return terminalRPC{}, nil
	}
	return req, nil
}

func (w *workbench) terminalSocket(out http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	if w.stopping || w.sockets >= webTerminalLimit*3 {
		w.mu.Unlock()
		out.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.sockets++
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.sockets--; w.mu.Unlock() }()
	c, err := websocket.Accept(out, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(32 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	send := func(msg M) bool {
		deadline, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		msg["jsonrpc"] = "2.0"
		return wsjson.Write(deadline, c, msg) == nil
	}
	fail := func(id *int64, code int, message string) bool {
		return send(M{"id": id, "error": M{"code": code, "message": message}})
	}
	ack := func(id *int64) bool { return send(M{"id": id, "result": M{"ok": true}}) }

	handshake, stop := context.WithTimeout(ctx, 4*time.Second)
	first, err := readTerminalRPC(handshake, c)
	stop()
	if err != nil {
		return
	}
	var token, target, cursor string
	var after int64
	var tab *webTerminal
	var readOnly bool
	var sessionRecord webCodexRecord
	var sessionInitial M
	switch first.Method {
	case "terminal.attach", "terminal.watch":
		var a struct {
			Token  string `json:"token"`
			Target string `json:"target"`
			After  int64  `json:"after"`
		}
		if !parseTerminalJSON(first.Params, &a) || a.After < 0 || !w.authorized(a.Token) || !w.canControl(a.Token) {
			fail(first.ID, -32001, "需要重新配对")
			return
		}
		token, target, after = a.Token, a.Target, a.After
		readOnly = first.Method == "terminal.watch"
		tab = w.getTerminal(target)
		if tab == nil {
			fail(first.ID, -32004, errTerminalMissing.Error())
			return
		}
	case "workflow.watch", "task.watch":
		var a struct {
			Token  string
			Target string
			After  int64
		}
		if !parseTerminalJSON(first.Params, &a) || a.After < 0 || a.After > 1<<53-1 || !w.authorized(a.Token) || !w.canControl(a.Token) {
			fail(first.ID, -32001, "需要重新配对")
			return
		}
		if first.Method == "workflow.watch" && !fleetID.MatchString(a.Target) || !isUnlocked() {
			fail(first.ID, -32004, "工作流不可用")
			return
		}
		if ack(first.ID) {
			w.workflowWatchSocket(ctx, c, a.Token, a.Target, a.After, first.Method == "task.watch", send, fail)
		}
		return
	case "session.watch":
		var a struct {
			Token  string `json:"token"`
			Target string `json:"target"`
			Cursor string `json:"cursor"`
		}
		if !parseTerminalJSON(first.Params, &a) || !w.authorized(a.Token) || !w.canControl(a.Token) {
			fail(first.ID, -32001, "需要重新配对")
			return
		}
		token, target, cursor = a.Token, a.Target, a.Cursor
		var resolveErr error
		sessionRecord, resolveErr = webCodexConsoleRecord(target, true)
		if resolveErr != nil {
			fail(first.ID, -32004, "Codex 会话不可用")
			return
		}
		sessionInitial, resolveErr = webCodexConsoleForRecord(target, sessionRecord, cursor)
		if resolveErr != nil {
			fail(first.ID, -32004, "Codex 会话记录不可用")
			return
		}
		if !w.checkPair(token, true) {
			fail(first.ID, -32001, "配对已失效，请重新连接")
			return
		}
	default:
		fail(first.ID, -32001, "需要重新配对")
		return
	}
	if !ack(first.ID) {
		return
	}
	if first.Method == "session.watch" {
		w.sessionWatchSocket(ctx, c, token, target, sessionRecord, sessionInitial, send, fail)
		return
	}

	// The pumps are intentionally bounded. A slow or disconnected browser can
	// never back up the PTY draining into the process-owned circular buffer.
	requests := make(chan terminalRPC)
	frames := make(chan webPTYFrame)
	go func() {
		defer cancel()
		for {
			req, e := readTerminalRPC(ctx, c)
			if e != nil {
				return
			}
			select {
			case requests <- req:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		defer close(frames)
		streamAfter := after
		for {
			frame, e := tab.process.read(ctx, streamAfter, 15*time.Second)
			if e != nil {
				return
			}
			if frame.Next != streamAfter || frame.Reset || frame.Done {
				select {
				case frames <- frame:
				case <-ctx.Done():
					return
				}
				streamAfter = frame.Next
				if frame.Done {
					return
				}
			}
		}
	}()
	heartbeat := time.NewTicker(2 * time.Second)
	defer heartbeat.Stop()
	for {
		var request terminalRPC
		var frame webPTYFrame
		var verify, output bool
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			verify = true
		case request = <-requests:
		case f, ok := <-frames:
			if !ok {
				return
			}
			frame, output = f, true
		}
		if !w.checkPair(token, verify) {
			fail(request.ID, -32001, "配对已失效，请重新连接")
			return
		}
		if w.getTerminal(target) != tab {
			fail(request.ID, -32004, errTerminalMissing.Error())
			return
		}
		if verify {
			continue
		}
		if output {
			if !send(M{"method": "terminal.output", "params": frame}) || frame.Done {
				return
			}
			continue
		}
		if readOnly {
			if !fail(request.ID, -32003, "此连接仅允许只读查看") {
				return
			}
			continue
		}
		if request.ID == nil {
			fail(nil, -32600, "无效的终端请求")
			return
		}
		code, e := terminalOperation(tab.process, request)
		if e != nil {
			if !fail(request.ID, code, e.Error()) {
				return
			}
		} else if !ack(request.ID) {
			return
		}
	}
}

func terminalOperation(p *webPTY, req terminalRPC) (int, error) {
	var e error
	switch req.Method {
	case "terminal.input":
		var in struct {
			Data string `json:"data"`
		}
		if !parseTerminalJSON(req.Params, &in) || len(in.Data) == 0 || len(in.Data) > 16384 {
			return -32602, errors.New("输入为空或过长")
		}
		e = p.write([]byte(in.Data))
	case "terminal.resize":
		var size struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
		}
		if !parseTerminalJSON(req.Params, &size) || size.Cols < webPTYMinCols || size.Cols > webPTYMaxCols || size.Rows < webPTYMinRows || size.Rows > webPTYMaxRows {
			return -32602, errors.New("终端尺寸无效")
		}
		e = p.resize(size.Cols, size.Rows)
	default:
		return -32601, errors.New("不支持该终端操作")
	}
	if e != nil {
		return -32002, errTerminalIO
	}
	return 0, nil
}
