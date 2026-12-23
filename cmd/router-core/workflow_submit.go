package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The CLI can run preview and execute in different processes. Only a checksum
// is kept on disk; prompt text and project paths stay out of the pin.
type workflowSubmission struct {
	path, id string
	execute  bool
}

func (c workflowSubmission) bind(root, head, binding string, spec workflowSpec) (string, error) {
	if c.path == "" {
		return randomHex(8), nil
	}
	path, e := filepath.Abs(c.path)
	if e != nil {
		return "", e
	}
	if c.id != "" && !fleetID.MatchString(c.id) {
		return "", errors.New("--id 需要 16 位小写十六进制请求编号")
	}
	raw, _ := json.Marshal([]any{root, head, binding, clusterRelease(), spec, c.id})
	signature := clusterChecksum(raw)
	id := c.id
	if id == "" {
		id = signature[:16]
	}
	if e = privateRoot(); e != nil {
		return "", e
	}
	folder := privatePath("workflow-plans")
	if e = os.Mkdir(folder, 0700); e != nil && !os.IsExist(e) {
		return "", e
	}
	if owned(folder, os.ModeDir) != nil {
		return "", errors.New("本机计划目录权限异常")
	}
	pin := filepath.Join(folder, digest(root+"\n"+path+"\n"+c.id))
	unlock, e := lockFile(pin+".lock", false)
	if e != nil {
		return "", e
	}
	defer unlock()
	if c.execute && spec.Joint && !existsEntry(pin) {
		return "", errors.New("联合开发必须先预览并确认，再按原计划执行")
	}
	if c.execute && existsEntry(pin) {
		b, err := readOwnedFile(pin, 64, true)
		if err != nil || string(b) != signature {
			return "", errors.New("计划、项目基准、程序或节点已变化，请先重新预览该计划")
		}
	} else if e = atomicWrite(pin, []byte(signature), 0600); e != nil {
		return "", e
	}
	return id, nil
}

func (c workflowSubmission) reserve(id, root, head, binding string, spec workflowSpec) (func(), string, error) {
	if c.path == "" {
		return func() {}, "", nil
	}
	s := workflowStore{}
	release, e := lockFile(filepath.Join(s.folder(id), ".submit.lock"), false)
	if e != nil {
		return nil, "", e
	}
	if existsEntry(filepath.Join(s.folder(id), ".deleted")) {
		release()
		return nil, "", errors.New("该请求已删除。如需独立重跑，请用新 --id 编号预览")
	}
	prior, e := s.read(id)
	if errors.Is(e, sql.ErrNoRows) {
		return release, "", nil
	}
	release()
	if e != nil {
		return nil, "", e
	}
	if prior.Root != root || prior.Binding != binding || prior.Release != clusterRelease() || (!spec.Offline && prior.Base != head) || mustJSON(prior.Spec) != mustJSON(spec) {
		return nil, "", errors.New("请求编号已用于不同计划，请核对或指定新 --id 编号")
	}
	if prior.Phase == "unconfirmed" {
		return nil, "", fmt.Errorf("原工作流 %s 未确认，请先查 status，必要时按原编号 resend", id)
	}
	return nil, fmt.Sprintf("工作流 %s 已存在（%s），未重复派发。如需独立重跑请用新 --id 编号。", id, prior.Phase), nil
}
