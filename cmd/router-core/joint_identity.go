package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type jointPolicy struct {
	Mode    string `json:"mode"`
	Node    string `json:"node"`
	Account int    `json:"account"`
	Model   string `json:"model,omitempty"`
}

var jointModelName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,79}$")

func (p *jointPolicy) validate(s workflowSpec) error {
	if p == nil {
		return nil
	}
	if !s.Joint || s.Executor != "fleet" || s.Offline || p.Mode != "auto" && p.Mode != "assigned" ||
		p.Node == "" || p.Node != s.Reviewer || p.Node == s.Developer || p.Account < 0 || (p.Account == 0 && p.Mode != "auto") || p.Account > 1000000 ||
		p.Model != "" && !jointModelName.MatchString(p.Model) {
		return errors.New("终审策略无效。请指定审核节点上的独立账号及有效 Codex 模型")
	}
	return nil
}

var errJointIdentity = errors.New("无法确认独立登录，请检查节点账号或改用严格本机终审")

// The local login store is trusted for routing only. Codex authenticates
// the request. Never send an ID token or a stable account ID over the wire.
func jointIdentity(home, scope string) (string, error) {
	if !fleetID.MatchString(scope) {
		return "", errJointIdentity
	}
	file := filepath.Join(home, "auth.json")
	if home == defaultCodexHome() {
		if target, e := filepath.EvalSymlinks(file); e == nil {
			file = target
		}
	}
	data, e := readOwnedFile(file, 1<<20, false)
	if e != nil {
		return "", errJointIdentity
	}
	var auth struct {
		Key    string `json:"OPENAI_API_KEY"`
		Mode   string `json:"auth_mode"`
		Tokens struct {
			ID     string `json:"id_token"`
			Access string `json:"access_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(data, &auth) != nil || auth.Tokens.Access == "" || auth.Key != "" || (auth.Mode != "" && auth.Mode != "chatgpt") {
		return "", errJointIdentity
	}
	parts := strings.Split(auth.Tokens.ID, ".")
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return "", errJointIdentity
	}
	payload, e := base64.RawURLEncoding.DecodeString(parts[1])
	if e != nil {
		return "", errJointIdentity
	}
	var claims struct {
		Auth struct {
			Chat string `json:"chatgpt_user_id"`
			User string `json:"user_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return "", errJointIdentity
	}
	subject := claims.Auth.Chat
	if subject == "" {
		subject = claims.Auth.User
	}
	if strings.TrimSpace(subject) == "" || len(subject) > 256 {
		return "", errJointIdentity
	}
	return digest("joint-user\x00" + scope + "\x00" + subject), nil
}

func jointFinalAccount(id int, scope string) (routerAccount, string, error) {
	_, accounts, e := readAccountConfig()
	a, ok := accountByID(accounts, id)
	if e != nil || !ok || id <= 0 || a.Paused || a.Home != accountHome(id) || defaultAccountID(accounts) == id {
		return routerAccount{}, "", errJointIdentity
	}
	if st, e := os.Lstat(a.Home); e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return routerAccount{}, "", errJointIdentity
	}
	tag, e := jointIdentity(a.Home, scope)
	base, bad := jointIdentity(defaultCodexHome(), scope)
	if e != nil || bad != nil || tag == base {
		return routerAccount{}, "", errJointIdentity
	}
	return a, tag, nil
}

func independentFinal(tag, dev, review string) bool {
	return sha256Pattern.MatchString(tag) && sha256Pattern.MatchString(dev) && sha256Pattern.MatchString(review) && dev != review && tag != dev && tag != review
}

// Avoid charging a developer for work that the assigned reviewer cannot
// independently assess. The runner checks identity again on both sides of
// the actual invocation. Do not retain these preflight tags in status rows.
func (w *workflow) verifyJointActors(nodes []M) error {
	var dev, review string
	for _, n := range nodes {
		switch n["name"] {
		case w.Spec.Developer:
			dev = str(n["jointActor"])
		case w.Spec.Reviewer:
			review = str(n["jointActor"])
		}
		delete(n, "jointActor")
	}
	if !sha256Pattern.MatchString(dev) || !sha256Pattern.MatchString(review) {
		return errors.New("等待开发与审核节点上线，并确认两端登录身份")
	}
	if dev == review {
		return errors.New("开发与审核节点使用了同一登录，请先切换为独立账号")
	}
	if b := w.Broker; b != nil && (b.Dev != "" && b.Dev != dev || b.Review != "" && b.Review != review) {
		return errors.New("开发或审核身份已变化，请恢复原登录后继续")
	}
	return nil
}

// Only the paired scheduler selects a numbered account. Never accept an
// account path, command, or provider configuration supplied by a peer.
func jointNodeJob(req M, body []byte) (M, []byte, error) {
	scope := str(req["jointScope"])
	if !fleetID.MatchString(scope) || req["jointPlan"] == nil || req["receipt"] != true || req["offline"] == true || req["reviewer"] != "codex" {
		return nil, nil, errJointIdentity
	}
	home := defaultCodexHome()
	var tag string
	var err error
	if req["jointAccount"] != nil {
		id, valid := webProgressInteger(req["jointAccount"])
		if !valid || req["op"] != "review" || str(req["jointModel"]) != "" && !jointModelName.MatchString(str(req["jointModel"])) {
			return nil, nil, errJointIdentity
		}
		a, t, e := jointFinalAccount(id, scope)
		if e != nil || !independentFinal(t, str(req["jointDev"]), str(req["jointReview"])) || t != str(req["jointTag"]) {
			return nil, nil, errJointIdentity
		}
		home, tag = a.Home, t
	} else {
		if req["jointModel"] != nil {
			return nil, nil, errJointIdentity
		}
		tag, err = jointIdentity(home, scope)
		if err != nil {
			return nil, nil, err
		}
	}
	if tag == str(req["jointExclude"]) {
		return nil, nil, errJointIdentity
	}
	info, out, e := nodeJobAs(req, body, nodeWorkspace(), home)
	if e != nil {
		return info, nil, e
	}
	if now, e := jointIdentity(home, scope); e != nil || now != tag {
		return nil, nil, errJointIdentity
	}
	info["jointActor"] = tag
	return info, out, nil
}

// Return only account numbers to the paired UI. The short-lived equality
// tags used to filter aliases are scoped to this one inventory request.
func jointAccountOptions(dev, review string) ([]int, error) {
	reg, e := clusterRegistry()
	if e != nil || dev == review || reg[dev] == "" || reg[review] == "" {
		return nil, errors.New("请先选择不同的开发和审核节点")
	}
	scope := randomHex(8)
	src, _, e := clusterRPC(dev, "fleet-probe", M{"finalProbe": scope, "account": 0, "identityOnly": true}, nil)
	if e != nil || src["release"] != clusterRelease() || !sha256Pattern.MatchString(str(src["defaultTag"])) {
		return nil, errJointIdentity
	}
	dest, _, e := clusterRPC(review, "fleet-probe", M{"finalProbe": scope, "account": 0, "excluded": src["defaultTag"]}, nil)
	if e != nil || dest["release"] != clusterRelease() {
		return nil, errJointIdentity
	}
	ids := []int{}
	for _, raw := range list(dest["accounts"]) {
		if n, ok := webProgressInteger(raw); ok && n > 0 && n <= 1000000 {
			ids = append(ids, n)
		}
	}
	return ids, nil
}
