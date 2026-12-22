package cli

import (
	"context"

	"github.com/smallnest/pigo/internal/predict"
	"github.com/smallnest/pigo/internal/provider"
)

// BuildPredictConfig adapts the live session configuration into the isolated
// request settings used for next-prompt prediction.
func BuildPredictConfig(ctx context.Context, live *LiveConfig, creds *provider.CredentialStore) predict.Config {
	if live == nil {
		return predict.Config{}
	}
	apiKey := ""
	if creds != nil {
		apiKey = creds.GetAPIKey(ctx, live.ProviderName)
	}
	return predict.Config{
		Provider:        live.Provider,
		Model:           live.Model,
		APIKey:          apiKey,
		MaxOutputTokens: live.MaxOutputTokens,
		ServiceTier:     live.ServiceTier,
	}
}
