package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var workflowEvidencePrivatePath = regexp.MustCompile(`(?i)(/Users/|/home/|bearer |://[^ ]+@|[\w-]{40,})`)
var workflowDependencyFingerprintPattern = regexp.MustCompile(`^env-v1:[0-9a-f]{64}$`)

const workflowEvidenceRedacted = "审查证据可能含敏感信息，已隐藏"

func workflowDependencyFingerprintValid(value string) bool {
	return value == "offline-fixture-v1" || workflowDependencyFingerprintPattern.MatchString(value)
}

func workflowCriteria(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		out := make([]string, 0, len(values))
		for _, value := range values {
			if criterion, ok := value.(string); ok {
				out = append(out, criterion)
			}
		}
		return out
	default:
		return nil
	}
}

func nodeWorkflowReviewPrompt(goal string, criteria []string) string {
	prompt := "仅只读审查 git diff HEAD^ HEAD 的改动，核对以下需求，不修改代码。未满足需求或无法确认时 pass=false，禁止返回机密信息。\n" + goal
	if len(criteria) == 0 {
		return prompt
	}
	return prompt + "\n\n逐条查阅相关实现、调用方和测试断言。可以只读检索整个快照，按条件分批核对，不要在只看完部分文件时提前结束。有具体缺陷时标为 failed 并指出位置。每条只输出 passed、failed 或 unverified，并提供基于当前候选的简短证据；无法从代码或验证结果确认时必须是 unverified。不要合并条件，也不要遗漏条件：\n" + mustJSON(criteria)
}

func nodeWorkflowReviewSchema(criteria []string) M {
	required := []any{"pass", "findings"}
	properties := M{
		"pass": M{"type": "boolean"},
		"findings": M{"type": "array", "items": M{
			"type": "object", "additionalProperties": false,
			"required": []any{"severity", "detail"},
			"properties": M{
				"severity": M{"type": "string", "enum": []any{"critical", "high", "medium", "low"}},
				"detail":   M{"type": "string"},
			},
		}},
	}
	if len(criteria) > 0 {
		required = append(required, "checks")
		properties["checks"] = M{"type": "array", "minItems": len(criteria), "maxItems": len(criteria), "items": M{
			"type": "object", "additionalProperties": false,
			"required": []any{"criterion", "status", "evidence"},
			"properties": M{
				"criterion": M{"type": "string", "enum": workflowAnyStrings(criteria)},
				"status":    M{"type": "string", "enum": []any{"passed", "failed", "unverified"}},
				"evidence":  M{"type": "string", "maxLength": 1000},
			},
		}}
	}
	return M{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
}

func workflowAnyStrings(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func nodeWorkflowReview(report M, criteria []string, sha string, verified bool) (bool, []any, []workflowCheck, error) {
	passed, findings, err := nodeValidateReview(report)
	if err != nil || len(criteria) == 0 {
		return passed, findings, nil, err
	}
	checks := nodeWorkflowChecks(criteria, report["checks"], sha, verified)
	for _, check := range checks {
		if check.Status != "passed" {
			passed = false
		}
	}
	return passed, findings, checks, nil
}

func nodeWorkflowSyntheticChecks(criteria []string, sha, evidence string) []workflowCheck {
	if len(criteria) == 0 {
		return nil
	}
	raw := make([]any, 0, len(criteria))
	for _, criterion := range criteria {
		raw = append(raw, M{"criterion": criterion, "status": "passed", "evidence": evidence})
	}
	return nodeWorkflowChecks(criteria, raw, sha, true)
}

func nodeWorkflowChecks(criteria []string, raw any, sha string, verified bool) []workflowCheck {
	items := workflowRawChecks(raw)
	byCriterion := map[string][]M{}
	for _, item := range items {
		criterion := str(item["criterion"])
		byCriterion[criterion] = append(byCriterion[criterion], item)
	}
	out := make([]workflowCheck, 0, len(criteria))
	for _, criterion := range criteria {
		check := workflowCheck{Criterion: criterion, SHA: sha, Status: "unverified", Evidence: "未提供该条件的可核实证据"}
		if !gitRevision.MatchString(sha) {
			check.SHA = ""
			check.Evidence = "候选提交编号无效，条件未验证"
		} else if !verified {
			check.Evidence = "完整验证未通过，条件未验证"
		} else if candidates := byCriterion[criterion]; len(candidates) == 1 {
			candidate := candidates[0]
			status := str(candidate["status"])
			evidence := workflowSafeEvidence(str(candidate["evidence"]))
			if (status == "passed" || status == "failed" || status == "unverified") && evidence != "" && evidence != workflowEvidenceRedacted {
				check.Status = status
				check.Evidence = "完整验证已通过；" + evidence
			} else if evidence == workflowEvidenceRedacted {
				check.Evidence = "审查证据可能含敏感信息，已隐藏，条件未验证"
			} else {
				check.Evidence = "审查未提供有效证据，条件未验证"
			}
		} else if len(byCriterion[criterion]) > 1 {
			check.Evidence = "审查重复报告该条件，条件未验证"
		}
		out = append(out, check)
	}
	return out
}

func workflowRawChecks(raw any) []M {
	switch values := raw.(type) {
	case []workflowCheck:
		out := make([]M, 0, len(values))
		for _, value := range values {
			out = append(out, M{"criterion": value.Criterion, "sha": value.SHA, "status": value.Status, "evidence": value.Evidence})
		}
		return out
	case []any:
		out := make([]M, 0, len(values))
		for _, value := range values {
			if item := obj(value); item != nil {
				out = append(out, item)
			}
		}
		return out
	default:
		return nil
	}
}

func workflowStoredChecks(criteria []string, raw any, sha string) []workflowCheck {
	items := workflowRawChecks(raw)
	byCriterion := map[string][]M{}
	for _, item := range items {
		byCriterion[str(item["criterion"])] = append(byCriterion[str(item["criterion"])], item)
	}
	out := make([]workflowCheck, 0, len(criteria))
	for _, criterion := range criteria {
		check := workflowCheck{Criterion: criterion, SHA: sha, Status: "unverified", Evidence: "未提供该条件的可核实证据"}
		candidates := byCriterion[criterion]
		if len(candidates) == 1 {
			candidate := candidates[0]
			status, evidence := str(candidate["status"]), workflowSafeEvidence(str(candidate["evidence"]))
			candidateSHA := str(candidate["sha"])
			if candidateSHA == sha && gitRevision.MatchString(sha) && (status == "passed" || status == "failed" || status == "unverified") && evidence != "" && evidence != workflowEvidenceRedacted {
				check.Status, check.Evidence = status, evidence
			} else if evidence == workflowEvidenceRedacted {
				check.Evidence = "审查证据可能含敏感信息，已隐藏，条件未验证"
			} else {
				check.Evidence = "验收证据与候选提交不匹配，条件未验证"
			}
		} else if len(candidates) > 1 {
			check.Evidence = "审查重复报告该条件，条件未验证"
		}
		out = append(out, check)
	}
	return out
}

func workflowSafeEvidence(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		return ""
	}
	if nodeSecretPattern.MatchString(value) || workflowEvidencePrivatePath.MatchString(value) {
		return workflowEvidenceRedacted
	}
	var clean strings.Builder
	for _, r := range value {
		if r >= 0x20 && r != 0x7f {
			clean.WriteRune(r)
		}
		if clean.Len() >= 240 {
			break
		}
	}
	return clean.String()
}

func workflowStoredFindings(raw any) []workflowFinding {
	items, ok := raw.([]workflowFinding)
	if ok {
		out := make([]workflowFinding, 0, len(items))
		for _, item := range items {
			out = append(out, workflowFinding{Severity: item.Severity, Detail: workflowSafeEvidence(item.Detail)})
		}
		return out
	}
	values, ok := raw.([]any)
	if !ok {
		return nil
	}
	if len(values) > 10 {
		values = values[:10]
	}
	out := make([]workflowFinding, 0, len(values))
	for _, value := range values {
		item := obj(value)
		if item == nil {
			continue
		}
		severity := str(item["severity"])
		if severity != "critical" && severity != "high" && severity != "medium" && severity != "low" {
			severity = ""
		}
		detail := workflowSafeEvidence(str(item["detail"]))
		if detail != "" {
			out = append(out, workflowFinding{Severity: severity, Detail: detail})
		}
	}
	return out
}

func workflowFeedback(findings []workflowFinding, checks []workflowCheck) []string {
	out := make([]string, 0, len(findings))
	for _, finding := range findings {
		if detail := workflowSafeEvidence(finding.Detail); detail != "" {
			out = append(out, detail)
		}
	}
	for _, check := range checks {
		if check.Status == "passed" {
			continue
		}
		status := check.Status
		if status != "failed" && status != "unverified" {
			status = "unverified"
		}
		detail := workflowSafeEvidence("验收条件" + status + "：" + check.Criterion + "；原因：" + check.Evidence)
		if detail != "" {
			out = append(out, detail)
		}
	}
	return out
}

var workflowEnvironmentFiles = func() []string {
	files := []string{
		"scripts/agent-setup", "scripts/verify", "uv.lock", "pyproject.toml", "requirements.txt", "Pipfile.lock", "poetry.lock",
		"go.mod", "go.sum", "Cargo.toml", "Cargo.lock",
	}
	for _, dir := range []string{"", "frontend", "web", "backend", "api", "server", "workbench-ui"} {
		prefix := ""
		if dir != "" {
			prefix = dir + "/"
		}
		for _, name := range []string{"package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock"} {
			files = append(files, prefix+name)
		}
	}
	return files
}()

func workflowHasEnvironmentFile(files map[string]bool, name string) bool {
	for path, present := range files {
		if present && filepath.Base(path) == name {
			return true
		}
	}
	return false
}

func nodeEnvironmentFingerprint(repo string, offline bool, method string) (string, error) {
	if offline {
		return "offline-fixture-v1", nil
	}
	h := sha256.New()
	_, _ = io.WriteString(h, "router-workflow-environment-v1\x00"+method+"\x00")
	files := map[string]bool{}
	for _, name := range workflowEnvironmentFiles {
		path := filepath.Join(repo, filepath.FromSlash(name))
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !within(repo, path) || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("依赖或准备文件不是普通文件")
		}
		files[name] = true
	}
	for _, name := range workflowEnvironmentFiles {
		if !files[name] {
			continue
		}
		path := filepath.Join(repo, filepath.FromSlash(name))
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		fileHash := sha256.New()
		_, copyErr := io.Copy(fileHash, file)
		closeErr := file.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		_, _ = io.WriteString(h, name+"\x00")
		_, _ = h.Write(fileHash.Sum(nil))
	}
	tools := []string{"git"}
	if workflowHasEnvironmentFile(files, "package-lock.json") {
		tools = append(tools, "node", "npm")
	}
	if workflowHasEnvironmentFile(files, "pnpm-lock.yaml") {
		tools = append(tools, "node", "pnpm")
	}
	if workflowHasEnvironmentFile(files, "yarn.lock") {
		tools = append(tools, "node", "yarn")
	}
	if files["uv.lock"] || files["pyproject.toml"] || files["requirements.txt"] || files["Pipfile.lock"] || files["poetry.lock"] {
		tools = append(tools, "uv", "python3", "pip")
	}
	if files["Pipfile.lock"] {
		tools = append(tools, "pipenv")
	}
	if files["poetry.lock"] {
		tools = append(tools, "poetry")
	}
	if files["go.mod"] || files["go.sum"] {
		tools = append(tools, "go")
	}
	if files["Cargo.toml"] || files["Cargo.lock"] {
		tools = append(tools, "cargo", "rustc")
	}
	for _, name := range tools {
		version := nodeEnvironmentToolVersion(name)
		_, _ = io.WriteString(h, name+"\x00"+version+"\x00")
	}
	return "env-v1:" + hex.EncodeToString(h.Sum(nil)), nil
}

func nodeEnvironmentToolVersion(name string) string {
	executable, err := exec.LookPath(name)
	if err != nil {
		return "unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	args := []string{"--version"}
	if name == "go" {
		args = []string{"version"}
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Env = nodeSafeEnv()
	output, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return "unavailable"
	}
	version := strings.Join(strings.Fields(string(output)), " ")
	if len(version) > 120 {
		version = version[:120]
	}
	if version == "" {
		return "unavailable"
	}
	return version
}
