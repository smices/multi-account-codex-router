package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Dependencies are one-based and always point backwards. This keeps both
// interactive plans and the wire format topologically ordered.
type workflowStep struct {
	Goal     string   `json:"goal"`
	Needs    []int    `json:"needs,omitempty"`
	Criteria []string `json:"criteria,omitempty"`
}
type workflowSpec struct {
	FinalPolicy      *jointPolicy   `json:"finalPolicy,omitempty"`
	Joint            bool           `json:"joint,omitempty"`
	Selected         []string       `json:"selected,omitempty"`
	Plan             *jointPlan     `json:"plan,omitempty"`
	Rotate           bool           `json:"rotate,omitempty"`
	Inspection       bool           `json:"inspection,omitempty"`
	InspectionOrigin string         `json:"inspectionOrigin,omitempty"`
	Mode             string         `json:"mode"`
	Executor         string         `json:"executor"`
	Steps            []workflowStep `json:"steps"`
	Limit            int            `json:"limit"`
	Offline          bool           `json:"offline"`
	Dev              int            `json:"dev,omitempty"`
	Review           int            `json:"review,omitempty"`
	Developer        string         `json:"developer,omitempty"`
	Reviewer         string         `json:"reviewer,omitempty"`
	Distinct         bool           `json:"distinct,omitempty"`
}

func (s *workflowSpec) normalize() error {
	if err := s.FinalPolicy.validate(*s); err != nil {
		return err
	}
	if !s.Joint && (s.Plan != nil || len(s.Selected) > 0) {
		return errors.New("只有联合开发可选择仓库")
	}
	if s.Joint {
		if s.Executor != "fleet" || len(s.Steps) != 1 || s.Mode != "parallel" || s.Limit != 1 || s.Inspection || s.Rotate || s.Offline || s.Developer == "" || s.Reviewer == "" || s.Plan == nil || len(s.Plan.Repos) == 0 {
			return errors.New("联合开发需要双机固定分工、单项目标和已确认的仓库清单")
		}
	}
	if s.Rotate && (s.Executor != "fleet" || s.Developer == "" || s.Reviewer == "" || len(s.Steps) < 2) {
		return errors.New("轮换角色需要两台指定节点和至少两步任务")
	}
	if (!s.Inspection && s.InspectionOrigin != "") || (s.Inspection && !sha256Pattern.MatchString(s.InspectionOrigin)) {
		return errors.New("巡检的远程仓库标识无效")
	}
	if s.Inspection && (len(s.Steps) != 1 || s.Offline || s.Mode != "parallel" || s.Limit != 1) {
		return errors.New("巡检仅执行单个检查任务")
	}
	if s.Executor == "" {
		s.Executor = "local"
	}
	if s.Mode == "" {
		s.Mode = "parallel"
	}
	if s.Limit == 0 {
		s.Limit = 1
	}
	if len(s.Steps) < 1 || len(s.Steps) > 12 || s.Limit < 1 || s.Limit > 4 || s.Dev < 0 || s.Review < 0 {
		return errors.New("请填写 1 至 12 项任务，并发上限为 1 至 4")
	}
	if s.Distinct && s.Dev != 0 && s.Dev == s.Review {
		return errors.New("独立账号审核需要不同账号")
	}
	if s.Mode == "audit" && (len(s.Steps) != 1 || s.Executor != "local" || s.Dev != 0 || s.Distinct) {
		return errors.New("只读审计仅使用本机审核账号和一项要求")
	}
	switch s.Executor {
	case "local":
		if s.Developer != "" || s.Reviewer != "" {
			return errors.New("本机流程不接受远端节点")
		}
	case "fleet":
		if s.Dev != 0 || s.Review != 0 || s.Distinct || (s.Developer == "") != (s.Reviewer == "") || s.Developer != "" && s.Developer == s.Reviewer {
			return errors.New("常驻调度请选择两台不同的节点或使用自动分配")
		}
		if s.Limit > 2 {
			return errors.New("双机并发上限为 2")
		}
	case "hybrid":
		if (s.Developer == "") == (s.Reviewer == "") || s.Developer != "" && s.Dev != 0 || s.Reviewer != "" && s.Review != 0 || s.Distinct {
			return errors.New("混合模式请选择一台远端开发机或审核机，另一角色使用本机")
		}
	default:
		return errors.New("请选择本机、混合或常驻双机")
	}
	for _, name := range []string{s.Developer, s.Reviewer} {
		if name != "" && !clusterNamePattern.MatchString(name) {
			return errors.New("节点名称无效")
		}
	}
	for i := range s.Steps {
		step := &s.Steps[i]
		step.Goal = strings.TrimSpace(step.Goal)
		if !validGoal(step.Goal) {
			return fmt.Errorf("请填写第 %d 项的目标和验收要求，限 500 个可打印字符", i+1)
		}
		if len(step.Criteria) > 10 {
			return fmt.Errorf("第 %d 项最多 10 条验收条件", i+1)
		}
		seenCriteria := map[string]bool{}
		for k, c := range step.Criteria {
			c = strings.TrimSpace(c)
			if !validGoal(c) || len([]rune(c)) > 240 || seenCriteria[c] {
				return fmt.Errorf("第 %d 项的验收条件需非空、不重复且每条不超过 240 字", i+1)
			}
			seenCriteria[c] = true
			if s.Offline {
				c = fmt.Sprintf("演练验收 %d", k+1)
			}
			step.Criteria[k] = c
		}
		if s.Offline {
			step.Goal = fmt.Sprintf("离线演练 %d", i+1)
		}
		switch s.Mode {
		case "custom":
			seen := map[int]bool{}
			for _, n := range step.Needs {
				if n < 1 || n > i || seen[n] {
					return fmt.Errorf("第 %d 项只能依赖不重复的前序任务", i+1)
				}
				seen[n] = true
			}
			sort.Ints(step.Needs)
		case "parallel", "chain", "serial", "audit":
			if len(step.Needs) > 0 {
				return errors.New("指定依赖时请选择自定义工作流")
			}
			if s.Mode == "chain" && i > 0 {
				step.Needs = []int{i}
			}
		default:
			return errors.New("未知执行模式")
		}
	}
	if s.Mode == "chain" || s.Mode == "serial" || s.Mode == "audit" {
		s.Limit = 1
	}
	return nil
}

type workflowFinding struct {
	Severity string `json:"severity"`
	Detail   string `json:"detail"`
}
type workflowCheck struct {
	Criterion string `json:"criterion"`
	SHA       string `json:"sha"`
	Status    string `json:"status"`
	Evidence  string `json:"evidence"`
}
type workflowEvent struct {
	Review         []workflowFinding `json:"review,omitempty"`
	Checks         []workflowCheck   `json:"checks,omitempty"`
	SHA            string            `json:"sha,omitempty"`
	Stage          string            `json:"stage"`
	At             int64             `json:"at"`
	End            int64             `json:"end,omitempty"`
	Status         string            `json:"status"`
	Reason         string            `json:"reason,omitempty"`
	ID             string            `json:"id"`
	Tokens         int               `json:"tokens,omitempty"`
	CodexStartedMs int64             `json:"codexStartedMs,omitempty"`
	CodexEndedMs   int64             `json:"codexEndedMs,omitempty"`
}
type workflowJob struct {
	GitReview     *jointGitReceipt  `json:"gitReview,omitempty"`
	ReviewReturns int               `json:"reviewReturns,omitempty"`
	FinalReturns  int               `json:"finalReturns,omitempty"`
	Findings      []workflowFinding `json:"findings,omitempty"`
	Checks        []workflowCheck   `json:"checks,omitempty"`
	Phase         string            `json:"phase"`
	Parent        string            `json:"parent,omitempty"`
	Source        string            `json:"source,omitempty"`
	SHA           string            `json:"sha,omitempty"`
	Checksum      string            `json:"checksum,omitempty"`
	Deps          string            `json:"deps,omitempty"`
	Dev           int               `json:"dev,omitempty"`
	Review        int               `json:"review,omitempty"`
	Developer     string            `json:"developer,omitempty"`
	Reviewer      string            `json:"reviewer,omitempty"`
	Tokens        int               `json:"tokens,omitempty"`
	Attempts      []workflowEvent   `json:"attempts,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Failures      int               `json:"failures,omitempty"`
	Receipt       string            `json:"receipt,omitempty"`
	Revise        bool              `json:"revise,omitempty"`
	Feedback      []string          `json:"feedback,omitempty"`
}
type workflow struct {
	Broker        *jointBroker `json:"broker,omitempty"`
	JointSeq      int64        `json:"jointSeq,omitempty"`
	Final         *jointFinal  `json:"final,omitempty"`
	ConsoleKey    string       `json:"consoleKey,omitempty"`
	ConsoleLost   bool         `json:"consoleLost,omitempty"`
	consoleSecret string
	Withdrawn     bool          `json:"withdrawn,omitempty"`
	Legacy        bool          `json:"legacy,omitempty"`
	Pending       string        `json:"pending,omitempty"`
	ID            string        `json:"id"`
	Spec          workflowSpec  `json:"spec"`
	Jobs          []workflowJob `json:"jobs"`
	Root          string        `json:"root,omitempty"`
	Release       string        `json:"release"`
	Binding       string        `json:"binding,omitempty"`
	Base          string        `json:"base"`
	Digest        string        `json:"digest"`
	Created       int64         `json:"created"`
	Updated       int64         `json:"updated"`
	Next          int64         `json:"next,omitempty"`
	Phase         string        `json:"phase"`
	Reason        string        `json:"reason,omitempty"`
	SHA           string        `json:"sha,omitempty"`
	Checksum      string        `json:"checksum,omitempty"`
	Verified      int64         `json:"verified,omitempty"`
	Imported      bool          `json:"imported,omitempty"`
}
type workflowStore struct{ pair M }

func (s workflowStore) folder(id string) string {
	if s.pair != nil {
		return fleetDir("workflows", id)
	}
	return dataPath("workflows", id)
}
func (s workflowStore) lock(id string) (func(), error) {
	if !fleetID.MatchString(id) {
		return nil, errors.New("无效工作流编号")
	}
	return lockFile(filepath.Join(s.folder(id), ".lock"), true)
}
func (s workflowStore) save(w *workflow) error {
	if s.pair != nil || w.Spec.Executor != "fleet" {
		w.Updated = time.Now().Unix()
	}
	name := filepath.Join(s.folder(w.ID), "state.json")
	m := M{"workflow": w}
	if s.pair != nil {
		return writeMap(name, m)
	}
	if w.consoleSecret != "" {
		m["consoleSecret"] = w.consoleSecret
	}
	return vaultWrite(name, m)
}
func (s workflowStore) read(id string) (*workflow, error) {
	if !fleetID.MatchString(id) {
		return nil, errors.New("无效工作流编号")
	}
	name := filepath.Join(s.folder(id), "state.json")
	var m M
	var e error
	if s.pair != nil {
		m, e = readMap(name)
	} else {
		m, e = vaultRead(name, nil)
	}
	if e != nil {
		return nil, e
	}
	w, e := decodeWorkflow(id, m["workflow"])
	if e == nil {
		if s.pair == nil {
			w.consoleSecret = str(m["consoleSecret"])
		}
		w.Pending = s.pending(w)
	}
	return w, e
}
func decodeWorkflow(id string, v any) (*workflow, error) {
	var w workflow
	if unpackRow(v, &w) != nil || !fleetID.MatchString(id) || w.ID != id || !gitRevision.MatchString(w.Base) || len(w.Spec.Steps) == 0 || len(w.Jobs) != len(w.Spec.Steps) || len(w.Jobs) > 12 {
		return nil, errors.New("工作流记录无效")
	}
	// A normalized chain stores its resolved edges, not the original request.
	spec := w.Spec
	if spec.Mode == "chain" {
		for i, step := range spec.Steps {
			if i == 0 && len(step.Needs) != 0 || i > 0 && (len(step.Needs) != 1 || step.Needs[0] != i) {
				return nil, errors.New("接力依赖记录无效")
			}
		}
		spec.Mode = "custom"
	}
	if spec.Limit < 1 || spec.Executor == "" || spec.Mode == "" || ((w.Spec.Mode == "chain" || spec.Mode == "serial" || spec.Mode == "audit") && spec.Limit != 1) {
		return nil, errors.New("工作流调度参数无效")
	}
	if e := spec.normalize(); e != nil {
		return nil, e
	}
	return &w, nil
}
func (s workflowStore) list() ([]*workflow, error) {
	rows := []*workflow{}
	if s.pair != nil {
		files, e := filepath.Glob(filepath.Join(s.folder("*"), "state.json"))
		if e != nil {
			return nil, e
		}
		for _, p := range files {
			w, e := s.read(filepath.Base(filepath.Dir(p)))
			if e != nil {
				return nil, e
			}
			rows = append(rows, w)
		}
	} else {
		if !isUnlocked() {
			return nil, errLocked
		}
		e := eachRecord(func(k string, m M) error {
			if m["workflow"] == nil {
				return nil
			}
			id := str(obj(m["workflow"])["id"])
			w, e := decodeWorkflow(id, m["workflow"])
			if e != nil {
				return e
			}
			key, e := recordName(filepath.Join(s.folder(id), "state.json"))
			if e != nil || key != k {
				return errors.New("工作流索引无效")
			}
			if s.pair == nil {
				w.consoleSecret = str(m["consoleSecret"])
			}
			w.Pending = s.pending(w)
			rows = append(rows, w)
			return nil
		})
		if e != nil {
			return nil, e
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Created == rows[j].Created {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].Created < rows[j].Created
	})
	return rows, nil
}
func newWorkflow(id, root, binding, base string, spec workflowSpec, body []byte) *workflow {
	w := &workflow{ID: id, Root: root, Base: base, Spec: spec, Binding: binding, Created: time.Now().Unix(), Phase: "queued", Release: clusterRelease(), Digest: clusterChecksum(body)}
	for range spec.Steps {
		w.Jobs = append(w.Jobs, workflowJob{Phase: "queued"})
	}
	return w
}
func (s workflowStore) create(w *workflow, body []byte) error {
	if !fleetID.MatchString(w.ID) || !gitRevision.MatchString(w.Base) || len(body) == 0 || clusterChecksum(body) != w.Digest {
		return errors.New("工作流基准无效")
	}
	unlock, e := s.lock(w.ID)
	if e != nil {
		return e
	}
	defer unlock()
	if existsEntry(filepath.Join(s.folder(w.ID), ".deleted")) {
		return errors.New("工作流已删除，请使用新请求编号")
	}
	f := filepath.Join(s.folder(w.ID), "source.bundle")
	if existsEntry(f) {
		old, e := s.read(w.ID)
		if e == nil && old.identity() == w.identity() {
			return nil
		}
		return errors.New("工作流编号冲突，请核对已有记录")
	}
	if e = atomicWrite(f, body, 0600); e != nil {
		return e
	}
	if e = s.save(w); e != nil {
		_ = os.Remove(f)
		return e
	}
	return nil
}
func (w *workflow) identity() string {
	raw, _ := json.Marshal([]any{w.ID, w.Spec, w.Base, w.Release, w.Digest})
	return digest(string(raw))
}
func (w *workflow) active() bool {
	return w.Phase == "queued" || w.Phase == "running" || w.Phase == "waiting"
}
func (w *workflow) dependencyFailed(i int) bool {
	failed := func(phase string) bool { return phase == "blocked" || phase == "skipped" }
	if w.Spec.Mode == "serial" && i > 0 && failed(w.Jobs[i-1].Phase) {
		return true
	}
	for _, n := range w.Spec.Steps[i].Needs {
		if failed(w.Jobs[n-1].Phase) {
			return true
		}
	}
	return false
}
func (w *workflow) ready(i int) bool {
	if w.Spec.Mode == "serial" && i > 0 && w.Jobs[i-1].Phase != "passed" {
		return false
	}
	for _, n := range w.Spec.Steps[i].Needs {
		if w.Jobs[n-1].Phase != "passed" {
			return false
		}
	}
	return true
}

// An unfinished review needs another read of the same commit. A failed
// criterion, a final-review return or a different candidate still needs work.
func (j *workflowJob) incompleteReview() bool {
	if len(j.Attempts) == 0 || !gitRevision.MatchString(j.SHA) {
		return false
	}
	last := j.Attempts[len(j.Attempts)-1]
	if last.Stage != "review" || last.Status != "failed" || last.SHA != j.SHA {
		return false
	}
	incomplete := false
	for _, c := range j.Checks {
		if c.SHA != j.SHA || c.Status != "passed" && c.Status != "unverified" {
			return false
		}
		incomplete = incomplete || c.Status == "unverified"
	}
	return incomplete
}

func (w *workflow) retry() error {
	if w.Phase != "blocked" {
		return errors.New("只能重试阻塞的工作流")
	}
	for i := range w.Jobs {
		j := &w.Jobs[i]
		if j.Phase == "blocked" || j.Phase == "skipped" {
			if w.Spec.Joint && j.Revise && j.incompleteReview() {
				j.Revise = false
			}
			j.Phase = "queued"
			if j.SHA != "" && !j.Revise {
				j.Phase = "candidate"
			}
			j.Failures = 0
			j.Reason = ""
		}
	}
	w.Next, w.Phase, w.Reason = 0, "queued", ""
	return nil
}
