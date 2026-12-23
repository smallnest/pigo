// Package swarm implements Antigravity and Claude Code-inspired multi-agent
// swarm orchestration with per-worker LLM selection, isolated git worktrees,
// a shared message board, and full worker lifecycle control.
package swarm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
)

// ParentLLM captures the live LLM configuration of the main (coordinator)
// agent so workers that omit an explicit model inherit the parent cleanly.
type ParentLLM struct {
	Model           string
	ProviderName    string
	Provider        provider.Provider
	BaseURL         string
	Protocol        string
	ThinkingLevel   agentcore.ThinkingLevel
	ContextWindow   int
	MaxOutputTokens int
	ServiceTier     string
	FetchedModels   []string
	GetAPIKey       func(ctx context.Context, providerName string) string
}

// ModelRequest describes which LLM a task sub-agent or swarm worker should use.
// Empty fields inherit from the parent agent (or from swarm default when set).
type ModelRequest struct {
	Model         string
	Provider      string
	Connection    string
	ThinkingLevel string
}

// ResolvedLLM is a fully resolved, ready-to-run LLM binding for one worker or
// sub-agent call.
type ResolvedLLM struct {
	Model           string
	ProviderName    string
	Connection      string
	BaseURL         string
	Protocol        string
	ThinkingLevel   agentcore.ThinkingLevel
	ContextWindow   int
	MaxOutputTokens int
	ServiceTier     string
	Source          string // e.g. "inherit", "alias:fast", "connection:ds", "provider:deepseek"
	Stream          provider.StreamFn
	GetAPIKey       func(ctx context.Context, providerName string) string
}

// Display returns a concise label suitable for status rows and board entries.
func (r ResolvedLLM) Display() string {
	if r.Model == "" {
		return "(unset)"
	}
	if r.ThinkingLevel != "" && r.ThinkingLevel != agentcore.ThinkingOff {
		return fmt.Sprintf("%s@%s", r.Model, r.ThinkingLevel)
	}
	return r.Model
}

// ModelCatalogEntry describes one selectable LLM source (never contains secrets).
type ModelCatalogEntry struct {
	Name       string
	Kind       string // "alias", "connection", "provider"
	Detail     string
	Configured bool
}

// ModelCatalog summarizes the LLMs available to swarm workers and task calls.
type ModelCatalog struct {
	ParentModel   string
	ParentProv    string
	DefaultWorker string
	Aliases       []ModelCatalogEntry
	Connections   []ModelCatalogEntry
	Providers     []ModelCatalogEntry
}

// LLMResolver resolves per-worker and per-task LLM selections against the
// parent's live configuration, config.toml [swarm.models] aliases, named
// [connections] / [providers], and the built-in provider registry.
//
// It is safe for concurrent use: parent lookups go through the bound callback
// and streamOverride is guarded by a mutex.
type LLMResolver struct {
	mu             sync.RWMutex
	parentFn       func() ParentLLM
	fileCfg        config.FileConfig
	env            func(string) string
	streamOverride func(ResolvedLLM) provider.StreamFn
}

// NewLLMResolver creates a resolver backed by parentFn, fileCfg, and env.
// If env is nil it defaults to os.Getenv.
func NewLLMResolver(parentFn func() ParentLLM, fileCfg config.FileConfig, env func(string) string) *LLMResolver {
	if env == nil {
		env = os.Getenv
	}
	return &LLMResolver{
		parentFn: parentFn,
		fileCfg:  fileCfg,
		env:      env,
	}
}

// BindParent updates the parent live-config callback (used after the REPL or
// TUI creates its mutable LiveConfig so /model and /think switches propagate).
func (r *LLMResolver) BindParent(fn func() ParentLLM) {
	r.mu.Lock()
	r.parentFn = fn
	r.mu.Unlock()
}

// SetStreamOverrideForTest replaces provider stream construction for unit
// tests and skips external credential checks so tests run offline.
func (r *LLMResolver) SetStreamOverrideForTest(fn func(ResolvedLLM) provider.StreamFn) {
	r.mu.Lock()
	r.streamOverride = fn
	r.mu.Unlock()
}

func (r *LLMResolver) parent() ParentLLM {
	r.mu.RLock()
	fn := r.parentFn
	r.mu.RUnlock()
	if fn == nil {
		return ParentLLM{}
	}
	return fn()
}

func (r *LLMResolver) getStreamOverride() func(ResolvedLLM) provider.StreamFn {
	r.mu.RLock()
	fn := r.streamOverride
	r.mu.RUnlock()
	return fn
}

// Resolve turns req into a runnable ResolvedLLM. Credentials from the parent
// agent are never leaked to a different provider.
func (r *LLMResolver) Resolve(req ModelRequest) (ResolvedLLM, error) {
	parent := r.parent()
	override := r.getStreamOverride()
	profiles := r.fileCfg.ConnectionProfiles()

	rawModel := strings.TrimSpace(req.Model)
	rawProvider := strings.TrimSpace(req.Provider)
	rawConn := strings.TrimSpace(req.Connection)
	rawThink := strings.TrimSpace(req.ThinkingLevel)

	// Parse optional @<effort> suffix on the initial model spec.
	var parsedThink agentcore.ThinkingLevel
	if rawModel != "" {
		m, th, err := splitModelEffort(rawModel)
		if err != nil {
			return ResolvedLLM{}, err
		}
		rawModel = m
		parsedThink = th
	}
	if rawThink != "" {
		th, err := parseThinkingLevel(rawThink)
		if err != nil {
			return ResolvedLLM{}, err
		}
		parsedThink = th
	}

	// Expand [swarm.models] aliases when no explicit connection/provider forces
	// another target. Guard against cyclic alias definitions.
	source := ""
	if rawModel != "" && rawConn == "" && rawProvider == "" {
		const maxAliasDepth = 4
		seen := make(map[string]bool)
		for depth := 0; depth < maxAliasDepth; depth++ {
			target, ok := lookupFold(r.fileCfg.Swarm.Models, rawModel)
			if !ok {
				break
			}
			key := strings.ToLower(rawModel)
			if seen[key] {
				return ResolvedLLM{}, fmt.Errorf("swarm model alias cycle involving %q", rawModel)
			}
			seen[key] = true
			if source == "" {
				source = "alias:" + rawModel
			}
			nextModel, nextThink, err := splitModelEffort(strings.TrimSpace(target))
			if err != nil {
				return ResolvedLLM{}, fmt.Errorf("swarm model alias %q: %w", rawModel, err)
			}
			rawModel = nextModel
			if parsedThink == "" && nextThink != "" {
				parsedThink = nextThink
			}
		}
	}

	// Inherit parent when no model, connection, or provider is requested.
	if (rawModel == "" || strings.EqualFold(rawModel, "inherit") || strings.EqualFold(rawModel, "auto")) &&
		rawConn == "" && rawProvider == "" {
		res := ResolvedLLM{
			Model:           parent.Model,
			ProviderName:    parent.ProviderName,
			BaseURL:         parent.BaseURL,
			Protocol:        parent.Protocol,
			ThinkingLevel:   parent.ThinkingLevel,
			ContextWindow:   parent.ContextWindow,
			MaxOutputTokens: parent.MaxOutputTokens,
			ServiceTier:     parent.ServiceTier,
			Source:          "inherit",
			GetAPIKey:       parent.GetAPIKey,
		}
		if parsedThink != "" {
			res.ThinkingLevel = parsedThink
		}
		if override != nil {
			res.Stream = override(res)
		} else if parent.Provider != nil {
			res.Stream = provider.StreamFnFromProvider(parent.Provider)
		}
		return res, nil
	}

	// Support "<connection>:<model>" shorthand when the prefix matches a
	// configured connection/provider profile.
	if rawConn == "" && rawModel != "" {
		if idx := strings.IndexByte(rawModel, ':'); idx > 0 {
			prefix := strings.TrimSpace(rawModel[:idx])
			suffix := strings.TrimSpace(rawModel[idx+1:])
			if _, ok := profiles[prefix]; ok && suffix != "" {
				rawConn = prefix
				rawModel = suffix
			}
		}
	}

	// Named connection resolution: explicit connection, model matching a
	// connection name, or provider matching a connection name.
	if rawConn == "" {
		if _, ok := profiles[rawModel]; ok {
			rawConn = rawModel
			rawModel = ""
		} else if rawProvider != "" {
			if _, ok := profiles[rawProvider]; ok {
				rawConn = rawProvider
				rawProvider = ""
			}
		}
	}

	if rawConn != "" {
		conn, ok := profiles[rawConn]
		if !ok {
			return ResolvedLLM{}, fmt.Errorf("unknown connection %q", rawConn)
		}
		res, err := r.resolveConnection(rawConn, conn, rawModel, parsedThink, source, override)
		if err != nil {
			return ResolvedLLM{}, err
		}
		return res, nil
	}

	// Parent fetched online catalog keeps routing through the parent's gateway.
	if rawProvider == "" && rawModel != "" && len(parent.FetchedModels) > 0 && slices.Contains(parent.FetchedModels, rawModel) {
		prov, provName, err := provider.ResolveProvider(rawModel, parent.BaseURL, parent.Protocol, parent.ProviderName, r.env)
		if err != nil && override == nil {
			return ResolvedLLM{}, err
		}
		res := ResolvedLLM{
			Model:           rawModel,
			ProviderName:    provName,
			BaseURL:         parent.BaseURL,
			Protocol:        parent.Protocol,
			ThinkingLevel:   parent.ThinkingLevel,
			ContextWindow:   parent.ContextWindow,
			MaxOutputTokens: parent.MaxOutputTokens,
			ServiceTier:     parent.ServiceTier,
			Source:          firstNonEmpty(source, "fetched:"+parent.ProviderName),
			GetAPIKey:       parent.GetAPIKey,
		}
		if res.ProviderName == "" {
			res.ProviderName = parent.ProviderName
		}
		if parsedThink != "" {
			res.ThinkingLevel = parsedThink
		}
		if override != nil {
			res.Stream = override(res)
		} else {
			res.Stream = provider.StreamFnFromProvider(prov)
		}
		return res, nil
	}

	// General model / provider resolution via the built-in registry.
	modelID := provider.CanonicalizeModel(rawModel)
	if modelID == "" && rawProvider != "" {
		modelID = provider.CanonicalizeModel(rawProvider)
	}

	// Inherit parent's custom BaseURL/Protocol only when resolving onto the
	// same provider; never route a different provider or an OpenRouter
	// "vendor/model" id through the parent's custom gateway or key.
	baseURL := ""
	protocol := ""
	if rawProvider != "" && strings.EqualFold(rawProvider, parent.ProviderName) {
		baseURL = parent.BaseURL
		protocol = parent.Protocol
	} else if rawProvider == "" && parent.BaseURL != "" && override == nil {
		isSlashID := strings.Contains(modelID, "/")
		sameProvider := false
		switch {
		case modelID != "" && modelID == parent.Model:
			sameProvider = true
		case isSlashID && strings.EqualFold(parent.ProviderName, "openrouter") &&
			!strings.HasPrefix(modelID, "ollama/") && !strings.HasPrefix(modelID, "nvidia/"):
			sameProvider = true
		case !isSlashID:
			if inferred, ok := provider.InferProviderFromModel(modelID); ok {
				sameProvider = strings.EqualFold(inferred, parent.ProviderName)
			} else if p, ok := provider.LookupPreset(modelID); ok && p.Provider != "" {
				sameProvider = strings.EqualFold(p.Provider, parent.ProviderName)
			} else if strings.EqualFold(parent.ProviderName, "openai") ||
				strings.EqualFold(parent.ProviderName, "openrouter") ||
				strings.EqualFold(parent.ProviderName, "anthropic") {
				sameProvider = true
			}
		}
		if sameProvider {
			baseURL = parent.BaseURL
			protocol = parent.Protocol
		}
	}

	prov, resolvedName, err := provider.ResolveProvider(modelID, baseURL, protocol, rawProvider, r.env)
	if err != nil {
		if override == nil {
			return ResolvedLLM{}, err
		}
		// Under test override, keep the requested identifiers so tests can use
		// synthetic model names without touching external provider definitions.
		resolvedName = firstNonEmpty(rawProvider, parent.ProviderName, "test")
	}

	// Select credential resolver: reuse parent.GetAPIKey ONLY for the same
	// provider so parent's --api-key override never leaks to another vendor.
	// For a different provider, resolve strictly through r.env so injected test
	// environments and scrubbed lookups never fall back to ambient os.Getenv.
	var keyFn func(context.Context, string) string
	if strings.EqualFold(resolvedName, parent.ProviderName) && parent.GetAPIKey != nil {
		keyFn = parent.GetAPIKey
	} else {
		envFn := r.env
		keyFn = func(_ context.Context, provName string) string {
			return provider.ResolveAPIKey(provName, envFn)
		}
	}

	if override == nil && requiresAPIKey(resolvedName) {
		if keyFn == nil || keyFn(context.Background(), resolvedName) == "" {
			return ResolvedLLM{}, missingKeyError(resolvedName, modelID)
		}
	}

	res := ResolvedLLM{
		Model:         modelID,
		ProviderName:  resolvedName,
		BaseURL:       baseURL,
		Protocol:      protocol,
		ThinkingLevel: parsedThink,
		Source:        firstNonEmpty(source, "provider:"+resolvedName),
		GetAPIKey:     keyFn,
	}
	if override != nil {
		res.Stream = override(res)
	} else {
		res.Stream = provider.StreamFnFromProvider(prov)
	}
	return res, nil
}

func (r *LLMResolver) resolveConnection(connName string, conn config.ConnectionConfig, modelOverride string, thinkOverride agentcore.ThinkingLevel, aliasSource string, override func(ResolvedLLM) provider.StreamFn) (ResolvedLLM, error) {
	modelID := strings.TrimSpace(modelOverride)
	if modelID == "" {
		modelID = strings.TrimSpace(conn.Model)
	}
	providerName := strings.TrimSpace(conn.Provider)
	baseURL := strings.TrimSpace(conn.BaseURL)
	protocol := strings.TrimSpace(conn.Protocol)

	if providerName == "" {
		if _, ok := provider.LookupProviderSpec(connName); ok {
			providerName = connName
		}
	}
	if providerName == "openai-chat" {
		providerName = ""
		if protocol == "" {
			protocol = provider.ProtocolOpenAI
		}
	}
	if providerName == "" && protocol == "" {
		protocol = provider.ProtocolOpenAI
	}
	if modelID == "" {
		if providerName != "" {
			modelID = provider.CanonicalizeModel(providerName)
		} else {
			return ResolvedLLM{}, fmt.Errorf("connection %q has no default model; specify %s:<model>", connName, connName)
		}
	}

	// Resolve connection-specific API key matching main.go precedence:
	// APIKey > Credential > APIKeyEnv. Never leak parent keys or fall back to
	// first-party env vars (e.g. OPENAI_API_KEY) for custom third-party endpoints.
	rawConnProvider := strings.TrimSpace(conn.Provider)
	apiKey := strings.TrimSpace(conn.APIKey)
	if apiKey == "" && strings.TrimSpace(conn.Credential) != "" {
		credPath := credentialFilePath(r.env)
		k, credErr := provider.ResolveCredentialReference(credPath, strings.TrimSpace(conn.Credential))
		if credErr != nil && override == nil {
			return ResolvedLLM{}, fmt.Errorf("connection %q: credential %q: %w", connName, conn.Credential, credErr)
		}
		apiKey = strings.TrimSpace(k)
	}
	if apiKey == "" && strings.TrimSpace(conn.APIKeyEnv) != "" {
		apiKey = strings.TrimSpace(r.env(strings.TrimSpace(conn.APIKeyEnv)))
	}

	prov, resolvedName, err := provider.ResolveProvider(modelID, baseURL, protocol, providerName, r.env)
	if err != nil {
		if override == nil {
			return ResolvedLLM{}, fmt.Errorf("connection %q: %w", connName, err)
		}
		resolvedName = firstNonEmpty(providerName, connName)
	}

	allowBuiltinEnvFallback := baseURL == "" &&
		rawConnProvider != "openai-chat" &&
		strings.TrimSpace(conn.APIKeyEnv) == "" &&
		strings.TrimSpace(conn.Credential) == "" &&
		resolvedName != ""
	if apiKey == "" && allowBuiltinEnvFallback {
		apiKey = provider.ResolveAPIKey(resolvedName, r.env)
	}
	if override == nil && requiresAPIKey(resolvedName) && apiKey == "" {
		hint := ""
		if envName := strings.TrimSpace(conn.APIKeyEnv); envName != "" {
			hint = fmt.Sprintf(" (set $%s)", envName)
		} else if conn.Credential != "" {
			hint = fmt.Sprintf(" (credential %q missing)", conn.Credential)
		}
		return ResolvedLLM{}, fmt.Errorf("connection %q (provider %s, model %s): missing API key%s", connName, resolvedName, modelID, hint)
	}

	keyCopy := apiKey
	envFn := r.env
	keyFn := func(_ context.Context, provName string) string {
		if keyCopy != "" {
			return keyCopy
		}
		if allowBuiltinEnvFallback {
			return provider.ResolveAPIKey(provName, envFn)
		}
		return ""
	}

	res := ResolvedLLM{
		Model:         modelID,
		ProviderName:  resolvedName,
		Connection:    connName,
		BaseURL:       baseURL,
		Protocol:      protocol,
		ThinkingLevel: thinkOverride,
		Source:        firstNonEmpty(aliasSource, "connection:"+connName),
		GetAPIKey:     keyFn,
	}
	if meta, ok := r.fileCfg.ConnectionModel(connName, modelID); ok {
		res.ContextWindow = meta.ContextWindow
		res.MaxOutputTokens = meta.MaxOutputTokens
		res.ServiceTier = meta.ServiceTier
		if res.ThinkingLevel == "" && meta.ReasoningEffort != "" {
			if th, err := parseThinkingLevel(meta.ReasoningEffort); err == nil {
				res.ThinkingLevel = th
			}
		}
	}
	if override != nil {
		res.Stream = override(res)
	} else {
		res.Stream = provider.StreamFnFromProvider(prov)
	}
	return res, nil
}

// BuildRunConfig constructs a runtime.RunConfig from a resolved LLM and a
// child tool slice.
func BuildRunConfig(resolved ResolvedLLM, childTools []agentcore.AgentTool) runtime.RunConfig {
	reg := agenttool.NewToolRegistry()
	for _, tl := range childTools {
		_ = reg.Register(tl)
	}
	cfg := runtime.RunConfig{
		LoopConfig: runtime.LoopConfig{
			Model:         resolved.Model,
			Provider:      resolved.ProviderName,
			ThinkingLevel: resolved.ThinkingLevel,
			Stream:        resolved.Stream,
			GetAPIKey:     resolved.GetAPIKey,
			ContextWindow: resolved.ContextWindow,
		},
		Batch: agenttool.BatchConfig{
			ToolExecutorConfig: agenttool.ToolExecutorConfig{Registry: reg},
		},
	}
	if resolved.MaxOutputTokens > 0 || resolved.ServiceTier != "" {
		cfg.Extra = make(map[string]any)
		if resolved.MaxOutputTokens > 0 {
			cfg.Extra["max_tokens"] = resolved.MaxOutputTokens
		}
		if resolved.ServiceTier != "" {
			cfg.Extra["service_tier"] = resolved.ServiceTier
		}
	}
	return cfg
}

// Catalog returns a non-secret summary of available models, aliases,
// connections, and built-in providers whose credentials are configured.
func (r *LLMResolver) Catalog(defaultWorkerModel string) ModelCatalog {
	parent := r.parent()
	cat := ModelCatalog{
		ParentModel:   parent.Model,
		ParentProv:    parent.ProviderName,
		DefaultWorker: defaultWorkerModel,
	}

	if len(r.fileCfg.Swarm.Models) > 0 {
		names := make([]string, 0, len(r.fileCfg.Swarm.Models))
		for k := range r.fileCfg.Swarm.Models {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			cat.Aliases = append(cat.Aliases, ModelCatalogEntry{
				Name:       k,
				Kind:       "alias",
				Detail:     r.fileCfg.Swarm.Models[k],
				Configured: true,
			})
		}
	}

	profiles := r.fileCfg.ConnectionProfiles()
	if len(profiles) > 0 {
		names := make([]string, 0, len(profiles))
		for k := range profiles {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			conn := profiles[name]
			detail := firstNonEmpty(conn.Model, conn.Provider, name)
			cat.Connections = append(cat.Connections, ModelCatalogEntry{
				Name:       name,
				Kind:       "connection",
				Detail:     detail,
				Configured: r.connectionHasKey(name, conn),
			})
		}
	}

	for _, name := range provider.ProviderNames() {
		spec, ok := provider.LookupProviderSpec(name)
		if !ok {
			continue
		}
		hasKey := !requiresAPIKey(name) || provider.ResolveAPIKey(name, r.env) != ""
		if !hasKey {
			continue
		}
		envHint := "local"
		if len(spec.EnvVars) > 0 && requiresAPIKey(name) {
			envHint = "$" + spec.EnvVars[0]
		}
		defaultID := ""
		if presets := provider.PresetsByProvider(name); len(presets) > 0 {
			defaultID = presets[0].ID
		}
		detail := envHint
		if defaultID != "" {
			detail = defaultID + " (" + envHint + ")"
		}
		cat.Providers = append(cat.Providers, ModelCatalogEntry{
			Name:       name,
			Kind:       "provider",
			Detail:     detail,
			Configured: true,
		})
	}
	return cat
}

// FormatCatalog renders a concise human-readable overview of available LLMs.
func (r *LLMResolver) FormatCatalog(defaultWorkerModel string) string {
	cat := r.Catalog(defaultWorkerModel)
	var b strings.Builder
	fmt.Fprintf(&b, "main model: %s", firstNonEmpty(cat.ParentModel, "(unset)"))
	if cat.ParentProv != "" {
		fmt.Fprintf(&b, " (provider: %s)", cat.ParentProv)
	}
	def := firstNonEmpty(cat.DefaultWorker, "inherit")
	fmt.Fprintf(&b, "\nswarm default worker model: %s", def)

	if len(cat.Aliases) > 0 {
		b.WriteString("\n\naliases ([swarm.models]):")
		for _, e := range cat.Aliases {
			fmt.Fprintf(&b, "\n  %-16s -> %s", e.Name, e.Detail)
		}
	}
	if len(cat.Connections) > 0 {
		b.WriteString("\n\nconnections (config.toml):")
		for _, e := range cat.Connections {
			state := "missing key"
			if e.Configured {
				state = "configured"
			}
			fmt.Fprintf(&b, "\n  %-16s %s (%s)", e.Name, e.Detail, state)
		}
	}
	if len(cat.Providers) > 0 {
		b.WriteString("\n\nready providers:")
		for _, e := range cat.Providers {
			fmt.Fprintf(&b, "\n  %-16s %s", e.Name, e.Detail)
		}
	}
	b.WriteString("\n\noverride with: model=\"<id|alias|connection|connection:model> [@effort]\" on task or swarm calls")
	return b.String()
}

func (r *LLMResolver) connectionHasKey(name string, conn config.ConnectionConfig) bool {
	if strings.TrimSpace(conn.APIKey) != "" {
		return true
	}
	if ref := strings.TrimSpace(conn.Credential); ref != "" {
		if k, err := provider.ResolveCredentialReference(credentialFilePath(r.env), ref); err == nil && k != "" {
			return true
		}
		return false
	}
	if envName := strings.TrimSpace(conn.APIKeyEnv); envName != "" {
		return strings.TrimSpace(r.env(envName)) != ""
	}
	if strings.TrimSpace(conn.BaseURL) != "" || strings.TrimSpace(conn.Provider) == "openai-chat" {
		return false
	}
	provName := firstNonEmpty(strings.TrimSpace(conn.Provider), name)
	if !requiresAPIKey(provName) {
		return true
	}
	return provider.ResolveAPIKey(provName, r.env) != ""
}

func credentialFilePath(env func(string) string) string {
	if env != nil {
		if home := strings.TrimSpace(env("PIGO_HOME")); home != "" {
			return filepath.Join(home, ".credentials.yaml")
		}
	}
	return provider.CredentialFilePath()
}

func requiresAPIKey(providerName string) bool {
	switch strings.ToLower(strings.TrimSpace(providerName)) {
	case "", "ollama":
		return false
	default:
		return true
	}
}

func missingKeyError(providerName, modelID string) error {
	if spec, ok := provider.LookupProviderSpec(providerName); ok && len(spec.EnvVars) > 0 {
		return fmt.Errorf("missing API key for provider %q (model %q); set $%s", providerName, modelID, strings.Join(spec.EnvVars, " or $"))
	}
	envName := strings.ToUpper(strings.ReplaceAll(providerName, "-", "_")) + "_API_KEY"
	return fmt.Errorf("missing API key for provider %q (model %q); set $%s", providerName, modelID, envName)
}

func splitModelEffort(spec string) (string, agentcore.ThinkingLevel, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", nil
	}
	idx := strings.LastIndexByte(spec, '@')
	if idx < 0 {
		return spec, "", nil
	}
	left := strings.TrimSpace(spec[:idx])
	right := strings.TrimSpace(spec[idx+1:])
	if left == "" || right == "" {
		return spec, "", nil
	}
	th, err := parseThinkingLevel(right)
	if err != nil {
		return "", "", err
	}
	return left, th, nil
}

func parseThinkingLevel(s string) (agentcore.ThinkingLevel, error) {
	v := agentcore.ThinkingLevel(strings.ToLower(strings.TrimSpace(s)))
	switch v {
	case agentcore.ThinkingOff, agentcore.ThinkingMinimal, agentcore.ThinkingLow,
		agentcore.ThinkingMedium, agentcore.ThinkingHigh, agentcore.ThinkingXHigh, agentcore.ThinkingMax:
		return v, nil
	default:
		return "", fmt.Errorf("invalid thinking level %q (want off|minimal|low|medium|high|xhigh|max)", s)
	}
}

func lookupFold(m map[string]string, key string) (string, bool) {
	if len(m) == 0 {
		return "", false
	}
	if v, ok := m[key]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
