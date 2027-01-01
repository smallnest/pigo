package cli

import (
	"context"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/swarm"
)

const intentHint = "没有执行验收。请单独说明要精简的补丁、回放的组数，或要恢复的检查点、任务和文件。"

var (
	intentText      = regexp.MustCompile(`^[\p{Han}A-Za-z0-9_.,， /-]{1,300}$`)
	intentSkip      = regexp.MustCompile(`不|别|取消|禁止|暂缓|怎么|如何|是否|能否|解释|示例|举例|假如|如果|吗|么|只看|演示|停止|忽略|假设|请问|--|\.\.`)
	benchIntent     = regexp.MustCompile(`回放|重放|重跑|跑一遍|再跑|跑一下|测一遍`)
	benchUnits      = regexp.MustCompile(`[0-9]+ *(?:组|条|次|个)`)
	patchIntent     = regexp.MustCompile(`精简|最小|缩小|瘦身|裁剪|去掉多余`)
	resumeIntent    = regexp.MustCompile(`继续|恢复|接着|接上`)
	intentLiteral   = regexp.MustCompile(`[A-Za-z0-9_./-]+`)
	validRef        = regexp.MustCompile("^" + reviewRef + "$")
	validCheckpoint = regexp.MustCompile("^" + checkpointPattern + "$")
	validFile       = regexp.MustCompile("^" + filePattern + "$")
	validTask       = regexp.MustCompile("^" + taskPattern + "$")
)

// The explicit prefix opts in for one turn. Reserve only a single operation
// locally before asking the model to resolve phrasing and parameter roles.
func assistedReview(text string) reviewRequest {
	skip := reviewRequest{command: "验收助手", hint: intentHint}
	if !intentText.MatchString(text) || intentSkip.MatchString(text) {
		return skip
	}
	var actions []string
	if benchIntent.MatchString(text) && (strings.Contains(text, "历史") || strings.Contains(text, "提交")) {
		actions = append(actions, "/bench")
	}
	if patchIntent.MatchString(text) && strings.Contains(text, ".patch") {
		actions = append(actions, "/cause")
	}
	if resumeIntent.MatchString(text) && strings.Contains(text, "检查点") {
		actions = append(actions, "/auto")
	}
	if len(actions) != 1 {
		return skip
	}
	return reviewRequest{command: actions[0], assist: text}
}

func (r reviewRequest) resolveIntent(ctx context.Context, h Host) reviewRequest {
	fail := func(hint string) reviewRequest { return reviewRequest{command: r.command, hint: hint} }
	if !canVerify(h) || h.Cwd() == "" || h.Plan().Active() {
		return fail("验收助手需要受信任的项目、内置 bash 工具和非只读会话。")
	}
	live := h.Live()
	if live == nil || live.Provider == nil || live.Model == "" {
		return fail("当前模型不可用，未执行验收。")
	}
	llm := swarm.ResolvedLLM{
		Model: live.Model, ProviderName: live.ProviderName,
		MaxOutputTokens: live.MaxOutputTokens,
		Stream:          provider.StreamFnFromProvider(live.Provider),
	}
	if creds := h.Creds(); creds != nil {
		llm.GetAPIKey = creds.GetAPIKey
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	answer, err := run.ReviewIntent(ctx, llm, r.assist)
	if err != nil || ctx.Err() != nil {
		return fail("模型识别失败或已取消，未执行验收。")
	}
	req := r.parseIntent(answer)
	if req.command != r.command {
		return fail(intentHint)
	}
	return req
}

// Every ASCII literal must be accounted for exactly once. In particular a
// partial filename, invented revision or an omitted contract cannot pass.
func sameLiterals(text string, values ...string) bool {
	got := intentLiteral.FindAllString(text, -1)
	want := intentLiteral.FindAllString(strings.Join(values, " "), -1)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

func (r reviewRequest) parseIntent(answer string) reviewRequest {
	text := r.assist
	// Decode only the schema of the requested operation. Fields of another
	// action must not be silently accepted, even if they would be ignored.
	if len(answer) > 2048 {
		return reviewRequest{}
	}
	decode := func(v any) bool {
		return json.Unmarshal([]byte(answer), v, json.RejectUnknownMembers(true)) == nil
	}
	switch r.command {
	case "/bench":
		var p struct {
			Action string `json:"action"`
			Count  int    `json:"count"`
		}
		if !decode(&p) || p.Action != "bench" || !benchUnits.MatchString(text) {
			return reviewRequest{}
		}
		count := strconv.Itoa(p.Count)
		if sameLiterals(text, count) {
			return benchReview(count)
		}
	case "/cause":
		var p struct {
			Action   string `json:"action"`
			Base     string `json:"base"`
			Target   string `json:"target"`
			Out      string `json:"out"`
			Contract string `json:"contract"`
		}
		if !decode(&p) || p.Action != "minimize" || !validRef.MatchString(p.Out) || !strings.HasSuffix(p.Out, ".patch") {
			return reviewRequest{}
		}
		if p.Contract != "" && (!validRef.MatchString(p.Contract) || !strings.HasSuffix(p.Contract, ".json")) {
			return reviewRequest{}
		}
		if p.Base == "" && p.Target == "" {
			if !strings.Contains(text, "本次") && !strings.Contains(text, "当前") && !strings.Contains(text, "这次") {
				return reviewRequest{}
			}
		} else {
			refs := intentLiteral.FindAllString(text, -1)
			if !validRef.MatchString(p.Base) || !validRef.MatchString(p.Target) || slices.Index(refs, p.Base) >= slices.Index(refs, p.Target) {
				return reviewRequest{}
			}
		}
		if sameLiterals(text, p.Base, p.Target, p.Out, p.Contract) {
			return minimizeReview(p.Base, p.Target, p.Out, p.Contract)
		}
	case "/auto":
		var p struct {
			Action     string `json:"action"`
			Checkpoint string `json:"checkpoint"`
			File       string `json:"file"`
			Task       string `json:"task"`
		}
		if !decode(&p) || p.Action != "resume" || !validCheckpoint.MatchString(p.Checkpoint) || !validFile.MatchString(p.File) {
			return reviewRequest{}
		}
		if validTask.MatchString(p.Task) && strings.Contains(text, p.Task) && sameLiterals(text, p.Checkpoint, p.File, p.Task) {
			return checkpointReview("resume", p.Task, p.File, p.Checkpoint)
		}
	}
	return reviewRequest{}
}
