package cli

import (
	"context"

	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/recap"
)

// BuildRecapConfig adapts the live session configuration into the isolated
// request settings used by the /recap and automatic recap paths.
func BuildRecapConfig(ctx context.Context, live *LiveConfig, creds *provider.CredentialStore) recap.Config {
	if live == nil {
		return recap.Config{}
	}
	apiKey := ""
	if creds != nil {
		apiKey = creds.GetAPIKey(ctx, live.ProviderName)
	}
	return recap.Config{
		Provider:        live.Provider,
		Model:           live.Model,
		APIKey:          apiKey,
		MaxOutputTokens: live.MaxOutputTokens,
		ServiceTier:     live.ServiceTier,
	}
}
