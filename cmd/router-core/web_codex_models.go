package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const webModelCacheLimit = 1 << 20

var webModelSlugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

type webModelChoice struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Speed  string `json:"speed"`
}

// Router links each account to this one shared cache. Read only the
// fixed destination, never a file named by an arbitrary account symlink.
func webModelSource(home string) string {
	if strings.TrimSpace(home) == "" {
		return ""
	}
	path := filepath.Join(home, "models_cache.json")
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	if info.Mode().IsRegular() {
		return path
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	target, e := os.Readlink(path)
	if e != nil {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(home, target)
	}
	expected := filepath.Join(sharedHome(), "models_cache.json")
	if filepath.Clean(target) != expected {
		return ""
	}
	dir, e := os.Lstat(sharedHome())
	if e != nil || !dir.IsDir() {
		return ""
	}
	return expected
}

func webModelCache(path string) M {
	if path == "" {
		return nil
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() > webModelCacheLimit {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) || after.Size() > webModelCacheLimit {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, webModelCacheLimit+1))
	if err != nil || len(data) > webModelCacheLimit {
		return nil
	}
	var cache M
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil
	}
	return cache
}

func webModelStringList(value any, allowed map[string]bool) []string {
	values, ok := value.([]any)
	if !ok || len(values) > 64 {
		return []string{}
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, raw := range values {
		item := str(raw)
		if !allowed[item] || seen[item] {
			continue
		}
		seen[item] = true
		result = append(result, item)
	}
	return result
}

func webModelEfforts(model M) []string {
	levels := list(model["supported_reasoning_levels"])
	if len(levels) > 64 {
		return []string{}
	}
	allowed := map[string]bool{
		"low": true, "medium": true, "high": true, "xhigh": true,
		"ultra": true, "persistent": true, "max": true,
	}
	seen := map[string]bool{}
	efforts := make([]string, 0, len(levels))
	for _, raw := range levels {
		level := obj(raw)
		effort := str(level["effort"])
		if !allowed[effort] || seen[effort] {
			continue
		}
		seen[effort] = true
		efforts = append(efforts, effort)
	}
	return efforts
}

func webModelSpeeds(model M) []string {
	return webModelStringList(model["additional_speed_tiers"], map[string]bool{
		"fast": true, "ultrafast": true,
	})
}

func webModelOptions(home string) []M {
	return webModelOptionsAt(webModelSource(home))
}

func webModelOptionsAt(path string) []M {
	result := []M{}
	models := list(webModelCache(path)["models"])
	if len(models) > 512 {
		return result
	}
	seen := map[string]bool{}
	for _, raw := range models {
		model := obj(raw)
		id := str(model["slug"])
		if model == nil || !webModelSlugPattern.MatchString(id) || seen[id] || model["visibility"] != "list" || model["supported_in_api"] != true {
			continue
		}
		seen[id] = true
		result = append(result, M{
			"id":      id,
			"efforts": webModelEfforts(model),
			"speeds":  webModelSpeeds(model),
		})
	}
	return result
}

func webModelArgs(home string, choice webModelChoice) ([]string, error) {
	if choice.Model != strings.TrimSpace(choice.Model) || choice.Effort != strings.TrimSpace(choice.Effort) || choice.Speed != strings.TrimSpace(choice.Speed) {
		return nil, errors.New("模型参数格式不正确")
	}
	if choice.Model == "" {
		if choice.Effort != "" || choice.Speed != "" {
			return nil, errors.New("模型推理强度和速度必须随模型选择")
		}
		return []string{}, nil
	}
	if !webModelSlugPattern.MatchString(choice.Model) {
		return nil, errors.New("所选模型不在账号支持列表中")
	}
	for _, option := range webModelOptions(home) {
		if str(option["id"]) != choice.Model {
			continue
		}
		if choice.Effort != "" && !webModelContains(option["efforts"], choice.Effort) {
			return nil, errors.New("所选推理强度不受此模型支持")
		}
		if choice.Speed != "" && !webModelContains(option["speeds"], choice.Speed) {
			return nil, errors.New("所选速度不受此模型支持")
		}
		args := []string{"--model", choice.Model}
		if choice.Effort != "" {
			args = append(args, "-c", `model_reasoning_effort="`+choice.Effort+`"`)
		}
		if choice.Speed != "" {
			args = append(args, "-c", `service_tier="`+choice.Speed+`"`)
		}
		return args, nil
	}
	return nil, errors.New("所选模型不在账号支持列表中")
}

func webModelContains(value any, want string) bool {
	items, ok := value.([]string)
	if !ok {
		return false
	}
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func webModelCatalog() map[int][]M {
	models := map[int][]M{}
	byPath := map[string][]M{}
	if _, accounts, err := readAccountConfig(); err == nil {
		for _, a := range accounts[:min(len(accounts), webCodexAccountLimit)] {
			if !a.Paused && a.ID > 0 && a.Home == accountHome(a.ID) {
				path := webModelSource(a.Home)
				if _, ok := byPath[path]; !ok {
					byPath[path] = webModelOptionsAt(path)
				}
				models[a.ID] = byPath[path]
			}
		}
	}
	return models
}

func webModelSummary(choice webModelChoice) string {
	if choice.Model == "" {
		return ""
	}
	text := "模型 " + choice.Model
	if choice.Effort != "" {
		text += " · 推理 " + choice.Effort
	}
	if choice.Speed != "" {
		text += " · 速度 " + choice.Speed
	}
	return text + "。"
}
