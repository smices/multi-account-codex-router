package main

import (
	"errors"
	"net/url"
	"sort"
	"strings"
	"unicode"
)

func webDirectoryEntries(call hubCall, machine, dir string) (map[string]bool, error) {
	reply, err := call("machines/"+url.PathEscape(machine)+"/list-directory", M{"path": dir, "includeHidden": false})
	if err != nil || reply["success"] != true {
		return nil, errors.New("Runner 无法访问此目录，请核对授权")
	}
	entries := map[string]bool{}
	for _, v := range list(reply["entries"]) {
		item := obj(v)
		name := str(item["name"])
		if item["type"] != "directory" || name == "" || strings.HasPrefix(name, ".") || strings.TrimSpace(name) != name || len(name) > 255 ||
			strings.ContainsAny(name, "/\\:") || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			continue
		}
		entries[name] = item["isGitRepo"] == true
	}
	return entries, nil
}

// The client can only follow opaque children of an advertised root. Recheck
// every component with the runner before spawn, including after a preview.
func webDirectoryValid(state webHAPIState, call hubCall, t webHAPITarget) bool {
	if t.root == "" {
		return webHAPIDirectoryIsAllowed(state, t.machineID, t.directory)
	}
	if !webHAPIDirectoryIsAllowed(state, t.machineID, t.root) {
		return false
	}
	dir := strings.TrimRight(t.root, "/")
	relative, ok := strings.CutPrefix(t.directory, dir+"/")
	parts := strings.Split(relative, "/")
	if !ok || len(parts) > 10 {
		return false
	}
	for _, name := range parts {
		entries, err := webDirectoryEntries(call, t.machineID, dir+"/")
		if _, ok := entries[name]; err != nil || !ok {
			return false
		}
		dir += "/" + name
	}
	return dir == t.directory
}
func webDirectories(target string) (M, error) {
	entry, ok := lookupWebHAPITarget(target)
	if !ok || entry.target.kind != "directory" {
		return nil, errors.New("目录已失效，请刷新连接")
	}
	t := entry.target
	call, err := webHAPIHubAPICallFactory()
	if err != nil {
		return nil, errors.New("HAPI 暂不可用")
	}
	state, err := readWebHAPIState(call)
	if err != nil || !webDirectoryValid(state, call, t) {
		return nil, errors.New("机器离线或目录授权已变化")
	}
	if t.root == "" {
		t.root = t.directory
	}
	if strings.Count(strings.TrimPrefix(t.directory, strings.TrimRight(t.root, "/")), "/") >= 10 {
		return nil, errors.New("已到可浏览的目录深度")
	}
	entries, err := webDirectoryEntries(call, t.machineID, t.directory)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 1000 {
		return nil, errors.New("子目录过多，请在 Runner 中登记更具体的工作目录")
	}
	rows := []M{}
	for _, name := range names {
		child := t
		child.directory = strings.TrimRight(t.directory, "/") + "/" + name
		child.dirName = webHAPIPathLabel(name, "项目")
		id := registerWebHAPITarget(child)
		if id == "" {
			return nil, errors.New("目录列表已满，请稍后重试")
		}
		rows = append(rows, M{"id": id, "name": child.dirName, "git": entries[name]})
	}
	return M{"dirs": rows}, nil
}
