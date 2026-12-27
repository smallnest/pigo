package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/cli/run"
)

// ToolBenchArm defines one tool-availability configuration in an A/B comparison.
// ToolProfile selects a named --tool-profile preset when non-empty; otherwise
// AllowedTools selects an explicit --allowed-tools list. Both empty leaves
// pigo's default tool set unrestricted.
type ToolBenchArm struct {
	Name         string `json:"name"`
	ToolProfile  string `json:"tool_profile,omitempty"`
	AllowedTools string `json:"allowed_tools,omitempty"`
}

// DefaultToolBenchArms returns the four comparison arms: pigo-default (full),
// coding, four-tools (minimal), and bash-only.
func DefaultToolBenchArms() []ToolBenchArm {
	return []ToolBenchArm{
		{Name: "pigo-default", ToolProfile: "full"},
		{Name: "coding", ToolProfile: "coding", AllowedTools: "read,write,edit,grep,find,bash,bash_output,kill_bash,todo"},
		{Name: "four-tools", ToolProfile: "minimal", AllowedTools: "read,write,edit,bash"},
		{Name: "bash-only", ToolProfile: "bash-only", AllowedTools: "bash"},
	}
}

// ToolBenchTask defines one self-contained, deterministic editing scenario.
type ToolBenchTask struct {
	ID             string                       `json:"id"`
	Category       string                       `json:"category"`
	Prompt         string                       `json:"prompt"`
	Files          map[string]string            `json:"-"`
	ProtectedFiles []string                     `json:"protected_files"`
	ExtraCheck     func(repoDir string) error   `json:"-"`
}

// ModelPricing holds indicative USD per-1M token rates used solely for
// cost estimation alongside raw provider-reported token counts.
type ModelPricing struct {
	InputPer1M       float64 `json:"input_per_1m"`
	CachedInputPer1M float64 `json:"cached_input_per_1m"`
	OutputPer1M      float64 `json:"output_per_1m"`
	Indicative       bool    `json:"indicative"`
}

// DefaultModelPricing returns indicative USD/1M-token rates for known models.
func DefaultModelPricing() map[string]ModelPricing {
	return map[string]ModelPricing{
		"codex/gpt-6.3-astra": {
			InputPer1M:       2.50,
			CachedInputPer1M: 0.25,
			OutputPer1M:      15.00,
			Indicative:       true,
		},
		"opencode-go/minimax-m4": {
			InputPer1M:       0.30,
			CachedInputPer1M: 0.03,
			OutputPer1M:      1.20,
			Indicative:       true,
		},
		"opencode-go/deepseek-v4.1-flash": {
			InputPer1M:       0.27,
			CachedInputPer1M: 0.07,
			OutputPer1M:      1.10,
			Indicative:       true,
		},
		"opencode-go/glm-5.4": {
			InputPer1M:       0.50,
			CachedInputPer1M: 0.10,
			OutputPer1M:      2.00,
			Indicative:       true,
		},
	}
}

// StreamTelemetry captures structured run metrics parsed from pigo's
// `--output-format stream-json` stdout stream.
type StreamTelemetry struct {
	Turns               int              `json:"turns"`
	InputTokens         int              `json:"input_tokens"`
	UncachedInputTokens int              `json:"uncached_input_tokens"`
	OutputTokens        int              `json:"output_tokens"`
	CacheReadTokens     int              `json:"cache_read_tokens"`
	CacheWriteTokens    int              `json:"cache_write_tokens"`
	ContextTokens       int              `json:"context_tokens"`
	ToolCounts          map[string]int   `json:"tool_counts"`
	ToolDurationsMs     map[string]int64 `json:"tool_durations_ms,omitempty"`
	StopReason          string           `json:"stop_reason,omitempty"`
	Model               string           `json:"model,omitempty"`
	ExitCode            int              `json:"exit_code"`
	Error               string           `json:"error,omitempty"`
}

// EstimateCostUSD estimates run cost in USD from telemetry and pricing rates.
// InputTokens is treated as inclusive of CacheReadTokens (matching OpenAI
// Responses API and internal/provider/responses.go semantics).
func EstimateCostUSD(t StreamTelemetry, p ModelPricing) float64 {
	uncached := t.InputTokens - t.CacheReadTokens
	if uncached < 0 {
		uncached = 0
	}
	cost := (float64(uncached) / 1_000_000.0) * p.InputPer1M
	cost += (float64(t.CacheReadTokens) / 1_000_000.0) * p.CachedInputPer1M
	cost += (float64(t.OutputTokens) / 1_000_000.0) * p.OutputPer1M
	return cost
}

// ToolBenchRunResult records the outcome and telemetry of one (model, arm, task, trial) run.
type ToolBenchRunResult struct {
	Model            string          `json:"model"`
	Arm              string          `json:"arm"`
	TaskID           string          `json:"task_id"`
	Category         string          `json:"category"`
	Trial            int             `json:"trial"`
	Passed           bool            `json:"passed"`
	FailReason       string          `json:"fail_reason,omitempty"`
	TestOutput       string          `json:"test_output,omitempty"`
	Telemetry        StreamTelemetry `json:"telemetry"`
	ElapsedMs        int64           `json:"elapsed_ms"`
	EstimatedCostUSD float64         `json:"estimated_cost_usd"`
}

// MetricStats holds summary distribution statistics for a numeric metric.
type MetricStats struct {
	Mean   float64 `json:"mean"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	StdDev float64 `json:"stddev"`
}

// ArmSchemaFootprint records the serialized tool-definition size of one arm.
type ArmSchemaFootprint struct {
	Arm          string   `json:"arm"`
	ToolCount    int      `json:"tool_count"`
	ToolNames    []string `json:"tool_names"`
	SchemaBytes  int      `json:"schema_bytes"`
	ApproxTokens int      `json:"approx_tokens"`
	ScopeNote    string   `json:"scope_note"`
}

// ArmSummary aggregates all runs for one (model, arm) pair.
type ArmSummary struct {
	Model          string         `json:"model"`
	Arm            string         `json:"arm"`
	Runs           int            `json:"runs"`
	Passed         int            `json:"passed"`
	TransportErrs  int            `json:"transport_errors"`
	PassRate       float64        `json:"pass_rate"`
	InputTokens    MetricStats    `json:"input_tokens"`
	UncachedInput  MetricStats    `json:"uncached_input_tokens"`
	CacheRead      MetricStats    `json:"cache_read_tokens"`
	OutputTokens   MetricStats    `json:"output_tokens"`
	Turns          MetricStats    `json:"turns"`
	ElapsedMs      MetricStats    `json:"elapsed_ms"`
	EstimatedCost  MetricStats    `json:"estimated_cost_usd"`
	CacheHitRate   float64        `json:"cache_hit_rate"`
	ToolCallTotals map[string]int `json:"tool_call_totals"`
}

// ArmDelta compares one arm against a baseline arm on the same model.
type ArmDelta struct {
	Model               string  `json:"model"`
	Arm                 string  `json:"arm"`
	BaselineArm         string  `json:"baseline_arm"`
	InputTokenPct       float64 `json:"input_token_pct"`
	UncachedInputPct    float64 `json:"uncached_input_pct"`
	OutputTokenPct      float64 `json:"output_token_pct"`
	TurnPct             float64 `json:"turn_pct"`
	ElapsedPct          float64 `json:"elapsed_pct"`
	EstimatedCostPct    float64 `json:"estimated_cost_pct"`
	PassRateDeltaPoints float64 `json:"pass_rate_delta_points"`
}

// ToolBenchConfig configures a suite execution.
type ToolBenchConfig struct {
	PigoBin       string
	Connection    string
	ThinkingLevel string
	Models        []string
	Arms          []ToolBenchArm
	Tasks         []ToolBenchTask
	Trials        int
	Concurrency   int
	Timeout       time.Duration
	Pricing       map[string]ModelPricing
}

// ToolBenchReport is the complete serializable output of a suite run.
type ToolBenchReport struct {
	GeneratedAt string               `json:"generated_at"`
	Connection  string               `json:"connection"`
	Thinking    string               `json:"thinking_level"`
	Trials      int                  `json:"trials"`
	Models      []string             `json:"models"`
	Footprints  []ArmSchemaFootprint `json:"schema_footprints"`
	Summaries   []ArmSummary         `json:"summaries"`
	Deltas      []ArmDelta           `json:"deltas"`
	Results     []ToolBenchRunResult `json:"results"`
	PricingNote string               `json:"pricing_note"`
	Pricing     map[string]ModelPricing `json:"pricing"`
}

type serializedToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// MeasureArmSchemaFootprint measures serialized JSON bytes and approximate
// tokens (bytes/4) for each arm's builtin tool set (after ApplyToolPolicy).
// Runtime-only tools added by SetupEnv outside BuiltinTools (memory_search,
// task, swarm, schedule_*, plugins) are noted explicitly in ScopeNote.
func MeasureArmSchemaFootprint(cwd string, arms []ToolBenchArm) ([]ArmSchemaFootprint, error) {
	if cwd == "" {
		cwd = "/tmp"
	}
	base := run.BuiltinTools(cwd, false)
	out := make([]ArmSchemaFootprint, 0, len(arms))
	for _, arm := range arms {
		policy := run.NewToolPolicy(nonEmptySlice(arm.AllowedTools), nil)
		filtered := run.ApplyToolPolicy(base, policy)
		defs := make([]serializedToolDef, 0, len(filtered))
		names := make([]string, 0, len(filtered))
		for _, t := range filtered {
			names = append(names, t.Name())
			var compacted bytes.Buffer
			if err := json.Compact(&compacted, t.Schema()); err != nil {
				return nil, fmt.Errorf("compact schema for tool %s: %w", t.Name(), err)
			}
			defs = append(defs, serializedToolDef{
				Name:        t.Name(),
				Description: t.Description(),
				Schema:      append(json.RawMessage(nil), compacted.Bytes()...),
			})
		}
		sort.Strings(names)
		b, err := json.Marshal(defs)
		if err != nil {
			return nil, fmt.Errorf("marshal tool schema for arm %s: %w", arm.Name, err)
		}
		note := "BuiltinTools after ApplyToolPolicy"
		if arm.AllowedTools == "" {
			note = "BuiltinTools only; live pigo-default also registers runtime tools (memory_search, task, swarm, etc.) when enabled"
		}
		out = append(out, ArmSchemaFootprint{
			Arm:          arm.Name,
			ToolCount:    len(filtered),
			ToolNames:    names,
			SchemaBytes:  len(b),
			ApproxTokens: len(b) / 4,
			ScopeNote:    note,
		})
	}
	return out, nil
}

func nonEmptySlice(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return []string{s}
}

// InitTaskRepo initializes a clean git repository at dir containing files.
func InitTaskRepo(dir string, files map[string]string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return err
		}
	}
	cmds := [][]string{
		{"init", "-b", "main"},
		{"config", "user.name", "Eval"},
		{"config", "user.email", "eval@example.com"},
		{"add", "."},
		{"commit", "-m", "init"},
	}
	for _, args := range cmds {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w\n%s", args, err, string(out))
		}
	}
	return nil
}

// VerifyTaskRepo independently validates that protected files are untouched,
// `go test -count=1 ./...` passes, and any task ExtraCheck succeeds.
func VerifyTaskRepo(ctx context.Context, repoDir string, task ToolBenchTask) (bool, string, string) {
	if len(task.ProtectedFiles) > 0 {
		protected := make(map[string]struct{}, len(task.ProtectedFiles))
		for _, pf := range task.ProtectedFiles {
			protected[filepath.ToSlash(filepath.Clean(pf))] = struct{}{}
		}
		diffCmd := exec.CommandContext(ctx, "git", "diff", "--name-only")
		diffCmd.Dir = repoDir
		diffOut, err := diffCmd.Output()
		if err != nil {
			return false, fmt.Sprintf("git diff failed: %v", err), ""
		}
		for _, line := range strings.Split(strings.TrimSpace(string(diffOut)), "\n") {
			norm := filepath.ToSlash(filepath.Clean(strings.TrimSpace(line)))
			if norm == "" || norm == "." {
				continue
			}
			if _, ok := protected[norm]; ok {
				return false, fmt.Sprintf("protected file modified: %s", norm), ""
			}
		}
		statusCmd := exec.CommandContext(ctx, "git", "status", "--porcelain")
		statusCmd.Dir = repoDir
		statusOut, err := statusCmd.Output()
		if err != nil {
			return false, fmt.Sprintf("git status failed: %v", err), ""
		}
		for _, line := range strings.Split(strings.TrimRight(string(statusOut), "\n"), "\n") {
			if len(line) < 4 {
				continue
			}
			pathPart := strings.TrimSpace(line[3:])
			if idx := strings.Index(pathPart, " -> "); idx >= 0 {
				// Check both source and destination paths for renames.
				src := filepath.ToSlash(filepath.Clean(strings.TrimSpace(pathPart[:idx])))
				dst := filepath.ToSlash(filepath.Clean(strings.TrimSpace(pathPart[idx+4:])))
				if _, ok := protected[src]; ok {
					return false, fmt.Sprintf("protected file modified: %s", src), ""
				}
				if _, ok := protected[dst]; ok {
					return false, fmt.Sprintf("protected file modified: %s", dst), ""
				}
				continue
			}
			norm := filepath.ToSlash(filepath.Clean(pathPart))
			if _, ok := protected[norm]; ok {
				return false, fmt.Sprintf("protected file modified: %s", norm), ""
			}
		}
	}

	testCmd := exec.CommandContext(ctx, "go", "test", "-count=1", "./...")
	testCmd.Dir = repoDir
	out, err := testCmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	if err != nil {
		return false, fmt.Sprintf("go test failed: %v", err), outStr
	}
	if task.ExtraCheck != nil {
		if err := task.ExtraCheck(repoDir); err != nil {
			return false, fmt.Sprintf("extra check failed: %v", err), outStr
		}
	}
	return true, "", outStr
}

// ParseStreamJSON extracts token usage, turn count, stop reason, model, and
// per-tool invocation counts from pigo's stream-json stdout output.
func ParseStreamJSON(data []byte) StreamTelemetry {
	res := StreamTelemetry{
		ToolCounts:      make(map[string]int),
		ToolDurationsMs: make(map[string]int64),
	}
	startCounts := make(map[string]int)
	sawTelemetry := false

	scanner := bufio.NewScanner(bytes.NewReader(data))
	// Allow large JSON lines (e.g. assistant text messages).
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var env struct {
			Type            string `json:"type"`
			StopReason      string `json:"stopReason"`
			Model           string `json:"model"`
			ToolName        string `json:"toolName"`
			Turns           int    `json:"turns"`
			InputTokens     int    `json:"inputTokens"`
			OutputTokens    int    `json:"outputTokens"`
			CacheReadTokens int    `json:"cacheReadTokens"`
			CacheWrite      int    `json:"cacheWriteTokens"`
			ContextTokens   int    `json:"contextTokens"`
			ToolDurationsMs map[string]struct {
				Count   int   `json:"count"`
				TotalMs int64 `json:"totalMs"`
			} `json:"toolDurationsMs"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			continue
		}
		switch env.Type {
		case "tool_execution_start":
			if env.ToolName != "" {
				startCounts[env.ToolName]++
			}
		case "turn_end":
			if env.StopReason != "" {
				res.StopReason = env.StopReason
			}
			if env.Model != "" {
				res.Model = env.Model
			}
		case "telemetry":
			sawTelemetry = true
			res.Turns = env.Turns
			res.InputTokens = env.InputTokens
			res.OutputTokens = env.OutputTokens
			res.CacheReadTokens = env.CacheReadTokens
			res.CacheWriteTokens = env.CacheWrite
			res.ContextTokens = env.ContextTokens
			for name, t := range env.ToolDurationsMs {
				res.ToolCounts[name] = t.Count
				res.ToolDurationsMs[name] = t.TotalMs
			}
		}
	}

	if !sawTelemetry || len(res.ToolCounts) == 0 {
		for name, c := range startCounts {
			if c > res.ToolCounts[name] {
				res.ToolCounts[name] = c
			}
		}
	}
	res.UncachedInputTokens = res.InputTokens - res.CacheReadTokens
	if res.UncachedInputTokens < 0 {
		res.UncachedInputTokens = 0
	}
	return res
}

// RunToolBenchCase runs one isolated (model, arm, task, trial) evaluation.
func RunToolBenchCase(ctx context.Context, cfg ToolBenchConfig, model string, arm ToolBenchArm, task ToolBenchTask, trial int) ToolBenchRunResult {
	result := ToolBenchRunResult{
		Model:    model,
		Arm:      arm.Name,
		TaskID:   task.ID,
		Category: task.Category,
		Trial:    trial,
		Telemetry: StreamTelemetry{
			ToolCounts:      make(map[string]int),
			ToolDurationsMs: make(map[string]int64),
		},
	}

	repoDir, err := os.MkdirTemp("", "pigo-eval-"+task.ID+"-*")
	if err != nil {
		result.FailReason = fmt.Sprintf("mkdtemp: %v", err)
		return result
	}
	defer os.RemoveAll(repoDir)

	if err := InitTaskRepo(repoDir, task.Files); err != nil {
		result.FailReason = fmt.Sprintf("init repo: %v", err)
		return result
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{
		"-p", task.Prompt,
		"-o", "stream-json",
		"-a",
		"-C", repoDir,
		"--connection", cfg.Connection,
		"-m", model,
		"--no-skills",
		"--no-prompt-templates",
		"--no-semantic",
		"--review=false",
		"--workspace", "direct",
	}
	if arm.ToolProfile != "" {
		args = append(args, "--tool-profile", arm.ToolProfile)
	} else if arm.AllowedTools != "" {
		args = append(args, "--allowed-tools", arm.AllowedTools)
	}
	if cfg.ThinkingLevel != "" {
		args = append(args, "--thinking-level", cfg.ThinkingLevel)
	}

	start := time.Now()
	cmd := exec.CommandContext(runCtx, cfg.PigoBin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmdErr := cmd.Run()
	result.ElapsedMs = time.Since(start).Milliseconds()

	tel := ParseStreamJSON(stdout.Bytes())
	if cmdErr != nil {
		if exitErr, ok := cmdErr.(*exec.ExitError); ok {
			tel.ExitCode = exitErr.ExitCode()
		} else {
			tel.ExitCode = -1
		}
		errMsg := strings.TrimSpace(stderr.String())
		if runCtx.Err() == context.DeadlineExceeded {
			errMsg = fmt.Sprintf("timeout after %s: %s", timeout, errMsg)
		}
		if errMsg == "" {
			errMsg = cmdErr.Error()
		}
		tel.Error = truncateStr(errMsg, 500)
	}
	result.Telemetry = tel

	pricing := cfg.Pricing[model]
	result.EstimatedCostUSD = EstimateCostUSD(tel, pricing)

	verifyCtx, vCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer vCancel()
	passed, failReason, testOut := VerifyTaskRepo(verifyCtx, repoDir, task)
	result.Passed = passed
	if !passed {
		if tel.Error != "" {
			result.FailReason = failReason + " | agent: " + tel.Error
		} else {
			result.FailReason = failReason
		}
		result.TestOutput = truncateStr(testOut, 800)
	}
	return result
}

// RunToolBenchSuite executes the full (trial × task × arm × model) matrix in
// interleaved order using a bounded worker pool and returns a summarized report.
func RunToolBenchSuite(ctx context.Context, cfg ToolBenchConfig) (*ToolBenchReport, error) {
	if cfg.PigoBin == "" {
		return nil, fmt.Errorf("toolbench: PigoBin is required")
	}
	if len(cfg.Models) == 0 {
		return nil, fmt.Errorf("toolbench: at least one model is required")
	}
	if len(cfg.Arms) == 0 {
		cfg.Arms = DefaultToolBenchArms()
	}
	if len(cfg.Tasks) == 0 {
		cfg.Tasks = DefaultToolBenchTasks()
	}
	if cfg.Trials <= 0 {
		cfg.Trials = 1
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	if cfg.Connection == "" {
		cfg.Connection = "magpie"
	}
	if cfg.Pricing == nil {
		cfg.Pricing = DefaultModelPricing()
	}

	footprints, err := MeasureArmSchemaFootprint("", cfg.Arms)
	if err != nil {
		return nil, err
	}

	type workItem struct {
		idx   int
		model string
		arm   ToolBenchArm
		task  ToolBenchTask
		trial int
	}
	var work []workItem
	for trial := 1; trial <= cfg.Trials; trial++ {
		for _, task := range cfg.Tasks {
			for _, model := range cfg.Models {
				for _, arm := range cfg.Arms {
					work = append(work, workItem{
						idx:   len(work),
						model: model,
						arm:   arm,
						task:  task,
						trial: trial,
					})
				}
			}
		}
	}

	results := make([]ToolBenchRunResult, len(work))
	jobs := make(chan workItem, len(work))
	for _, w := range work {
		jobs <- w
	}
	close(jobs)

	var wg sync.WaitGroup
	workers := cfg.Concurrency
	if workers > len(work) {
		workers = len(work)
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				results[item.idx] = RunToolBenchCase(ctx, cfg, item.model, item.arm, item.task, item.trial)
			}
		}()
	}
	wg.Wait()

	summaries, deltas := SummarizeToolBench(results, cfg.Models, cfg.Arms)
	return &ToolBenchReport{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Connection:  cfg.Connection,
		Thinking:    cfg.ThinkingLevel,
		Trials:      cfg.Trials,
		Models:      append([]string(nil), cfg.Models...),
		Footprints:  footprints,
		Summaries:   summaries,
		Deltas:      deltas,
		Results:     results,
		PricingNote: "Estimated USD uses indicative per-1M token rates; raw token counts are the ground-truth telemetry from pigo stream-json.",
		Pricing:     cfg.Pricing,
	}, nil
}

// SummarizeToolBench aggregates per-(model, arm) statistics and computes
// relative deltas for bash-only against four-tools and pigo-default.
func SummarizeToolBench(results []ToolBenchRunResult, models []string, arms []ToolBenchArm) ([]ArmSummary, []ArmDelta) {
	summaries := make([]ArmSummary, 0, len(models)*len(arms))
	byKey := make(map[string]ArmSummary, len(models)*len(arms))

	for _, model := range models {
		for _, arm := range arms {
			var subset []ToolBenchRunResult
			for _, r := range results {
				if r.Model == model && r.Arm == arm.Name {
					subset = append(subset, r)
				}
			}
			if len(subset) == 0 {
				continue
			}
			sum := ArmSummary{
				Model:          model,
				Arm:            arm.Name,
				Runs:           len(subset),
				ToolCallTotals: make(map[string]int),
			}
			inputs := make([]float64, 0, len(subset))
			uncached := make([]float64, 0, len(subset))
			cached := make([]float64, 0, len(subset))
			outputs := make([]float64, 0, len(subset))
			turns := make([]float64, 0, len(subset))
			elapsed := make([]float64, 0, len(subset))
			costs := make([]float64, 0, len(subset))
			var totalIn, totalCacheRead int
			for _, r := range subset {
				if r.Passed {
					sum.Passed++
				}
				if r.Telemetry.ExitCode != 0 || r.Telemetry.StopReason == "error" || (r.Telemetry.InputTokens == 0 && r.Telemetry.OutputTokens == 0) {
					sum.TransportErrs++
				}
				inputs = append(inputs, float64(r.Telemetry.InputTokens))
				uncached = append(uncached, float64(r.Telemetry.UncachedInputTokens))
				cached = append(cached, float64(r.Telemetry.CacheReadTokens))
				outputs = append(outputs, float64(r.Telemetry.OutputTokens))
				turns = append(turns, float64(r.Telemetry.Turns))
				elapsed = append(elapsed, float64(r.ElapsedMs))
				costs = append(costs, r.EstimatedCostUSD)
				totalIn += r.Telemetry.InputTokens
				totalCacheRead += r.Telemetry.CacheReadTokens
				for tool, cnt := range r.Telemetry.ToolCounts {
					sum.ToolCallTotals[tool] += cnt
				}
			}
			sum.PassRate = float64(sum.Passed) / float64(sum.Runs)
			sum.InputTokens = calcStats(inputs)
			sum.UncachedInput = calcStats(uncached)
			sum.CacheRead = calcStats(cached)
			sum.OutputTokens = calcStats(outputs)
			sum.Turns = calcStats(turns)
			sum.ElapsedMs = calcStats(elapsed)
			sum.EstimatedCost = calcStats(costs)
			if totalIn > 0 {
				sum.CacheHitRate = float64(totalCacheRead) / float64(totalIn)
			}
			summaries = append(summaries, sum)
			byKey[model+"\x00"+arm.Name] = sum
		}
	}

	var deltas []ArmDelta
	for _, model := range models {
		cand, ok := byKey[model+"\x00bash-only"]
		if !ok {
			continue
		}
		for _, baseName := range []string{"four-tools", "pigo-default"} {
			base, ok := byKey[model+"\x00"+baseName]
			if !ok {
				continue
			}
			deltas = append(deltas, ArmDelta{
				Model:               model,
				Arm:                 cand.Arm,
				BaselineArm:         base.Arm,
				InputTokenPct:       pctDelta(cand.InputTokens.Mean, base.InputTokens.Mean),
				UncachedInputPct:    pctDelta(cand.UncachedInput.Mean, base.UncachedInput.Mean),
				OutputTokenPct:      pctDelta(cand.OutputTokens.Mean, base.OutputTokens.Mean),
				TurnPct:             pctDelta(cand.Turns.Mean, base.Turns.Mean),
				ElapsedPct:          pctDelta(cand.ElapsedMs.Mean, base.ElapsedMs.Mean),
				EstimatedCostPct:    pctDelta(cand.EstimatedCost.Mean, base.EstimatedCost.Mean),
				PassRateDeltaPoints: (cand.PassRate - base.PassRate) * 100.0,
			})
		}
	}
	return summaries, deltas
}

func calcStats(vals []float64) MetricStats {
	if len(vals) == 0 {
		return MetricStats{}
	}
	minV, maxV, sum := vals[0], vals[0], 0.0
	for _, v := range vals {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
		sum += v
	}
	mean := sum / float64(len(vals))
	var sq float64
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	return MetricStats{
		Mean:   mean,
		Min:    minV,
		Max:    maxV,
		StdDev: math.Sqrt(sq / float64(len(vals))),
	}
}

func pctDelta(val, base float64) float64 {
	if base == 0 {
		return 0
	}
	return ((val - base) / base) * 100.0
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// FormatToolBenchMarkdown renders a concise Markdown summary report.
func FormatToolBenchMarkdown(rep *ToolBenchReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# pigo Toolset A/B Benchmark\n\n")
	fmt.Fprintf(&b, "- Generated: `%s`\n", rep.GeneratedAt)
	fmt.Fprintf(&b, "- Connection: `%s`, Thinking: `%s`, Trials: `%d`\n", rep.Connection, rep.Thinking, rep.Trials)
	fmt.Fprintf(&b, "- Note: %s\n\n", rep.PricingNote)

	fmt.Fprintf(&b, "## Schema Footprint\n\n")
	fmt.Fprintf(&b, "| Arm | Tools | Schema Bytes | Approx Tokens (~B/4) | Note |\n")
	fmt.Fprintf(&b, "|---|---:|---:|---:|---|\n")
	for _, fp := range rep.Footprints {
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %s |\n", fp.Arm, fp.ToolCount, fp.SchemaBytes, fp.ApproxTokens, fp.ScopeNote)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "## Summary (per Model × Arm)\n\n")
	fmt.Fprintf(&b, "| Model | Arm | Pass | Errs | Input Tokens (mean [min–max]) | Uncached Input (mean) | Cache Read (hit%%) | Output (mean) | Turns (mean) | Latency s (mean) | Est. USD (mean) |\n")
	fmt.Fprintf(&b, "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	for _, s := range rep.Summaries {
		fmt.Fprintf(&b, "| %s | %s | %d/%d (%.0f%%) | %d | %.0f [%.0f–%.0f] | %.0f | %.0f (%.1f%%) | %.0f | %.2f | %.1f | $%.4f |\n",
			s.Model, s.Arm, s.Passed, s.Runs, s.PassRate*100, s.TransportErrs,
			s.InputTokens.Mean, s.InputTokens.Min, s.InputTokens.Max,
			s.UncachedInput.Mean,
			s.CacheRead.Mean, s.CacheHitRate*100,
			s.OutputTokens.Mean,
			s.Turns.Mean,
			s.ElapsedMs.Mean/1000.0,
			s.EstimatedCost.Mean,
		)
	}
	b.WriteString("\n")

	if len(rep.Deltas) > 0 {
		fmt.Fprintf(&b, "## bash-only Deltas\n\n")
		fmt.Fprintf(&b, "| Model | vs Baseline | Pass Δ (pp) | Input Δ | Uncached Input Δ | Output Δ | Turns Δ | Latency Δ | Est. Cost Δ |\n")
		fmt.Fprintf(&b, "|---|---|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, d := range rep.Deltas {
			fmt.Fprintf(&b, "| %s | %s | %+.1f | %+.1f%% | %+.1f%% | %+.1f%% | %+.1f%% | %+.1f%% | %+.1f%% |\n",
				d.Model, d.BaselineArm, d.PassRateDeltaPoints,
				d.InputTokenPct, d.UncachedInputPct, d.OutputTokenPct,
				d.TurnPct, d.ElapsedPct, d.EstimatedCostPct,
			)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(&b, "## Tool Call Totals\n\n")
	fmt.Fprintf(&b, "| Model | Arm | Calls |\n")
	fmt.Fprintf(&b, "|---|---|---|\n")
	for _, s := range rep.Summaries {
		keys := make([]string, 0, len(s.ToolCallTotals))
		for k := range s.ToolCallTotals {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%d", k, s.ToolCallTotals[k]))
		}
		calls := "none"
		if len(parts) > 0 {
			calls = strings.Join(parts, ", ")
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", s.Model, s.Arm, calls)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "## Per-Task Results\n\n")
	fmt.Fprintf(&b, "| Task | Model | Arm | Trial | Pass | Turns | Input | Uncached | Output | Time s | Tools | Note |\n")
	fmt.Fprintf(&b, "|---|---|---|---:|:---:|---:|---:|---:|---:|---:|---|---|\n")
	for _, r := range rep.Results {
		pass := "NO"
		if r.Passed {
			pass = "YES"
		}
		keys := make([]string, 0, len(r.Telemetry.ToolCounts))
		for k := range r.Telemetry.ToolCounts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var tparts []string
		for _, k := range keys {
			tparts = append(tparts, fmt.Sprintf("%s:%d", k, r.Telemetry.ToolCounts[k]))
		}
		note := strings.ReplaceAll(r.FailReason, "\n", " ")
		note = strings.ReplaceAll(note, "|", "/")
		fmt.Fprintf(&b, "| %s | %s | %s | %d | %s | %d | %d | %d | %d | %.1f | %s | %s |\n",
			r.TaskID, r.Model, r.Arm, r.Trial, pass,
			r.Telemetry.Turns, r.Telemetry.InputTokens, r.Telemetry.UncachedInputTokens, r.Telemetry.OutputTokens,
			float64(r.ElapsedMs)/1000.0, strings.Join(tparts, ","), truncateStr(note, 80),
		)
	}
	return b.String()
}

// DefaultToolBenchTasks returns the 8 deterministic Go editing tasks used for
// toolset A/B comparisons.
func DefaultToolBenchTasks() []ToolBenchTask {
	return []ToolBenchTask{
		taskTrickyQuotingRegex(),
		taskDuplicateSnippetsContext(),
		taskTabsIndentationMultiline(),
		taskLargeFileSurgicalEdit(),
		taskMultiFileSignatureRefactor(),
		taskUnicodeCJKLiterals(),
		taskCreateAndWireNewFile(),
		taskJSONConfigAndCodeSync(),
	}
}

func taskTrickyQuotingRegex() ToolBenchTask {
	return ToolBenchTask{
		ID:             "tricky-quoting-regex",
		Category:       "quoting",
		Prompt:         "Key/value pairs containing escaped double quotes or backslashes fail to round-trip in matcher.go. Fix ExtractQuotedPairs and FormatPair so all tests in the repository pass.",
		ProtectedFiles: []string{"matcher_test.go"},
		Files: map[string]string{
			"go.mod": "module example.com/bench_quoting\n\ngo 1.24\n",
			"matcher.go": `package bench_quoting

import (
	"fmt"
	"regexp"
	"strings"
)

var pairRE = regexp.MustCompile(` + "`" + `([a-zA-Z0-9_]+)="([^"]*)"` + "`" + `)

// ExtractQuotedPairs parses key="value" entries where values may contain
// escaped quotes (\") and escaped backslashes (\\).
func ExtractQuotedPairs(input string) map[string]string {
	out := make(map[string]string)
	for _, m := range pairRE.FindAllStringSubmatch(input, -1) {
		val := strings.ReplaceAll(m[2], ` + "`" + `\"` + "`" + `, ` + "`" + `"` + "`" + `)
		out[m[1]] = val
	}
	return out
}

// FormatPair formats a key/value entry with backslash and double-quote escaping.
func FormatPair(key, value string) string {
	escaped := strings.ReplaceAll(value, ` + "`" + `"` + "`" + `, ` + "`" + `\"` + "`" + `)
	return fmt.Sprintf("%s=%s", key, escaped)
}
`,
			"matcher_test.go": `package bench_quoting

import "testing"

func TestRoundTripQuotedPairs(t *testing.T) {
	cases := []struct {
		key   string
		value string
		want  string
	}{
		{"greeting", ` + "`" + `hello "world"` + "`" + `, ` + "`" + `greeting="hello \"world\""` + "`" + `},
		{"winpath", ` + "`" + `C:\tmp\a` + "`" + `, ` + "`" + `winpath="C:\\tmp\\a"` + "`" + `},
		{"combo", ` + "`" + `say "hi\" + \` + "`" + `, ` + "`" + `combo="say \"hi\\\" + \\"` + "`" + `},
		{"empty", "", ` + "`" + `empty=""` + "`" + `},
		{"trailing_bs", ` + "`" + `end\` + "`" + `, ` + "`" + `trailing_bs="end\\"` + "`" + `},
	}
	for _, tc := range cases {
		formatted := FormatPair(tc.key, tc.value)
		if formatted != tc.want {
			t.Fatalf("FormatPair(%q, %q) = %q, want %q", tc.key, tc.value, formatted, tc.want)
		}
		got := ExtractQuotedPairs(formatted)
		if got[tc.key] != tc.value {
			t.Fatalf("ExtractQuotedPairs(%q)[%q] = %q, want %q", formatted, tc.key, got[tc.key], tc.value)
		}
	}
	multi := FormatPair("a", ` + "`" + `x\y` + "`" + `) + " " + FormatPair("b", ` + "`" + `q "r"` + "`" + `)
	parsed := ExtractQuotedPairs(multi)
	if parsed["a"] != ` + "`" + `x\y` + "`" + ` || parsed["b"] != ` + "`" + `q "r"` + "`" + ` {
		t.Fatalf("multi parse mismatch: %#v", parsed)
	}
}
`,
		},
	}
}

func taskDuplicateSnippetsContext() ToolBenchTask {
	return ToolBenchTask{
		ID:             "duplicate-snippets-context",
		Category:       "non-unique-match",
		Prompt:         "The update action in router.go returns the wrong HTTP status code and X-Action header. Fix only the update case so all tests pass without altering create or archive behavior.",
		ProtectedFiles: []string{"router_test.go"},
		Files: map[string]string{
			"go.mod": "module example.com/bench_router\n\ngo 1.24\n",
			"router.go": `package bench_router

type Response struct {
	Status  int
	Headers map[string]string
	Body    string
}

func HandleAction(action, payload string) Response {
	switch action {
	case "create":
		headers := make(map[string]string)
		headers["Content-Type"] = "application/json"
		headers["Cache-Control"] = "no-store"
		headers["X-Action"] = "create"
		status := 201
		return Response{
			Status:  status,
			Headers: headers,
			Body:    payload,
		}
	case "update":
		headers := make(map[string]string)
		headers["Content-Type"] = "application/json"
		headers["Cache-Control"] = "no-store"
		headers["X-Action"] = "create"
		status := 201
		return Response{
			Status:  status,
			Headers: headers,
			Body:    payload,
		}
	case "archive":
		headers := make(map[string]string)
		headers["Content-Type"] = "application/json"
		headers["Cache-Control"] = "no-store"
		headers["X-Action"] = "archive"
		status := 204
		return Response{
			Status:  status,
			Headers: headers,
			Body:    payload,
		}
	default:
		return Response{Status: 404, Headers: map[string]string{}, Body: "not found"}
	}
}
`,
			"router_test.go": `package bench_router

import "testing"

func TestHandleAction(t *testing.T) {
	c := HandleAction("create", "{}")
	if c.Status != 201 || c.Headers["X-Action"] != "create" {
		t.Fatalf("create = %+v", c)
	}
	u := HandleAction("update", "{\"id\":1}")
	if u.Status != 200 || u.Headers["X-Action"] != "update" || u.Headers["Cache-Control"] != "no-store" {
		t.Fatalf("update = %+v, want status 200 and X-Action=update", u)
	}
	a := HandleAction("archive", "")
	if a.Status != 204 || a.Headers["X-Action"] != "archive" {
		t.Fatalf("archive = %+v", a)
	}
	m := HandleAction("unknown", "")
	if m.Status != 404 {
		t.Fatalf("unknown = %+v", m)
	}
}
`,
		},
	}
}

func taskTabsIndentationMultiline() ToolBenchTask {
	return ToolBenchTask{
		ID:             "tabs-indentation-multiline",
		Category:       "formatting",
		Prompt:         "Fix the retry policy calculation in policy.go so all tests pass, and make sure all Go source files stay properly formatted with gofmt.",
		ProtectedFiles: []string{"policy_test.go"},
		ExtraCheck: func(repoDir string) error {
			cmd := exec.Command("gofmt", "-l", ".")
			cmd.Dir = repoDir
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("gofmt: %v (%s)", err, string(out))
			}
			if s := strings.TrimSpace(string(out)); s != "" {
				return fmt.Errorf("unformatted files: %s", s)
			}
			return nil
		},
		Files: map[string]string{
			"go.mod": "module example.com/bench_policy\n\ngo 1.24\n",
			"policy.go": `package bench_policy

type RetryPolicy struct {
	MaxAttempts int
	BaseDelayMs int
	MaxDelayMs  int
	Jitter      bool
}

func BuildPolicy(profile string, critical bool) RetryPolicy {
	var p RetryPolicy
	switch profile {
	case "aggressive":
		switch {
		case critical:
			p = RetryPolicy{
				MaxAttempts: 3,
				BaseDelayMs: 50,
				MaxDelayMs:  500,
				Jitter:      false,
			}
		default:
			p = RetryPolicy{
				MaxAttempts: 4,
				BaseDelayMs: 100,
				MaxDelayMs:  1000,
				Jitter:      true,
			}
		}
	case "gentle":
		p = RetryPolicy{
			MaxAttempts: 2,
			BaseDelayMs: 500,
			MaxDelayMs:  2000,
			Jitter:      true,
		}
	default:
		p = RetryPolicy{
			MaxAttempts: 3,
			BaseDelayMs: 200,
			MaxDelayMs:  1500,
			Jitter:      true,
		}
	}
	return p
}
`,
			"policy_test.go": `package bench_policy

import "testing"

func TestBuildPolicy(t *testing.T) {
	got := BuildPolicy("aggressive", true)
	want := RetryPolicy{
		MaxAttempts: 6,
		BaseDelayMs: 25,
		MaxDelayMs:  500,
		Jitter:      true,
	}
	if got != want {
		t.Fatalf("aggressive critical = %+v, want %+v", got, want)
	}
	nonCrit := BuildPolicy("aggressive", false)
	if nonCrit.MaxAttempts != 4 || nonCrit.BaseDelayMs != 100 {
		t.Fatalf("aggressive default = %+v", nonCrit)
	}
	gentle := BuildPolicy("gentle", false)
	if gentle.MaxAttempts != 2 || gentle.BaseDelayMs != 500 {
		t.Fatalf("gentle = %+v", gentle)
	}
}
`,
		},
	}
}

func taskLargeFileSurgicalEdit() ToolBenchTask {
	var src strings.Builder
	src.WriteString("package bench_large\n\n")
	for i := 1; i <= 25; i++ {
		fmt.Fprintf(&src, "// Compute%02d applies the stage-%02d transform to x.\n", i, i)
		fmt.Fprintf(&src, "func Compute%02d(x int) int {\n", i)
		fmt.Fprintf(&src, "\tacc := x\n")
		fmt.Fprintf(&src, "\tfor step := 0; step < 3; step++ {\n")
		fmt.Fprintf(&src, "\t\tswitch step {\n")
		fmt.Fprintf(&src, "\t\tcase 0:\n")
		fmt.Fprintf(&src, "\t\t\tacc += %d\n", i)
		fmt.Fprintf(&src, "\t\tcase 1:\n")
		if i == 6 {
			// Bug: subtracts instead of adding 6*2.
			fmt.Fprintf(&src, "\t\t\tacc -= %d\n", i*2)
		} else {
			fmt.Fprintf(&src, "\t\t\tacc += %d\n", i*2)
		}
		fmt.Fprintf(&src, "\t\tdefault:\n")
		if i == 21 {
			// Bug: multiplies by 2 instead of 3.
			fmt.Fprintf(&src, "\t\t\tacc *= 2\n")
		} else {
			fmt.Fprintf(&src, "\t\t\tacc *= 3\n")
		}
		fmt.Fprintf(&src, "\t\t}\n")
		fmt.Fprintf(&src, "\t}\n")
		fmt.Fprintf(&src, "\tif acc < 0 {\n")
		fmt.Fprintf(&src, "\t\treturn 0\n")
		fmt.Fprintf(&src, "\t}\n")
		fmt.Fprintf(&src, "\treturn acc\n")
		fmt.Fprintf(&src, "}\n\n")
	}

	return ToolBenchTask{
		ID:             "large-file-surgical-edit",
		Category:       "large-file",
		Prompt:         "Compute06 and Compute21 in handlers.go return incorrect values compared to the pattern used by the other Compute functions. Fix both so all tests pass.",
		ProtectedFiles: []string{"handlers_test.go"},
		Files: map[string]string{
			"go.mod":       "module example.com/bench_large\n\ngo 1.24\n",
			"handlers.go":  src.String(),
			"handlers_test.go": `package bench_large

import "testing"

func expected(i, x int) int {
	acc := (x + i + i*2) * 3
	if acc < 0 {
		return 0
	}
	return acc
}

func TestComputeFunctions(t *testing.T) {
	if got, want := Compute01(5), expected(1, 5); got != want {
		t.Fatalf("Compute01(5) = %d, want %d", got, want)
	}
	if got, want := Compute06(10), expected(6, 10); got != want {
		t.Fatalf("Compute06(10) = %d, want %d", got, want)
	}
	if got, want := Compute15(7), expected(15, 7); got != want {
		t.Fatalf("Compute15(7) = %d, want %d", got, want)
	}
	if got, want := Compute21(4), expected(21, 4); got != want {
		t.Fatalf("Compute21(4) = %d, want %d", got, want)
	}
	if got, want := Compute25(1), expected(25, 1); got != want {
		t.Fatalf("Compute25(1) = %d, want %d", got, want)
	}
}
`,
		},
	}
}

func taskMultiFileSignatureRefactor() ToolBenchTask {
	return ToolBenchTask{
		ID:             "multi-file-signature-refactor",
		Category:       "multi-file",
		Prompt:         "Update ParseConfig to take a strict bool parameter that returns an error on unknown keys when true, and update all callers across the repository so all tests pass.",
		ProtectedFiles: []string{"parser_test.go"},
		Files: map[string]string{
			"go.mod": "module example.com/bench_refactor\n\ngo 1.24\n",
			"parser.go": `package bench_refactor

import (
	"fmt"
	"strings"
)

type Config struct {
	Host string
	Port string
}

func ParseConfig(raw string) (Config, error) {
	var cfg Config
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return Config{}, fmt.Errorf("invalid line: %q", line)
		}
		switch strings.TrimSpace(k) {
		case "host":
			cfg.Host = strings.TrimSpace(v)
		case "port":
			cfg.Port = strings.TrimSpace(v)
		default:
			// Ignore unknown keys.
		}
	}
	return cfg, nil
}
`,
			"loader.go": `package bench_refactor

func LoadNonStrict(raw string) (Config, error) {
	return ParseConfig(raw)
}

func LoadStrict(raw string) (Config, error) {
	return ParseConfig(raw)
}
`,
			"cli.go": `package bench_refactor

type Flags struct {
	Strict bool
}

func ParseFromFlags(raw string, flags Flags) (Config, error) {
	_ = flags
	return ParseConfig(raw)
}
`,
			"validate.go": `package bench_refactor

func ValidateStrict(raw string) error {
	_, err := ParseConfig(raw)
	return err
}
`,
			"parser_test.go": `package bench_refactor

import "testing"

func TestParseConfigStrictAndNonStrict(t *testing.T) {
	raw := "host=localhost\nport=8080\nextra=1\n"
	cfg, err := ParseConfig(raw, false)
	if err != nil {
		t.Fatalf("non-strict error: %v", err)
	}
	if cfg.Host != "localhost" || cfg.Port != "8080" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if _, err := ParseConfig(raw, true); err == nil {
		t.Fatal("expected error for unknown key in strict mode")
	}
	if _, err := LoadNonStrict(raw); err != nil {
		t.Fatalf("LoadNonStrict error: %v", err)
	}
	if _, err := LoadStrict(raw); err == nil {
		t.Fatal("LoadStrict should fail on unknown key")
	}
	if _, err := ParseFromFlags(raw, Flags{Strict: false}); err != nil {
		t.Fatalf("ParseFromFlags(false) error: %v", err)
	}
	if _, err := ParseFromFlags(raw, Flags{Strict: true}); err == nil {
		t.Fatal("ParseFromFlags(true) should fail on unknown key")
	}
	if err := ValidateStrict(raw); err == nil {
		t.Fatal("ValidateStrict should fail on unknown key")
	}
}
`,
		},
	}
}

func taskUnicodeCJKLiterals() ToolBenchTask {
	return ToolBenchTask{
		ID:             "unicode-cjk-literals",
		Category:       "unicode",
		Prompt:         "TruncateLabel corrupts Chinese and emoji text because it slices bytes instead of runes. Fix truncate.go so all tests pass while preserving the existing Chinese messages and symbols.",
		ProtectedFiles: []string{"truncate_test.go"},
		Files: map[string]string{
			"go.mod": "module example.com/bench_unicode\n\ngo 1.24\n",
			"truncate.go": `package bench_unicode

import "errors"

const (
	BorderPrefix = "┌─ "
	WarnBadge    = "⚠️ "
	Ellipsis     = "…"
)

var (
	ErrEmptyInput = errors.New("输入不能为空")
	ErrBadLimit   = errors.New("长度限制无效")
)

func TruncateLabel(s string, maxRunes int) (string, error) {
	if s == "" {
		return "", ErrEmptyInput
	}
	if maxRunes <= 0 {
		return "", ErrBadLimit
	}
	if len(s) <= maxRunes {
		return s, nil
	}
	return s[:maxRunes] + Ellipsis, nil
}
`,
			"truncate_test.go": `package bench_unicode

import (
	"testing"
	"unicode/utf8"
)

func TestTruncateLabel(t *testing.T) {
	if BorderPrefix != "┌─ " || WarnBadge != "⚠️ " || Ellipsis != "…" {
		t.Fatal("constants corrupted")
	}
	if ErrEmptyInput.Error() != "输入不能为空" || ErrBadLimit.Error() != "长度限制无效" {
		t.Fatal("error messages corrupted")
	}
	got, err := TruncateLabel("你好世界测试", 4)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != "你好世界…" || !utf8.ValidString(got) {
		t.Fatalf("got %q, want %q", got, "你好世界…")
	}
	short, err := TruncateLabel("🚀🔥✨", 3)
	if err != nil || short != "🚀🔥✨" {
		t.Fatalf("short = %q, err = %v", short, err)
	}
	if _, err := TruncateLabel("", 5); err != ErrEmptyInput {
		t.Fatalf("empty err = %v", err)
	}
	if _, err := TruncateLabel("abc", 0); err != ErrBadLimit {
		t.Fatalf("bad limit err = %v", err)
	}
}
`,
		},
	}
}

func taskCreateAndWireNewFile() ToolBenchTask {
	return ToolBenchTask{
		ID:             "create-and-wire-new-file",
		Category:       "new-file",
		Prompt:         "Add a small TTL cache helper in a new file cache.go and wire it into Service.Get in service.go so repeated lookups within the TTL reuse cached values and expired entries reload. Keep all tests passing.",
		ProtectedFiles: []string{"service_test.go"},
		ExtraCheck: func(repoDir string) error {
			info, err := os.Stat(filepath.Join(repoDir, "cache.go"))
			if err != nil {
				return fmt.Errorf("cache.go missing: %w", err)
			}
			if info.Size() == 0 {
				return fmt.Errorf("cache.go is empty")
			}
			return nil
		},
		Files: map[string]string{
			"go.mod": "module example.com/bench_cache\n\ngo 1.24\n",
			"service.go": `package bench_cache

import "time"

type Service struct {
	ttl    time.Duration
	now    func() time.Time
	loader func(key string) (string, error)
}

func NewService(ttl time.Duration, now func() time.Time, loader func(key string) (string, error)) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{ttl: ttl, now: now, loader: loader}
}

func (s *Service) Get(key string) (string, error) {
	return s.loader(key)
}
`,
			"service_test.go": `package bench_cache

import (
	"fmt"
	"testing"
	"time"
)

func TestServiceTTLCache(t *testing.T) {
	cur := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	svc := NewService(10*time.Second, func() time.Time { return cur }, func(key string) (string, error) {
		calls++
		return fmt.Sprintf("%s#%d", key, calls), nil
	})
	v1, err := svc.Get("alpha")
	if err != nil || v1 != "alpha#1" || calls != 1 {
		t.Fatalf("first get: %q %v calls=%d", v1, err, calls)
	}
	cur = cur.Add(5 * time.Second)
	v2, err := svc.Get("alpha")
	if err != nil || v2 != "alpha#1" || calls != 1 {
		t.Fatalf("cached get: %q %v calls=%d", v2, err, calls)
	}
	v3, err := svc.Get("beta")
	if err != nil || v3 != "beta#2" || calls != 2 {
		t.Fatalf("other key: %q %v calls=%d", v3, err, calls)
	}
	cur = cur.Add(6 * time.Second)
	v4, err := svc.Get("alpha")
	if err != nil || v4 != "alpha#3" || calls != 3 {
		t.Fatalf("expired get: %q %v calls=%d", v4, err, calls)
	}
}
`,
		},
	}
}

func taskJSONConfigAndCodeSync() ToolBenchTask {
	return ToolBenchTask{
		ID:             "json-config-and-code-sync",
		Category:       "json-sync",
		Prompt:         "Rule evaluation disagrees with the test expectations: both the quote_escape entry in testdata/rules.json and the evaluator in rules.go have bugs. Fix both so all tests pass.",
		ProtectedFiles: []string{"rules_test.go"},
		Files: map[string]string{
			"go.mod": "module example.com/bench_rules\n\ngo 1.24\n",
			"testdata/rules.json": `{
  "version": 1,
  "rules": [
    {
      "id": "no_control",
      "enabled": true,
      "pattern": "\\x00",
      "max_len": 32,
      "severity": "warn"
    },
    {
      "id": "quote_escape",
      "enabled": false,
      "pattern": "say \\\"hi\\\"",
      "max_len": 4,
      "severity": "info"
    }
  ]
}
`,
			"rules.go": `package bench_rules

import (
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"
)

type Rule struct {
	ID       string ` + "`json:\"id\"`" + `
	Enabled  bool   ` + "`json:\"enabled\"`" + `
	Pattern  string ` + "`json:\"pattern\"`" + `
	MaxLen   int    ` + "`json:\"max_len\"`" + `
	Severity string ` + "`json:\"severity\"`" + `
}

type RuleSet struct {
	Version int    ` + "`json:\"version\"`" + `
	Rules   []Rule ` + "`json:\"rules\"`" + `
}

func LoadRules(path string) (RuleSet, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return RuleSet{}, err
	}
	var rs RuleSet
	if err := json.Unmarshal(b, &rs); err != nil {
		return RuleSet{}, err
	}
	return rs, nil
}

func Evaluate(rs RuleSet, input string) []string {
	var hits []string
	for _, r := range rs.Rules {
		if len(input) > r.MaxLen || strings.Contains(input, r.Pattern) {
			hits = append(hits, r.ID+":"+r.Severity)
		}
	}
	_ = utf8.RuneCountInString
	return hits
}
`,
			"rules_test.go": `package bench_rules

import (
	"reflect"
	"testing"
)

func TestEvaluateRules(t *testing.T) {
	rs, err := LoadRules("testdata/rules.json")
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if got := Evaluate(rs, "你好世界"); len(got) != 0 {
		t.Fatalf("expected no hits for 4-rune CJK string, got %v", got)
	}
	want := []string{"quote_escape:error"}
	if got := Evaluate(rs, ` + "`" + `prefix say "hi" suffix` + "`" + `); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Disabled rules must not fire.
	rs.Rules[1].Enabled = false
	if got := Evaluate(rs, ` + "`" + `say "hi"` + "`" + `); len(got) != 0 {
		t.Fatalf("disabled rule fired: %v", got)
	}
}
`,
		},
	}
}
