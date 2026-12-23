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
	emit     consoleEmit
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
			} else {
				consoleSend(w.emit, M{"kind": "output", "text": "Oversized Codex event omitted", "truncated": true})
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

// Only forward timestamps from the local CLI process. A model response and a
// cumulative job counter are not measurements of an individual invocation.
func codexInterval(report M) (int64, int64) {
	start, a := webProgressInteger(report["codexStartedMs"])
	end, b := webProgressInteger(report["codexEndedMs"])
	if !a || !b || start <= 0 || end < start || end-start > 24*60*60*1000 {
		return 0, 0
	}
	return int64(start), int64(end)
}

func addNodeUsage(job, report, fields M) M {
	if job == nil {
		delete(fields, "codexStartedMs")
		delete(fields, "codexEndedMs")
		if start, end := codexInterval(report); start != 0 {
			fields["codexStartedMs"], fields["codexEndedMs"] = start, end
		}
	}
	for _, k := range []string{"tokens", "input", "output"} {
		n, ok := webProgressInteger(report[k])
		if ok && n <= 1<<40 {
			fields[k] = num(job[k]) + n
		}
	}
	return fields
}

func (w *nodeUsageWriter) parseLine() {
	consoleJSONLine(w.emit, w.pending)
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

// Failed attempts never carry a patch, model output or status flags. Require
// a measured invocation interval before counting usage on that error path.
func nodeFailedUsage(record M) M {
	start, end := codexInterval(record)
	if start == 0 {
		return nil
	}
	stats := M{"codexStartedMs": start, "codexEndedMs": end}
	if n, ok := webProgressInteger(record["tokens"]); ok && n > 0 && n <= 1<<40 {
		stats["tokens"] = n
	}
	return stats
}
