// Package doctorcmd implements `pigo doctor`, a read-only configuration
// diagnostic with an explicitly opt-in, conservative repair mode.
package doctorcmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"

	flag "github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
)

type options struct {
	path string
	fix  bool
}

type severity string

const (
	severityWarning severity = "warning"
	severityError   severity = "error"
)

type issue struct {
	severity severity
	message  string
	fix      fixAction
}

type fixAction struct {
	section string
	key     string
	value   string
	remove  bool
}

type report struct {
	issues []issue
	fixes  []fixAction
}

// Run executes `pigo doctor`. The default mode never writes the config file.
// --fix only applies deterministic repairs and then re-runs all diagnostics.
func Run(args []string, out, errOut io.Writer) int {
	var opts options
	fs := flag.NewFlagSet("pigo doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&opts.path, "path", "", "config file path (default: $XDG_CONFIG_HOME/pigo/config.toml)")
	fs.BoolVar(&opts.fix, "fix", false, "repair deterministic configuration issues after creating a backup")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "usage: pigo doctor [--path file] [--fix]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "pigo doctor: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	path := strings.TrimSpace(opts.path)
	if path == "" {
		path = config.FileConfigPath()
	}
	if path == "" {
		fmt.Fprintln(errOut, "pigo doctor: cannot resolve config path; pass --path")
		return 1
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(out, "ERROR %s: config file does not exist; run `pigo init` to create it\n", path)
			return 1
		}
		fmt.Fprintf(errOut, "pigo doctor: read %s: %v\n", path, err)
		return 1
	}
	if opts.fix {
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().Perm()&0o077 != 0 {
			if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
				fmt.Fprintf(errOut, "pigo doctor: fix permissions: %v\n", chmodErr)
				return 1
			}
			fmt.Fprintln(out, "Fixed config permissions to 600")
		}
	}

	current := data
	var backup string
	for pass := 0; pass < 2; pass++ {
		rep, parseOK := diagnose(path, current)
		printReport(out, path, rep)
		if !parseOK {
			return 1
		}
		if !opts.fix || pass == 1 || len(rep.fixes) == 0 {
			if !hasErrors(rep) {
				return 0
			}
			return 1
		}
		repaired, changed := applyFixes(current, rep.fixes)
		if !changed {
			fmt.Fprintln(out, "No deterministic repairs are available.")
			return 1
		}
		if backup == "" {
			backup, err = config.BackupFile(path, current)
			if err != nil {
				fmt.Fprintf(errOut, "pigo doctor: create backup: %v\n", err)
				return 1
			}
			if err := config.WriteFile(path, repaired); err != nil {
				fmt.Fprintf(errOut, "pigo doctor: write repaired config: %v\n", err)
				return 1
			}
			fmt.Fprintf(out, "Backed up previous config to %s\n", backup)
		}
		current = repaired
	}
	return 1
}

func hasErrors(rep report) bool {
	for _, item := range rep.issues {
		if item.severity == severityError {
			return true
		}
	}
	return false
}

func diagnose(path string, data []byte) (report, bool) {
	var rep report
	info, err := os.Stat(path)
	if err == nil && info.Mode().Perm()&0o077 != 0 {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("config permissions are %o, expected 600", info.Mode().Perm()),
		})
	}

	cfg, unknown, err := config.DecodeFileConfig(data)
	if err != nil {
		rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("invalid TOML: %v", err)})
		return rep, false
	}
	for _, key := range unknown {
		rep.issues = append(rep.issues, issue{
			severity: severityWarning,
			message:  fmt.Sprintf("unknown configuration key %q", key),
		})
	}

	profiles := cfg.ConnectionProfiles()
	if cfg.Connection != "" {
		if _, ok := profiles[cfg.Connection]; !ok {
			i := issue{severity: severityError, message: fmt.Sprintf("top-level connection %q does not exist", cfg.Connection)}
			if len(profiles) == 1 {
				for name := range profiles {
					i.fix = fixAction{section: "", key: "connection", value: config.QuoteTOMLString(name)}
				}
			}
			rep.issues = append(rep.issues, i)
		}
	}
	if len(profiles) == 0 && strings.TrimSpace(cfg.Provider) == "" && strings.TrimSpace(cfg.Model) == "" {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  "no connection or top-level provider/model configured; run `pigo init`",
		})
	}

	checkTopLevel(&rep, cfg)
	for name, connection := range profiles {
		checkConnection(&rep, name, connection)
	}
	checkLists(&rep, cfg.AllowedTools, "allowed_tools")
	checkLists(&rep, cfg.DisallowedTools, "disallowed_tools")
	for _, item := range rep.issues {
		if item.fix.key != "" {
			rep.fixes = append(rep.fixes, item.fix)
		}
	}
	return rep, true
}

func checkTopLevel(rep *report, cfg config.FileConfig) {
	if cfg.Provider != "" && cfg.Provider != "openai-chat" {
		if _, ok := provider.LookupProviderSpec(cfg.Provider); !ok {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("unknown top-level provider %q", cfg.Provider)})
		}
	}
	if cfg.Protocol != "" {
		if _, err := provider.NormalizeProtocol(cfg.Protocol); err != nil {
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("invalid top-level protocol: %v", err),
				fix:      fixAction{section: "", key: "protocol", remove: true},
			})
		}
	}
	if cfg.ThinkingLevel != "" {
		switch cfg.ThinkingLevel {
		case "off", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("invalid thinking_level %q", cfg.ThinkingLevel),
				fix:      fixAction{section: "", key: "thinking_level", remove: true},
			})
		}
	}
	if cfg.OutputFormat != "" && cfg.OutputFormat != "text" && cfg.OutputFormat != "stream-json" {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("invalid output_format %q", cfg.OutputFormat),
			fix:      fixAction{section: "", key: "output_format", remove: true},
		})
	}
	if _, err := cfg.Compaction.ResolveMaxContext(); err != nil {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("invalid compaction.max_context: %v", err),
			fix:      fixAction{section: "compaction", key: "max_context", remove: true},
		})
	}
	for _, threshold := range cfg.Checkpoint.Thresholds {
		if _, ok := config.ParseThresholdFraction(threshold); !ok {
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("invalid checkpoint threshold %q", threshold),
			})
		}
	}
	if floor := cfg.Memory.SearchScoreFloor; floor != nil && (*floor < 0 || *floor > 1) {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("memory.search_score_floor %.4g is outside [0,1]", *floor),
		})
	}
	if cfg.Dream.IntervalDays < 0 || cfg.Dream.RecentSessions < 0 {
		rep.issues = append(rep.issues, issue{severity: severityError, message: "dream interval_days and recent_sessions cannot be negative"})
	}
	checkFeatures(rep, cfg)
}

func checkFeatures(rep *report, cfg config.FileConfig) {
	if mode := strings.ToLower(strings.TrimSpace(cfg.Workspace.Mode)); mode != "" && mode != config.WorkspaceModeDirect && mode != config.WorkspaceModeWorktree {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("invalid workspace.mode %q (want %s|%s)", cfg.Workspace.Mode, config.WorkspaceModeDirect, config.WorkspaceModeWorktree),
			fix:      fixAction{section: "workspace", key: "mode", value: config.QuoteTOMLString(config.WorkspaceModeDirect)},
		})
	}
	if level := strings.ToLower(strings.TrimSpace(cfg.Review.Level)); level != "" && level != config.ReviewLevelMinimal && level != config.ReviewLevelStandard && level != config.ReviewLevelThorough {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("invalid review.level %q (want %s|%s|%s)", cfg.Review.Level, config.ReviewLevelMinimal, config.ReviewLevelStandard, config.ReviewLevelThorough),
			fix:      fixAction{section: "review", key: "level", value: config.QuoteTOMLString(config.ReviewLevelStandard)},
		})
	}
	if cfg.Speculate.MaxBranches != 0 && cfg.Speculate.MaxBranches < 2 {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("invalid speculate.max_branches %d (must be >= 2)", cfg.Speculate.MaxBranches),
		})
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.Workspace.Mode))
	if cfg.Speculate.IsEnabled() && mode == config.WorkspaceModeDirect {
		rep.issues = append(rep.issues, issue{
			severity: severityError,
			message:  fmt.Sprintf("speculate.enabled=true requires workspace.mode=%q (got %q)", config.WorkspaceModeWorktree, mode),
			fix:      fixAction{section: "workspace", key: "mode", value: config.QuoteTOMLString(config.WorkspaceModeWorktree)},
		})
	}
	if cfg.Semantic.IsEnabled() {
		if _, err := exec.LookPath("gopls"); err != nil {
			rep.issues = append(rep.issues, issue{
				severity: severityWarning,
				message:  "semantic.enabled=true but gopls was not found on PATH; falling back to L0 go/parser outline",
			})
		}
	}
}

func checkConnection(rep *report, name string, connection config.ConnectionConfig) {
	if err := config.ValidateConnectionName(name); err != nil {
		rep.issues = append(rep.issues, issue{severity: severityError, message: err.Error()})
	}
	providerName := strings.TrimSpace(connection.Provider)
	if providerName == "" {
		providerName = name
	}
	custom := providerName == "openai-chat"
	spec, known := provider.LookupProviderSpec(providerName)
	if !known && !custom {
		rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("connection %q uses unknown provider %q", name, providerName)})
	}
	if connection.Protocol != "" {
		canonical, err := provider.NormalizeProtocol(connection.Protocol)
		if err != nil {
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("connection %q has invalid protocol: %v", name, err),
				fix:      fixAction{section: "connections." + name, key: "protocol", remove: true},
			})
		} else if known && canonical != spec.Protocol {
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("connection %q protocol %q conflicts with provider %q default %q", name, canonical, providerName, spec.Protocol),
				fix:      fixAction{section: "connections." + name, key: "protocol", remove: true},
			})
		}
	}
	if custom {
		if strings.TrimSpace(connection.BaseURL) == "" {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("connection %q custom provider requires base_url", name)})
		} else if err := config.ValidateBaseURL(connection.BaseURL); err != nil {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("connection %q: %v", name, err)})
		}
		if strings.TrimSpace(connection.Protocol) == "" {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("connection %q custom provider requires protocol", name)})
		}
	}
	if connection.APIKeyEnv != "" {
		if err := config.ValidateEnvVarName(connection.APIKeyEnv); err != nil {
			rep.issues = append(rep.issues, issue{
				severity: severityError,
				message:  fmt.Sprintf("connection %q api_key_env: %v", name, err),
				fix:      fixAction{section: "connections." + name, key: "api_key_env", remove: true},
			})
		} else if os.Getenv(connection.APIKeyEnv) == "" && connection.APIKey == "" && connection.Credential == "" {
			rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("connection %q credential environment variable %q is not set", name, connection.APIKeyEnv)})
		}
	} else if connection.APIKey == "" && connection.Credential == "" && !known {
		rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("connection %q has no credential reference", name)})
	}
	if connection.APIKey != "" {
		rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("connection %q stores an inline api_key, prefer api_key_env or credential", name)})
	}
	if connection.Credential != "" {
		if _, err := provider.ResolveCredentialReference(provider.CredentialFilePath(), connection.Credential); err != nil {
			rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("connection %q credential %q is unavailable", name, connection.Credential)})
		}
	}
	for model, metadata := range connection.Models {
		section := "connections." + name + ".models." + model
		if strings.TrimSpace(model) == "" {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("connection %q contains an empty model name", name)})
		}
		if metadata.ContextWindow < 0 {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("model %q has negative context_window", model), fix: fixAction{section: section, key: "context_window", value: "0"}})
		}
		if metadata.MaxOutputTokens < 0 {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("model %q has negative max_output_tokens", model), fix: fixAction{section: section, key: "max_output_tokens", value: "0"}})
		}
		if metadata.ContextWindow > 0 && metadata.MaxOutputTokens > metadata.ContextWindow {
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("model %q max_output_tokens exceeds context_window", model)})
		}
		switch metadata.ReasoningEffort {
		case "", "off", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			rep.issues = append(rep.issues, issue{severity: severityError, message: fmt.Sprintf("model %q has invalid reasoning_effort %q", model, metadata.ReasoningEffort)})
		}
	}
}

func checkLists(rep *report, values []string, field string) {
	seen := make(map[string]bool)
	for _, value := range values {
		name := strings.ToLower(strings.TrimSpace(value))
		if name == "" {
			rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("%s contains an empty tool name", field)})
		} else if seen[name] {
			rep.issues = append(rep.issues, issue{severity: severityWarning, message: fmt.Sprintf("%s contains duplicate tool %q", field, value)})
		}
		seen[name] = true
	}
}

func printReport(out io.Writer, path string, rep report) {
	if len(rep.issues) == 0 {
		fmt.Fprintf(out, "OK %s\n", path)
		return
	}
	for _, item := range rep.issues {
		fmt.Fprintf(out, "%s %s\n", strings.ToUpper(string(item.severity)), item.message)
	}
	if !hasErrors(rep) {
		fmt.Fprintf(out, "OK %s (warnings only)\n", path)
	}
}

var (
	sectionPattern = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*(?:#.*)?$`)
	keyPattern     = regexp.MustCompile(`^(\s*)([[:alnum:]_-]+)(\s*=)(.*?)(\s*(?:#.*)?)$`)
)

func applyFixes(data []byte, fixes []fixAction) ([]byte, bool) {
	if len(fixes) == 0 {
		return data, false
	}
	bySection := make(map[string]map[string]fixAction)
	for _, fix := range fixes {
		if fix.key == "" {
			continue
		}
		if bySection[fix.section] == nil {
			bySection[fix.section] = make(map[string]fixAction)
		}
		bySection[fix.section][fix.key] = fix
	}
	lines := strings.SplitAfter(string(data), "\n")
	current := ""
	changed := false
	seen := make(map[string]bool)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		content := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if match := sectionPattern.FindStringSubmatch(content); match != nil {
			current = match[1]
			out = append(out, line)
			continue
		}
		match := keyPattern.FindStringSubmatch(content)
		if match == nil {
			out = append(out, line)
			continue
		}
		fix, ok := bySection[current][match[2]]
		if !ok {
			out = append(out, line)
			continue
		}
		seen[current+"."+match[2]] = true
		if fix.remove {
			changed = true
			continue
		}
		newline := match[1] + match[2] + match[3] + " " + fix.value + match[5]
		if strings.HasSuffix(line, "\n") {
			newline += "\n"
		}
		out = append(out, newline)
		changed = true
	}
	for section, values := range bySection {
		for key, fix := range values {
			if fix.remove || seen[section+"."+key] || section != "" {
				continue
			}
			eol := "\n"
			if len(out) > 0 && !strings.HasSuffix(out[len(out)-1], "\n") {
				eol = "\n"
			}
			out = append(out, key+" = "+fix.value+eol)
			changed = true
		}
	}
	return []byte(strings.Join(out, "")), changed
}
