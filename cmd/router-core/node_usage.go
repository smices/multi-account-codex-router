package main

import (
	"bytes"
	"sync"
)

// Drain JSONL without retaining model output. Oversized non-usage records are
// skipped whole so a large command result cannot stop a remote job.
type nodeUsageWriter struct {
	mu       sync.Mutex
	activity bool
	pending  []byte
	skip     bool
	counts   M
}

func (w *nodeUsageWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if w.counts == nil {
		w.counts = M{}
	}
	for len(p) > 0 {
		line, tail, ok := bytes.Cut(p, []byte{'\n'})
		if len(w.pending)+len(line) > 256<<10 {
			w.skip = true
		}
		if !w.skip {
			w.pending = append(w.pending, line...)
		}
		if ok {
			if !w.skip {
				w.parseLine()
			}
			w.pending = w.pending[:0]
			w.skip = false
		}
		p = tail
	}
	return n, nil
}
func (w *nodeUsageWriter) result() M {
	if len(w.pending) > 0 && !w.skip {
		w.parseLine()
		w.pending = nil
	}
	return addNodeUsage(nil, w.counts, M{})
}
func addNodeUsage(job, report, fields M) M {
	for _, k := range []string{"tokens", "input", "output"} {
		n, ok := webProgressInteger(report[k])
		if ok && n <= 1<<40 {
			fields[k] = num(job[k]) + n
		}
	}
	return fields
}

func (w *nodeUsageWriter) parseLine() {
	if w.activity {
		flowProgressApplyEvent(w.pending, w.counts)
	}
	flowProgressApplyUsage(w.pending, w.counts)
}

// The subprocess writer and the task heartbeat run in separate goroutines.
// Transfer only sanitized counters and event names, never the JSONL itself.
func (w *nodeUsageWriter) drain(dst M, final bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if final && len(w.pending) > 0 && !w.skip {
		w.parseLine()
		w.pending = nil
	}
	counts := w.counts
	if len(counts) == 0 {
		return false
	}
	w.counts = nil
	addNodeUsage(dst, counts, dst)
	for _, key := range []string{"reported", "input_known", "output_known"} {
		if counts[key] == true {
			dst[key] = true
		}
	}
	events := append(list(dst["pending_events"]), list(counts["pending_events"])...)
	dst["pending_events"] = events[max(0, len(events)-webProgressEventLimit):]
	return true
}
