package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// jointRepo is the public, path-free description of a checkout included in a
// joint source snapshot. Path is only a short-lived local convenience and is
// deliberately omitted from serialized plans. Target binds the logical name
// to its canonical filesystem target without revealing that target.
type jointRepo struct {
	Name     string        `json:"name"`
	Base     string        `json:"base"`
	Verify   string        `json:"verify"`
	ReadOnly bool          `json:"readOnly"`
	Problem  string        `json:"problem,omitempty"`
	Target   string        `json:"target,omitempty"`
	Modules  []jointModule `json:"modules,omitempty"`
	Omitted  []string      `json:"omitted,omitempty"`
	Path     string        `json:"-"`
}

type jointModule struct {
	Name string `json:"name"`
	Base string `json:"base"`
	Tree string `json:"tree"`
	Path string `json:"-"`
}

type jointPlan struct {
	Tagged    bool        `json:"tagged,omitempty"`
	Repos     []jointRepo `json:"repos"`
	Aggregate bool        `json:"aggregate"`
	Blockers  []string    `json:"blockers,omitempty"`
}

type jointTreeEntry struct {
	Mode string
	Type string
	OID  string
	Name string
}

type jointCheck struct {
	Dir string
	Cmd string
}

type jointLimitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (w *jointLimitedBuffer) Write(value []byte) (int, error) {
	if len(value) > w.limit-w.buf.Len() {
		return 0, errors.New("Git 对象批次超过允许大小")
	}
	return w.buf.Write(value)
}

var jointNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$`)
var jointGoModulePattern = regexp.MustCompile(`(?m)^module\s+\S+`)
var jointMakeTestPattern = regexp.MustCompile(`(?m)^test\s*:`)
var jointDevicePattern = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9]|lpt[1-9])(?:\..*)?$`)

var jointVendorOmittedLinks = []string{".agents/skills", ".claude/skills"}

// jointInventory discovers Git checkouts under root without changing any of
// them. A Git root is a single wrapped repository; otherwise only direct Git
// children and direct Git dependencies under vendor/ are candidates.
func jointInventory(root string) (*jointPlan, error) {
	canonical, err := jointCanonical(root)
	if err != nil {
		return nil, errors.New("项目目录不可用")
	}
	if top, topErr := jointGitText(canonical, "rev-parse", "--show-toplevel"); topErr == nil {
		top, err = jointCanonical(top)
		if err != nil {
			return nil, errors.New("Git 项目路径不可用")
		}
		return jointInventorySingle(top)
	}
	if _, err := os.Lstat(filepath.Join(canonical, ".git")); err == nil {
		return nil, errors.New("Git 项目不可读取")
	}

	entries, err := os.ReadDir(canonical)
	if err != nil {
		return nil, errors.New("无法读取项目目录")
	}
	plan := &jointPlan{Aggregate: true}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if name == "vendor" {
			vendorPath := filepath.Join(canonical, name)
			vendorInfo, statErr := os.Lstat(vendorPath)
			if statErr != nil || !vendorInfo.IsDir() || vendorInfo.Mode()&os.ModeSymlink != 0 {
				if statErr == nil && vendorInfo.Mode()&os.ModeSymlink != 0 {
					plan.Repos = append(plan.Repos, jointRepo{Name: "vendor", ReadOnly: true, Problem: "vendor 目录不能是符号链接"})
				}
				continue
			}
			vendorEntries, readErr := os.ReadDir(vendorPath)
			if readErr != nil {
				plan.Repos = append(plan.Repos, jointRepo{Name: "vendor", ReadOnly: true, Problem: "无法读取 vendor 依赖目录"})
				continue
			}
			for _, child := range vendorEntries {
				if strings.HasPrefix(child.Name(), ".") {
					continue
				}
				candidate := "vendor/" + child.Name()
				plan.Repos = appendCandidate(plan.Repos, jointInspectCandidate(canonical, candidate, true))
			}
			continue
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			plan.Repos = appendCandidate(plan.Repos, jointInspectCandidate(canonical, name, false))
		}
	}
	if len(plan.Repos) == 0 {
		return nil, errors.New("没有发现 Git 项目")
	}
	jointMarkAliases(plan.Repos)
	plan.Repos = jointSortRepos(plan.Repos)
	plan.Blockers = jointBlockers(plan.Repos)
	return plan, nil
}

func jointInventorySingle(root string) (*jointPlan, error) {
	name := filepath.Base(root)
	if name == "." || name == string(filepath.Separator) || name == "" {
		return nil, errors.New("项目名称无效")
	}
	repo := jointInspectRepo(root, name, false)
	plan := &jointPlan{Repos: []jointRepo{repo}, Aggregate: false}
	if repo.Problem != "" {
		plan.Blockers = []string{repo.Name + ": " + repo.Problem}
	}
	return plan, nil
}

func appendCandidate(repos []jointRepo, candidate jointRepo) []jointRepo {
	if candidate.Name == "" {
		return repos
	}
	return append(repos, candidate)
}

func jointInspectCandidate(root, name string, readOnly bool) jointRepo {
	repo := jointRepo{Name: name, ReadOnly: readOnly}
	lexical := filepath.Join(root, filepath.FromSlash(name))
	st, err := os.Lstat(lexical)
	if err != nil {
		if stErr := os.IsNotExist(err); stErr {
			return jointRepo{}
		}
		repo.Problem = "仓库目录不可读取"
		return repo
	}
	if st.Mode()&os.ModeSymlink == 0 && !st.IsDir() {
		return jointRepo{}
	}
	target, err := jointCanonical(lexical)
	if err != nil {
		if st.Mode()&os.ModeSymlink != 0 {
			repo.Problem = "仓库链接目标不可用"
			return repo
		}
		return jointRepo{}
	}
	top, err := jointGitText(target, "rev-parse", "--show-toplevel")
	if err != nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return jointRepo{}
		}
		return jointRepo{}
	}
	top, err = jointCanonical(top)
	if err != nil || top != target {
		repo.Problem = "路径不是独立 Git checkout 的根目录"
		return repo
	}
	if !jointValidRepoName(name, readOnly) {
		repo.Problem = "仓库名称不能安全地用作快照目录"
		return repo
	}
	return jointInspectRepo(target, name, readOnly)
}

func jointInspectRepo(target, name string, readOnly bool) jointRepo {
	repo := jointRepo{Name: name, ReadOnly: readOnly, Path: target}
	if !jointValidRepoName(name, readOnly) {
		repo.Problem = "仓库名称不能安全地用作快照目录"
		return repo
	}
	repo.Target = jointTarget(target)
	head, err := jointGitText(target, "rev-parse", "HEAD")
	if err != nil || !gitRevision.MatchString(head) {
		repo.Problem = "仓库没有可用的固定提交"
		return repo
	}
	repo.Base = head
	tree, err := jointTree(target, head)
	if err != nil {
		repo.Problem = "无法读取提交中的文件清单"
		return repo
	}
	modules, err := jointInspectModules(target, tree)
	if err != nil {
		repo.Problem = err.Error()
		return repo
	}
	repo.Modules = modules
	omitted, err := jointOmittedLinks(target, readOnly, tree)
	if err != nil {
		repo.Problem = err.Error()
		return repo
	}
	repo.Omitted = omitted
	tree = jointFilterTree(tree, omitted)
	if err = jointValidateTree(target, tree, true); err != nil {
		repo.Problem = err.Error()
		return repo
	}
	status, err := nodeGitRaw(target, "--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		repo.Problem = "工作区存在未提交或未跟踪变更"
		return repo
	}
	if !readOnly {
		checks, checkErr := jointChecks(target, tree)
		if checkErr != nil {
			repo.Problem = checkErr.Error()
			return repo
		}
		if len(checks) == 0 {
			repo.Problem = "没有受支持的已跟踪验证入口"
			return repo
		}
		repo.Verify = jointChecksSummary(checks)
	}
	return repo
}

func jointInspectModules(parent string, tree []jointTreeEntry) ([]jointModule, error) {
	modules := []jointModule{}
	for _, item := range tree {
		if item.Mode != "160000" && item.Type != "commit" {
			continue
		}
		if item.Mode != "160000" || item.Type != "commit" || !gitRevision.MatchString(item.OID) {
			return nil, errors.New("固定提交含有无效子模块记录")
		}
		module, err := jointInspectModule(parent, item.Name, item.OID)
		if err != nil {
			return nil, err
		}
		modules = append(modules, module)
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].Name < modules[j].Name })
	return modules, nil
}

func jointInspectModule(parent, name, revision string) (jointModule, error) {
	module := jointModule{Name: name, Base: revision}
	if !jointSafeTreePath(name) || !gitRevision.MatchString(revision) {
		return module, errors.New("固定提交含有不安全子模块路径")
	}
	modulePath := filepath.Join(parent, filepath.FromSlash(name))
	current := parent
	for _, part := range strings.Split(name, "/") {
		current = filepath.Join(current, part)
		st, err := os.Lstat(current)
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return module, errors.New("子模块未初始化或路径链接不安全")
		}
	}
	canonical, err := jointCanonical(modulePath)
	if err != nil || canonical != filepath.Clean(modulePath) {
		return module, errors.New("子模块路径不是本地独立 checkout")
	}
	top, err := jointGitText(canonical, "rev-parse", "--show-toplevel")
	if err != nil {
		return module, errors.New("子模块未初始化或 Git 元数据不可用")
	}
	top, err = jointCanonical(top)
	if err != nil || top != canonical {
		return module, errors.New("子模块不是独立 Git checkout")
	}
	gitEntry, err := os.Lstat(filepath.Join(canonical, ".git"))
	if err != nil || gitEntry.Mode()&os.ModeSymlink != 0 || (!gitEntry.IsDir() && !gitEntry.Mode().IsRegular()) {
		return module, errors.New("子模块 Git 元数据不可用")
	}
	head, err := jointGitText(canonical, "rev-parse", "HEAD")
	if err != nil || head != revision {
		return module, errors.New("子模块提交与父项目 gitlink 不一致")
	}
	module.Tree, err = jointGitText(canonical, "rev-parse", revision+"^{tree}")
	if err != nil || !gitRevision.MatchString(module.Tree) {
		return module, errors.New("子模块树对象不可用")
	}
	status, err := nodeGitRaw(canonical, "--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		return module, errors.New("子模块工作区存在未提交或未跟踪变更")
	}
	moduleTree, err := jointTree(canonical, revision)
	if err != nil {
		return module, errors.New("无法读取固定子模块文件清单")
	}
	if err = jointValidateTree(canonical, moduleTree, false); err != nil {
		return module, err
	}
	module.Path = canonical
	return module, nil
}

func jointRevalidateModule(parent string, expected jointModule) error {
	current, err := jointInspectModule(parent, expected.Name, expected.Base)
	if err != nil || current.Tree != expected.Tree {
		return errors.New("子模块提交、树或本地工作区在预览后发生变化")
	}
	return nil
}

func jointModulesEqual(a, b []jointModule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Base != b[i].Base || a[i].Tree != b[i].Tree {
			return false
		}
	}
	return true
}

func jointStringsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func jointOmittedLinks(repo string, readOnly bool, tree []jointTreeEntry) ([]string, error) {
	if !readOnly {
		return nil, nil
	}
	byName := make(map[string]jointTreeEntry, len(tree))
	selected := []jointTreeEntry{}
	for _, item := range tree {
		byName[item.Name] = item
	}
	for _, name := range jointVendorOmittedLinks {
		if item, ok := byName[name]; ok && item.Mode == "120000" {
			selected = append(selected, item)
		}
	}
	if len(selected) == 0 {
		return nil, nil
	}
	blobs, err := jointBlobs(repo, selected)
	if err != nil {
		return nil, errors.New("无法检查 vendor 私有链接")
	}
	omitted := []string{}
	for _, item := range selected {
		target := string(blobs[item.OID])
		if utf8.ValidString(target) && (path.IsAbs(target) || filepath.IsAbs(target)) {
			omitted = append(omitted, item.Name)
		}
	}
	return omitted, nil
}

func jointFilterTree(tree []jointTreeEntry, omitted []string) []jointTreeEntry {
	if len(omitted) == 0 {
		return tree
	}
	set := make(map[string]bool, len(omitted))
	for _, name := range omitted {
		set[name] = true
	}
	out := make([]jointTreeEntry, 0, len(tree)-len(set))
	for _, item := range tree {
		if !set[item.Name] {
			out = append(out, item)
		}
	}
	return out
}

// discoverJoint selects a snapshot plan. An empty selection means all detected
// repositories and fails if any discovered checkout is blocked.
func discoverJoint(root string, selected []string) (*jointPlan, error) {
	inventory, err := jointInventory(root)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]jointRepo, len(inventory.Repos))
	for _, repo := range inventory.Repos {
		byName[repo.Name] = repo
	}
	if len(selected) == 0 {
		if len(inventory.Blockers) > 0 {
			return nil, fmt.Errorf("存在未解决的项目阻塞项：%s", strings.Join(inventory.Blockers, "；"))
		}
		mutable := false
		for _, repo := range inventory.Repos {
			mutable = mutable || !repo.ReadOnly
		}
		if !mutable {
			return nil, errors.New("当前工作区只有 vendor 依赖；至少选择一个可开发项目")
		}
		return &jointPlan{Repos: jointSortRepos(inventory.Repos), Aggregate: inventory.Aggregate}, nil
	}

	wanted := make(map[string]bool, len(selected))
	for _, name := range selected {
		if name == "" || wanted[name] {
			return nil, errors.New("项目选择无效或重复")
		}
		wanted[name] = true
		repo, ok := byName[name]
		if !ok {
			return nil, errors.New("选择的项目未在当前工作区中发现")
		}
		if repo.Problem != "" {
			return nil, fmt.Errorf("选择的项目 %s 不可用：%s", jointDisplayName(repo), repo.Problem)
		}
	}
	repos := make([]jointRepo, 0, len(wanted))
	for _, repo := range inventory.Repos {
		if wanted[repo.Name] {
			repos = append(repos, repo)
		}
	}
	if len(repos) != len(wanted) {
		return nil, errors.New("项目选择不完整")
	}
	mutable := false
	for _, repo := range repos {
		mutable = mutable || !repo.ReadOnly
	}
	if !mutable {
		return nil, errors.New("至少需要选择一个可开发的 Git 项目；vendor 依赖只能随项目只读打包")
	}
	return &jointPlan{Repos: repos, Aggregate: inventory.Aggregate}, nil
}

func jointSource(root string, plan *jointPlan) (string, []byte, error) {
	if plan == nil || len(plan.Repos) == 0 {
		return "", nil, errors.New("联合源计划为空")
	}
	names := make([]string, 0, len(plan.Repos))
	for _, repo := range plan.Repos {
		if repo.Name == "" {
			return "", nil, errors.New("联合源计划包含无效仓库")
		}
		names = append(names, repo.Name)
	}
	current, err := discoverJoint(root, names)
	if err != nil {
		return "", nil, err
	}
	if current.Aggregate != plan.Aggregate || len(current.Repos) != len(plan.Repos) {
		return "", nil, errors.New("项目结构在预览后发生变化")
	}
	for i, now := range current.Repos {
		old := plan.Repos[i]
		if now.Name != old.Name || now.Base != old.Base || now.Verify != old.Verify || now.ReadOnly != old.ReadOnly || now.Target != old.Target || !jointModulesEqual(now.Modules, old.Modules) || !jointStringsEqual(now.Omitted, old.Omitted) {
			return "", nil, errors.New("项目提交、身份或验证方式在预览后发生变化")
		}
	}
	if len(plan.Blockers) != 0 {
		return "", nil, errors.New("联合源计划包含阻塞项")
	}

	tmp, err := os.MkdirTemp("", "router-joint-source-*")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	if _, err = nodeGit(tmp, "init", "-q"); err != nil {
		return "", nil, err
	}
	if _, err = nodeGit(tmp, "config", "core.filemode", "true"); err != nil {
		return "", nil, err
	}
	for _, repo := range current.Repos {
		if err = jointMaterializeRepo(tmp, repo); err != nil {
			return "", nil, err
		}
	}
	if err = jointWriteVerifier(tmp, current.Repos); err != nil {
		return "", nil, err
	}
	if err = jointWriteSetup(tmp, current.Repos); err != nil {
		return "", nil, err
	}
	if _, err = nodeGit(tmp, "-c", "core.autocrlf=false", "-c", "core.safecrlf=false", "-c", "core.attributesFile=/dev/null", "add", "-f", "--all"); err != nil {
		return "", nil, err
	}
	if err = jointCommit(tmp); err != nil {
		return "", nil, err
	}
	sha, err := nodeGitText(tmp, "rev-parse", "HEAD")
	if err != nil || !gitRevision.MatchString(sha) {
		return "", nil, errors.New("联合源提交无效")
	}
	if err = jointVerifySnapshotTree(tmp, sha, current.Repos); err != nil {
		return "", nil, err
	}
	for _, repo := range current.Repos {
		if err = jointRevalidateRepo(root, repo, current.Aggregate); err != nil {
			return "", nil, err
		}
	}
	bundle, err := jointCodeBundle(tmp, "source", sha, plan.Tagged)
	if err != nil {
		return "", nil, err
	}
	return sha, bundle, nil
}

func jointRevalidateRepo(root string, repo jointRepo, aggregate bool) error {
	pathOnDisk := repo.Path
	if pathOnDisk == "" {
		canonical, err := jointCanonical(root)
		if err != nil {
			return errors.New("项目目录在预览后发生变化")
		}
		if aggregate {
			pathOnDisk = filepath.Join(canonical, filepath.FromSlash(repo.Name))
		} else {
			pathOnDisk = canonical
		}
	}
	target, err := jointCanonical(pathOnDisk)
	if err != nil || jointTarget(target) != repo.Target {
		return errors.New("仓库链接目标在预览后发生变化")
	}
	head, err := jointGitText(target, "rev-parse", "HEAD")
	if err != nil || head != repo.Base {
		return errors.New("仓库提交在预览后发生变化")
	}
	status, err := nodeGitRaw(target, "--no-optional-locks", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		return errors.New("工作区在预览或打包期间发生变化")
	}
	for _, module := range repo.Modules {
		if err = jointRevalidateModule(target, module); err != nil {
			return err
		}
	}
	return nil
}

func jointMaterializeRepo(destination string, repo jointRepo) error {
	if err := jointRevalidateRepo(repo.Path, repo, false); err != nil && repo.Path != "" {
		// This early check uses the canonical checkout path directly; aggregate
		// and single roots are both already resolved in the in-memory plan.
		return err
	}
	tree, err := jointTree(repo.Path, repo.Base)
	if err != nil {
		return errors.New("无法读取固定提交的文件清单")
	}
	modules, err := jointInspectModules(repo.Path, tree)
	if err != nil || !jointModulesEqual(modules, repo.Modules) {
		return errors.New("子模块在预览后发生变化")
	}
	omitted, err := jointOmittedLinks(repo.Path, repo.ReadOnly, tree)
	if err != nil || !jointStringsEqual(omitted, repo.Omitted) {
		return errors.New("vendor 私有链接在预览后发生变化")
	}
	tree = jointFilterTree(tree, omitted)
	if err = jointValidateTree(repo.Path, tree, true); err != nil {
		return err
	}
	if repo.ReadOnly {
		if repo.Verify != "" {
			return errors.New("只读 vendor 依赖不能提供项目验证入口")
		}
	} else {
		checks, checkErr := jointChecks(repo.Path, tree)
		if checkErr != nil || jointChecksSummary(checks) != repo.Verify {
			return errors.New("验证方式在预览后发生变化")
		}
	}
	if err = jointMaterializeTreeFiles(destination, repo.Path, repo.Name, tree, true); err != nil {
		return err
	}
	for _, module := range modules {
		moduleTree, treeErr := jointTree(module.Path, module.Base)
		if treeErr != nil || jointValidateTree(module.Path, moduleTree, false) != nil {
			return errors.New("固定子模块树不可安全打包")
		}
		if err = jointMaterializeTreeFiles(destination, module.Path, path.Join(repo.Name, module.Name), moduleTree, false); err != nil {
			return err
		}
	}
	return nil
}

func jointMaterializeTreeFiles(destination, source, prefix string, tree []jointTreeEntry, allowGitlinks bool) error {
	base := filepath.Join(destination, filepath.FromSlash(prefix))
	if err := os.MkdirAll(base, 0700); err != nil {
		return errors.New("无法创建联合源目录")
	}
	blobs, err := jointBlobs(source, tree)
	if err != nil {
		return errors.New("固定提交文件对象不可用")
	}
	symlinks := map[string]string{}
	for _, item := range tree {
		if item.Mode == "160000" && allowGitlinks {
			continue
		}
		if item.Mode == "120000" {
			body := blobs[item.OID]
			if !utf8.Valid(body) {
				return errors.New("固定提交包含无效符号链接")
			}
			symlinks[item.Name] = string(body)
			continue
		}
		if item.Type != "blob" {
			return errors.New("固定提交包含未能安全打包的对象")
		}
		body := blobs[item.OID]
		if jointIsLFS(body) {
			return errors.New("固定提交包含未能安全打包的 LFS 对象")
		}
		file := filepath.Join(base, filepath.FromSlash(item.Name))
		if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return errors.New("无法创建固定提交目录")
		}
		mode := os.FileMode(0644)
		if item.Mode == "100755" {
			mode = 0755
		}
		if err = os.WriteFile(file, body, mode); err != nil {
			return errors.New("无法写入固定提交文件")
		}
	}
	for name, target := range symlinks {
		if !jointSafeLink(name, target, tree, symlinks) {
			return errors.New("固定提交包含越界或悬空符号链接")
		}
		file := filepath.Join(base, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return errors.New("无法创建符号链接目录")
		}
		if err = os.Symlink(filepath.FromSlash(target), file); err != nil {
			return errors.New("无法创建固定提交符号链接")
		}
	}
	return nil
}

func jointWriteVerifier(root string, repos []jointRepo) error {
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\n")
	script.WriteString(jointCacheEnvironment)
	script.WriteString("level=${1:-quick}\ncase \"$level\" in quick|full) ;; *) exit 2 ;; esac\n")
	for _, repo := range repos {
		if repo.ReadOnly {
			continue
		}
		tree := jointFilterTree(mustJointTree(repo.Path, repo.Base), repo.Omitted)
		checks, err := jointChecks(repo.Path, tree)
		if err != nil || jointChecksSummary(checks) != repo.Verify {
			return errors.New("验证方式在生成脚本前发生变化")
		}
		for _, check := range checks {
			label := repo.Name
			if check.Dir != "" {
				label = path.Join(label, check.Dir)
			}
			label += " · " + check.Cmd
			script.WriteString("printf '%s\\n' " + jointShellQuote(label) + "\n")
			if check.Cmd == "scripts/verify" || check.Cmd == "scripts/verify-integration" {
				script.WriteString("(cd " + jointShellQuote(repo.Name) + " && ./" + check.Cmd + " \"$level\")\n")
				continue
			}
			script.WriteString("(cd " + jointShellQuote(path.Join(repo.Name, check.Dir)) + " && " + check.Cmd + ")\n")
		}
	}
	entry := filepath.Join(root, "scripts", "verify")
	if err := os.MkdirAll(filepath.Dir(entry), 0700); err != nil {
		return errors.New("无法创建验证入口目录")
	}
	if err := os.WriteFile(entry, []byte(script.String()), 0755); err != nil {
		return errors.New("无法生成验证入口")
	}
	return nil
}

func mustJointTree(repo, base string) []jointTreeEntry {
	tree, err := jointTree(repo, base)
	if err != nil {
		return nil
	}
	return tree
}

func jointCommit(repo string) error {
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false", "-c", "user.name=Router Joint Source", "-c", "user.email=joint-source@localhost", "commit", "--quiet", "--allow-empty", "-m", "Router joint source snapshot"}
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = append(nodeSafeEnv(), "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	if err := cmd.Run(); err != nil {
		return errors.New("无法创建确定性的联合源提交")
	}
	return nil
}

func jointChecks(repo string, tree []jointTreeEntry) ([]jointCheck, error) {
	if len(tree) == 0 {
		return nil, errors.New("项目提交没有可验证文件")
	}
	byName := make(map[string]jointTreeEntry, len(tree))
	for _, item := range tree {
		byName[item.Name] = item
	}
	if item, ok := byName["scripts/verify"]; ok {
		if item.Mode != "100755" || item.Type != "blob" {
			return nil, errors.New("已跟踪 scripts/verify 必须是可执行普通文件")
		}
		checks := []jointCheck{{Cmd: "scripts/verify"}}
		if integration, exists := byName["scripts/verify-integration"]; exists {
			if integration.Mode != "100755" || integration.Type != "blob" {
				return nil, errors.New("已跟踪 scripts/verify-integration 必须是可执行普通文件")
			}
			checks = append(checks, jointCheck{Cmd: "scripts/verify-integration"})
		}
		return checks, nil
	}

	checks := []jointCheck{}
	for _, item := range tree {
		if item.Type != "blob" || item.Mode != "100644" {
			continue
		}
		dir := path.Dir(item.Name)
		if dir == "." {
			dir = ""
		}
		switch path.Base(item.Name) {
		case "go.mod":
			body, err := jointBlob(repo, item.OID)
			if err != nil || !jointGoModulePattern.Match(body) {
				return nil, errors.New("Go 模块文件格式无效")
			}
			checks = append(checks, jointCheck{Dir: dir, Cmd: "go test ./..."})
		case "package.json":
			body, err := jointBlob(repo, item.OID)
			if err != nil {
				return nil, errors.New("无法读取 package.json")
			}
			var pkg struct {
				Scripts map[string]json.RawMessage `json:"scripts"`
			}
			if json.Unmarshal(body, &pkg) != nil {
				return nil, errors.New("package.json 格式无效")
			}
			var testValue string
			if raw, exists := pkg.Scripts["test"]; exists {
				if json.Unmarshal(raw, &testValue) != nil {
					return nil, errors.New("package.json 的 test 脚本格式无效")
				}
			}
			if strings.TrimSpace(testValue) != "" {
				manager, managerErr := jointPackageManager(dir, byName)
				if managerErr != nil {
					return nil, managerErr
				}
				checks = append(checks, jointCheck{Dir: dir, Cmd: manager + " test"})
			}
		case "Cargo.toml":
			cmd := "cargo test"
			if _, ok := byName[path.Join(dir, "Cargo.lock")]; ok {
				cmd += " --locked"
			}
			checks = append(checks, jointCheck{Dir: dir, Cmd: cmd})
		case "pom.xml":
			checks = append(checks, jointCheck{Dir: dir, Cmd: "mvn -B test"})
		case "phpunit.xml", "phpunit.xml.dist":
			checks = append(checks, jointCheck{Dir: dir, Cmd: "vendor/bin/phpunit"})
		case "Makefile":
			body, err := jointBlob(repo, item.OID)
			if err != nil {
				return nil, errors.New("无法读取 Makefile")
			}
			if jointMakeTestPattern.Match(body) {
				checks = append(checks, jointCheck{Dir: dir, Cmd: "make test"})
			}
		case "pyproject.toml":
			if jointHasPythonTests(dir, tree) {
				body, err := jointBlob(repo, item.OID)
				if err != nil {
					return nil, errors.New("无法读取 pyproject.toml")
				}
				cmd := "python3 -m unittest discover -s tests"
				if bytes.Contains(body, []byte("pytest")) {
					cmd = "python3 -m pytest"
				}
				checks = append(checks, jointCheck{Dir: dir, Cmd: cmd})
			}
		case "Rakefile":
			if _, ok := byName[path.Join(dir, "Gemfile")]; ok {
				checks = append(checks, jointCheck{Dir: dir, Cmd: "bundle exec rake test"})
			}
		}
	}
	if len(checks) == 0 {
		return nil, nil
	}
	sort.Slice(checks, func(i, j int) bool {
		if checks[i].Dir == checks[j].Dir {
			return checks[i].Cmd < checks[j].Cmd
		}
		return checks[i].Dir < checks[j].Dir
	})
	for i := 1; i < len(checks); i++ {
		if checks[i] == checks[i-1] {
			checks = append(checks[:i], checks[i+1:]...)
			i--
		}
	}
	if integration, ok := byName["scripts/verify-integration"]; ok {
		if integration.Mode != "100755" || integration.Type != "blob" {
			return nil, errors.New("已跟踪 scripts/verify-integration 必须是可执行普通文件")
		}
		checks = append(checks, jointCheck{Cmd: "scripts/verify-integration"})
	}
	return checks, nil
}

func jointBlobs(repo string, tree []jointTreeEntry) (map[string][]byte, error) {
	oids := []string{}
	seen := map[string]bool{}
	for _, item := range tree {
		if item.Type != "blob" || item.Mode == "160000" {
			continue
		}
		if !seen[item.OID] {
			seen[item.OID] = true
			oids = append(oids, item.OID)
		}
	}
	if len(oids) == 0 {
		return map[string][]byte{}, nil
	}
	var input strings.Builder
	for _, oid := range oids {
		input.WriteString(oid)
		input.WriteByte('\n')
	}
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "cat-file", "--batch"}
	cmd := exec.Command("git", args...)
	cmd.Dir = repo
	cmd.Env = nodeSafeEnv()
	cmd.Stdin = strings.NewReader(input.String())
	var output jointLimitedBuffer
	output.limit = nodePacketLimit
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	data := output.buf.Bytes()
	blobs := make(map[string][]byte, len(oids))
	offset := 0
	for index := 0; index < len(oids); index++ {
		lineEnd := bytes.IndexByte(data[offset:], '\n')
		if lineEnd < 0 {
			return nil, errors.New("Git blob batch 格式无效")
		}
		header := strings.Fields(string(data[offset : offset+lineEnd]))
		offset += lineEnd + 1
		if len(header) != 3 || header[0] != oids[index] || header[1] != "blob" {
			return nil, errors.New("Git blob batch 内容不匹配")
		}
		size, parseErr := strconv.Atoi(header[2])
		if parseErr != nil || size < 0 || size > len(data)-offset-1 {
			return nil, errors.New("Git blob batch 长度无效")
		}
		blobs[oids[index]] = data[offset : offset+size]
		offset += size
		if offset >= len(data) || data[offset] != '\n' {
			return nil, errors.New("Git blob batch 分隔符无效")
		}
		offset++
	}
	if offset != len(data) {
		return nil, errors.New("Git blob batch 存在额外内容")
	}
	return blobs, nil
}

func jointVerifySnapshotTree(repo, revision string, repos []jointRepo) error {
	actual, err := jointTree(repo, revision)
	if err != nil {
		return errors.New("无法验证联合源树")
	}
	expected := map[string]jointTreeEntry{}
	for _, source := range repos {
		tree, treeErr := jointTree(source.Path, source.Base)
		if treeErr != nil {
			return errors.New("无法复核固定提交的文件树")
		}
		tree = jointFilterTree(tree, source.Omitted)
		for _, item := range tree {
			if item.Mode == "160000" {
				continue
			}
			item.Name = path.Join(source.Name, item.Name)
			expected[item.Name] = item
		}
		for _, module := range source.Modules {
			moduleTree, moduleErr := jointTree(module.Path, module.Base)
			if moduleErr != nil {
				return errors.New("无法复核固定子模块文件树")
			}
			moduleTreeSHA, hashErr := jointGitText(module.Path, "rev-parse", module.Base+"^{tree}")
			if hashErr != nil || moduleTreeSHA != module.Tree {
				return errors.New("子模块树在打包期间发生变化")
			}
			for _, item := range moduleTree {
				item.Name = path.Join(source.Name, module.Name, item.Name)
				expected[item.Name] = item
			}
		}
	}
	extra := 0
	verifySeen := false
	for _, item := range actual {
		if item.Name == "scripts/verify" {
			verifySeen = true
			extra++
			if item.Mode != "100755" || item.Type != "blob" {
				return errors.New("生成的验证入口模式无效")
			}
			body, blobErr := jointBlob(repo, item.OID)
			if blobErr != nil || !bytes.HasPrefix(body, []byte("#!/bin/sh\nset -eu\n")) {
				return errors.New("生成的验证入口内容无效")
			}
			continue
		}
		if item.Name == "scripts/agent-setup" {
			extra++
			if item.Mode != "100755" || item.Type != "blob" {
				return errors.New("生成的环境准备入口模式无效")
			}
			continue
		}
		want, ok := expected[item.Name]
		if !ok || item.Mode != want.Mode || item.Type != want.Type || item.OID != want.OID {
			return errors.New("联合源树未精确保留固定提交内容")
		}
	}
	if !verifySeen || (extra != 1 && extra != 2) || len(actual) != len(expected)+extra {
		return errors.New("联合源树包含缺失文件或额外文件")
	}
	return nil
}

func jointPackageManager(dir string, tree map[string]jointTreeEntry) (string, error) {
	managers := []string{}
	for _, candidate := range []struct{ file, command string }{
		{"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"}, {"npm-shrinkwrap.json", "npm"},
	} {
		if _, ok := tree[path.Join(dir, candidate.file)]; ok {
			managers = append(managers, candidate.command)
		}
	}
	if len(managers) > 1 {
		return "", errors.New("package.json 存在多个包管理器锁文件")
	}
	if len(managers) == 0 {
		return "npm", nil
	}
	return managers[0], nil
}

func jointHasPythonTests(dir string, tree []jointTreeEntry) bool {
	prefix := path.Join(dir, "tests")
	if dir == "" {
		prefix = "tests"
	}
	for _, item := range tree {
		if strings.HasPrefix(item.Name, prefix+"/") && strings.HasSuffix(item.Name, ".py") && item.Type == "blob" {
			return true
		}
	}
	return false
}

func jointChecksSummary(checks []jointCheck) string {
	parts := make([]string, 0, len(checks))
	for _, check := range checks {
		if check.Dir == "" {
			parts = append(parts, check.Cmd)
		} else {
			parts = append(parts, check.Dir+": "+check.Cmd)
		}
	}
	return strings.Join(parts, "; ")
}

func jointTree(repo, revision string) ([]jointTreeEntry, error) {
	if !gitRevision.MatchString(revision) {
		return nil, errors.New("提交无效")
	}
	data, err := nodeGitRaw(repo, "ls-tree", "-rz", "-r", "--full-tree", revision)
	if err != nil {
		return nil, err
	}
	return jointParseTree(data)
}

func jointParseTree(data []byte) ([]jointTreeEntry, error) {
	records := bytes.Split(data, []byte{0})
	entries := make([]jointTreeEntry, 0, len(records))
	for _, record := range records {
		if len(record) == 0 {
			continue
		}
		separator := bytes.IndexByte(record, '\t')
		if separator < 0 {
			return nil, errors.New("Git tree 格式无效")
		}
		metadata := strings.Fields(string(record[:separator]))
		if len(metadata) != 3 {
			return nil, errors.New("Git tree 格式无效")
		}
		name := string(record[separator+1:])
		if !jointSafeTreePath(name) {
			return nil, errors.New("固定提交包含不安全路径别名")
		}
		entries = append(entries, jointTreeEntry{Mode: metadata[0], Type: metadata[1], OID: metadata[2], Name: name})
	}
	return entries, nil
}

func jointValidateTree(repo string, tree []jointTreeEntry, allowGitlinks bool) error {
	caseNames := map[string]string{}
	seen := map[string]bool{}
	symlinkEntries := []jointTreeEntry{}
	for _, item := range tree {
		lower := strings.ToLower(item.Name)
		if seen[lower] {
			return errors.New("固定提交含有大小写冲突的路径别名")
		}
		seen[lower] = true
		parts := strings.Split(item.Name, "/")
		for i := range parts {
			actual := strings.Join(parts[:i+1], "/")
			folded := strings.ToLower(actual)
			if old, ok := caseNames[folded]; ok && old != actual {
				return errors.New("固定提交含有大小写冲突的路径别名")
			}
			caseNames[folded] = actual
		}
		if item.Mode == "160000" || item.Type == "commit" {
			if allowGitlinks && item.Mode == "160000" && item.Type == "commit" && gitRevision.MatchString(item.OID) {
				continue
			}
			return errors.New("固定提交含有未初始化或嵌套子模块")
		}
		if item.Mode != "100644" && item.Mode != "100755" && item.Mode != "120000" {
			return errors.New("固定提交含有不受支持的文件类型")
		}
		if item.Mode == "120000" {
			symlinkEntries = append(symlinkEntries, item)
		}
	}
	if len(symlinkEntries) > 0 {
		blobs, err := jointBlobs(repo, symlinkEntries)
		if err != nil {
			return errors.New("无法验证固定提交中的符号链接")
		}
		symlinks := make(map[string]string, len(symlinkEntries))
		for _, item := range symlinkEntries {
			body := blobs[item.OID]
			if !utf8.Valid(body) {
				return errors.New("固定提交包含无效符号链接")
			}
			symlinks[item.Name] = string(body)
		}
		for name, target := range symlinks {
			if !jointSafeLink(name, target, tree, symlinks) {
				return errors.New("固定提交包含越界或悬空符号链接")
			}
		}
	}
	return nil
}

func jointSafeTreePath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\:\x00") || !utf8.ValidString(name) {
		return false
	}
	if path.Clean(name) != name || strings.HasPrefix(name, "../") || name == ".." {
		return false
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.EqualFold(segment, ".git") || strings.HasSuffix(segment, ".") || strings.HasSuffix(segment, " ") || jointDevicePattern.MatchString(segment) {
			return false
		}
		for _, r := range segment {
			if r < 32 || r == 127 {
				return false
			}
		}
	}
	return true
}

func jointSafeLink(name, target string, tree []jointTreeEntry, symlinks map[string]string) bool {
	if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\:\x00") || !utf8.ValidString(target) {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(name), target))
	if resolved == "." {
		resolved = ""
	}
	if resolved != "" && !jointSafeTreePath(resolved) {
		return false
	}
	return jointTreePathExists(resolved, tree, symlinks, map[string]bool{})
}

func jointTreePathExists(value string, tree []jointTreeEntry, symlinks map[string]string, visiting map[string]bool) bool {
	if value == "" || value == "." {
		return true
	}
	if value == ".." || strings.HasPrefix(value, "../") || !jointSafeTreePath(value) {
		return false
	}
	parts := strings.Split(value, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		if target, ok := symlinks[prefix]; ok {
			if visiting[prefix] {
				return false
			}
			visiting[prefix] = true
			resolved := path.Clean(path.Join(path.Dir(prefix), target))
			if resolved == "." {
				resolved = ""
			}
			if i+1 < len(parts) {
				resolved = path.Join(resolved, strings.Join(parts[i+1:], "/"))
			}
			ok := jointTreePathExists(resolved, tree, symlinks, visiting)
			delete(visiting, prefix)
			return ok
		}
		if i < len(parts)-1 {
			directory := false
			for _, item := range tree {
				if strings.HasPrefix(item.Name, prefix+"/") {
					directory = true
					break
				}
			}
			if !directory {
				return false
			}
		}
	}
	for _, item := range tree {
		if item.Name == value || strings.HasPrefix(item.Name, value+"/") {
			return true
		}
	}
	return false
}

func jointBlob(repo, oid string) ([]byte, error) {
	if !regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`).MatchString(oid) {
		return nil, errors.New("Git 对象编号无效")
	}
	return nodeGitRaw(repo, "cat-file", "blob", oid)
}

func jointIsLFS(body []byte) bool {
	return bytes.HasPrefix(body, []byte("version https://git-lfs.github.com/spec/v1\n"))
}

func jointCanonical(value string) (string, error) {
	if value == "" {
		return "", errors.New("路径为空")
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", errors.New("路径不是目录")
	}
	return filepath.Clean(canonical), nil
}

func jointTarget(canonical string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(canonical)))
	return hex.EncodeToString(sum[:])
}

func jointValidRepoName(name string, readOnly bool) bool {
	if readOnly {
		if !strings.HasPrefix(name, "vendor/") {
			return false
		}
		name = strings.TrimPrefix(name, "vendor/")
	}
	if strings.Contains(name, "/") || !jointNamePattern.MatchString(name) || strings.EqualFold(name, ".git") || strings.EqualFold(name, "scripts") {
		return false
	}
	return true
}

func jointMarkAliases(repos []jointRepo) {
	seen := map[string]int{}
	for i := range repos {
		key := strings.ToLower(repos[i].Name)
		if previous, ok := seen[key]; ok {
			repos[i].Problem = "仓库目录与另一个候选发生大小写或名称冲突"
			repos[previous].Problem = "仓库目录与另一个候选发生大小写或名称冲突"
		} else {
			seen[key] = i
		}
	}
}

func jointBlockers(repos []jointRepo) []string {
	blockers := []string{}
	for _, repo := range repos {
		if repo.Problem != "" {
			name := repo.Name
			if !jointValidRepoName(repo.Name, repo.ReadOnly) {
				name = "（名称不安全）"
			}
			blockers = append(blockers, name+": "+repo.Problem)
		}
	}
	return blockers
}

func jointSortRepos(repos []jointRepo) []jointRepo {
	out := append([]jointRepo(nil), repos...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func jointGitText(repo string, args ...string) (string, error) {
	output, err := nodeGitRaw(repo, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

func jointDisplayName(repo jointRepo) string {
	if !jointValidRepoName(repo.Name, repo.ReadOnly) {
		return "（名称不安全）"
	}
	return repo.Name
}

func jointShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
