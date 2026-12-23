package swarm

import (
	"context"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
)

func TestLLMResolverInheritAndLiveSwitch(t *testing.T) {
	parent := ParentLLM{
		Model:         "claude-opus-4-8",
		ProviderName:  "anthropic",
		ThinkingLevel: agentcore.ThinkingMedium,
		GetAPIKey:     func(context.Context, string) string { return "sk-parent" },
	}
	r := NewLLMResolver(func() ParentLLM { return parent }, config.FileConfig{}, func(string) string { return "" })

	got, err := r.Resolve(ModelRequest{})
	if err != nil {
		t.Fatalf("Resolve inherit: %v", err)
	}
	if got.Model != "claude-opus-4-8" || got.ProviderName != "anthropic" || got.ThinkingLevel != agentcore.ThinkingMedium {
		t.Fatalf("unexpected inherited LLM: %+v", got)
	}
	if got.Source != "inherit" {
		t.Errorf("source = %q, want inherit", got.Source)
	}

	// Simulate /model + /think switch on the parent.
	parent.Model = "deepseek-chat"
	parent.ProviderName = "deepseek"
	parent.ThinkingLevel = agentcore.ThinkingHigh
	got2, err := r.Resolve(ModelRequest{Model: "inherit"})
	if err != nil {
		t.Fatalf("Resolve after switch: %v", err)
	}
	if got2.Model != "deepseek-chat" || got2.ProviderName != "deepseek" || got2.ThinkingLevel != agentcore.ThinkingHigh {
		t.Fatalf("expected updated parent LLM, got %+v", got2)
	}
}

func TestLLMResolverDifferentProviderDoesNotLeakParentKey(t *testing.T) {
	parent := ParentLLM{
		Model:        "claude-opus-4-8",
		ProviderName: "anthropic",
		GetAPIKey:    func(context.Context, string) string { return "sk-ant-secret" },
	}
	env := map[string]string{"DEEPSEEK_API_KEY": "sk-ds-secret"}
	r := NewLLMResolver(func() ParentLLM { return parent }, config.FileConfig{}, func(k string) string { return env[k] })

	got, err := r.Resolve(ModelRequest{Model: "deepseek-chat @high"})
	if err != nil {
		t.Fatalf("Resolve deepseek-chat: %v", err)
	}
	if got.ProviderName != "deepseek" {
		t.Fatalf("provider = %q, want deepseek", got.ProviderName)
	}
	if got.Model != "deepseek-chat" || got.ThinkingLevel != agentcore.ThinkingHigh {
		t.Fatalf("got model=%q think=%q, want deepseek-chat/high", got.Model, got.ThinkingLevel)
	}
	if key := got.GetAPIKey(context.Background(), "deepseek"); key != "sk-ds-secret" {
		t.Fatalf("got API key %q, want sk-ds-secret (must not leak parent key)", key)
	}

	// Missing key for another provider fails fast with an actionable error.
	rNoKey := NewLLMResolver(func() ParentLLM { return parent }, config.FileConfig{}, func(string) string { return "" })
	_, err = rNoKey.Resolve(ModelRequest{Model: "deepseek-chat"})
	if err == nil {
		t.Fatal("expected missing API key error for deepseek")
	}
	if !strings.Contains(err.Error(), "DEEPSEEK_API_KEY") {
		t.Errorf("error %q should name DEEPSEEK_API_KEY", err.Error())
	}
}

func TestLLMResolverConnectionsAndAliases(t *testing.T) {
	fileCfg := config.FileConfig{
		Connections: map[string]config.ConnectionConfig{
			"corp": {
				Provider:  "openai-chat",
				Model:     "internal-coder",
				BaseURL:   "https://llm.example.com/v1",
				Protocol:  "openai",
				APIKeyEnv: "CORP_API_KEY",
				Models: map[string]config.ModelConfig{
					"internal-coder": {
						ContextWindow:   64000,
						MaxOutputTokens: 8192,
						ReasoningEffort: "high",
						ServiceTier:     "fast",
					},
					"internal-mini": {
						ContextWindow: 32000,
					},
				},
			},
		},
		Swarm: config.SwarmConfig{
			Models: map[string]string{
				"fast":  "corp:internal-mini @low",
				"coder": "corp",
				"loopA": "loopB",
				"loopB": "loopA",
			},
		},
	}
	env := map[string]string{"CORP_API_KEY": "sk-corp-value"}
	r := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, fileCfg, func(k string) string { return env[k] })

	// Connection alias with model metadata.
	coder, err := r.Resolve(ModelRequest{Model: "coder"})
	if err != nil {
		t.Fatalf("Resolve coder: %v", err)
	}
	if coder.Connection != "corp" || coder.Model != "internal-coder" || coder.ContextWindow != 64000 ||
		coder.MaxOutputTokens != 8192 || coder.ThinkingLevel != agentcore.ThinkingHigh || coder.ServiceTier != "fast" {
		t.Fatalf("unexpected coder resolution: %+v", coder)
	}
	if key := coder.GetAPIKey(context.Background(), coder.ProviderName); key != "sk-corp-value" {
		t.Fatalf("coder key = %q, want sk-corp-value", key)
	}

	// Alias expanding to <connection>:<model> @effort.
	fast, err := r.Resolve(ModelRequest{Model: "fast"})
	if err != nil {
		t.Fatalf("Resolve fast: %v", err)
	}
	if fast.Connection != "corp" || fast.Model != "internal-mini" || fast.ThinkingLevel != agentcore.ThinkingLow || fast.ContextWindow != 32000 {
		t.Fatalf("unexpected fast resolution: %+v", fast)
	}

	// Cycle detection.
	if _, err := r.Resolve(ModelRequest{Model: "loopA"}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected alias cycle error, got %v", err)
	}

	// FormatCatalog lists main, aliases, connections without leaking secret values.
	cat := r.FormatCatalog("fast")
	for _, want := range []string{"claude-opus-4-8", "fast", "corp", "configured"} {
		if !strings.Contains(cat, want) {
			t.Errorf("catalog missing %q:\n%s", want, cat)
		}
	}
	if strings.Contains(cat, "sk-corp-value") {
		t.Fatalf("catalog leaked secret value:\n%s", cat)
	}
}

func TestLLMResolverNoFirstPartyKeyLeakToCustomConnection(t *testing.T) {
	fileCfg := config.FileConfig{
		Connections: map[string]config.ConnectionConfig{
			"thirdparty": {
				Provider:  "openai-chat",
				Model:     "custom-model",
				BaseURL:   "https://thirdparty.example/v1",
				APIKeyEnv: "TP_API_KEY",
			},
		},
	}
	// OPENAI_API_KEY is set, TP_API_KEY is NOT set. Must fail instead of leaking.
	env := map[string]string{"OPENAI_API_KEY": "sk-personal-openai"}
	r := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, fileCfg, func(k string) string { return env[k] })

	if _, err := r.Resolve(ModelRequest{Model: "thirdparty"}); err == nil || !strings.Contains(err.Error(), "TP_API_KEY") {
		t.Fatalf("expected missing TP_API_KEY error (no OPENAI_API_KEY leak), got %v", err)
	}
	if r.connectionHasKey("thirdparty", fileCfg.Connections["thirdparty"]) {
		t.Fatal("connectionHasKey must be false when TP_API_KEY is unset")
	}
}

func TestLLMResolverCustomParentDoesNotLeakToOpenRouterSlashModel(t *testing.T) {
	parent := ParentLLM{
		Model:        "claude-opus-4-8",
		ProviderName: "anthropic",
		BaseURL:      "https://proxy.corp.example/v1",
		Protocol:     "anthropic",
		GetAPIKey:    func(context.Context, string) string { return "sk-corp-anthropic" },
	}
	env := map[string]string{"OPENROUTER_API_KEY": "sk-or-key"}
	r := NewLLMResolver(func() ParentLLM { return parent }, config.FileConfig{}, func(k string) string { return env[k] })

	got, err := r.Resolve(ModelRequest{Model: "openai/o3-mini"})
	if err != nil {
		t.Fatalf("Resolve openai/o3-mini: %v", err)
	}
	if got.ProviderName != "openrouter" {
		t.Fatalf("provider = %q, want openrouter", got.ProviderName)
	}
	if got.BaseURL != "" {
		t.Fatalf("BaseURL leaked from parent: %q", got.BaseURL)
	}
	if k := got.GetAPIKey(context.Background(), got.ProviderName); k != "sk-or-key" {
		t.Fatalf("API key leaked from parent: got %q, want sk-or-key", k)
	}
}

func TestLLMResolverCallerEffortOverridesAliasEffort(t *testing.T) {
	fileCfg := config.FileConfig{
		Swarm: config.SwarmConfig{
			Models: map[string]string{"fast": "deepseek-chat @low"},
		},
	}
	env := map[string]string{"DEEPSEEK_API_KEY": "sk-ds"}
	r := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, fileCfg, func(k string) string { return env[k] })

	got, err := r.Resolve(ModelRequest{Model: "fast @high"})
	if err != nil {
		t.Fatalf("Resolve fast @high: %v", err)
	}
	if got.ThinkingLevel != agentcore.ThinkingHigh {
		t.Fatalf("ThinkingLevel = %q, want high (caller overrides alias)", got.ThinkingLevel)
	}
}
