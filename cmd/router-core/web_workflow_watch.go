package main

import (
	"context"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// The browser can only follow a workflow that the paired controller already
// owns. It cannot provide an SSH destination, filesystem path, or command.
func (w *workbench) workflowWatchSocket(ctx context.Context, c *websocket.Conn, token, id string, after int64, localTask bool, send func(M) bool, fail func(*int64, int, string) bool) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	requests := make(chan terminalRPC)
	go func() {
		defer stop()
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
	next := time.NewTimer(0)
	defer next.Stop()
	initial := true
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-requests:
			fail(r.ID, -32003, "此连接仅允许只读查看")
			return
		case <-next.C:
		}
		if !w.checkPair(token, true) || !w.canControl(token) {
			fail(nil, -32001, "配对已失效，请重新连接")
			return
		}
		if localTask {
			frame, err := w.localTaskPage(id, after)
			if !w.checkPair(token, true) || !w.canControl(token) {
				fail(nil, -32001, "配对已失效，请重新连接")
				return
			}
			if err != nil {
				fail(nil, -32004, "任务记录已删除或不可用")
				return
			}
			if initial || num(frame["after"]) != int(after) || frame["done"] == true {
				if !send(M{"method": "workflow.output", "params": frame}) {
					return
				}
				initial = false
				after = int64(num(frame["after"]))
			}
			if frame["done"] == true {
				return
			}
			if frame["more"] == true {
				next.Reset(0)
			} else {
				next.Reset(time.Second)
			}
			continue
		}
		current, e := (workflowStore{}).read(id)
		if e != nil {
			fail(nil, -32004, "工作流不存在或已删除")
			return
		}
		p, e := current.consolePage(after)
		if e != nil {
			fail(nil, -32003, errConsole.Error())
			return
		}
		result, e := openConsolePage(id, current.consoleSecret, p, after)
		if !w.checkPair(token, true) || !w.canControl(token) {
			fail(nil, -32001, "配对已失效，请重新连接")
			return
		}
		if e != nil {
			fail(nil, -32004, "回放校验失败，已停止读取")
			return
		}
		if ctx.Err() != nil {
			return
		}
		if existsEntry((workflowStore{}).folder(id) + "/.deleted") {
			fail(nil, -32004, "工作流已删除")
			return
		}
		if initial || len(p.Records) > 0 || p.Done || p.Lost {
			if !send(M{"method": "workflow.output", "params": result}) {
				return
			}
			after = result["after"].(int64)
			initial = false
		}
		if p.More {
			next.Reset(0)
			continue
		}
		if p.Done {
			return
		}
		delay := 450 * time.Millisecond
		if current.Spec.Executor == "fleet" {
			delay = 1500 * time.Millisecond
		}
		next.Reset(delay)
	}
}

// Tasks opened in the older project queue live in the controller vault.
// Resolve an opaque, registered project ID on each read, never a client path.
func (w *workbench) localTaskPage(id string, after int64) (M, error) {
	project, key, ok := strings.Cut(id, ":")
	if !ok || !decimalID(key) {
		return nil, errConsole
	}
	w.mu.Lock()
	root := w.projects[project]
	w.mu.Unlock()
	if root == "" {
		return nil, errConsole
	}
	data, e := vaultRead(localProjectPath(root), nil)
	if e != nil {
		return nil, errConsole
	}
	task := obj(obj(data["tasks"])[key])
	if task == nil || str(task["project"]) != root {
		return nil, errConsole
	}
	entries := []M{}
	clipped, more := false, false
	total := 0
	for _, raw := range list(task["console"]) {
		row := obj(raw)
		n := int64(num(row["seq"]))
		if n <= after {
			continue
		}
		if n != after+1 {
			clipped = true
		}
		item := consoleCleanEvent(row)
		if item == nil {
			clipped = true
			continue
		}
		total += len(str(item["text"]))
		if total > consolePageLimit || len(entries) >= 200 {
			more = true
			break
		}
		item["step"], item["at"], item["stage"], item["seq"] = 1, num(row["at"]), str(row["stage"]), n
		entries = append(entries, item)
		after = n
	}
	phase := str(task["phase"])
	return M{"after": after, "entries": entries, "truncated": clipped, "more": more, "done": !more && !activePhase(phase) && phase != "queued"}, nil
}
