package providercmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
)

// Run executes provider connection management commands.
func Run(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		printUsage(errOut)
		return 2
	}
	cfg, err := config.LoadFileConfig(config.FileConfigPath())
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}
	switch args[0] {
	case "list":
		return list(cfg, out)
	case "status":
		return status(cfg, out)
	case "models":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "pigo: provider models requires a connection name")
			return 2
		}
		return models(cfg, args[1], out, errOut)
	case "check":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "pigo: provider check requires a connection name")
			return 2
		}
		return check(cfg, args[1], out, errOut)
	default:
		fmt.Fprintf(errOut, "pigo: unknown provider command %q\n", args[0])
		printUsage(errOut)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "usage: pigo provider list|status|models <connection>|check <connection>")
}

func list(cfg config.FileConfig, out io.Writer) int {
	names := connectionNames(cfg)
	if len(names) == 0 {
		fmt.Fprintln(out, "no provider connections configured")
		return 0
	}
	for _, name := range names {
		connection := cfg.ConnectionProfiles()[name]
		transport := connection.Provider
		if transport == "" {
			transport = name
		}
		model := connection.Model
		if model == "" {
			model = "-"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\n", name, transport, model)
	}
	return 0
}

func status(cfg config.FileConfig, out io.Writer) int {
	names := connectionNames(cfg)
	if len(names) == 0 {
		fmt.Fprintln(out, "no provider connections configured")
		return 0
	}
	profiles := cfg.ConnectionProfiles()
	for _, name := range names {
		connection := profiles[name]
		_, protocol, baseURL, keyConfigured, err := resolveConnection(connection, name)
		if err != nil {
			fmt.Fprintf(out, "%s\tinvalid\t%s\n", name, err)
			continue
		}
		credential := "missing"
		if keyConfigured {
			credential = "configured"
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", name, protocol, baseURL, credential)
	}
	return 0
}

func models(cfg config.FileConfig, name string, out, errOut io.Writer) int {
	connection, ok := cfg.ConnectionProfiles()[name]
	if !ok {
		fmt.Fprintf(errOut, "pigo: unknown connection %q\n", name)
		return 2
	}
	_, protocol, baseURL, _, err := resolveConnection(connection, name)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}
	key := resolveConnectionKey(connection, name)
	ids, err := provider.FetchRemoteModels(context.Background(), baseURL, protocol, key)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 1
	}
	for _, id := range ids {
		fmt.Fprintln(out, id)
	}
	return 0
}

func check(cfg config.FileConfig, name string, out, errOut io.Writer) int {
	connection, ok := cfg.ConnectionProfiles()[name]
	if !ok {
		fmt.Fprintf(errOut, "pigo: unknown connection %q\n", name)
		return 2
	}
	_, protocol, baseURL, _, err := resolveConnection(connection, name)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}
	start := time.Now()
	path := "/models"
	if protocol == provider.ProtocolAnthropic && !strings.HasSuffix(strings.TrimRight(baseURL, "/"), "/v1") {
		path = "/v1/models"
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(baseURL, "/")+path, nil)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 1
	}
	applyAuth(req, protocol, resolveConnectionKey(connection, name))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: connection %s failed: %v\n", name, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(errOut, "pigo: connection %s returned HTTP %d\n", name, resp.StatusCode)
		return 1
	}
	fmt.Fprintf(out, "%s\tok\t%s\t%dms\n", name, protocol, time.Since(start).Milliseconds())
	return 0
}

func connectionNames(cfg config.FileConfig) []string {
	profiles := cfg.ConnectionProfiles()
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func resolveConnection(connection config.ConnectionConfig, name string) (string, string, string, bool, error) {
	transport := strings.TrimSpace(connection.Provider)
	if transport == "" {
		if _, ok := provider.LookupProviderSpec(name); ok {
			transport = name
		} else {
			transport = "openai-chat"
		}
	}
	protocol := strings.TrimSpace(connection.Protocol)
	baseURL := strings.TrimSpace(connection.BaseURL)
	if spec, ok := provider.LookupProviderSpec(transport); ok {
		if protocol == "" {
			protocol = spec.Protocol
		}
		if baseURL == "" {
			baseURL = provider.ResolveBaseURL(spec, "", os.Getenv)
		}
	} else if protocol == "" {
		protocol = provider.ProtocolOpenAI
	}
	if baseURL == "" {
		return transport, protocol, baseURL, false, fmt.Errorf("connection %q has no base_url", name)
	}
	key := resolveConnectionKey(connection, name)
	return transport, protocol, baseURL, key != "", nil
}

func resolveConnectionKey(connection config.ConnectionConfig, name string) string {
	if connection.APIKey != "" {
		return connection.APIKey
	}
	if connection.APIKeyEnv != "" {
		return os.Getenv(connection.APIKeyEnv)
	}
	if connection.Credential != "" {
		key, _ := provider.ResolveCredentialReference(provider.CredentialFilePath(), connection.Credential)
		return key
	}
	transport := strings.TrimSpace(connection.Provider)
	if transport == "" {
		transport = name
	}
	return provider.ResolveAPIKey(transport, os.Getenv)
}

func applyAuth(req *http.Request, protocol, key string) {
	if key == "" {
		return
	}
	if protocol == provider.ProtocolAnthropic {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
}
