// Package initcmd implements `pigo init`, the guided setup for
// ~/.config/pigo/config.toml. It writes one ready-to-use [connections.<name>]
// entry, asks for any missing values interactively, and keeps credentials out
// of the file by default through api_key_env.
package initcmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	flag "github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
)

type options struct {
	path       string
	connection string
	provider   string
	model      string
	baseURL    string
	protocol   string
	apiKeyEnv  string
	force      bool
}

type renderedConfig struct {
	connection string
	provider   string
	model      string
	baseURL    string
	protocol   string
	apiKeyEnv  string
}

// Run executes `pigo init`. It returns 0 on success or a user-declined
// overwrite, 1 on an I/O or input failure, and 2 on invalid flags.
func Run(args []string, in io.Reader, out, errOut io.Writer) int {
	var opts options
	fs := flag.NewFlagSet("pigo init", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&opts.path, "path", "", "config file path (default: $XDG_CONFIG_HOME/pigo/config.toml)")
	fs.StringVar(&opts.connection, "connection", "", "connection name")
	fs.StringVar(&opts.provider, "provider", "", "built-in provider name, or \"custom\" for an OpenAI/Anthropic-compatible endpoint")
	fs.StringVar(&opts.model, "model", "", "default model id")
	fs.StringVar(&opts.baseURL, "base-url", "", "custom endpoint base URL")
	fs.StringVar(&opts.protocol, "protocol", "", "wire protocol: openai|openai/resp_api|anthropic")
	fs.StringVar(&opts.apiKeyEnv, "api-key-env", "", "environment variable holding the API key (\"none\" to omit)")
	fs.BoolVar(&opts.force, "force", false, "overwrite an existing config after creating a backup")
	fs.Usage = func() {
		fmt.Fprintln(errOut, "usage: pigo init [--connection name] [--provider name] [--model id] [--base-url url] [--protocol value] [--api-key-env VAR] [--path file] [--force]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(errOut, "pigo init: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	path := strings.TrimSpace(opts.path)
	if path == "" {
		path = config.FileConfigPath()
	}
	if path == "" {
		fmt.Fprintln(errOut, "pigo init: cannot resolve config path from home directory; pass --path")
		return 1
	}

	prompt := &prompter{in: bufio.NewReader(in), out: out}
	var existingData []byte
	if info, err := os.Stat(path); err == nil {
		if info.IsDir() {
			fmt.Fprintf(errOut, "pigo init: %s is a directory\n", path)
			return 1
		}
		if !opts.force {
			overwrite, err := prompt.yesNo(fmt.Sprintf("%s already exists. Overwrite?", path))
			if err != nil {
				fmt.Fprintf(errOut, "pigo init: %s already exists; use --force to overwrite\n", path)
				return 1
			}
			if !overwrite {
				fmt.Fprintln(out, "aborted; existing config left unchanged")
				return 0
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(errOut, "pigo init: read existing config: %v\n", err)
			return 1
		}
		existingData = data
	} else if !os.IsNotExist(err) {
		fmt.Fprintf(errOut, "pigo init: inspect %s: %v\n", path, err)
		return 1
	}

	providerID, custom, ok := chooseProvider(fs, opts, prompt, out, errOut)
	if !ok {
		return 2
	}

	protocol, ok := chooseProtocol(fs, opts, custom, providerID, prompt, errOut)
	if !ok {
		return 2
	}

	baseURL, ok := chooseBaseURL(fs, opts, custom, prompt, errOut)
	if !ok {
		return 2
	}

	model, ok := chooseModel(fs, opts, custom, providerID, prompt, errOut)
	if !ok {
		return 2
	}

	connection, ok := chooseConnection(fs, opts, providerID, custom, prompt, errOut)
	if !ok {
		return 2
	}

	apiKeyEnv, ok := chooseAPIKeyEnv(fs, opts, custom, providerID, connection, prompt, errOut)
	if !ok {
		return 2
	}

	content := render(renderedConfig{
		connection: connection,
		provider:   providerID,
		model:      model,
		baseURL:    baseURL,
		protocol:   protocol,
		apiKeyEnv:  apiKeyEnv,
	})
	backupPath := ""
	if existingData != nil {
		var err error
		backupPath, err = config.BackupFile(path, existingData)
		if err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return 1
		}
	}
	if err := config.WriteFile(path, []byte(content)); err != nil {
		fmt.Fprintf(errOut, "pigo init: %v\n", err)
		return 1
	}

	if backupPath != "" {
		fmt.Fprintf(out, "Backed up previous config to %s\n", backupPath)
	}
	fmt.Fprintf(out, "Created %s\n", path)
	fmt.Fprintf(out, "Connection: %s\n", connection)
	if custom {
		fmt.Fprintf(out, "Endpoint: %s (%s)\n", baseURL, protocol)
	} else {
		fmt.Fprintf(out, "Provider: %s\n", providerID)
	}
	fmt.Fprintf(out, "Model: %s\n", model)
	if apiKeyEnv != "" {
		if os.Getenv(apiKeyEnv) == "" {
			fmt.Fprintf(out, "Set %s in your environment before running pigo.\n", apiKeyEnv)
		} else {
			fmt.Fprintf(out, "%s is set in your environment.\n", apiKeyEnv)
		}
	}
	fmt.Fprintf(out, "Use it with --connection %s, or run `pigo doctor` to validate the file.\n", connection)
	return 0
}

type prompter struct {
	in  *bufio.Reader
	out io.Writer
}

func (p *prompter) ask(label, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", label, def)
	} else {
		fmt.Fprintf(p.out, "%s: ", label)
	}
	line, err := p.in.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && strings.TrimSpace(line) != "") {
		return "", err
	}
	answer := strings.TrimSpace(line)
	if answer == "" {
		answer = def
	}
	return answer, nil
}

func (p *prompter) yesNo(question string) (bool, error) {
	answer, err := p.ask(question+" [y/N]", "n")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

func chooseProvider(fs *flag.FlagSet, opts options, prompt *prompter, out, errOut io.Writer) (string, bool, bool) {
	if fs.Changed("provider") {
		id, custom, err := parseProvider(opts.provider)
		if err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return "", false, false
		}
		return id, custom, true
	}
	fmt.Fprintf(out, "Built-in providers: %s\n", strings.Join(provider.ProviderNames(), ", "))
	fmt.Fprintln(out, `Use "custom" for an OpenAI/Anthropic-compatible endpoint.`)
	for {
		raw, err := prompt.ask("Provider", "openrouter")
		if err != nil {
			fmt.Fprintln(errOut, "pigo init: input closed before provider was selected")
			return "", false, false
		}
		id, custom, err := parseProvider(raw)
		if err == nil {
			return id, custom, true
		}
		fmt.Fprintf(errOut, "pigo init: %v\n", err)
	}
}

func parseProvider(raw string) (string, bool, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "custom" || value == "openai-chat" {
		return "openai-chat", true, nil
	}
	if spec, ok := provider.LookupProviderSpec(value); ok {
		return spec.Name, false, nil
	}
	return "", false, fmt.Errorf("unknown provider %q (use a built-in provider or \"custom\")", raw)
}

func chooseProtocol(fs *flag.FlagSet, opts options, custom bool, providerID string, prompt *prompter, errOut io.Writer) (string, bool) {
	if custom {
		if fs.Changed("protocol") {
			protocol, err := normalizeProtocol(opts.protocol)
			if err != nil {
				fmt.Fprintf(errOut, "pigo init: %v\n", err)
				return "", false
			}
			return protocol, true
		}
		for {
			raw, err := prompt.ask("Protocol (openai|openai/resp_api|anthropic)", provider.ProtocolOpenAI)
			if err != nil {
				fmt.Fprintln(errOut, "pigo init: input closed before protocol was selected")
				return "", false
			}
			protocol, err := normalizeProtocol(raw)
			if err == nil {
				return protocol, true
			}
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
		}
	}
	if fs.Changed("protocol") {
		protocol, err := normalizeProtocol(opts.protocol)
		if err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return "", false
		}
		spec, ok := provider.LookupProviderSpec(providerID)
		if !ok {
			fmt.Fprintf(errOut, "pigo init: provider %q has no built-in protocol\n", providerID)
			return "", false
		}
		if protocol != spec.Protocol {
			fmt.Fprintf(errOut, "pigo init: provider %q uses protocol %q, not %q\n", providerID, spec.Protocol, protocol)
			return "", false
		}
	}
	return "", true
}

func normalizeProtocol(raw string) (string, error) {
	canonical, err := provider.NormalizeProtocol(raw)
	if err != nil || canonical == "" {
		return "", fmt.Errorf("invalid protocol %q (want openai|openai/resp_api|anthropic)", raw)
	}
	return canonical, nil
}

func chooseBaseURL(fs *flag.FlagSet, opts options, custom bool, prompt *prompter, errOut io.Writer) (string, bool) {
	if fs.Changed("base-url") {
		baseURL := strings.TrimSpace(opts.baseURL)
		if err := config.ValidateBaseURL(baseURL); err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return "", false
		}
		return baseURL, true
	}
	if !custom {
		return "", true
	}
	for {
		raw, err := prompt.ask("Base URL (e.g. https://llm.example.com/v1)", "")
		if err != nil {
			fmt.Fprintln(errOut, "pigo init: input closed before base URL was entered")
			return "", false
		}
		baseURL := strings.TrimSpace(raw)
		if baseURL == "" {
			fmt.Fprintln(errOut, "pigo init: base URL is required for a custom connection")
			continue
		}
		if err := config.ValidateBaseURL(baseURL); err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			continue
		}
		return baseURL, true
	}
}

func chooseModel(fs *flag.FlagSet, opts options, custom bool, providerID string, prompt *prompter, errOut io.Writer) (string, bool) {
	if fs.Changed("model") {
		model := strings.TrimSpace(opts.model)
		if model == "" {
			fmt.Fprintln(errOut, "pigo init: model must not be empty")
			return "", false
		}
		return model, true
	}
	defaultModel := ""
	if !custom {
		if presets := provider.PresetsByProvider(providerID); len(presets) > 0 {
			defaultModel = presets[0].ID
		}
	}
	for {
		raw, err := prompt.ask("Model", defaultModel)
		if err != nil {
			fmt.Fprintln(errOut, "pigo init: input closed before model was entered")
			return "", false
		}
		model := strings.TrimSpace(raw)
		if model == "" {
			fmt.Fprintln(errOut, "pigo init: model is required")
			continue
		}
		return model, true
	}
}

func chooseConnection(fs *flag.FlagSet, opts options, providerID string, custom bool, prompt *prompter, errOut io.Writer) (string, bool) {
	defaultName := providerID
	if custom {
		defaultName = "custom"
	}
	if fs.Changed("connection") {
		name := strings.TrimSpace(opts.connection)
		if err := config.ValidateConnectionName(name); err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return "", false
		}
		return name, true
	}
	for {
		raw, err := prompt.ask("Connection name", defaultName)
		if err != nil {
			fmt.Fprintln(errOut, "pigo init: input closed before connection name was entered")
			return "", false
		}
		name := strings.TrimSpace(raw)
		if err := config.ValidateConnectionName(name); err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			continue
		}
		return name, true
	}
}

func chooseAPIKeyEnv(fs *flag.FlagSet, opts options, custom bool, providerID, connection string, prompt *prompter, errOut io.Writer) (string, bool) {
	defaultEnv := ""
	if custom {
		defaultEnv = derivedEnvVar(connection)
	} else if spec, ok := provider.LookupProviderSpec(providerID); ok && len(spec.EnvVars) > 0 {
		defaultEnv = spec.EnvVars[0]
	}
	if fs.Changed("api-key-env") {
		envName, err := parseAPIKeyEnv(opts.apiKeyEnv)
		if err != nil {
			fmt.Fprintf(errOut, "pigo init: %v\n", err)
			return "", false
		}
		return envName, true
	}
	for {
		raw, err := prompt.ask(`API key environment variable ("none" to omit)`, defaultEnv)
		if err != nil {
			fmt.Fprintln(errOut, "pigo init: input closed before API key environment variable was entered")
			return "", false
		}
		envName, err := parseAPIKeyEnv(raw)
		if err == nil {
			return envName, true
		}
		fmt.Fprintf(errOut, "pigo init: %v\n", err)
	}
}

func parseAPIKeyEnv(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" || strings.EqualFold(value, "none") || value == "-" {
		return "", nil
	}
	if err := config.ValidateEnvVarName(value); err != nil {
		return "", err
	}
	return value, nil
}

func derivedEnvVar(connection string) string {
	name := strings.ToUpper(strings.ReplaceAll(connection, "-", "_")) + "_API_KEY"
	if err := config.ValidateEnvVarName(name); err != nil {
		return "CUSTOM_API_KEY"
	}
	return name
}

func render(c renderedConfig) string {
	var b strings.Builder
	b.WriteString("# Pigo configuration generated by `pigo init`.\n")
	b.WriteString("# Inspect with `pigo doctor`; regenerate with `pigo init --force`.\n\n")
	fmt.Fprintf(&b, "connection = %s\n\n", config.QuoteTOMLString(c.connection))
	fmt.Fprintf(&b, "[connections.%s]\n", c.connection)
	fmt.Fprintf(&b, "provider = %s\n", config.QuoteTOMLString(c.provider))
	fmt.Fprintf(&b, "model = %s\n", config.QuoteTOMLString(c.model))
	if c.baseURL != "" {
		fmt.Fprintf(&b, "base_url = %s\n", config.QuoteTOMLString(c.baseURL))
	}
	if c.protocol != "" {
		fmt.Fprintf(&b, "protocol = %s\n", config.QuoteTOMLString(c.protocol))
	}
	if c.apiKeyEnv != "" {
		fmt.Fprintf(&b, "api_key_env = %s\n", config.QuoteTOMLString(c.apiKeyEnv))
	}
	return b.String()
}
