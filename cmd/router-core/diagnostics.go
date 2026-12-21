package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

type hookCheck struct {
	known   *bool
	command string
}

func diagnosticCommand(args []string) error {
	var accountID int
	index := 0
	for index < len(args) && args[index] == "-a" {
		if index+1 >= len(args) {
			return commandError(2, "-a 缺少账号 ID")
		}
		id, err := parseAccountID(args[index+1], "-a")
		if err != nil {
			return err
		}
		accountID = id
		index += 2
	}
	args = args[index:]
	if len(args) == 0 {
		return commandError(2, "缺少诊断命令")
	}
	if accountID != 0 && args[0] != "doctor" {
		return commandError(2, "此命令不使用账号")
	}
	switch args[0] {
	case "doctor":
		return doctorCommand(args[1:], accountID)
	case "hooks":
		return hooksCommand(args[1:])
	case "security":
		if len(args) != 2 || args[1] != "doctor" {
			return commandError(2, "用法: security doctor")
		}
		return securityDoctor()
	case "context":
		if len(args) != 2 {
			return commandError(2, "用法: context doctor|inventory")
		}
		switch args[1] {
		case "doctor":
			return contextDoctor()
		case "inventory":
			return contextInventory()
		default:
			return commandError(2, "用法: context doctor|inventory")
		}
	case "runners":
		if len(args) == 1 {
			return runnersCommand(false)
		}
		if len(args) == 2 && args[1] == "--save-baseline" {
			return runnersCommand(true)
		}
		return commandError(2, "用法: runners [--save-baseline]")
	default:
		return commandError(2, "未知诊断命令: "+args[0])
	}
}

func doctorCommand(args []string, accountID int) error {
	all, syncHooks := false, false
	for _, arg := range args {
		switch arg {
		case "--all":
			all = true
		case "--sync-hooks":
			syncHooks = true
		default:
			return commandError(2, "doctor 不接受参数: "+arg)
		}
	}
	if all && accountID > 0 {
		return commandError(2, "--all 与 -a 不能同时使用")
	}
	if !regular(accountConfigPath()) {
		return errors.New("未初始化 Router")
	}
	cfg, registered, err := readAccountConfig()
	if err != nil {
		return err
	}
	if len(registered) == 0 {
		return errors.New("未配置账号")
	}
	defaultID := defaultAccountID(registered)
	if account, ok := accountByID(registered, defaultID); !ok || account.Paused {
		defaultID = 0
	}
	accounts := registered
	if !all {
		selected := accountID
		if selected == 0 {
			selected = defaultID
		}
		if selected == 0 {
			usable := routingRouterAccounts(registered)
			if len(usable) == 0 {
				return errors.New("无可用账号")
			}
			position, _ := exactJSONInt(cfg["last_used"])
			if position < 0 {
				position = 0
			}
			selected = usable[position%len(usable)].ID
		}
		account, ok := accountByID(registered, selected)
		if !ok {
			return errors.New("指定账号不存在")
		}
		accounts = []routerAccount{account}
	}
	source := filepath.Join(sharedHome(), "hooks.json")
	if syncHooks {
		if !all {
			return errors.New("同步需要 --all --sync-hooks")
		}
		err := withConfigLock(func() error {
			homes := make([]string, 0, len(accounts))
			for _, account := range accounts {
				homes = append(homes, account.Home)
			}
			return syncHookLinks(homes, source)
		})
		if err != nil {
			return err
		}
	}
	_, codexErr := exec.LookPath("codex")
	_, rtkErr := exec.LookPath("rtk")
	fmt.Println("Codex", presence(codexErr), "· RTK", presence(rtkErr), "· 默认账号", defaultStatus(defaultID))
	if lexists(source) {
		if err := validateHooksFile(source); err != nil {
			return err
		}
	}
	ok := codexErr == nil
	sharedItems, err := routerSharedItems()
	if err != nil && !routerSharedDisabled() {
		return err
	}
	for _, account := range accounts {
		home := account.Home
		var problems []string
		if account.Paused {
			fmt.Printf("账号 #%d 已暂停路由\n", account.ID)
		}
		info, err := os.Stat(home)
		if err != nil || !info.IsDir() {
			problems = append(problems, "目录缺失")
		}
		if !regular(filepath.Join(home, "auth.json")) {
			problems = append(problems, "无本地授权文件")
		}
		data, err := os.ReadFile(filepath.Join(home, "config.toml"))
		if err != nil {
			problems = append(problems, "配置缺失或格式错误")
		} else if parsed, parseErr := parseTOML(string(data)); parseErr != nil {
			problems = append(problems, "配置缺失或格式错误")
		} else if parsed["sandbox_mode"] == "danger-full-access" && parsed["approval_policy"] == "never" {
			fmt.Println("提示：本地配置为完全访问且不请求审批")
		}
		if !routerSharedDisabled() {
			hooks := filepath.Join(home, "hooks.json")
			if info, err := os.Lstat(hooks); err == nil && info.Mode()&os.ModeSymlink != 0 {
				if _, err := os.Stat(hooks); errors.Is(err, os.ErrNotExist) {
					problems = append(problems, "Hooks 链接失效")
				}
			}
			for _, name := range append(sharedItems, "hooks.json") {
				shared, local := filepath.Join(sharedHome(), name), filepath.Join(home, name)
				if name == "AGENTS.md" {
					if info, err := os.Lstat(local); err == nil && info.Mode().IsRegular() {
						continue
					}
				}
				if _, err := os.Stat(shared); err == nil {
					if !sameFile(local, shared) {
						if name == "hooks.json" {
							problems = append(problems, "Hooks 不一致")
						} else {
							problems = append(problems, "共享项不一致")
						}
					}
				}
			}
		}
		problems = uniqueStrings(problems)
		status := "OK"
		if len(problems) > 0 {
			status = strings.Join(problems, "、")
			ok = false
		}
		fmt.Printf("账号 #%d %s\n", account.ID, status)
	}
	if !ok {
		return commandError(1, "账号诊断未通过")
	}
	return nil
}

func presence(err error) string {
	if err == nil {
		return "OK"
	}
	return "缺失"
}

func defaultStatus(id int) string {
	if id > 0 {
		return "已设置"
	}
	return "未设置"
}

func sameFile(a, b string) bool {
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

func validateHooksFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("缺少共享 Hooks 常规文件")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0022 != 0 {
		return errors.New("共享 Hooks 权限不安全")
	}
	data, err := readMap(path)
	if err != nil {
		return err
	}
	hooks := obj(data["hooks"])
	if len(hooks) == 0 {
		return errors.New("共享 Hooks 无效")
	}
	for _, rawGroups := range hooks {
		groups, ok := rawGroups.([]any)
		if !ok || len(groups) == 0 {
			return errors.New("Hook 事件格式错误")
		}
		for _, rawGroup := range groups {
			group, ok := rawGroup.(map[string]any)
			if !ok {
				return errors.New("Hook 配置无效")
			}
			items, ok := group["hooks"].([]any)
			if !ok || len(items) == 0 {
				return errors.New("Hook 配置无效")
			}
			for _, rawItem := range items {
				item, ok := rawItem.(map[string]any)
				if !ok || str(item["type"]) == "" {
					return errors.New("Hook 配置无效")
				}
				if str(item["type"]) == "command" {
					command, ok := item["command"].(string)
					if !ok || strings.TrimSpace(command) == "" {
						return errors.New("Hook 配置无效")
					}
				}
			}
		}
	}
	return nil
}

func syncHookLinks(homes []string, source string) error {
	if routerSharedDisabled() {
		return errors.New("共享已禁用")
	}
	if err := validateHooksFile(source); err != nil {
		return err
	}
	var missing []string
	for _, home := range homes {
		info, err := os.Lstat(home)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("账号目录缺失或为符号链接")
		}
		target := filepath.Join(home, "hooks.json")
		if lexists(target) {
			info, err := os.Stat(target)
			if err != nil || !info.Mode().IsRegular() || !sameFile(target, source) {
				return errors.New("存在独立或失效的 Hooks，未覆盖")
			}
		} else {
			missing = append(missing, target)
		}
	}
	for _, target := range missing {
		if err := os.Symlink(source, target); err != nil {
			return err
		}
	}
	fmt.Printf("新增 Hooks 链接 %d，未更改信任状态\n", len(missing))
	return nil
}

func diagnosticDoctorAll() error { return doctorCommand([]string{"--all"}, 0) }

func hooksCommand(args []string) error {
	if len(args) != 1 {
		return commandError(2, "用法: hooks list|doctor|test|sync")
	}
	action := args[0]
	if action == "sync" {
		return doctorCommand([]string{"--all", "--sync-hooks"}, 0)
	}
	if action != "list" && action != "doctor" && action != "test" {
		return commandError(2, "用法: hooks list|doctor|test|sync")
	}
	source := filepath.Join(sharedHome(), "hooks.json")
	if err := validateHooksFile(source); err != nil {
		return err
	}
	data, err := readMap(source)
	if err != nil {
		return err
	}
	hooks := obj(data["hooks"])
	var total, failures, unknown int
	for eventRaw, rawGroups := range hooks {
		event := eventRaw
		if !isAlphanumeric(event) {
			event = "未识别事件"
		}
		groups, _ := rawGroups.([]any)
		seen := map[string]bool{}
		for _, rawGroup := range groups {
			group := obj(rawGroup)
			items := list(group["hooks"])
			for _, rawItem := range items {
				item := obj(rawItem)
				total++
				command, _ := item["command"].(string)
				key := str(group["matcher"]) + "\x00" + command
				known := hookExecutable(command)
				duplicate := str(item["type"]) == "command" && seen[key]
				if str(item["type"]) == "command" {
					seen[key] = true
				}
				if known != nil && !*known || duplicate {
					failures++
				}
				if known == nil {
					unknown++
				}
				if action == "list" || (known != nil && !*known) || duplicate {
					note := "需人工核对"
					if duplicate {
						note = "重复"
					} else if known != nil && *known {
						note = "可执行"
					} else if known != nil {
						note = "不可执行"
					}
					fmt.Println(event, total, note)
				}
			}
		}
	}
	fmt.Printf("共享 Hooks %d 项，异常 %d 项，需人工核对 %d 项。未运行命令或更改信任。\n", total, failures, unknown)
	if action == "doctor" {
		if err := diagnosticDoctorAll(); err != nil {
			return err
		}
	}
	if failures > 0 {
		return commandError(1, "Hooks 检查未通过")
	}
	return nil
}

func isAlphanumeric(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func hookExecutable(command string) *bool {
	words, ok := splitHookCommand(command)
	if !ok || len(words) == 0 {
		return boolPointer(false)
	}
	first := words[0]
	if containsString([]string{":", "if", "case", "for", "set", "exec", "export"}, first) || strings.Contains(first, "=") || strings.Contains(first, "$ ") || strings.Contains(first, "$") {
		return nil
	}
	if strings.HasPrefix(first, "~/") {
		first = filepath.Join(homeDir(), strings.TrimPrefix(first, "~/"))
	}
	path, err := exec.LookPath(first)
	if err != nil {
		return boolPointer(false)
	}
	base := filepath.Base(path)
	if containsString([]string{"sh", "bash", "zsh", "env", "python", "python3", "node"}, base) {
		return nil
	}
	return boolPointer(true)
}

func boolPointer(value bool) *bool { return &value }

func splitHookCommand(command string) ([]string, bool) {
	var words []string
	var current strings.Builder
	quote := rune(0)
	escaped := false
	started := false
	for _, r := range command {
		if escaped {
			current.WriteRune(r)
			escaped, started = false, true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped, started = true, true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote, started = r, true
			continue
		}
		if unicode.IsSpace(r) {
			if started {
				words = append(words, current.String())
				current.Reset()
				started = false
			}
			continue
		}
		current.WriteRune(r)
		started = true
	}
	if escaped || quote != 0 {
		return nil, false
	}
	if started {
		words = append(words, current.String())
	}
	return words, true
}

func securityDoctor() error {
	if !regular(accountConfigPath()) {
		return errors.New("未初始化 Router")
	}
	_, accounts, err := readAccountConfig()
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		return errors.New("没有登记账号")
	}
	alerts := 0
	for _, account := range accounts {
		var checks []string
		data, err := os.ReadFile(filepath.Join(account.Home, "config.toml"))
		if err != nil {
			checks = append(checks, "配置不可读")
		} else if config, err := parseTOML(string(data)); err != nil {
			checks = append(checks, "配置不可读")
		} else {
			if config["sandbox_mode"] == "danger-full-access" {
				checks = append(checks, "完全访问")
			}
			if config["approval_policy"] == "never" {
				checks = append(checks, "不请求审批")
			}
			if obj(config["sandbox_workspace_write"])["network_access"] == true {
				checks = append(checks, "工作区沙箱可联网")
			}
			auth := filepath.Join(account.Home, "auth.json")
			if !regular(auth) {
				checks = append(checks, "无本地凭据文件")
			} else if info, err := os.Stat(auth); err != nil || info.Mode().Perm()&0077 != 0 {
				checks = append(checks, "凭据文件权限过宽")
			}
		}
		status := "未发现上述风险"
		if len(checks) > 0 {
			status = strings.Join(checks, "、")
		}
		fmt.Printf("账号 #%d %s\n", account.ID, status)
		alerts += len(checks)
	}
	fmt.Println("只检查本机账号的静态配置，不代表最终生效的沙箱、网络策略或模型授权。")
	if alerts > 0 {
		return commandError(1, "安全配置检查发现风险")
	}
	return nil
}

func contextInventory() error {
	data, err := os.ReadFile(filepath.Join(sharedHome(), "config.toml"))
	if err != nil {
		return err
	}
	config, err := parseTOML(string(data))
	if err != nil {
		return err
	}
	for _, section := range []string{"mcp_servers", "model_providers"} {
		items, ok := config[section].(map[string]any)
		if !ok && config[section] != nil {
			return errors.New("配置格式异常")
		}
		fmt.Println(section, len(items))
		keys := make([]string, 0, len(items))
		for name := range items {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			if !isPrintable(name) {
				continue
			}
			item, ok := items[name].(map[string]any)
			if !ok {
				continue
			}
			status := "已配置"
			if enabled, ok := item["enabled"].(bool); ok && !enabled {
				status = "已禁用"
			}
			label := name
			if len([]rune(label)) > 64 {
				label = string([]rune(label)[:64])
			}
			fmt.Println(" ", label, status)
		}
	}
	fmt.Println("仅显示共享配置登记状态，未连接服务或读取凭据文件")
	return nil
}

func isPrintable(value string) bool {
	for _, r := range value {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func contextDoctor() error {
	root, err := projectRoot()
	if err != nil {
		return err
	}
	configPath := os.Getenv("CODEX_HOME")
	if configPath == "" {
		configPath = sharedHome()
	}
	config := map[string]any{}
	if data, err := os.ReadFile(filepath.Join(configPath, "config.toml")); err == nil {
		parsed, err := parseTOML(string(data))
		if err != nil {
			return err
		}
		config = parsed
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	limit := 32768
	if value, ok := exactJSONInt(config["project_doc_max_bytes"]); ok {
		limit = value
	}
	names := []string{"AGENTS.override.md", "AGENTS.md"}
	if raw, exists := config["project_doc_fallback_filenames"]; exists {
		fallback, ok := raw.([]any)
		if !ok {
			return errors.New("配置格式异常")
		}
		for _, item := range fallback {
			name, ok := item.(string)
			if !ok {
				return errors.New("配置格式异常")
			}
			names = append(names, name)
		}
	}
	namePriority := map[string]int{}
	for index, name := range names {
		if _, exists := namePriority[name]; !exists {
			namePriority[name] = index
		}
	}
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	stdout, err := cmd.Output()
	if err != nil {
		return errors.New("需要可用的 Git 工作区或提交")
	}
	type doc struct {
		priority int
		size     int64
	}
	docs := map[string]doc{}
	for _, raw := range bytesSplitNul(stdout) {
		if raw == "" {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(raw))
		priority, ok := namePriority[filepath.Base(path)]
		if !ok {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() == 0 {
			continue
		}
		parent := filepath.Dir(path)
		candidate := doc{priority: priority, size: info.Size()}
		if current, exists := docs[parent]; !exists || candidate.priority < current.priority || candidate.priority == current.priority && candidate.size < current.size {
			docs[parent] = candidate
		}
	}
	sizes := make([]int64, 0, len(docs))
	for parent := range docs {
		var total int64
		for current := parent; ; current = filepath.Dir(current) {
			if entry, exists := docs[current]; exists {
				total += entry.size
			}
			if current == root || filepath.Dir(current) == current {
				break
			}
		}
		sizes = append(sizes, total)
	}
	var longest int64
	over := 0
	for _, size := range sizes {
		if size > longest {
			longest = size
		}
		if size > int64(limit) {
			over++
		}
	}
	fmt.Printf("指令目录 %d，最长路径合计 %d 字节，预算 %d，超限 %d\n", len(docs), longest, limit, over)
	if len(docs) == 0 {
		fmt.Println("未找到项目级指令")
	}
	if over > 0 {
		return commandError(1, "项目指令超过预算")
	}
	return nil
}

func bytesSplitNul(data []byte) []string {
	parts := strings.Split(string(data), "\x00")
	return parts
}

func projectRoot() (string, error) {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	output, err := cmd.Output()
	if err != nil {
		return "", errors.New("需要可用的 Git 工作区或提交")
	}
	return filepath.Abs(strings.TrimSpace(string(output)))
}

func validateHubURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("Hub 必须使用 HTTPS 或本机回环地址")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && containsString([]string{"localhost", "127.0.0.1", "::1"}, strings.ToLower(u.Hostname()))) {
		return nil, errors.New("Hub 必须使用 HTTPS 或本机回环地址")
	}
	return u, nil
}

type hubCall func(path string, body M) (M, error)

var hubAPICallFactory = hubAPICall

func hubAPICall() (hubCall, error) {
	settingsPath := filepath.Join(homeDir(), ".hapi", "settings.json")
	settings, err := readMap(settingsPath)
	if err != nil {
		return nil, err
	}
	apiURL, ok := settings["apiUrl"].(string)
	if !ok {
		return nil, errors.New("Hub 必须使用 HTTPS 或本机回环地址")
	}
	u, err := validateHubURL(apiURL)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(u.String(), "/") + "/api/"
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	token, ok := settings["cliApiToken"].(string)
	if !ok || token == "" {
		return nil, errors.New("Hub CLI 凭据缺失")
	}
	var bearer string
	call := func(path string, body M) (M, error) {
		var reader io.Reader
		if body != nil {
			payload, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			reader = strings.NewReader(string(payload))
		}
		request, err := http.NewRequest(http.MethodGet, base+path, reader)
		if err != nil {
			return nil, err
		}
		if body != nil {
			request.Method = http.MethodPost
			request.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return nil, fmt.Errorf("Hub 响应状态异常: %d", response.StatusCode)
		}
		var result M
		if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&result); err != nil {
			return nil, err
		}
		return result, nil
	}
	auth, err := call("auth", M{"accessToken": token})
	if err != nil {
		return nil, err
	}
	bearer, ok = auth["token"].(string)
	if !ok || bearer == "" {
		return nil, errors.New("Hub 认证未返回访问令牌")
	}
	return call, nil
}

func runnersCommand(saveBaseline bool) error {
	call, err := hubAPICallFactory()
	if err != nil {
		return err
	}
	machineResponse, err := call("machines", nil)
	if err != nil {
		return err
	}
	machines, ok := machineResponse["machines"].([]any)
	if !ok || len(machines) == 0 {
		return errors.New("Hub 没有在线 Runner")
	}
	baselinePath := dataPath("runner-baseline.json")
	expected := M{}
	if lexists(baselinePath) {
		expected, err = readMap(baselinePath)
		if err != nil {
			return err
		}
	}
	snapshot := M{}
	type rootCheck struct{ machine, root string }
	checks := []rootCheck{}
	machineRows := make([]M, 0, len(machines))
	for _, raw := range machines {
		machine := obj(raw)
		metadata := obj(machine["metadata"])
		id, ok := machine["id"].(string)
		if !ok || id == "" || id == "." || id == ".." {
			return errors.New("Runner 元数据格式错误")
		}
		roots := []string{}
		if rawRoots, exists := metadata["workspaceRoots"]; exists && rawRoots != nil {
			items, ok := rawRoots.([]any)
			if !ok {
				return errors.New("Runner 元数据格式错误")
			}
			for _, rawRoot := range items {
				root, ok := rawRoot.(string)
				if !ok || root == "" {
					return errors.New("Runner 元数据格式错误")
				}
				roots = append(roots, root)
			}
		}
		hashes := make([]string, 0, len(roots))
		for _, root := range roots {
			hashes = append(hashes, digest(root))
			checks = append(checks, rootCheck{id, root})
		}
		sort.Strings(hashes)
		snapshot[digest(id)] = stringSliceAny(hashes)
		machineRows = append(machineRows, M{"id": id, "roots": hashes})
	}
	results := map[rootCheck]bool{}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, check := range checks {
		check := check
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			path := "machines/" + url.PathEscape(check.machine) + "/list-directory"
			response, err := call(path, M{"path": check.root, "includeHidden": false})
			passed := err == nil && response["success"] == true
			mu.Lock()
			results[check] = passed
			mu.Unlock()
		}()
	}
	wg.Wait()
	okay := true
	for _, row := range machineRows {
		id := str(row["id"])
		hashes := list(snapshot[digest(id)])
		count := len(hashes)
		readable := 0
		for check, passed := range results {
			if check.machine == id && passed {
				readable++
			}
		}
		lost, err := missingBaselineRoots(expected[digest(id)], hashes)
		if err != nil {
			return err
		}
		fmt.Printf("Runner %s 在线，可浏览 %d/%d，缺少 %d 个预期目录\n", digest(id)[:8], readable, count, lost)
		if count == 0 || count != readable || lost > 0 {
			okay = false
		}
	}
	for key := range expected {
		if _, exists := snapshot[key]; !exists {
			fmt.Printf("Runner %s 离线\n", truncate8(key))
			okay = false
		}
	}
	if saveBaseline {
		if !okay {
			return commandError(1, "检测未通过，保留原基线")
		}
		if err := writeMap(baselinePath, snapshot); err != nil {
			return err
		}
		fmt.Println("已保存匿名机器和目录基线")
	} else if len(expected) == 0 {
		fmt.Println("尚未设置基线，无法判断离线机器和缺失目录")
	}
	if !okay {
		return commandError(1, "Runner 检查未通过")
	}
	return nil
}

func stringSliceAny(values []string) []any {
	result := make([]any, len(values))
	for index, value := range values {
		result[index] = value
	}
	return result
}

func missingBaselineRoots(raw any, current []any) (int, error) {
	if raw == nil {
		return 0, nil
	}
	previous, ok := raw.([]any)
	if !ok {
		return 0, errors.New("Runner 基线格式错误")
	}
	currentSet := map[string]bool{}
	for _, item := range current {
		if value, ok := item.(string); ok {
			currentSet[value] = true
		}
	}
	previousSet := map[string]bool{}
	for _, item := range previous {
		value, ok := item.(string)
		if !ok {
			return 0, errors.New("Runner 基线格式错误")
		}
		previousSet[value] = true
	}
	lost := 0
	for value := range previousSet {
		if !currentSet[value] {
			lost++
		}
	}
	return lost, nil
}

func truncate8(value string) string {
	if len(value) > 8 {
		return value[:8]
	}
	return value
}
