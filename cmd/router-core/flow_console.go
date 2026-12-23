package main

import (
	"sync"
	"time"
)

const flowConsoleEventLimit = 500

type flowConsoleCollector struct {
	mu      sync.Mutex
	stage   string
	nextID  int
	pending []M
	dropped bool
}

func flowConsoleOpen(file, key string) *flowConsoleCollector {
	if key == "" || !protected() || !isUnlocked() {
		return nil
	}
	data, err := vaultRead(file, nil)
	if err != nil || obj(obj(data["tasks"])[key]) == nil {
		return nil
	}
	return &flowConsoleCollector{stage: "develop"}
}

func (c *flowConsoleCollector) setStage(stage string) {
	if c == nil || stage != "develop" && stage != "review" {
		return
	}
	c.mu.Lock()
	c.stage = stage
	c.mu.Unlock()
}

func (c *flowConsoleCollector) emit(raw M) {
	if c == nil {
		return
	}
	event := consoleCleanEvent(raw)
	if event == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stage := c.stage
	if stage == "review" && event["kind"] == "assistant" {
		// Codex can echo the private structured review in its JSONL stream.
		return
	}
	if stage != "review" {
		stage = "develop"
	}
	stored := M{
		"_consoleID": c.nextID + 1,
		"at":         time.Now().Unix(),
		"step":       1,
		"stage":      stage,
		"kind":       event["kind"],
		"text":       event["text"],
	}
	c.nextID++
	for _, key := range []string{"truncated", "tokens", "input", "output", "model", "effort", "speed"} {
		if value, exists := event[key]; exists {
			stored[key] = value
		}
	}
	if len(c.pending) >= flowConsoleEventLimit {
		c.pending = c.pending[1:]
		c.dropped = true
	}
	c.pending = append(c.pending, stored)
}

func (c *flowConsoleCollector) snapshot() ([]M, int) {
	if c == nil {
		return nil, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) == 0 {
		return nil, 0
	}
	events := make([]M, 0, len(c.pending)+1)
	if c.dropped {
		events = append(events, M{"at": time.Now().Unix(), "step": 1, "stage": c.stage, "kind": "status", "text": "此前控制台事件已省略", "truncated": true})
	}
	start := 0
	if c.dropped && len(c.pending) >= flowConsoleEventLimit {
		start = len(c.pending) - (flowConsoleEventLimit - 1)
	}
	for _, event := range c.pending[start:] {
		copyEvent := M{}
		for key, value := range event {
			copyEvent[key] = value
		}
		events = append(events, copyEvent)
	}
	return events, num(c.pending[len(c.pending)-1]["_consoleID"])
}

func (c *flowConsoleCollector) acknowledge(throughID int) {
	if c == nil || throughID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	remaining := c.pending[:0]
	for _, event := range c.pending {
		if num(event["_consoleID"]) > throughID {
			remaining = append(remaining, event)
		}
	}
	c.pending = remaining
	if len(c.pending) == 0 {
		c.dropped = false
	}
}

func flowConsoleFlush(file, key string, collector *flowConsoleCollector) {
	if collector == nil {
		return
	}
	events, throughID := collector.snapshot()
	if throughID == 0 {
		return
	}
	err := withConfigLock(func() error {
		if !protected() || !isUnlocked() {
			return errLocked
		}
		data, err := vaultRead(file, nil)
		if err != nil {
			return err
		}
		task := obj(obj(data["tasks"])[key])
		if task == nil {
			return nil
		}
		current := list(task["console"])
		last := 0
		if len(current) > 0 {
			last = max(last, num(obj(current[len(current)-1])["seq"]))
		}
		for _, event := range events {
			last++
			event["seq"] = last
			delete(event, "_consoleID")
			current = append(current, event)
		}
		if len(current) > flowConsoleEventLimit {
			current = current[len(current)-flowConsoleEventLimit:]
		}
		task["console"] = current
		return vaultWrite(file, data)
	})
	if err == nil {
		collector.acknowledge(throughID)
	}
}
