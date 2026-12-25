// This file defines LiveConfig, the mutable run configuration a control command
// may change mid-session. It was moved verbatim from cmd/pigo (the former
// liveRunConfig) and exported so the run, repl, btw, status and goal
// subpackages can read and mutate it through the Host contract. The run closure
// reads it on every prompt, so a /model switch takes effect on the next turn.
// It carries no lock: it is read and written only on the REPL's single main
// goroutine (slash actions and the run are both invoked synchronously from the
// REPL loop, never concurrently).
package cli

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/session"
	"github.com/smallnest/pigo/internal/swarm"
)

// LiveConfig is the mutable run configuration a control command may change
// mid-session.
type LiveConfig struct {
	Model        string
	ProviderName string
	Provider     provider.Provider
	Connection   string
	BaseURL      string
	Protocol     string
	// ThinkingLevel is the reasoning-effort level applied to each turn. It is
	// seeded from the resolved config chain and read on every prompt.
	ThinkingLevel agentcore.ThinkingLevel
	// ConfigPath is the user config.toml path that live-state commands (/think,
	// /effort) persist their changes to. Empty disables persistence (embedders,
	// tests, and headless runs that never expose slash commands).
	ConfigPath string
	// ContextWindow is the model's total context-token budget, used to gate
	// automatic compaction. When 0 the window is unknown and auto-compaction is
	// disabled; the REPL seeds it with a conservative default so long sessions
	// still compact rather than overflow.
	ContextWindow   int
	MaxOutputTokens int
	ServiceTier     string

	// FetchedModels is the online model catalog pulled from the live provider's
	// endpoint by an explicit "/models fetch" (issue #566), sorted and
	// deduplicated. It is session-lifetime state: /model prefers it over the
	// heuristic chain for ids it contains (so a fetched id stays on the gateway
	// that serves it) and /models fetch refreshes it. Nil until the first
	// successful fetch; never persisted.
	FetchedModels []string
	FetchedAt     time.Time
}

// ApplySessionDefaults fills runtime fields that are still empty from a resumed
// session header and resolves a provider best-effort when the caller did not
// supply one. It is the fallback for embedders that open a session directly,
// without going through cmd/pigo's flag/session precedence resolution; explicit
// non-empty live fields always win.
func ApplySessionDefaults(live *LiveConfig, h session.SessionHeader) {
	if live == nil {
		return
	}
	if live.Model == "" {
		live.Model = h.Model
	}
	if live.ProviderName == "" {
		live.ProviderName = h.Provider
	}
	if live.Connection == "" {
		live.Connection = h.Connection
	}
	if live.BaseURL == "" {
		live.BaseURL = h.BaseURL
	}
	if live.Protocol == "" {
		live.Protocol = h.Protocol
	}
	if live.ThinkingLevel == "" && h.ThinkingLevel != "" {
		live.ThinkingLevel = agentcore.ThinkingLevel(h.ThinkingLevel)
	}
	if live.Provider != nil || live.Model == "" {
		return
	}
	providerName := live.ProviderName
	if live.Protocol != "" && live.BaseURL != "" {
		providerName = ""
	}
	if prov, resolved, err := provider.ResolveProvider(live.Model, live.BaseURL, live.Protocol, providerName, os.Getenv); err == nil {
		live.Provider = prov
		live.ProviderName = resolved
	}
}

// RestoreSessionRuntime copies a resumed session's non-secret runtime
// configuration onto live and rebuilds the provider transport when it changed.
// Explicit custom endpoints (protocol + base URL both set) are resolved by
// protocol rather than by the recorded provider name, because a protocol
// selector like openai/resp_api resolves to the generic "openai" driver and
// would otherwise conflict with the openai registry spec's Chat Completions
// protocol on resume.
func RestoreSessionRuntime(live *LiveConfig, h session.SessionHeader, env func(string) string) error {
	if live == nil {
		return nil
	}
	changed := false
	if h.Model != "" && h.Model != live.Model {
		live.Model = h.Model
		changed = true
	}
	if h.BaseURL != "" && h.BaseURL != live.BaseURL {
		live.BaseURL = h.BaseURL
		changed = true
	}
	if h.Protocol != "" && h.Protocol != live.Protocol {
		live.Protocol = h.Protocol
		changed = true
	}
	if h.Provider != "" && h.Provider != live.ProviderName {
		live.ProviderName = h.Provider
		changed = true
	}
	if h.ThinkingLevel != "" {
		if lvl := agentcore.ThinkingLevel(h.ThinkingLevel); lvl != live.ThinkingLevel {
			live.ThinkingLevel = lvl
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if env == nil {
		env = os.Getenv
	}
	providerName := live.ProviderName
	if live.Protocol != "" && live.BaseURL != "" {
		providerName = ""
	}
	prov, resolved, err := provider.ResolveProvider(live.Model, live.BaseURL, live.Protocol, providerName, env)
	if err != nil {
		return err
	}
	live.Provider = prov
	live.ProviderName = resolved
	return nil
}

// DefaultContextWindow is the fallback context-token budget used when a model's
// true window is unknown. It is deliberately large so auto-compaction only fires
// on genuinely long sessions (threshold = window - ReserveTokens), never on
// ordinary short exchanges.
const DefaultContextWindow = 128000

// BindLiveSubagents binds the interactive session's mutable LiveConfig and
// CredentialStore onto the shared swarm/task LLMResolver found via tools.
func BindLiveSubagents(tools []agentcore.AgentTool, live *LiveConfig, creds *provider.CredentialStore) {
	mgr := run.SwarmFromTools(tools)
	if mgr == nil {
		return
	}
	BindLiveResolver(mgr.Resolver(), live, creds)
}

// BindLiveResolver binds a mutable LiveConfig and CredentialStore directly onto
// resolver so /model and /think switches propagate to task sub-agents even when
// tool policy removes the swarm tool.
func BindLiveResolver(resolver *swarm.LLMResolver, live *LiveConfig, creds *provider.CredentialStore) {
	if resolver == nil || live == nil {
		return
	}
	resolver.BindParent(func() swarm.ParentLLM {
		var getKey func(context.Context, string) string
		if creds != nil {
			getKey = creds.GetAPIKey
		}
		return swarm.ParentLLM{
			Model:           live.Model,
			ProviderName:    live.ProviderName,
			Provider:        live.Provider,
			BaseURL:         live.BaseURL,
			Protocol:        live.Protocol,
			ThinkingLevel:   live.ThinkingLevel,
			ContextWindow:   live.ContextWindow,
			MaxOutputTokens: live.MaxOutputTokens,
			ServiceTier:     live.ServiceTier,
			FetchedModels:   slices.Clone(live.FetchedModels),
			GetAPIKey:       getKey,
		}
	})
}
