package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

const (
	consoleFrameLineLimit  = 64 << 10
	consoleFrameTotalLimit = 2 << 20
)

// consoleResponseWriter consumes optional console frames before the ordinary
// checksummed response. Once the response header starts, all remaining bytes
// are preserved verbatim for the existing checksum validation.
type consoleResponseWriter struct {
	emit        consoleEmit
	responseCap int
	pending     []byte
	response    bytes.Buffer
	eventBytes  int
	finalHeader bool
	eventCutoff bool
	err         error
}

func newConsoleResponseWriter(emit consoleEmit, responseCap int) *consoleResponseWriter {
	return &consoleResponseWriter{emit: emit, responseCap: responseCap}
}

func (w *consoleResponseWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.finalHeader {
		return w.appendResponse(p)
	}

	for offset := 0; offset < len(p); {
		rel := bytes.IndexByte(p[offset:], '\n')
		if rel < 0 {
			w.pending = append(w.pending, p[offset:]...)
			if len(w.pending) > consoleFrameLineLimit {
				return w.fail("响应头或事件帧过大")
			}
			return len(p), nil
		}
		end := offset + rel
		line := make([]byte, 0, len(w.pending)+end-offset)
		line = append(line, w.pending...)
		line = append(line, p[offset:end]...)
		w.pending = w.pending[:0]
		if len(line) > consoleFrameLineLimit {
			return w.fail("响应头或事件帧过大")
		}
		if event, ok := consoleFrameEvent(line); ok {
			if clean := consoleCleanEvent(event); clean != nil {
				nextBytes := w.eventBytes + len(line) + 1
				if nextBytes > consoleFrameTotalLimit {
					if !w.eventCutoff {
						w.eventCutoff = true
						consoleEmitSafely(w.emit, M{"kind": "output", "text": "Console output truncated", "truncated": true})
					}
				} else if !w.eventCutoff {
					w.eventBytes = nextBytes
					consoleEmitSafely(w.emit, clean)
				}
			}
			offset = end + 1
			continue
		}
		w.finalHeader = true
		if _, err := w.appendResponse(append(line, '\n')); err != nil {
			return 0, err
		}
		if _, err := w.appendResponse(p[end+1:]); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	return len(p), nil
}

func (w *consoleResponseWriter) appendResponse(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.responseCap > 0 && w.response.Len()+len(p) > w.responseCap {
		return w.fail("响应过大")
	}
	return w.response.Write(p)
}

func (w *consoleResponseWriter) fail(message string) (int, error) {
	w.err = errors.New(message)
	return 0, w.err
}

func (w *consoleResponseWriter) bytes() ([]byte, error) {
	if w.err != nil {
		return nil, w.err
	}
	if !w.finalHeader || len(w.pending) != 0 {
		return nil, errors.New("响应头无效")
	}
	return w.response.Bytes(), nil
}

// consoleFrameEvent accepts only the exact envelope written by
// nodeFrameConsoleEvent. Canonical re-encoding rejects unknown and duplicate
// fields, so ordinary response headers cannot masquerade as console frames.
func consoleFrameEvent(line []byte) (M, bool) {
	var envelope M
	if json.Unmarshal(line, &envelope) != nil || len(envelope) != 2 || str(envelope["frame"]) != "console" {
		return nil, false
	}
	event, ok := envelope["event"].(map[string]any)
	if !ok || event == nil {
		return nil, false
	}
	canonical, err := json.Marshal(envelope)
	if err != nil || !bytes.Equal(canonical, line) {
		return nil, false
	}
	return event, true
}

func nodeFrameConsoleEvent(out io.Writer, event M) error {
	frame, err := consoleEventFrame(event)
	if err != nil || frame == nil {
		return err
	}
	_, err = out.Write(frame)
	return err
}

func consoleEventFrame(event M) ([]byte, error) {
	clean := consoleCleanEvent(event)
	if clean == nil {
		return nil, nil
	}
	frame, err := json.Marshal(M{"frame": "console", "event": clean})
	if err != nil {
		return nil, err
	}
	if len(frame) > consoleFrameLineLimit {
		return nil, errors.New("事件帧过大")
	}
	return append(frame, '\n'), nil
}

func consoleEmitSafely(emit consoleEmit, event M) {
	if emit == nil {
		return
	}
	defer func() { _ = recover() }()
	emit(event)
}
