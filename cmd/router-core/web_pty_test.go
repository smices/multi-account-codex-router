package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func webPTYCommand(mode string) *exec.Cmd {
	switch mode {
	case "delayed":
		return exec.Command("sh", "-c", "sleep 0.04; printf pty-ready; exit 7")
	case "large":
		return exec.Command("sh", "-c", "head -c 1114112 /dev/zero")
	case "cat":
		return exec.Command("sh", "-c", "stty -echo; exec cat")
	case "sink":
		return exec.Command("sh", "-c", "stty -icanon -echo; printf sink-ready; exec sleep 30")
	case "group":
		return exec.Command("sh", "-c", `trap '' TERM; (trap - TERM; exec sleep 30) & child=$!; printf 'group-ready %s\n' "$child"; wait "$child"; while :; do sleep 30; done`)
	case "orphan":
		return exec.Command("sh", "-c", `(trap '' TERM; exec sleep 30) </dev/null >/dev/null 2>&1 & child=$!; printf 'orphan-ready %s\n' "$child"; exit 0`)
	default:
		panic("unknown synthetic PTY command mode: " + mode)
	}
}

func webPTYWaitDone(t *testing.T, p *webPTY) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("web PTY did not finish draining and waiting for its process")
	}
}

func TestWebPTYSizeValidationAndLongPoll(t *testing.T) {
	for _, size := range [][2]int{{19, 5}, {501, 5}, {20, 4}, {20, 201}} {
		cmd := webPTYCommand("delayed")
		if _, err := startWebPTY(cmd, size[0], size[1]); err == nil {
			t.Fatalf("start accepted invalid size %dx%d", size[0], size[1])
		}
		if cmd.Process != nil {
			t.Fatalf("invalid size started a process: %dx%d", size[0], size[1])
		}
	}

	p, err := startWebPTY(webPTYCommand("delayed"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.resize(120, 40); err != nil {
		t.Fatal(err)
	}
	if err := p.resize(19, 24); err == nil {
		t.Fatal("resize accepted invalid columns")
	}
	frame, err := p.read(context.Background(), 0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(frame.Data) != "pty-ready" || frame.Next != int64(len("pty-ready")) {
		t.Fatalf("long poll returned %#v", frame)
	}
	last := frame
	if !frame.Done {
		last, err = p.read(context.Background(), frame.Next, time.Second)
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(last.Data) != 0 || !last.Done || last.Code != 7 {
		t.Fatalf("finished process frame = %#v", last)
	}
	webPTYWaitDone(t, p)
}

func TestWebPTYBufferResetAndReadLimit(t *testing.T) {
	const outputSize = (1 << 20) + (64 << 10)
	p, err := startWebPTY(webPTYCommand("large"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	webPTYWaitDone(t, p)

	after := int64(0)
	var total int
	first := true
	for {
		frame, err := p.read(context.Background(), after, 0)
		if err != nil {
			t.Fatal(err)
		}
		if first && !frame.Reset {
			t.Fatal("expired cursor was not marked as reset")
		}
		first = false
		if len(frame.Data) > webPTYReadLimit {
			t.Fatalf("read returned %d bytes, limit is %d", len(frame.Data), webPTYReadLimit)
		}
		for _, b := range frame.Data {
			if b != 0 {
				t.Fatal("buffer changed synthetic output")
			}
		}
		total += len(frame.Data)
		after = frame.Next
		if frame.Done {
			break
		}
		if len(frame.Data) == 0 {
			t.Fatalf("empty non-final frame: %#v", frame)
		}
	}
	if total != 1<<20 || after != outputSize {
		t.Fatalf("retained output total=%d next=%d; want %d retained bytes and cursor %d", total, after, 1<<20, outputSize)
	}
}

func TestWebPTYWriteCancellationAndGroupTermination(t *testing.T) {
	p, err := startWebPTY(webPTYCommand("cat"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.write([]byte(strings.Repeat("x", webPTYWriteLimit+1))); err == nil {
		t.Fatal("write accepted oversized input")
	}
	if err := p.write([]byte("webpty-input\n")); err != nil {
		t.Fatal(err)
	}
	frame, err := p.read(context.Background(), 0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(frame.Data), "webpty-input") {
		t.Fatalf("PTY did not deliver child input, frame=%#v", frame)
	}
	p.terminate()
	webPTYWaitDone(t, p)

	sink, err := startWebPTY(webPTYCommand("sink"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := sink.read(context.Background(), 0, time.Second)
	if err != nil || string(ready.Data) != "sink-ready" {
		t.Fatalf("sink did not initialize PTY input mode: frame=%#v err=%v", ready, err)
	}
	writeStarted := time.Now()
	err = sink.write(make([]byte, webPTYWriteLimit))
	if elapsed := time.Since(writeStarted); elapsed > 2*time.Second {
		t.Fatalf("write to a hung child took %v", elapsed)
	}
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("bounded write error = %v", err)
	}
	sink.terminate()
	webPTYWaitDone(t, sink)

	group, err := startWebPTY(webPTYCommand("group"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = group.read(context.Background(), 0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(ready.Data))
	if len(fields) != 2 || fields[0] != "group-ready" {
		t.Fatalf("group helper did not report its child PID: %q", ready.Data)
	}
	childPID, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("invalid child PID %q: %v", fields[1], err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := group.read(ctx, ready.Next, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read error = %v", err)
	}
	started := time.Now()
	group.terminate()
	group.terminate()
	webPTYWaitDone(t, group)
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("terminate took %v; process group did not stop promptly", elapsed)
	}
	if err := syscall.Kill(childPID, 0); err == nil {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("PTY child process %d survived process-group termination", childPID)
	} else if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("checking child process %d: %v", childPID, err)
	}

	checkWebPTYOrphanExit(t)
}

func TestWebPTYRepeatedParentExit(t *testing.T) {
	for i := 0; i < 12; i++ {
		checkWebPTYOrphanExit(t)
	}
}

func checkWebPTYOrphanExit(t *testing.T) {
	t.Helper()
	orphan, err := startWebPTY(webPTYCommand("orphan"), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := orphan.read(context.Background(), 0, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(ready.Data))
	if len(fields) != 2 || fields[0] != "orphan-ready" {
		t.Fatalf("orphan helper did not report its child PID: %q", ready.Data)
	}
	orphanPID, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("invalid orphan PID %q: %v", fields[1], err)
	}
	webPTYWaitDone(t, orphan)
	orphan.terminate()
	if err := syscall.Kill(orphanPID, 0); err == nil {
		_ = syscall.Kill(orphanPID, syscall.SIGKILL)
		t.Fatalf("PTY child process %d survived termination after its parent exited", orphanPID)
	} else if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("checking orphan process %d: %v", orphanPID, err)
	}
}
