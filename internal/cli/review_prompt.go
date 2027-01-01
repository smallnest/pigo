package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/smallnest/pigo/internal/workspace"
)

// Only standalone requests with a fixed local operation are eligible. Never
// turn model responses, partial matches, quoted examples or arbitrary flags into commands.
type reviewRequest struct {
	command   string
	args      []string
	hint      string
	inferBase bool
	assist    string
}

const reviewRef = "([A-Za-z0-9_][A-Za-z0-9_./-]{0,159})"

var compareRequest = regexp.MustCompile(`^(?:以\s*` + reviewRef + `\s*为基准[，, ]*)?(?:比较|对比)(?:一下)?\s*(?:分支\s*)?` + reviewRef + `\s*(?:和|与|、|对比)\s*` + reviewRef + `\s*(?:这两个分支|两个分支|分支)?(?:[，, ]*用\s*([A-Za-z0-9_][A-Za-z0-9_./-]*\.json)\s*验收)?(?:[，, ]*((?:选出|挑出|选择)(?:更好|最好|更合适)的(?:实现|版本|改法|分支)))?$`)

const (
	checkpointPattern = `([A-Za-z0-9_][A-Za-z0-9_-]{0,63})`
	taskPattern       = `([\p{Han}A-Za-z0-9_][\p{Han}A-Za-z0-9_ ]{0,119})`
	filePattern       = `([A-Za-z0-9_][A-Za-z0-9_./-]{0,159}\.[a-zA-Z0-9_]+)`
	resumeExample     = "从检查点 price 继续修复负数价格，文件是 price.go"
)

var (
	minimizeRequest = regexp.MustCompile(`^(?:把|将)?\s*(?:` + reviewRef + `\s*(?:到|至)\s*` + reviewRef + `\s*的(?:改动|修改)|本次修复|这次修复)精简(?:成|为)\s*([A-Za-z0-9_][A-Za-z0-9_./-]{0,159}\.patch)(?:[，, ]+用\s*([A-Za-z0-9_][A-Za-z0-9_./-]{0,159}\.json)\s*验收)?$`)
	benchRequest    = regexp.MustCompile(`^(?:回放|重放)(?:一下)?(?:最近的?)?\s*([0-9]+)\s*(?:组|次|条)(?:历史改动|历史提交|提交记录|提交)$`)
	resumeRequest   = regexp.MustCompile(`^从检查点\s*` + checkpointPattern + `\s*(?:继续|恢复)\s*` + taskPattern + `[，,]\s*文件(?:是|为)?\s*` + filePattern + `$`)
	saveRequest     = regexp.MustCompile(`^验收任务\s*` + taskPattern + `[，,]\s*文件(?:是|为)?\s*` + filePattern + `[，,]\s*保存检查点\s*` + checkpointPattern + `$`)
)

func localPath(s string) bool {
	return filepath.IsLocal(s) && filepath.ToSlash(filepath.Clean(s)) == s && !strings.Contains(s, "..")
}

func minimizeReview(base, target, out, contract string) reviewRequest {
	if !localPath(out) || contract != "" && !localPath(contract) || strings.Contains(base, "..") || strings.Contains(target, "..") {
		return reviewRequest{}
	}
	args := []string{"minimize"}
	if base != "" {
		args = append(args, base, target)
	}
	if contract != "" {
		args = append(args, "--contract", contract)
	}
	return reviewRequest{command: "/cause", args: append(args, "--out", out)}
}

func benchReview(count string) reviewRequest {
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 || n > 100 {
		return reviewRequest{command: "/bench", hint: "请指定 1 到 100 组历史改动，例如“回放最近 30 组历史改动”。"}
	}
	return reviewRequest{command: "/bench", args: []string{"--count", strconv.Itoa(n)}}
}

func checkpointReview(action, task, file, checkpoint string) reviewRequest {
	if !localPath(file) {
		return reviewRequest{}
	}
	return reviewRequest{command: "/auto", args: []string{action, strings.TrimSpace(task), "--file", file, "--checkpoint", checkpoint}}
}

func naturalReview(line string) reviewRequest {
	s := strings.TrimSpace(line)
	if len(s) > 1024 || strings.ContainsAny(s, "\n\r") {
		return reviewRequest{}
	}
	s = strings.TrimSpace(strings.TrimSuffix(s, "。"))
	if strings.HasPrefix(s, "验收助手，") || strings.HasPrefix(s, "验收助手,") {
		rest := strings.TrimSpace(strings.TrimLeft(strings.TrimPrefix(s, "验收助手"), "，,"))
		if req := localReview(rest); req.command != "" {
			return req
		}
		return assistedReview(rest)
	}
	return localReview(s)
}

func localReview(s string) reviewRequest {
	for _, prefix := range []string{"请帮我", "帮我", "请"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			s = strings.TrimSpace(rest)
			break
		}
	}
	switch s {
	case "验收刚才的改动", "验证刚才的修改", "验收这次改动", "跑一下验收":
		return reviewRequest{command: "/verify"}
	case "深度验收刚才的改动", "仔细检查刚才的改动":
		return reviewRequest{command: "/verify", args: []string{"--deep"}}
	case "比较修改前后的测试结果", "对比修改前后的测试结果", "对比修复前后的测试结果":
		return reviewRequest{command: "/verify", args: []string{"--diff"}}
	case "查看上次验收结果", "查看上次验收报告", "查看最近一次验收报告":
		return reviewRequest{command: "/verify", args: []string{"--last"}}
	case "查看自动验收配置", "查看验收状态":
		return reviewRequest{command: "/verify", args: []string{"--status"}}
	case "预览本次验收计划", "看看这次改动怎么验收":
		return reviewRequest{command: "/auto", args: []string{"plan", "验收当前改动"}}
	case "验收并精简本次修复", "验收并精简这次修复":
		return reviewRequest{command: "/auto", args: []string{"run", "修复当前问题"}}
	case "查看项目验收历史", "查看验收历史":
		return reviewRequest{command: "/auto", args: []string{"history"}}
	case "分析本次修改的必要性", "分析哪些改动修复了问题":
		return reviewRequest{command: "/cause", args: []string{"analyze"}}
	case "比较这两个分支，挑出更好的实现", "比较这两个分支", "对比这两个分支":
		return reviewRequest{command: "/behavior", hint: "请写明两个分支名，例如“比较 fix 和 free，挑出更好的实现”。"}
	}
	if m := minimizeRequest.FindStringSubmatch(s); m != nil {
		return minimizeReview(m[1], m[2], m[3], m[4])
	}
	if m := benchRequest.FindStringSubmatch(s); m != nil {
		return benchReview(m[1])
	}
	if m := resumeRequest.FindStringSubmatch(s); m != nil {
		return checkpointReview("resume", m[2], m[3], m[1])
	}
	if m := saveRequest.FindStringSubmatch(s); m != nil {
		return checkpointReview("run", m[1], m[2], m[3])
	}
	if s == "从检查点继续验收" || s == "恢复上次验收" {
		return reviewRequest{command: "/auto", hint: "请写明上次的检查点、任务和文件，例如“" + resumeExample + "”。"}
	}
	m := compareRequest.FindStringSubmatch(s)
	if m == nil {
		return reviewRequest{}
	}
	base, left, right, contract, choose := m[1], m[2], m[3], m[4], m[5]
	if choose == "" && base == "" && contract == "" && !strings.Contains(s, "分支") {
		return reviewRequest{}
	}
	req := reviewRequest{command: "/behavior", args: []string{"diff", left, right}}
	if choose != "" || base != "" {
		req.args = []string{"compete", base, left, right}
		req.inferBase = base == ""
	}
	if contract != "" {
		req.args = append(req.args, "--contract", contract)
	}
	return req
}

// Pin both branch tips before looking up their common ancestor. In particular,
// HEAD may be unrelated to either requested branch.
func (r *reviewRequest) resolveBase(ctx context.Context, dir string) error {
	left, err := workspace.CommitBaseline(ctx, dir, r.args[2])
	if err != nil {
		return err
	}
	right, err := workspace.CommitBaseline(ctx, dir, r.args[3])
	if err != nil {
		return err
	}
	base, err := workspace.CommonAncestor(ctx, left, right)
	if err != nil {
		return err
	}
	if base == left.BaseCommit || base == right.BaseCommit {
		return fmt.Errorf("其中一个版本是另一个的祖先，请指定更早的基准，例如“以 base 为基准，比较 fix 和 free，挑出更好的实现”。")
	}
	r.args[1], r.args[2], r.args[3] = base, left.BaseCommit, right.BaseCommit
	return nil
}
