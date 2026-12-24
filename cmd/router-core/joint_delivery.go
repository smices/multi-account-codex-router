package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var jointSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var jointID = regexp.MustCompile(`^[0-9a-f]{16}$`)

const jointEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

type jointChangedPath struct {
	path    string
	oldMode string
	newMode string
	newOID  string
}

type jointReceiveRepo struct {
	plan          jointRepo
	path          string
	tree          string
	nativeTree    string
	commit        string
	exists        bool
	tags, created map[string]string
}

// jointGuard checks every changed endpoint in a synthetic snapshot diff. It
// accepts a tree or commit as tip because the local controller also checks a
// freshly written tree before it creates a candidate commit.
func jointGuard(repo, base, tip string, p *jointPlan) error {
	if p == nil || len(p.Repos) == 0 || !jointSHA.MatchString(base) || !jointSHA.MatchString(tip) {
		return errors.New("联合候选基准或仓库清单无效")
	}
	if len(p.Blockers) != 0 {
		return errors.New("联合仓库清单含有未解决阻塞项")
	}
	baseType, err := nodeGitText(repo, "cat-file", "-t", base)
	if err != nil || baseType != "commit" {
		return errors.New("联合候选基准不是提交")
	}
	tipType, err := nodeGitText(repo, "cat-file", "-t", tip)
	if err != nil || (tipType != "commit" && tipType != "tree") {
		return errors.New("联合候选版本不是提交或树")
	}
	if err = jointValidateRepos(p); err != nil {
		return err
	}
	for _, r := range p.Repos {
		for _, module := range r.Modules {
			name := r.Name + "/" + module.Name
			baseTree, baseErr := jointModuleExpandedTree(repo, base, name, module.Tree)
			tipTree, tipErr := jointModuleExpandedTree(repo, tip, name, module.Tree)
			if baseErr != nil || tipErr != nil || baseTree != module.Tree || tipTree != module.Tree {
				return fmt.Errorf("联合候选子模块树与固定版本不符: %s", name)
			}
		}
	}
	changes, err := jointDiff(repo, base, tip)
	if err != nil {
		return errors.New("无法检查联合候选差异")
	}
	for _, change := range changes {
		if err = jointValidateChangedPath(change, repo, p); err != nil {
			return err
		}
	}
	return nil
}

func jointValidateRepos(p *jointPlan) error {
	seen := map[string]bool{}
	writable := false
	for _, r := range p.Repos {
		if !jointSafePath(r.Name) || r.Name == "." || !jointSHA.MatchString(r.Base) || seen[r.Name] {
			return errors.New("联合仓库清单含有无效路径或基准")
		}
		if r.Problem != "" {
			return fmt.Errorf("联合仓库不可用: %s", r.Name)
		}
		moduleNames := map[string]bool{}
		for _, module := range r.Modules {
			if !jointSafePath(module.Name) || !jointSHA.MatchString(module.Base) || !jointSHA.MatchString(module.Tree) || moduleNames[module.Name] {
				return fmt.Errorf("联合仓库子模块清单无效: %s", r.Name)
			}
			moduleNames[module.Name] = true
		}
		for name := range moduleNames {
			for other := range moduleNames {
				if name != other && (strings.HasPrefix(name, other+"/") || strings.HasPrefix(other, name+"/")) {
					return fmt.Errorf("不支持嵌套联合子模块: %s", r.Name)
				}
			}
		}
		omittedNames := map[string]bool{}
		for _, name := range r.Omitted {
			if !r.ReadOnly || !strings.HasPrefix(r.Name, "vendor/") || (name != ".agents/skills" && name != ".claude/skills") || omittedNames[name] {
				return fmt.Errorf("联合仓库省略路径清单无效: %s", r.Name)
			}
			omittedNames[name] = true
		}
		seen[r.Name] = true
		if !r.ReadOnly && r.Problem == "" {
			writable = true
		}
	}
	if !writable {
		return errors.New("联合清单没有可修改仓库")
	}
	return nil
}

func jointSafePath(value string) bool {
	if value == "" || strings.ContainsAny(value, "\\:") || strings.HasPrefix(value, "/") || filepath.IsAbs(value) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
	if clean != value || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return false
	}
	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func jointDiff(repo, base, tip string) ([]jointChangedPath, error) {
	// --no-renames gives a separate delete and add for renames, so both names
	// pass the authorization checks below.
	raw, err := nodeGitRaw(repo, "diff", "--raw", "-z", "--no-renames", "--no-abbrev", "--no-ext-diff", "--no-textconv", base, tip, "--")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	parts := bytes.Split(raw, []byte{0})
	changes := make([]jointChangedPath, 0, len(parts)/2)
	for i := 0; i < len(parts); {
		header := string(parts[i])
		i++
		if header == "" {
			continue
		}
		if !strings.HasPrefix(header, ":") {
			return nil, errors.New("invalid raw diff record")
		}
		fields := strings.Fields(strings.TrimPrefix(header, ":"))
		if len(fields) != 5 || i >= len(parts) {
			return nil, errors.New("invalid raw diff record")
		}
		path := string(parts[i])
		i++
		if !jointSafePath(path) {
			return nil, errors.New("联合候选含有无效 Git 路径")
		}
		changes = append(changes, jointChangedPath{path: path, oldMode: fields[0], newMode: fields[1], newOID: fields[3]})
	}
	return changes, nil
}

func jointValidateChangedPath(change jointChangedPath, repo string, p *jointPlan) error {
	owners := make([]struct {
		repo jointRepo
		path string
	}, 0, 2)
	for _, r := range p.Repos {
		prefix := r.Name + "/"
		if change.path == r.Name {
			owners = append(owners, struct {
				repo jointRepo
				path string
			}{r, ""})
		} else if strings.HasPrefix(change.path, prefix) {
			owners = append(owners, struct {
				repo jointRepo
				path string
			}{r, strings.TrimPrefix(change.path, prefix)})
		}
	}
	if len(owners) == 0 {
		return fmt.Errorf("联合候选改动了仓库范围以外的路径: %s", change.path)
	}
	for _, owner := range owners {
		if owner.repo.ReadOnly || owner.repo.Problem != "" {
			return fmt.Errorf("联合候选改动了只读或不可用仓库: %s", change.path)
		}
		if owner.path == "" || !jointSafePath(owner.path) || jointProtectedPath(owner.path) {
			return fmt.Errorf("联合候选改动了受保护路径: %s", change.path)
		}
		for _, module := range owner.repo.Modules {
			modulePath := owner.repo.Name + "/" + module.Name
			if change.path == modulePath || strings.HasPrefix(change.path, modulePath+"/") || strings.HasPrefix(modulePath, change.path+"/") {
				return fmt.Errorf("联合候选改动了已固定子模块或其目录: %s", change.path)
			}
		}
	}
	if change.oldMode == "160000" || change.newMode == "160000" {
		return fmt.Errorf("联合候选改动了 Git 子模块: %s", change.path)
	}
	if change.newMode == "120000" {
		body, err := nodeGitRaw(repo, "cat-file", "blob", change.newOID)
		if err != nil || !jointSymlinkWithinRepo(string(body), owners) {
			return fmt.Errorf("联合候选含有逃出仓库的符号链接: %s", change.path)
		}
	}
	return nil
}

func jointSymlinkWithinRepo(target string, owners []struct {
	repo jointRepo
	path string
}) bool {
	if target == "" || strings.ContainsRune(target, 0) || strings.Contains(target, "\\") || filepath.IsAbs(target) || strings.HasPrefix(target, "/") {
		return false
	}
	for _, owner := range owners {
		resolved := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.FromSlash(filepath.Dir(owner.path)), filepath.FromSlash(target))))
		if resolved == ".." || strings.HasPrefix(resolved, "../") || filepath.IsAbs(resolved) {
			return false
		}
	}
	return true
}

func jointProtectedPath(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) == 0 {
		return true
	}
	for _, part := range parts {
		switch strings.ToLower(part) {
		case ".git", ".github", ".gitlab", ".circleci", ".buildkite", ".azuredevops", ".husky", "vendor":
			return true
		}
	}
	if strings.EqualFold(rel, "scripts/verify") || strings.EqualFold(rel, "scripts/agent-setup") || strings.EqualFold(rel, "scripts/verify-integration") {
		return true
	}
	base := strings.ToLower(parts[len(parts)-1])
	if strings.HasPrefix(base, "phpunit.xml") {
		return true
	}
	switch base {
	case ".gitmodules", ".gitignore", ".gitattributes", ".travis.yml", "azure-pipelines.yml", "azure-pipelines.yaml", "jenkinsfile", "buildkite.yml", "appveyor.yml", "circle.yml", "gitlab-ci.yml", ".drone.yml", "package.json", "package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "composer.json", "composer.lock", "gemfile", "gemfile.lock", "rakefile", "pom.xml", "phpunit.xml", "phpunit.xml.dist", "uv.lock", "pyproject.toml", "requirements.txt", "pipfile.lock", "poetry.lock", "go.mod", "go.sum", "cargo.toml", "cargo.lock", "makefile", "dockerfile":
		return true
	default:
		return false
	}
}

// jointReceive imports reviewed subtrees as per-repository commits. It writes
// candidate objects and refs only; it never checks out, merges or pushes them.
func jointReceive(root, id, base, tip string, bundle []byte, p *jointPlan, approvals ...*workflow) (map[string]string, error) {
	if !jointID.MatchString(id) || !jointSHA.MatchString(base) || !jointSHA.MatchString(tip) || p == nil || len(bundle) == 0 || len(bundle) > nodePacketLimit {
		return nil, errors.New("联合候选接收参数无效")
	}
	if err := jointValidateRepos(p); err != nil {
		return nil, err
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, errors.New("项目目录不可用")
	}
	canonicalRoot, err = filepath.Abs(canonicalRoot)
	if err != nil {
		return nil, errors.New("项目目录不可用")
	}
	tmp, err := os.MkdirTemp("", "router-joint-receive-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	synthetic := filepath.Join(tmp, "snapshot")
	if p.Tagged {
		if len(approvals) != 1 || approvals[0] == nil || approvals[0].ID != id || approvals[0].SHA != tip || approvals[0].Base != base || !approvals[0].jointApproved() || len(approvals[0].Jobs) != 1 {
			return nil, errJointTag
		}
		w := approvals[0]
		j := w.Jobs[0]
		if w.Spec.Plan == nil || mustJSON(p) != mustJSON(w.Spec.Plan) || clusterChecksum(bundle) != w.Checksum || j.SHA != tip || j.Parent != base || j.Phase != "passed" || !j.GitReview.valid() {
			return nil, errJointTag
		}
		if err = nodeCheckoutTag(synthetic, bundle, tip, "review", j.GitReview.Commit, j.Deps); err != nil {
			return nil, err
		}
		if err = importJointReceipt(synthetic, "final", tip, j.Deps, w.Final.GitFinal); err != nil {
			return nil, err
		}
	} else if err = nodeCheckout(synthetic, bundle, tip); err != nil {
		return nil, errors.New("联合候选 bundle 无效")
	}
	if got, e := nodeGitText(synthetic, "rev-parse", "HEAD"); e != nil || got != tip {
		return nil, errors.New("联合候选版本不符")
	}
	if got, e := nodeGitText(synthetic, "cat-file", "-t", base); e != nil || got != "commit" {
		return nil, errors.New("联合候选缺少原始基准")
	}
	if _, e := nodeGit(synthetic, "merge-base", "--is-ancestor", base, tip); e != nil {
		return nil, errors.New("联合候选不基于原始快照")
	}
	if err = jointGuard(synthetic, base, tip, p); err != nil {
		return nil, err
	}
	ref := "refs/heads/router/workflow-" + id
	items := make([]jointReceiveRepo, 0, len(p.Repos))
	for _, r := range p.Repos {
		path, e := jointResolveRepoPath(canonicalRoot, r, p)
		if e != nil {
			return nil, e
		}
		if e = jointCheckRepo(path, r); e != nil {
			return nil, e
		}
		sourceExpandedTree, e := jointSubtree(synthetic, base, r.Name)
		if e != nil {
			return nil, e
		}
		if len(r.Omitted) > 0 {
			// For a sanitized dependency, match every remaining tracked entry against
			// the original checkout. Never attempt to materialize its host-only links.
			if !r.ReadOnly {
				return nil, errors.New("可写仓库不允许省略已跟踪文件")
			}
			if err = jointVerifySnapshotTree(synthetic, base, p.Repos); err != nil {
				return nil, err
			}
			reviewed, e := jointSubtree(synthetic, tip, r.Name)
			if e != nil || reviewed != sourceExpandedTree {
				return nil, errors.New("只读依赖与送审版本不一致")
			}
			continue
		}
		originalTree, e := nodeGitText(path, "rev-parse", r.Base+"^{tree}")
		sourceTree, restoreErr := jointRestoreModules(synthetic, sourceExpandedTree, r.Modules)
		if e != nil || restoreErr != nil || originalTree != sourceTree {
			return nil, fmt.Errorf("仓库基准树与已审核快照不符: %s", r.Name)
		}
		tipExpandedTree, e := jointSubtree(synthetic, tip, r.Name)
		if e != nil {
			return nil, fmt.Errorf("联合候选缺少仓库树: %s", r.Name)
		}
		tipTree, restoreErr := jointRestoreModules(synthetic, tipExpandedTree, r.Modules)
		if restoreErr != nil {
			return nil, fmt.Errorf("联合候选子模块树与固定版本不符: %s", r.Name)
		}
		if sourceTree == tipTree {
			continue
		}
		item := jointReceiveRepo{plan: r, path: path, tree: tipExpandedTree, nativeTree: tipTree}
		if current, readErr := nodeGitText(path, "rev-parse", "--verify", ref); readErr == nil {
			parent, parentErr := nodeGitText(path, "rev-parse", current+"^1")
			currentTree, treeErr := nodeGitText(path, "rev-parse", current+"^{tree}")
			if parentErr != nil || treeErr != nil || parent != r.Base || currentTree != tipTree {
				return nil, fmt.Errorf("候选分支已存在且内容不同: %s", r.Name)
			}
			item.commit, item.exists = current, true
		}
		items = append(items, item)
	}

	// Import each changed subtree through a tiny local bundle. This copies the
	// exact reviewed tree without copying unrelated synthetic repositories or
	// touching a checkout's index or worktree.
	for i := range items {
		item := &items[i]
		if item.exists {
			continue
		}
		if err = jointImportTree(synthetic, item.path, item.tree, id, i, tmp); err != nil {
			return nil, err
		}
		item.nativeTree, err = jointRestoreModules(item.path, item.tree, item.plan.Modules)
		if err != nil {
			return nil, fmt.Errorf("无法恢复固定子模块树: %s", item.plan.Name)
		}
		item.commit, err = nodeGitText(item.path, "commit-tree", item.nativeTree, "-p", item.plan.Base, "-m", "Joint workflow "+id+" candidate")
		if err != nil || !jointSHA.MatchString(item.commit) {
			return nil, fmt.Errorf("无法创建仓库候选提交: %s", item.plan.Name)
		}
		parent, e := nodeGitText(item.path, "rev-parse", item.commit+"^1")
		gotTree, te := nodeGitText(item.path, "rev-parse", item.commit+"^{tree}")
		if e != nil || te != nil || parent != item.plan.Base || gotTree != item.nativeTree {
			return nil, fmt.Errorf("仓库候选提交与审核树不符: %s", item.plan.Name)
		}
	}

	if p.Tagged {
		for i := range items {
			if err = jointHandoffRefs(synthetic, tmp, &items[i], approvals[0]); err != nil {
				return nil, err
			}
		}
	}

	// Recheck all source state immediately before the first ref mutation.
	for _, item := range items {
		if err = jointCheckRepo(item.path, item.plan); err != nil {
			return nil, err
		}
		if current, e := nodeGitText(item.path, "rev-parse", "--verify", ref); e == nil {
			if current != item.commit {
				return nil, fmt.Errorf("候选分支已变化: %s", item.plan.Name)
			}
		} else if item.exists {
			return nil, fmt.Errorf("候选分支已变化: %s", item.plan.Name)
		}
	}

	result := make(map[string]string, len(items))
	created := make([]jointReceiveRepo, 0, len(items))
	for _, item := range items {
		if err = jointPublishRefs(&item, ref); err != nil {
			rollback := jointRollback(created)
			if rollback != nil {
				return nil, fmt.Errorf("创建候选分支失败，部分本次分支回滚失败: %w", rollback)
			}
			return nil, fmt.Errorf("创建候选分支失败: %s", item.plan.Name)
		}
		created = append(created, item)
		result[item.plan.Name] = item.commit
	}
	return result, nil
}

func jointResolveRepoPath(root string, r jointRepo, p *jointPlan) (string, error) {
	path := strings.TrimSpace(r.Path)
	if path == "" {
		if p.Aggregate {
			path = filepath.Join(root, filepath.FromSlash(r.Name))
		} else if len(p.Repos) == 1 {
			path = root
		} else {
			return "", errors.New("联合仓库路径未重新解析")
		}
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("联合仓库路径不是绝对路径: %s", r.Name)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("联合仓库链接已变化或不可用: %s", r.Name)
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("联合仓库路径不可用: %s", r.Name)
	}
	if r.Target != "" && digest(resolved) != r.Target {
		return "", fmt.Errorf("联合仓库链接目标已变化: %s", r.Name)
	}
	if p.Aggregate {
		logical := filepath.Join(root, filepath.FromSlash(r.Name))
		logicalResolved, e := filepath.EvalSymlinks(logical)
		if e != nil {
			return "", fmt.Errorf("联合仓库链接已变化: %s", r.Name)
		}
		logicalResolved, e = filepath.Abs(logicalResolved)
		if e != nil || logicalResolved != resolved {
			return "", fmt.Errorf("联合仓库链接目标已变化: %s", r.Name)
		}
	} else if len(p.Repos) != 1 || resolved != root {
		return "", errors.New("单仓库路径已变化")
	}
	return resolved, nil
}

func jointCheckRepo(path string, r jointRepo) error {
	head, err := nodeGitText(path, "rev-parse", "HEAD")
	if err != nil || head != r.Base {
		return fmt.Errorf("仓库基准已变化: %s", r.Name)
	}
	top, err := nodeGitText(path, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("无法确认仓库根目录: %s", r.Name)
	}
	top, err = filepath.EvalSymlinks(top)
	if err != nil {
		return fmt.Errorf("无法确认仓库根目录: %s", r.Name)
	}
	top, err = filepath.Abs(top)
	if err != nil || top != path {
		return fmt.Errorf("联合仓库链接不是独立 Git 仓库: %s", r.Name)
	}
	status, err := nodeGit(path, "--no-optional-locks", "-c", "core.fsmonitor=false", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		return fmt.Errorf("仓库有未提交或未跟踪改动: %s", r.Name)
	}
	for _, module := range r.Modules {
		modulePath := module.Path
		if modulePath == "" {
			modulePath = filepath.Join(path, filepath.FromSlash(module.Name))
		}
		resolved, e := filepath.EvalSymlinks(modulePath)
		if e != nil || resolved != filepath.Clean(modulePath) {
			return fmt.Errorf("子模块链接已变化: %s/%s", r.Name, module.Name)
		}
		moduleTop, e := nodeGitText(resolved, "rev-parse", "--show-toplevel")
		if e == nil {
			moduleTop, e = filepath.EvalSymlinks(moduleTop)
		}
		if e == nil {
			moduleTop, e = filepath.Abs(moduleTop)
		}
		if e != nil || moduleTop != resolved {
			return fmt.Errorf("子模块 checkout 已变化: %s/%s", r.Name, module.Name)
		}
		moduleHead, e := nodeGitText(resolved, "rev-parse", "HEAD")
		moduleTree, te := nodeGitText(resolved, "rev-parse", module.Base+"^{tree}")
		if e != nil || te != nil || moduleHead != module.Base || moduleTree != module.Tree {
			return fmt.Errorf("子模块提交或树已变化: %s/%s", r.Name, module.Name)
		}
		moduleStatus, e := nodeGit(resolved, "--no-optional-locks", "-c", "core.fsmonitor=false", "status", "--ignore-submodules=none", "--porcelain=v1", "--untracked-files=all")
		if e != nil || len(moduleStatus) != 0 {
			return fmt.Errorf("子模块有未提交或未跟踪改动: %s/%s", r.Name, module.Name)
		}
	}
	return nil
}

func jointSubtree(repo, revision, name string) (string, error) {
	entry, err := nodeGitText(repo, "rev-parse", revision+":"+name)
	if err != nil {
		return "", err
	}
	if !jointSHA.MatchString(entry) {
		return "", errors.New("mapped repository tree is missing")
	}
	typeName, err := nodeGitText(repo, "cat-file", "-t", entry)
	if err != nil || typeName != "tree" {
		return "", errors.New("mapped repository tree is missing")
	}
	return entry, nil
}

func jointModuleExpandedTree(repo, revision, name, expected string) (string, error) {
	tree, err := jointSubtree(repo, revision, name)
	if err == nil {
		return tree, nil
	}
	if expected == jointEmptyTree {
		_, objectErr := nodeGitText(repo, "rev-parse", revision+":"+name)
		if objectErr != nil {
			return jointEmptyTree, nil
		}
		return "", errors.New("empty module path unexpectedly contains an object")
	}
	return "", err
}

func jointRestoreModules(repo, expandedTree string, modules []jointModule) (string, error) {
	if len(modules) == 0 {
		return expandedTree, nil
	}
	nonEmpty := make([]jointModule, 0, len(modules))
	root := expandedTree
	for _, module := range modules {
		if module.Tree != jointEmptyTree {
			nonEmpty = append(nonEmpty, module)
		}
	}
	if len(nonEmpty) > 0 {
		matched := make(map[string]bool, len(nonEmpty))
		var err error
		root, err = jointRestoreModuleTree(repo, root, "", nonEmpty, matched)
		if err != nil {
			return "", err
		}
		for _, module := range nonEmpty {
			if !matched[module.Name] {
				return "", fmt.Errorf("pinned module is missing: %s", module.Name)
			}
		}
	}
	for _, module := range modules {
		if module.Tree != jointEmptyTree {
			continue
		}
		if _, err := nodeGitText(repo, "rev-parse", root+":"+module.Name); err == nil {
			return "", fmt.Errorf("empty pinned module path is occupied: %s", module.Name)
		}
		var err error
		root, err = jointInsertTreeEntry(repo, root, strings.Split(module.Name, "/"), jointTreeEntry{Mode: "160000", Type: "commit", OID: module.Base})
		if err != nil {
			return "", err
		}
	}
	return root, nil
}

func jointRestoreModuleTree(repo, tree, prefix string, modules []jointModule, matched map[string]bool) (string, error) {
	raw, err := nodeGitRaw(repo, "ls-tree", "-z", tree)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", errors.New("expanded repository tree is empty")
	}
	entries := make([]jointTreeEntry, 0, bytes.Count(raw, []byte{0}))
	changed := false
	for _, record := range bytes.Split(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return "", errors.New("invalid Git tree entry")
		}
		fields := strings.Fields(string(parts[0]))
		if len(fields) != 3 {
			return "", errors.New("invalid Git tree entry")
		}
		entry := jointTreeEntry{Mode: fields[0], Type: fields[1], OID: fields[2], Name: string(parts[1])}
		full := entry.Name
		if prefix != "" {
			full = prefix + "/" + full
		}
		exact := false
		for _, module := range modules {
			if full == module.Name {
				if entry.Mode != "040000" || entry.Type != "tree" || entry.OID != module.Tree {
					return "", fmt.Errorf("expanded module tree does not match pin: %s", module.Name)
				}
				entry.Mode, entry.Type, entry.OID = "160000", "commit", module.Base
				matched[module.Name], changed, exact = true, true, true
				break
			}
		}
		if !exact {
			needsWalk := false
			for _, module := range modules {
				if strings.HasPrefix(module.Name, full+"/") {
					needsWalk = true
					break
				}
			}
			if needsWalk {
				if entry.Mode != "040000" || entry.Type != "tree" {
					return "", errors.New("module ancestor is not a tree")
				}
				restored, restoreErr := jointRestoreModuleTree(repo, entry.OID, full, modules, matched)
				if restoreErr != nil {
					return "", restoreErr
				}
				if restored != entry.OID {
					entry.OID, changed = restored, true
				}
			}
		}
		entries = append(entries, entry)
	}
	if !changed {
		return tree, nil
	}
	return jointWriteTree(repo, entries)
}

func jointReadTreeEntries(repo, tree string) ([]jointTreeEntry, error) {
	raw, err := nodeGitRaw(repo, "ls-tree", "-z", tree)
	if err != nil {
		return nil, err
	}
	entries := make([]jointTreeEntry, 0, bytes.Count(raw, []byte{0}))
	for _, record := range bytes.Split(raw, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return nil, errors.New("invalid Git tree entry")
		}
		fields := strings.Fields(string(parts[0]))
		if len(fields) != 3 {
			return nil, errors.New("invalid Git tree entry")
		}
		entries = append(entries, jointTreeEntry{Mode: fields[0], Type: fields[1], OID: fields[2], Name: string(parts[1])})
	}
	return entries, nil
}

func jointWriteTree(repo string, entries []jointTreeEntry) (string, error) {
	sort.Slice(entries, func(i, j int) bool {
		left, right := entries[i].Name, entries[j].Name
		if entries[i].Mode == "040000" {
			left += "/"
		}
		if entries[j].Mode == "040000" {
			right += "/"
		}
		return bytes.Compare([]byte(left), []byte(right)) < 0
	})
	var input bytes.Buffer
	for _, entry := range entries {
		fmt.Fprintf(&input, "%s %s %s\t", entry.Mode, entry.Type, entry.OID)
		input.WriteString(entry.Name)
		input.WriteByte(0)
	}
	result, err := jointGitInput(repo, input.Bytes(), "mktree", "-z", "--missing")
	if err != nil || !jointSHA.MatchString(string(result)) {
		return "", errors.New("无法重建含固定子模块的仓库树")
	}
	return string(result), nil
}

func jointInsertTreeEntry(repo, tree string, pathParts []string, value jointTreeEntry) (string, error) {
	if len(pathParts) == 0 {
		return "", errors.New("empty tree insertion path")
	}
	entries, err := jointReadTreeEntries(repo, tree)
	if err != nil {
		return "", err
	}
	for i, entry := range entries {
		if entry.Name != pathParts[0] {
			continue
		}
		if len(pathParts) == 1 {
			return "", errors.New("tree insertion path already exists")
		}
		if entry.Mode != "040000" || entry.Type != "tree" {
			return "", errors.New("tree insertion ancestor is not a directory")
		}
		entries[i].OID, err = jointInsertTreeEntry(repo, entry.OID, pathParts[1:], value)
		if err != nil {
			return "", err
		}
		return jointWriteTree(repo, entries)
	}
	if len(pathParts) == 1 {
		value.Name = pathParts[0]
		entries = append(entries, value)
		return jointWriteTree(repo, entries)
	}
	empty, err := jointWriteTree(repo, nil)
	if err != nil {
		return "", err
	}
	child, err := jointInsertTreeEntry(repo, empty, pathParts[1:], value)
	if err != nil {
		return "", err
	}
	entries = append(entries, jointTreeEntry{Mode: "040000", Type: "tree", OID: child, Name: pathParts[0]})
	return jointWriteTree(repo, entries)
}

func jointGitInput(repo string, input []byte, args ...string) ([]byte, error) {
	full := []string{"-c", "core.hooksPath=/dev/null", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false", "-c", "user.name=JBotCoder", "-c", "user.email=worker@localhost"}
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir, cmd.Env, cmd.Stdin = repo, nodeSafeEnv(), bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, errors.New("本地 Git 对象树操作失败")
	}
	return bytes.TrimSpace(stdout.Bytes()), nil
}

func jointImportTree(synthetic, target, tree, id string, index int, tmp string) error {
	transfer, err := nodeGitText(synthetic, "commit-tree", tree, "-m", "Joint subtree transfer")
	if err != nil || !jointSHA.MatchString(transfer) {
		return errors.New("无法准备联合仓库树")
	}
	transferRef := fmt.Sprintf("refs/heads/router/joint-transfer-%s-%d-%s", id, index, randomHex(4))
	zero := strings.Repeat("0", 40)
	if _, err = nodeGit(synthetic, "update-ref", transferRef, transfer, zero); err != nil {
		return errors.New("无法准备联合仓库树")
	}
	defer nodeGit(synthetic, "update-ref", "-d", transferRef, transfer)
	bundlePath := filepath.Join(tmp, fmt.Sprintf("tree-%d.bundle", index))
	if _, err = nodeGit(synthetic, "bundle", "create", bundlePath, transferRef); err != nil {
		return errors.New("无法打包联合仓库树")
	}
	if _, err = nodeGit(target, "fetch", "--no-tags", "--no-write-fetch-head", bundlePath, transferRef); err != nil {
		return errors.New("无法导入联合仓库树")
	}
	got, err := nodeGitText(target, "cat-file", "-t", tree)
	if err != nil || got != "tree" {
		return errors.New("导入的联合仓库树无效")
	}
	return nil
}

func jointRollback(created []jointReceiveRepo) error {
	var failures []string
	for i := len(created) - 1; i >= 0; i-- {
		item := created[i]
		if len(item.created) == 0 {
			continue
		}
		var batch strings.Builder
		for ref, sha := range item.created {
			fmt.Fprintf(&batch, "delete %s %s\n", ref, sha)
		}
		if _, err := jointGitInput(item.path, []byte(batch.String()), "update-ref", "--no-deref", "--stdin"); err != nil {
			failures = append(failures, item.plan.Name)
		}
	}
	if len(failures) == 0 {
		return nil
	}
	sort.Strings(failures)
	return fmt.Errorf("无法回滚本次创建的候选分支: %s", strings.Join(failures, ", "))
}
