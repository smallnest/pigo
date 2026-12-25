// This file adapts the live session configuration into the model/tool binding
// a model-backed hook ("prompt" / "agent") evaluates under, mirroring
// BuildRecapConfig: the evaluator reads live state on every evaluation so a
// mid-session /model switch takes effect on the next hook.
package cli

import (
	"context"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
)

// HookModelSettings returns a live-settings callback for run.InstallModelEvaluator
// backed by live, creds, reg, and cwd. The returned closure dereferences live on
// every call (never captures a snapshot), so /model, /think, and credential
// refreshes are honored. A nil live yields an empty-model binding whose
// evaluations fail open, which is harmless when no model-backed hooks exist.
func HookModelSettings(live *LiveConfig, creds *provider.CredentialStore, reg *agenttool.ToolRegistry, cwd string) func() run.HookModelSettings {
	return func() run.HookModelSettings {
		if live == nil {
			return run.HookModelSettings{ProjectDir: cwd}
		}
		var tools []agentcore.AgentTool
		if reg != nil {
			tools = reg.List()
		}
		return run.HookModelSettings{
			Model:           live.Model,
			ProviderName:    live.ProviderName,
			Provider:        live.Provider,
			GetAPIKey:       getAPIKey(creds),
			MaxOutputTokens: live.MaxOutputTokens,
			ServiceTier:     live.ServiceTier,
			ProjectDir:      cwd,
			Tools:           tools,
			Registry:        reg,
		}
	}
}

// getAPIKey returns a fresh-key resolver over creds, or nil when creds is nil
// so the evaluator falls back to its static key.
func getAPIKey(creds *provider.CredentialStore) func(ctx context.Context, providerName string) string {
	if creds == nil {
		return nil
	}
	return creds.GetAPIKey
}
