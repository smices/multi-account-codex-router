package main

import (
	listpkg "container/list"
	"os"
	"sync"
)

const webCodexRolloutMetricsCacheLimit = 8192

type webCodexCachedNumber struct {
	value int64
	valid bool
}

type webCodexCachedFloat struct {
	value float64
	valid bool
}

type webCodexCachedTurn struct {
	tokens, input, cached, output, reasoning, requests webCodexCachedNumber
	elapsed                                            webCodexCachedFloat
	model, effort, speed                               string
}

// This projection deliberately excludes raw rollout lines, result text, and
// event histories. It retains only counters, durations, timestamps and
// validated telemetry labels needed by the local usage summary.
type webCodexCachedMetrics struct {
	started, finished bool
	result            string
	startedAt         webCodexCachedNumber
	updatedAt         webCodexCachedNumber
	elapsed           webCodexCachedNumber
	tokens            webCodexCachedNumber
	input             webCodexCachedNumber
	output            webCodexCachedNumber
	turn              webCodexCachedTurn
}

type webCodexRolloutCacheEntry struct {
	path    string
	info    os.FileInfo
	metrics webCodexCachedMetrics
}

type webCodexRolloutMetricsCache struct {
	mu        sync.Mutex
	entries   map[string]*listpkg.Element
	order     *listpkg.List
	parseRead uint64
}

var webCodexRolloutCache = webCodexRolloutMetricsCache{
	entries: make(map[string]*listpkg.Element),
	order:   listpkg.New(),
}

func (c *webCodexRolloutMetricsCache) get(path string, info os.FileInfo) (webCodexCachedMetrics, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element := c.entries[path]
	if element == nil {
		return webCodexCachedMetrics{}, false
	}
	entry := element.Value.(webCodexRolloutCacheEntry)
	if entry.info.Size() != info.Size() || !entry.info.ModTime().Equal(info.ModTime()) || !os.SameFile(entry.info, info) {
		c.remove(path, element)
		return webCodexCachedMetrics{}, false
	}
	c.order.MoveToFront(element)
	return entry.metrics, true
}

func (c *webCodexRolloutMetricsCache) put(path string, info os.FileInfo, metrics webCodexCachedMetrics) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if element := c.entries[path]; element != nil {
		c.remove(path, element)
	}
	element := c.order.PushFront(webCodexRolloutCacheEntry{path: path, info: info, metrics: metrics})
	c.entries[path] = element
	for c.order.Len() > webCodexRolloutMetricsCacheLimit {
		oldest := c.order.Back()
		entry := oldest.Value.(webCodexRolloutCacheEntry)
		c.remove(entry.path, oldest)
	}
}

func (c *webCodexRolloutMetricsCache) remove(path string, element *listpkg.Element) {
	delete(c.entries, path)
	c.order.Remove(element)
}

func (c *webCodexRolloutMetricsCache) noteParseRead() {
	c.mu.Lock()
	c.parseRead++
	c.mu.Unlock()
}

func (c *webCodexRolloutMetricsCache) parseReadCount() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.parseRead
}

func (c *webCodexRolloutMetricsCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*listpkg.Element)
	c.order.Init()
	c.parseRead = 0
}

func webCodexMetricsFromSummary(summary webCodexRolloutSummary) webCodexCachedMetrics {
	metrics := webCodexCachedMetrics{
		started: summary.started, finished: summary.finished,
		result: summary.result,
	}
	if !webCodexSessionOneOf(metrics.result, []string{"running", "completed", "stopped", "failed", "unknown"}) {
		metrics.result = "unknown"
	}
	progress := summary.progress
	metrics.startedAt = webCodexCachedInt(progress["started"])
	metrics.updatedAt = webCodexCachedInt(progress["updated"])
	metrics.elapsed = webCodexCachedInt(progress["elapsed"])
	metrics.tokens = webCodexCachedInt(progress["tokens"])
	metrics.input = webCodexCachedInt(progress["input"])
	metrics.output = webCodexCachedInt(progress["output"])
	turn := obj(progress["turn"])
	metrics.turn = webCodexCachedTurn{
		tokens: webCodexCachedInt(turn["tokens"]), input: webCodexCachedInt(turn["input"]),
		cached: webCodexCachedInt(turn["cached"]), output: webCodexCachedInt(turn["output"]),
		reasoning: webCodexCachedInt(turn["reasoning"]), requests: webCodexCachedInt(turn["requests"]),
		elapsed: webCodexCachedNumberFloat(turn["elapsed"]),
		model:   webCodexModelLabel(str(turn["model"])),
		effort:  webCodexTelemetryLabel(str(turn["effort"])),
		speed:   webCodexTelemetryLabel(str(turn["speed"])),
	}
	return metrics
}

func webCodexCachedInt(value any) webCodexCachedNumber {
	switch number := value.(type) {
	case int64:
		return webCodexCachedNumber{value: number, valid: true}
	case int:
		return webCodexCachedNumber{value: int64(number), valid: true}
	}
	return webCodexCachedNumber{}
}

func webCodexCachedNumberFloat(value any) webCodexCachedFloat {
	switch number := value.(type) {
	case float64:
		if number >= 0 {
			return webCodexCachedFloat{value: number, valid: true}
		}
	case int64:
		if number >= 0 {
			return webCodexCachedFloat{value: float64(number), valid: true}
		}
	}
	return webCodexCachedFloat{}
}

func (metrics webCodexCachedMetrics) summary() webCodexRolloutSummary {
	activity := map[string]string{
		"running": "任务进行中", "completed": "任务已完成",
		"stopped": "任务已停止", "failed": "任务失败", "unknown": "状态未知",
	}[metrics.result]
	progress := M{"events": []any{}, "activity": activity, "turn": M{}}
	webCodexApplyCachedNumber(progress, "started", metrics.startedAt)
	webCodexApplyCachedNumber(progress, "updated", metrics.updatedAt)
	webCodexApplyCachedNumber(progress, "elapsed", metrics.elapsed)
	webCodexApplyCachedNumber(progress, "tokens", metrics.tokens)
	webCodexApplyCachedNumber(progress, "input", metrics.input)
	webCodexApplyCachedNumber(progress, "output", metrics.output)
	turn := M{}
	webCodexApplyCachedNumber(turn, "tokens", metrics.turn.tokens)
	webCodexApplyCachedNumber(turn, "input", metrics.turn.input)
	webCodexApplyCachedNumber(turn, "cached", metrics.turn.cached)
	webCodexApplyCachedNumber(turn, "output", metrics.turn.output)
	webCodexApplyCachedNumber(turn, "reasoning", metrics.turn.reasoning)
	webCodexApplyCachedNumber(turn, "requests", metrics.turn.requests)
	if metrics.turn.elapsed.valid {
		turn["elapsed"] = metrics.turn.elapsed.value
	}
	if metrics.turn.model != "" {
		turn["model"] = metrics.turn.model
	}
	if metrics.turn.effort != "" {
		turn["effort"] = metrics.turn.effort
	}
	if metrics.turn.speed != "" {
		turn["speed"] = metrics.turn.speed
	}
	progress["turn"] = turn
	return webCodexRolloutSummary{progress: progress, started: metrics.started, finished: metrics.finished, result: metrics.result}
}

func webCodexApplyCachedNumber(target M, key string, metric webCodexCachedNumber) {
	if metric.valid {
		target[key] = metric.value
	} else {
		target[key] = nil
	}
}
