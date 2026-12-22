package main

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
)

var uiStageID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func activateRunningUI(next uiSelection, encoded []byte) error {
	nonce := randomHex(8)
	stage := uiStorePath(".stage-" + nonce)
	if err := atomicWrite(stage, encoded, 0600); err != nil {
		return err
	}
	// Removing this unique name cancels a delayed RPC before it can
	// commit. Once renamed, the new pointer is the durable receipt.
	reply, live, err := uiControl("ui-activate:" + nonce + ":" + clusterChecksum(encoded))
	removed := os.Remove(stage)
	if removed == nil {
		return errors.New("工作台未确认页面切换，已保留原登记")
	}
	if !os.IsNotExist(removed) {
		return errors.New("无法撤销临时登记，请运行 ui status 核对")
	}
	if err != nil || !live || reply.UI != next.Current {
		reply, live, err = uiControl("ui-status")
	}
	current, e := readUISelection()
	if err != nil || !live || reply.UI != next.Current || e != nil || current != next {
		return errors.New("未能核实工作台切换结果，请运行 ui status 核对")
	}
	return nil
}

func (w *workbench) activateUI(request string) error {
	nonce, digest, ok := strings.Cut(request, ":")
	invalid := errors.New("界面切换请求无效或已撤销")
	if !ok || !uiStageID.MatchString(nonce) || !sha256Pattern.MatchString(digest) {
		return invalid
	}
	if err := uiDirectory(false); err != nil {
		return err
	}
	stage := uiStorePath(".stage-" + nonce)
	data, err := readOwnedFile(stage, 1024, true)
	var next uiSelection
	if err != nil || clusterChecksum(data) != digest || json.Unmarshal(data, &next) != nil || !uiIDValid(next.Current) || next.Current == next.Previous {
		return invalid
	}
	if next.Previous != "" {
		if _, err = loadUI(next.Previous); err != nil {
			return invalid
		}
	}
	a, err := loadUI(next.Current)
	if err != nil {
		return err
	}
	if err = os.Rename(stage, uiStorePath("current.json")); err != nil {
		return invalid
	}
	w.setUI(a)
	return nil
}
