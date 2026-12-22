package main

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const webSessionWatchInterval = 2 * time.Second

func webCodexWatchCanonicalOpenFiles(openFiles map[string]bool) map[string]bool {
	if len(openFiles) == 0 {
		return openFiles
	}
	canonical := make(map[string]bool, len(openFiles))
	for path, opened := range openFiles {
		if opened {
			canonical[filepath.Clean(path)] = true
		}
		if !opened || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".jsonl") {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			canonical[filepath.Clean(resolved)] = true
		}
	}
	return canonical
}

func (w *workbench) sessionWatchSocket(
	ctx context.Context,
	c *websocket.Conn,
	token, target string,
	record webCodexRecord,
	initial M,
	send func(M) bool,
	fail func(*int64, int, string) bool,
) {
	if !send(M{"method": "session.output", "params": initial}) {
		return
	}
	cursor := str(initial["cursor"])
	watchCtx, stop := context.WithCancel(ctx)
	defer stop()

	requests := make(chan terminalRPC)
	go func() {
		defer stop()
		for {
			req, err := readTerminalRPC(watchCtx, c)
			if err != nil {
				return
			}
			select {
			case requests <- req:
			case <-watchCtx.Done():
				return
			}
		}
	}()

	poll := time.NewTicker(webSessionWatchInterval)
	defer poll.Stop()
	for {
		select {
		case <-watchCtx.Done():
			return
		case request := <-requests:
			if !w.checkPair(token, false) {
				fail(request.ID, -32001, "配对已失效，请重新连接")
				return
			}
			if !fail(request.ID, -32003, "此连接仅允许只读查看") {
				return
			}
		case <-poll.C:
			if !w.checkPair(token, true) {
				fail(nil, -32001, "配对已失效，请重新连接")
				return
			}
			result, err := webCodexConsoleForRecord(target, record, cursor)
			if err != nil {
				fail(nil, -32004, "Codex 会话记录不可用")
				return
			}
			nextCursor := str(result["cursor"])
			entries, _ := result["entries"].([]M)
			if nextCursor != cursor || len(entries) > 0 {
				if !w.checkPair(token, false) {
					fail(nil, -32001, "配对已失效，请重新连接")
					return
				}
				if !send(M{"method": "session.output", "params": result}) {
					return
				}
				cursor = nextCursor
			}
		}
	}
}
