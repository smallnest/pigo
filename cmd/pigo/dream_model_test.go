package main

import (
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/dream"
)

func TestResolveDreamConsolidator_Precedence(t *testing.T) {
	t.Run("inherits main model when dream.model unset", func(t *testing.T) {
		opts := cliOptions{
			model:    "gpt-4o-mini",
			provider: "openai",
			apiKey:   "sk-test",
			dreamCfg: dream.NewConfig(nil, 7, 20),
		}
		cons, err := resolveDreamConsolidator(opts, agentcore.ThinkingOff)
		if err != nil {
			t.Fatalf("resolveDreamConsolidator inherit: %v", err)
		}
		if cons == nil {
			t.Fatal("expected non-nil consolidator")
		}
	})

	t.Run("uses dream.model override when configured without CLI flag", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "sk-env-openai")
		opts := cliOptions{
			model:    "claude-sonnet-4-5",
			provider: "anthropic",
			apiKey:   "sk-ant-test",
			dreamCfg: dream.NewConfig(nil, 7, 20).WithModel("fast"),
			fileCfg: config.FileConfig{
				Swarm: config.SwarmConfig{
					Models: map[string]string{
						"fast": "openai:gpt-4o-mini",
					},
				},
				Connections: map[string]config.ConnectionConfig{
					"openai": {
						Provider:  "openai",
						APIKeyEnv: "OPENAI_API_KEY",
					},
				},
			},
		}
		cons, err := resolveDreamConsolidator(opts, agentcore.ThinkingOff)
		if err != nil {
			t.Fatalf("resolveDreamConsolidator override: %v", err)
		}
		if cons == nil {
			t.Fatal("expected non-nil consolidator")
		}
	})

	t.Run("explicit CLI model overrides dream.model", func(t *testing.T) {
		opts := cliOptions{
			model:    "gpt-4o-mini",
			provider: "openai",
			apiKey:   "sk-test",
			explicit: map[string]bool{"model": true},
			dreamCfg: dream.NewConfig(nil, 7, 20).WithModel("nonexistent-connection:bad-model"),
		}
		cons, err := resolveDreamConsolidator(opts, agentcore.ThinkingOff)
		if err != nil {
			t.Fatalf("explicit CLI --model should bypass dream.model, got: %v", err)
		}
		if cons == nil {
			t.Fatal("expected non-nil consolidator")
		}
	})

	t.Run("invalid dream.model returns error", func(t *testing.T) {
		t.Setenv("OPENROUTER_API_KEY", "")
		t.Setenv("OPENAI_API_KEY", "")
		opts := cliOptions{
			model:    "gpt-4o-mini",
			provider: "openai",
			apiKey:   "sk-test",
			dreamCfg: dream.NewConfig(nil, 7, 20).WithModel("missing-conn:model"),
		}
		if _, err := resolveDreamConsolidator(opts, agentcore.ThinkingOff); err == nil {
			t.Fatal("expected error for unknown dream.model connection")
		}
	})
}
