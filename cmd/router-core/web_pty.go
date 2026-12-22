package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

const (
	webPTYMinCols       = 20
	webPTYMaxCols       = 500
	webPTYMinRows       = 5
	webPTYMaxRows       = 200
	webPTYBufferSize    = 1 << 20
	webPTYReadLimit     = 64 << 10
	webPTYWriteLimit    = 64 << 10
	webPTYWriteTimeout  = time.Second
	webPTYTerminateWait = 400 * time.Millisecond
)

type webPTYFrame struct {
	Data  []byte `json:"data"`
	Next  int64  `json:"next"`
	Reset bool   `json:"reset"`
	Done  bool   `json:"done"`
	Code  int    `json:"code"`
}

// webPTY owns a started command and its master terminal. Output offsets are
// absolute, so a client can detect when its cursor has fallen behind the ring.
type webPTY struct {
	file *os.File
	cmd  *exec.Cmd

	mu      sync.Mutex
	changed chan struct{}
	ring    []byte
	base    int64
	next    int64

	readDone bool
	waitDone bool
	done     chan struct{}
	doneOnce sync.Once
	code     int

	writeMu       sync.Mutex
	terminateOnce sync.Once
}

func startWebPTY(cmd *exec.Cmd, cols, rows int) (*webPTY, error) {
	if cmd == nil {
		return nil, errors.New("web PTY command is nil")
	}
	if cols < webPTYMinCols || cols > webPTYMaxCols || rows < webPTYMinRows || rows > webPTYMaxRows {
		return nil, fmt.Errorf("web PTY size must be %d..%d columns and %d..%d rows", webPTYMinCols, webPTYMaxCols, webPTYMinRows, webPTYMaxRows)
	}
	file, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(int(file.Fd()), true); err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = file.Close()
		_ = cmd.Wait()
		return nil, fmt.Errorf("set web PTY nonblocking: %w", err)
	}
	p := &webPTY{
		file:    file,
		cmd:     cmd,
		changed: make(chan struct{}),
		ring:    make([]byte, webPTYBufferSize),
		done:    make(chan struct{}),
	}
	go p.readOutput()
	go p.waitProcess()
	return p, nil
}

func (p *webPTY) read(ctx context.Context, after int64, wait time.Duration) (webPTYFrame, error) {
	if p == nil {
		return webPTYFrame{}, errors.New("web PTY is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if wait < 0 {
		wait = 0
	}
	var timer *time.Timer
	var timeout <-chan time.Time
	if wait > 0 {
		timer = time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}

	for {
		p.mu.Lock()
		start := after
		reset := false
		if start < p.base {
			start = p.base
			reset = true
		} else if start > p.next {
			start = p.next
			reset = true
		}

		available := p.next - start
		if available > webPTYReadLimit {
			available = webPTYReadLimit
		}
		if available > 0 || wait == 0 || p.finishedLocked() {
			data := make([]byte, int(available))
			from := int(start % int64(len(p.ring)))
			first := copy(data, p.ring[from:])
			copy(data[first:], p.ring)
			frame := webPTYFrame{
				Data:  data,
				Next:  start + available,
				Reset: reset,
				Done:  p.finishedLocked() && start+available >= p.next,
				Code:  p.code,
			}
			p.mu.Unlock()
			return frame, nil
		}
		changed := p.changed
		p.mu.Unlock()

		select {
		case <-ctx.Done():
			return webPTYFrame{}, ctx.Err()
		case <-timeout:
			wait = 0
		case <-changed:
		}
	}
}

func (p *webPTY) write(data []byte) error {
	if p == nil {
		return errors.New("web PTY is nil")
	}
	if len(data) > webPTYWriteLimit {
		return fmt.Errorf("web PTY input exceeds %d bytes", webPTYWriteLimit)
	}
	if len(data) == 0 {
		return nil
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()

	p.mu.Lock()
	finished := p.finishedLocked()
	p.mu.Unlock()
	if finished {
		return os.ErrClosed
	}

	fd := int(p.file.Fd())
	deadline := time.Now().Add(webPTYWriteTimeout)
	for len(data) > 0 {
		n, err := unix.Write(fd, data)
		if err != nil {
			switch err {
			case unix.EINTR:
				continue
			case unix.EAGAIN:
				if err := webPTYWaitWritable(fd, deadline); err != nil {
					return err
				}
				continue
			default:
				return err
			}
		}
		if n == 0 {
			if err := webPTYWaitWritable(fd, deadline); err != nil {
				return err
			}
			continue
		}
		data = data[n:]
	}
	return nil
}

func webPTYWaitWritable(fd int, deadline time.Time) error {
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return os.ErrDeadlineExceeded
		}
		milliseconds := int((remaining + time.Millisecond - 1) / time.Millisecond)
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		n, err := unix.Poll(fds, milliseconds)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return os.ErrDeadlineExceeded
		}
		if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return os.ErrClosed
		}
		if fds[0].Revents&unix.POLLOUT != 0 {
			return nil
		}
	}
}

func (p *webPTY) resize(cols, rows int) error {
	if p == nil {
		return errors.New("web PTY is nil")
	}
	if cols < webPTYMinCols || cols > webPTYMaxCols || rows < webPTYMinRows || rows > webPTYMaxRows {
		return fmt.Errorf("web PTY size must be %d..%d columns and %d..%d rows", webPTYMinCols, webPTYMaxCols, webPTYMinRows, webPTYMaxRows)
	}
	p.mu.Lock()
	finished := p.finishedLocked()
	p.mu.Unlock()
	if finished {
		return os.ErrClosed
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return pty.Setsize(p.file, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
}

// Reap remaining children when the leader exits. A retained screen must
// never signal an old process group when a user closes the tab hours later.
func (p *webPTY) stopGroup() {
	p.terminateOnce.Do(func() {
		pid := p.cmd.Process.Pid
		err := syscall.Kill(-pid, syscall.SIGTERM)
		// A group can already have no signal recipients during terminal
		// hangup while orphaned children are still being reaped. Wait for
		// the group to settle even if the initial signal returned ESRCH.
		// Never escalate a group we could not signal in the first place.
		if waitWebPTYGroupExit(pid) || err != nil {
			return
		}
		if webPTYProcessGroupExists(pid) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			waitWebPTYGroupExit(pid)
		}
	})
}

func waitWebPTYGroupExit(pid int) bool {
	deadline := time.Now().Add(webPTYTerminateWait)
	absent := false
	for {
		exists := webPTYProcessGroupExists(pid)
		if !exists && absent {
			return true
		}
		if !time.Now().Before(deadline) {
			return !exists
		}
		absent = !exists
		time.Sleep(10 * time.Millisecond)
	}
}

func (p *webPTY) terminate() {
	if p != nil {
		p.stopGroup()
		<-p.done
	}
}

func webPTYProcessGroupExists(pid int) bool {
	err := syscall.Kill(-pid, 0)
	return err == nil || err == syscall.EPERM
}

func (p *webPTY) readOutput() {
	defer func() {
		p.writeMu.Lock()
		_ = p.file.Close()
		p.writeMu.Unlock()
		p.mu.Lock()
		p.readDone = true
		p.signalLocked()
		p.finishLocked()
		p.mu.Unlock()
	}()
	buf := make([]byte, 32<<10)
	fd := int(p.file.Fd())
	for {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		// A detached descendant can retain the slave beyond group shutdown.
		// Drain pending data and stop once the leader has been reaped.
		polled, err := unix.Poll(fds, 500)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		if polled == 0 {
			p.mu.Lock()
			exited := p.waitDone
			p.mu.Unlock()
			if exited {
				return
			}
			continue
		}
		n, err := unix.Read(fd, buf)
		if n > 0 {
			p.appendOutput(buf[:n])
		}
		if err != nil {
			if err == unix.EINTR || err == unix.EAGAIN || err == unix.EWOULDBLOCK {
				continue
			}
			return
		}
		if n == 0 {
			return
		}
	}
}

func (p *webPTY) appendOutput(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(data) >= len(p.ring) {
		end := p.next + int64(len(data))
		data = data[len(data)-len(p.ring):]
		base := end - int64(len(p.ring))
		start := int(base % int64(len(p.ring)))
		first := copy(p.ring[start:], data)
		copy(p.ring, data[first:])
		p.next = end
		p.base = base
		p.signalLocked()
		return
	}
	from := int(p.next % int64(len(p.ring)))
	first := copy(p.ring[from:], data)
	copy(p.ring, data[first:])
	p.next += int64(len(data))
	if p.next-p.base > int64(len(p.ring)) {
		p.base = p.next - int64(len(p.ring))
	}
	p.signalLocked()
}

func (p *webPTY) waitProcess() {
	err := p.cmd.Wait()
	p.stopGroup()
	code := 0
	if p.cmd.ProcessState != nil {
		code = p.cmd.ProcessState.ExitCode()
	} else if err != nil {
		code = -1
	}
	p.mu.Lock()
	p.code = code
	p.waitDone = true
	p.signalLocked()
	p.finishLocked()
	p.mu.Unlock()
}

func (p *webPTY) finishedLocked() bool {
	return p.readDone && p.waitDone
}

func (p *webPTY) finishLocked() {
	if p.finishedLocked() {
		p.doneOnce.Do(func() { close(p.done) })
	}
}

func (p *webPTY) signalLocked() {
	close(p.changed)
	p.changed = make(chan struct{})
}
