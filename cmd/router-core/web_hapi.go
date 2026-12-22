package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	webHAPITargetTTL   = 10 * time.Minute
	webHAPITargetLimit = 8192
	webHAPIMaxSessions = 500
	webHAPIMaxMessage  = 64 << 10
)

type webHAPITarget struct {
	kind      string
	machineID string
	machine   string
	sessionID string
	directory string
	dirName   string
	peerPath  string
	project   string
}

type webHAPITargetEntry struct {
	target  webHAPITarget
	expires time.Time
}

var webHAPITargetStore = struct {
	sync.Mutex
	items    map[string]webHAPITargetEntry
	byTarget map[webHAPITarget]string
}{items: map[string]webHAPITargetEntry{}, byTarget: map[webHAPITarget]string{}}

var webHAPIHubAPICallFactory = func() (hubCall, error) { return hubAPICallFactory() }

var webHAPICommand = runWebHAPICommand

type webHAPIMachine struct {
	id     string
	name   string
	online bool
	roots  []string
}

type webHAPIPeer struct {
	id        string
	machineID string
	path      string
	project   string
	active    bool
	busy      bool
}

type webHAPIState struct {
	machines []webHAPIMachine
	peers    []webHAPIPeer
}

func webHAPIOverview() (M, error) {
	call, err := webHAPIHubAPICallFactory()
	if err != nil {
		return nil, errors.New("HAPI 暂不可用")
	}
	state, err := readWebHAPIState(call)
	if err != nil {
		return nil, errors.New("HAPI 概览读取失败")
	}

	rows := make([]M, 0, len(state.machines))
	machineIDs := make(map[string]string, len(state.machines))
	machineNames := make(map[string]string, len(state.machines))
	for _, machine := range state.machines {
		if !machine.online {
			continue
		}
		machineOpaque := registerWebHAPITarget(webHAPITarget{kind: "machine", machineID: machine.id})
		if machineOpaque == "" {
			return nil, errors.New("HAPI 目标列表已满")
		}
		machineIDs[machine.id] = machineOpaque
		machineName := webHAPIPathLabel(machine.name, "Runner")
		machineNames[machine.id] = machineName
		roots := make([]M, 0, len(machine.roots))
		for _, root := range machine.roots {
			name := webHAPIPathLabel(root, "Workspace")
			dirOpaque := registerWebHAPITarget(webHAPITarget{
				kind:      "directory",
				machineID: machine.id,
				machine:   machineName,
				directory: root,
				dirName:   name,
			})
			if dirOpaque == "" {
				return nil, errors.New("HAPI 目标列表已满")
			}
			roots = append(roots, M{"id": dirOpaque, "name": name})
		}
		rows = append(rows, M{
			"id":     machineOpaque,
			"name":   machineName,
			"online": true,
			"dirs":   roots,
		})
	}

	peers := make([]M, 0, len(state.peers))
	for _, peer := range state.peers {
		machineOpaque := machineIDs[peer.machineID]
		if machineOpaque == "" || !peer.active {
			continue
		}
		peerOpaque := registerWebHAPITarget(webHAPITarget{
			kind:      "peer",
			machineID: peer.machineID,
			machine:   machineNames[peer.machineID],
			sessionID: peer.id,
			peerPath:  peer.path,
			project:   peer.project,
		})
		if peerOpaque == "" {
			return nil, errors.New("HAPI 目标列表已满")
		}
		peers = append(peers, M{
			"id":      peerOpaque,
			"machine": machineOpaque,
			"project": webHAPILabel(peer.project, "Project"),
			"busy":    peer.busy,
		})
	}
	return M{"machines": rows, "peers": peers}, nil
}

func webHAPIPlan(action, target, message string) (string, func() (string, error), error) {
	entry, ok := lookupWebHAPITarget(target)
	if !ok {
		return "", nil, errors.New("HAPI 目标无效或已过期")
	}
	if strings.TrimSpace(message) == "" || len(message) > webHAPIMaxMessage {
		return "", nil, errors.New("任务内容不能为空且不能超过 64 KiB")
	}

	switch action {
	case "hapi-send":
		if entry.target.kind != "peer" {
			return "", nil, errors.New("请选择一个在线 HAPI 会话")
		}
		targetInfo := entry.target
		summary := fmt.Sprintf("发送任务至 %s 上的在线会话（%s）。", targetInfo.machine, targetInfo.project)
		return summary, func() (string, error) {
			call, err := webHAPIHubAPICallFactory()
			if err != nil {
				return "", errors.New("HAPI 暂不可用")
			}
			state, err := readWebHAPIState(call)
			if err != nil || !webHAPIPeerIsActive(state, targetInfo.sessionID, targetInfo.machineID, targetInfo.peerPath) {
				return "", errors.New("所选 HAPI 会话已离线或目录已变化，未发送任务")
			}
			args := []string{"ping-peer", targetInfo.sessionID, "--message-file", "-", "--delivery-mode", "auto"}
			if err := webHAPICommand(args, message, 90*time.Second); err != nil {
				return "", errors.New("HAPI 发送失败或结果未确认；重试前请先检查目标会话")
			}
			return "任务已提交给所选 HAPI peer。", nil
		}, nil

	case "hapi-spawn":
		if entry.target.kind != "directory" {
			return "", nil, errors.New("请选择一个 HAPI 机器目录")
		}
		targetInfo := entry.target
		summary := fmt.Sprintf("在 %s 的 %s 启动 Codex；权限模式：default。", targetInfo.machine, targetInfo.dirName)
		return summary, func() (string, error) {
			call, err := webHAPIHubAPICallFactory()
			if err != nil {
				return "", errors.New("HAPI 暂不可用")
			}
			state, err := readWebHAPIState(call)
			if err != nil || !webHAPIDirectoryIsAllowed(state, targetInfo.machineID, targetInfo.directory) {
				return "", errors.New("所选机器或目录已不允许使用，未启动会话")
			}
			args := []string{
				"spawn-peer", "--dir", targetInfo.directory,
				"--machine", targetInfo.machineID,
				"--agent", "codex",
				"--permission-mode", "default",
				"--name", "Codex task",
				"--message-file", "-",
				"--wait", "60",
			}
			if err := webHAPICommand(args, message, 90*time.Second); err != nil {
				return "", errors.New("HAPI 启动失败或结果未确认；重试前请先检查 HAPI")
			}
			return "Codex 会话已在所选 HAPI 机器启动。", nil
		}, nil
	default:
		return "", nil, errors.New("不支持的 HAPI 操作")
	}
}

func readWebHAPIState(call hubCall) (webHAPIState, error) {
	state := webHAPIState{machines: []webHAPIMachine{}, peers: []webHAPIPeer{}}
	machineResponse, err := call("machines", nil)
	if err != nil {
		return state, err
	}
	rows, ok := machineResponse["machines"].([]any)
	if !ok || len(rows) > 1000 {
		return state, errors.New("HAPI 机器数据格式错误")
	}
	knownMachines := map[string]bool{}
	for _, raw := range rows {
		machine := obj(raw)
		id := strings.TrimSpace(str(machine["id"]))
		if !webHAPIValidRawID(id) || knownMachines[id] {
			continue
		}
		knownMachines[id] = true
		metadata := obj(machine["metadata"])
		name := firstWebHAPIString(machine["displayName"], metadata["displayName"], metadata["host"], machine["hostname"], machine["name"])
		online := true // HAPI 0.37.3 GET /api/machines returns online machines only.
		if value, exists := machine["online"].(bool); exists {
			online = value
		}
		roots := []string{}
		if rawRoots, exists := metadata["workspaceRoots"]; exists && rawRoots != nil {
			items, ok := rawRoots.([]any)
			if !ok {
				return state, errors.New("HAPI 机器目录数据格式错误")
			}
			seen := map[string]bool{}
			for _, rawRoot := range items {
				root, ok := rawRoot.(string)
				root = strings.TrimSpace(root)
				if !ok || !webHAPIAbsolutePath(root) || seen[root] {
					continue
				}
				seen[root] = true
				roots = append(roots, root)
			}
		}
		state.machines = append(state.machines, webHAPIMachine{id: id, name: name, online: online, roots: roots})
	}

	sessionResponse, err := call("sessions?limit=500&order=updatedAt&active=true", nil)
	if err != nil {
		return state, err
	}
	sessions, ok := sessionResponse["sessions"].([]any)
	if !ok || len(sessions) > webHAPIMaxSessions {
		return state, errors.New("HAPI peer 数据格式错误")
	}
	for _, raw := range sessions {
		session := obj(raw)
		id := strings.TrimSpace(str(session["id"]))
		metadata := obj(session["metadata"])
		machineID := strings.TrimSpace(str(metadata["machineId"]))
		projectPath := strings.TrimSpace(str(metadata["path"]))
		active, _ := session["active"].(bool)
		if !webHAPIValidRawID(id) || !webHAPIValidRawID(machineID) || !webHAPIAbsolutePath(projectPath) || !active || !knownMachines[machineID] {
			continue
		}
		state.peers = append(state.peers, webHAPIPeer{
			id:        id,
			machineID: machineID,
			path:      projectPath,
			project:   webHAPIPathLabel(projectPath, "Project"),
			active:    true,
			busy:      session["thinking"] == true || obj(session["agentState"])["steeringActive"] == true,
		})
	}
	return state, nil
}

func webHAPIPeerIsActive(state webHAPIState, sessionID, machineID, projectPath string) bool {
	online := false
	for _, machine := range state.machines {
		if machine.id == machineID && machine.online {
			online = true
			break
		}
	}
	if !online {
		return false
	}
	for _, peer := range state.peers {
		if peer.id == sessionID && peer.machineID == machineID && peer.path == projectPath && peer.active {
			return true
		}
	}
	return false
}

func webHAPIDirectoryIsAllowed(state webHAPIState, machineID, directory string) bool {
	for _, machine := range state.machines {
		if !machine.online || machine.id != machineID {
			continue
		}
		for _, root := range machine.roots {
			if root == directory {
				return true
			}
		}
	}
	return false
}

func registerWebHAPITarget(target webHAPITarget) string {
	webHAPITargetStore.Lock()
	defer webHAPITargetStore.Unlock()
	now := time.Now()
	for id, entry := range webHAPITargetStore.items {
		if !entry.expires.After(now) {
			delete(webHAPITargetStore.items, id)
			delete(webHAPITargetStore.byTarget, entry.target)
		}
	}
	if id, exists := webHAPITargetStore.byTarget[target]; exists {
		return id
	}
	if len(webHAPITargetStore.items) >= webHAPITargetLimit {
		return ""
	}
	id := "hapi_" + randomHex(18)
	webHAPITargetStore.items[id] = webHAPITargetEntry{target: target, expires: now.Add(webHAPITargetTTL)}
	webHAPITargetStore.byTarget[target] = id
	return id
}

func lookupWebHAPITarget(id string) (webHAPITargetEntry, bool) {
	webHAPITargetStore.Lock()
	defer webHAPITargetStore.Unlock()
	entry, ok := webHAPITargetStore.items[id]
	if !ok {
		return webHAPITargetEntry{}, false
	}
	if !entry.expires.After(time.Now()) {
		delete(webHAPITargetStore.items, id)
		delete(webHAPITargetStore.byTarget, entry.target)
		return webHAPITargetEntry{}, false
	}
	return entry, true
}

func webHAPIAbsolutePath(value string) bool {
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, `\\`) {
		return true
	}
	return len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':' && (value[2] == '/' || value[2] == '\\')
}

func webHAPIValidRawID(value string) bool {
	if value == "" || len(value) > 128 || strings.HasPrefix(value, "-") {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func webHAPIPathLabel(value, fallback string) string {
	value = strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/")
	if index := strings.LastIndex(value, "/"); index >= 0 {
		value = value[index+1:]
	}
	return webHAPILabel(value, fallback)
}

func webHAPILabel(value, fallback string) string {
	value = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, strings.TrimSpace(value))
	value = strings.TrimSpace(value)
	if value == "" {
		value = fallback
	}
	runes := []rune(value)
	if len(runes) > 80 {
		value = string(runes[:80])
	}
	return value
}

func firstWebHAPIString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}

func runWebHAPICommand(args []string, message string, timeout time.Duration) error {
	exe, err := exec.LookPath("hapi")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = webHAPICLIEnvironment()
	cmd.Stdin = strings.NewReader(message)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return errors.New("HAPI command failed")
	}
	return nil
}

func webHAPICLIEnvironment() []string {
	// Keep the CLI on the settings file already authenticated by hubAPICall;
	// caller environment overrides could target another hub or stamp a parent.
	blocked := map[string]bool{
		"HAPI_API_URL":          true,
		"CLI_API_TOKEN":         true,
		"HAPI_SESSION_ID":       true,
		"HAPI_SESSION_NAME":     true,
		"HAPI_AGENT_SESSION_ID": true,
	}
	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if !ok || blocked[key] {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}
