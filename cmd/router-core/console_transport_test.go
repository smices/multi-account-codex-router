package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func consoleTestFrame(t *testing.T, event M) []byte {
	t.Helper()
	frame, err := json.Marshal(M{"frame": "console", "event": event})
	if err != nil {
		t.Fatal(err)
	}
	return append(frame, '\n')
}

func consoleTestResponse(t *testing.T, info M, body []byte) []byte {
	t.Helper()
	info = mapsCloneForTest(info)
	info["size"], info["sum"] = len(body), clusterChecksum(body)
	header, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	return append(append(header, '\n'), body...)
}

func mapsCloneForTest(m M) M {
	clone := M{}
	for key, value := range m {
		clone[key] = value
	}
	return clone
}

func TestConsoleResponseWriterHandlesChunkSplits(t *testing.T) {
	var events []M
	writer := newConsoleResponseWriter(func(event M) { events = append(events, event) }, nodePacketLimit+32768)
	stream := append(consoleTestFrame(t, M{"kind": "status", "text": "Preparing workspace", "spoof": "ignored"}), consoleTestResponse(t, M{"ok": true}, []byte("payload"))...)
	for i := range stream {
		if n, err := writer.Write(stream[i : i+1]); n != 1 || err != nil {
			t.Fatalf("split write %d: n=%d err=%v", i, n, err)
		}
	}
	response, err := writer.bytes()
	if err != nil || len(events) != 1 || events[0]["kind"] != "status" || events[0]["spoof"] != nil {
		t.Fatalf("events=%v err=%v", events, err)
	}
	line, body, ok := bytes.Cut(response, []byte{'\n'})
	var header M
	if !ok || json.Unmarshal(line, &header) != nil || string(body) != "payload" || header["ok"] != true {
		t.Fatalf("bad final response: header=%v body=%q", header, body)
	}
}

func TestClusterTransportStreamsConsoleBeforeProcessFinishes(t *testing.T) {
	eventLine, err := json.Marshal(M{"frame": "console", "event": M{"kind": "status", "text": "Preparing workspace"}})
	if err != nil {
		t.Fatal(err)
	}
	response := consoleTestResponse(t, M{"ok": true}, nil)
	script := "#!/bin/sh\nprintf '%s\\n' '" + string(eventLine) + "'\nsleep 0.4\nprintf '%s' '" + string(response) + "'\n"
	path := filepath.Join(t.TempDir(), "stream-console.sh")
	if err = os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	events := make(chan M, 1)
	done := make(chan error, 1)
	go func() {
		info, body, callErr := clusterTransport([]string{path}, "fake", "develop", M{"_console": consoleEmit(func(event M) { events <- event })}, nil)
		if callErr == nil && (info["ok"] != true || len(body) != 0) {
			callErr = fmt.Errorf("bad response info=%v body=%q", info, body)
		}
		done <- callErr
	}()
	select {
	case event := <-events:
		if event["kind"] != "status" || event["text"] != "Preparing workspace" {
			t.Fatalf("unexpected event: %v", event)
		}
	case err = <-done:
		t.Fatalf("transport ended before console event: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("console event was not streamed")
	}
	select {
	case err = <-done:
		t.Fatalf("transport finished before the remote command: %v", err)
	default:
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("transport did not finish after the remote command")
	}
}

func TestClusterTransportIgnoresSpoofedAndOversizedConsoleFrames(t *testing.T) {
	spoof := M{"frame": "console", "event": M{"kind": "status", "text": "spoof"}}
	final := consoleTestResponse(t, M{"ok": true, "frame": spoof["frame"], "event": spoof["event"]}, nil)
	path := filepath.Join(t.TempDir(), "spoof-console.sh")
	if err := os.WriteFile(path, append([]byte("#!/bin/sh\nprintf '%s' '"), append(final, []byte("'\n")...)...), 0700); err != nil {
		t.Fatal(err)
	}
	var emitted int
	info, _, err := clusterTransport([]string{path}, "fake", "develop", M{"_console": consoleEmit(func(M) { emitted++ })}, nil)
	if err != nil || emitted != 0 || info["frame"] != nil || info["event"] != nil {
		t.Fatalf("spoofed final fields escaped: info=%v emitted=%d err=%v", info, emitted, err)
	}

	writer := newConsoleResponseWriter(func(M) {}, nodePacketLimit+32768)
	if _, err = writer.Write(bytes.Repeat([]byte{'x'}, consoleFrameLineLimit+1)); err == nil || !strings.Contains(err.Error(), "过大") {
		t.Fatalf("oversized/binary pre-header data accepted: %v", err)
	}
	binary := filepath.Join(t.TempDir(), "binary-console.sh")
	if err = os.WriteFile(binary, []byte("#!/bin/sh\nprintf '\\377\\000\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err = clusterTransport([]string{binary}, "fake", "develop", M{"_console": consoleEmit(func(M) {})}, nil); err == nil || !strings.Contains(err.Error(), "响应头无效") {
		t.Fatalf("binary response header accepted: %v", err)
	}
	if !nodeReadOnlyOperation("fleet-workflow-console") {
		t.Fatal("workflow console RPC must use the read-only controller route")
	}
	if _, _, err = nodeHandle(M{"op": "fleet-workflow-console"}, nil, true); err == nil || !strings.Contains(err.Error(), "连接仅限任务执行") {
		t.Fatalf("peer accepted workflow console RPC: %v", err)
	}
}

func TestFleetReceiptReplayIgnoresConsoleCallback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	id := randomHex(8)
	req := M{"op": "develop", "job": id, "base": strings.Repeat("a", 40), "console_stream": true}
	var emitted int
	req["_console"] = consoleEmit(func(M) { emitted++ })
	body := []byte("already recorded")
	canonical := mapsCloneForTest(req)
	delete(canonical, "_console")
	delete(canonical, "console_stream")
	encoded, err := json.Marshal(canonical)
	if err != nil {
		t.Fatal(err)
	}
	dir := fleetDir("receipts", id+"-develop")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = atomicWrite(filepath.Join(dir, "body"), body, 0600); err != nil {
		t.Fatal(err)
	}
	if err = writeMap(filepath.Join(dir, "result.json"), M{"request": digest(string(encoded)), "info": M{"ok": true}, "digest": digest(string(body))}); err != nil {
		t.Fatal(err)
	}
	info, got, err := fleetRecorded(req, nil)
	if err != nil || info["ok"] != true || string(got) != string(body) || emitted != 0 {
		t.Fatalf("receipt replay changed with console callback: info=%v body=%q emitted=%d err=%v", info, got, emitted, err)
	}
}
