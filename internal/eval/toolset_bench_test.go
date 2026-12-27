package eval

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestToolBenchTasksFailBeforeFix(t *testing.T) {
	tasks := DefaultToolBenchTasks()
	if len(tasks) != 8 {
		t.Fatalf("expected 8 tasks, got %d", len(tasks))
	}
	forbiddenRE := regexp.MustCompile(`\b(eval|benchmark|tool|sed|awk|read_file|edit_file)\b`)
	for _, task := range tasks {
		t.Run(task.ID, func(t *testing.T) {
			if strings.TrimSpace(task.Prompt) == "" {
				t.Fatal("empty prompt")
			}
			if m := forbiddenRE.FindString(strings.ToLower(task.Prompt)); m != "" {
				t.Errorf("prompt leaks forbidden word %q: %s", m, task.Prompt)
			}
			dir := t.TempDir()
			if err := InitTaskRepo(dir, task.Files); err != nil {
				t.Fatalf("InitTaskRepo: %v", err)
			}
			passed, reason, _ := VerifyTaskRepo(context.Background(), dir, task)
			if passed {
				t.Fatalf("task %s unexpectedly passed before any fix", task.ID)
			}
			if reason == "" {
				t.Fatalf("task %s failed with empty reason", task.ID)
			}
		})
	}
}

func TestParseStreamJSONTelemetry(t *testing.T) {
	raw := strings.Join([]string{
		`{"sessionId":"s1","type":"agent_start"}`,
		`{"type":"turn_start"}`,
		`{"toolCallId":"c1","toolName":"bash","type":"tool_execution_start"}`,
		`{"isError":false,"toolCallId":"c1","toolName":"bash","type":"tool_execution_end"}`,
		`{"type":"turn_start"}`,
		`{"toolCallId":"c2","toolName":"bash","type":"tool_execution_start"}`,
		`{"isError":false,"toolCallId":"c2","toolName":"bash","type":"tool_execution_end"}`,
		`{"model":"opencode-go/minimax-m4","stopReason":"end_turn","text":"done","type":"turn_end"}`,
		`{"cacheReadTokens":600,"cacheWriteTokens":50,"compactionCount":0,"contextTokens":900,"contextUtilization":0.1,"contextWindow":9000,"inputTokens":1500,"outputTokens":220,"toolDurationsMs":{"bash":{"count":2,"totalMs":140}},"truncationCount":0,"turns":2,"type":"telemetry"}`,
		`{"messageCount":4,"type":"agent_end"}`,
	}, "\n")

	tel := ParseStreamJSON([]byte(raw))
	if tel.Turns != 2 || tel.InputTokens != 1500 || tel.CacheReadTokens != 600 || tel.UncachedInputTokens != 900 || tel.OutputTokens != 220 {
		t.Fatalf("unexpected telemetry: %+v", tel)
	}
	if tel.CacheWriteTokens != 50 || tel.ContextTokens != 900 {
		t.Fatalf("unexpected cache/context fields: %+v", tel)
	}
	if tel.StopReason != "end_turn" || tel.Model != "opencode-go/minimax-m4" {
		t.Fatalf("unexpected stop/model: %+v", tel)
	}
	if tel.ToolCounts["bash"] != 2 || tel.ToolDurationsMs["bash"] != 140 {
		t.Fatalf("unexpected tool counts/durations: %+v", tel)
	}
}

func TestMeasureArmSchemaFootprint(t *testing.T) {
	arms := DefaultToolBenchArms()
	fps, err := MeasureArmSchemaFootprint(t.TempDir(), arms)
	if err != nil {
		t.Fatalf("MeasureArmSchemaFootprint: %v", err)
	}
	if len(fps) != 4 {
		t.Fatalf("expected 4 footprints, got %d", len(fps))
	}
	byArm := make(map[string]ArmSchemaFootprint, len(fps))
	for _, fp := range fps {
		byArm[fp.Arm] = fp
		t.Logf("arm=%s tools=%d bytes=%d approxTokens=%d names=%v", fp.Arm, fp.ToolCount, fp.SchemaBytes, fp.ApproxTokens, fp.ToolNames)
	}
	bashOnly := byArm["bash-only"]
	four := byArm["four-tools"]
	coding := byArm["coding"]
	def := byArm["pigo-default"]
	if !(bashOnly.ToolCount == 1 && bashOnly.ToolCount < four.ToolCount && four.ToolCount < coding.ToolCount && coding.ToolCount < def.ToolCount) {
		t.Fatalf("expected bash-only(1) < four-tools < coding < pigo-default tool counts, got %+v %+v %+v %+v", bashOnly, four, coding, def)
	}
	if !(bashOnly.SchemaBytes < four.SchemaBytes && four.SchemaBytes < coding.SchemaBytes && coding.SchemaBytes < def.SchemaBytes) {
		t.Fatalf("expected bash-only < four-tools < coding < pigo-default schema bytes, got %d < %d < %d < %d", bashOnly.SchemaBytes, four.SchemaBytes, coding.SchemaBytes, def.SchemaBytes)
	}
}

func TestAggregateToolBenchSummary(t *testing.T) {
	models := []string{"m1"}
	arms := []ToolBenchArm{{Name: "four-tools"}, {Name: "bash-only"}}
	results := []ToolBenchRunResult{
		{
			Model: "m1", Arm: "four-tools", TaskID: "t1", Passed: true, ElapsedMs: 1000, EstimatedCostUSD: 0.20,
			Telemetry: StreamTelemetry{Turns: 4, InputTokens: 1000, CacheReadTokens: 200, UncachedInputTokens: 800, OutputTokens: 100, StopReason: "end_turn", ToolCounts: map[string]int{"read": 1, "edit": 1}},
		},
		{
			Model: "m1", Arm: "four-tools", TaskID: "t2", Passed: true, ElapsedMs: 3000, EstimatedCostUSD: 0.40,
			Telemetry: StreamTelemetry{Turns: 6, InputTokens: 2000, CacheReadTokens: 400, UncachedInputTokens: 1600, OutputTokens: 200, StopReason: "end_turn", ToolCounts: map[string]int{"bash": 2}},
		},
		{
			Model: "m1", Arm: "bash-only", TaskID: "t1", Passed: true, ElapsedMs: 1000, EstimatedCostUSD: 0.15,
			Telemetry: StreamTelemetry{Turns: 2, InputTokens: 600, CacheReadTokens: 100, UncachedInputTokens: 500, OutputTokens: 90, StopReason: "end_turn", ToolCounts: map[string]int{"bash": 2}},
		},
		{
			Model: "m1", Arm: "bash-only", TaskID: "t2", Passed: false, ElapsedMs: 2000, EstimatedCostUSD: 0.25,
			Telemetry: StreamTelemetry{Turns: 4, InputTokens: 900, CacheReadTokens: 200, UncachedInputTokens: 700, OutputTokens: 110, StopReason: "end_turn", ToolCounts: map[string]int{"bash": 3}},
		},
	}

	sums, deltas := SummarizeToolBench(results, models, arms)
	if len(sums) != 2 || len(deltas) != 1 {
		t.Fatalf("expected 2 summaries and 1 delta, got %d and %d", len(sums), len(deltas))
	}
	four := sums[0]
	if math.Abs(four.InputTokens.Mean-1500) > 1e-6 || math.Abs(four.InputTokens.Min-1000) > 1e-6 || math.Abs(four.InputTokens.Max-2000) > 1e-6 || math.Abs(four.InputTokens.StdDev-500) > 1e-6 {
		t.Fatalf("bad four-tools input stats: %+v", four.InputTokens)
	}
	if math.Abs(four.CacheHitRate-0.2) > 1e-6 {
		t.Fatalf("bad cache hit rate: %v", four.CacheHitRate)
	}
	d := deltas[0]
	if math.Abs(d.InputTokenPct-(-50.0)) > 1e-6 || math.Abs(d.PassRateDeltaPoints-(-50.0)) > 1e-6 {
		t.Fatalf("bad delta: %+v", d)
	}
}

func TestToolSetABBenchmark(t *testing.T) {
	if os.Getenv("PIGO_EVAL_LIVE") != "1" {
		t.Skip("set PIGO_EVAL_LIVE=1 to run live model toolset A/B benchmark")
	}

	bin := strings.TrimSpace(os.Getenv("PIGO_EVAL_BIN"))
	if bin == "" {
		bin = filepath.Join(t.TempDir(), "pigo")
		buildCmd := exec.Command("go", "build", "-o", bin, "./cmd/pigo")
		// Test cwd is internal/eval; build from repo root.
		buildCmd.Dir = filepath.Join("..", "..")
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("go build ./cmd/pigo: %v\n%s", err, string(out))
		}
	}

	conn := strings.TrimSpace(os.Getenv("PIGO_EVAL_CONNECTION"))
	if conn == "" {
		conn = "magpie"
	}
	thinking := strings.TrimSpace(os.Getenv("PIGO_EVAL_THINKING"))
	if thinking == "" {
		thinking = "medium"
	}
	models := splitEnvList("PIGO_EVAL_MODELS")
	if len(models) == 0 {
		models = []string{"opencode-go/minimax-m4", "opencode-go/deepseek-v4.1-flash"}
	}
	arms := DefaultToolBenchArms()
	if armNames := splitEnvList("PIGO_EVAL_ARMS"); len(armNames) > 0 {
		var selected []ToolBenchArm
		lookup := make(map[string]ToolBenchArm, len(arms))
		for _, a := range arms {
			lookup[a.Name] = a
		}
		for _, n := range armNames {
			a, ok := lookup[n]
			if !ok {
				t.Fatalf("unknown arm %q in PIGO_EVAL_ARMS", n)
			}
			selected = append(selected, a)
		}
		arms = selected
	}
	trials := 2
	if s := strings.TrimSpace(os.Getenv("PIGO_EVAL_TRIALS")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			t.Fatalf("invalid PIGO_EVAL_TRIALS=%q", s)
		}
		trials = n
	}
	concurrency := 4
	if s := strings.TrimSpace(os.Getenv("PIGO_EVAL_CONCURRENCY")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			t.Fatalf("invalid PIGO_EVAL_CONCURRENCY=%q", s)
		}
		concurrency = n
	}

	cfg := ToolBenchConfig{
		PigoBin:       bin,
		Connection:    conn,
		ThinkingLevel: thinking,
		Models:        models,
		Arms:          arms,
		Tasks:         DefaultToolBenchTasks(),
		Trials:        trials,
		Concurrency:   concurrency,
		Timeout:       180 * time.Second,
		Pricing:       DefaultModelPricing(),
	}

	rep, err := RunToolBenchSuite(context.Background(), cfg)
	if err != nil {
		t.Fatalf("RunToolBenchSuite: %v", err)
	}
	md := FormatToolBenchMarkdown(rep)
	if outBase := strings.TrimSpace(os.Getenv("PIGO_EVAL_OUT")); outBase != "" {
		if err := os.MkdirAll(filepath.Dir(outBase), 0o755); err != nil {
			t.Fatalf("mkdir out dir: %v", err)
		}
		jb, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			t.Fatalf("marshal report: %v", err)
		}
		if err := os.WriteFile(outBase+".json", jb, 0o644); err != nil {
			t.Fatalf("write json report: %v", err)
		}
		if err := os.WriteFile(outBase+".md", []byte(md), 0o644); err != nil {
			t.Fatalf("write md report: %v", err)
		}
	}
	t.Log("\n" + md)
}

func splitEnvList(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}
