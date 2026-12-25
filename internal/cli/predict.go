package cli

import (
	"context"

	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/predict"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/session"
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

// PredictStyleSources assembles the historical-memory sources used to steer
// next-prompt prediction toward the user's own tone: the persistent memory
// index (durable user/feedback entries) and the session store (the user's own
// past prompts in this project). Both arguments are optional — a nil store is
// simply omitted rather than passed as a typed-nil interface, so prediction
// stays fail-open when memory is disabled.
func PredictStyleSources(mem *memory.Store, sessions *session.Store, projectDir, sessionID string) predict.StyleSources {
	src := predict.StyleSources{ProjectDir: projectDir, CurrentSessionID: sessionID}
	if mem != nil {
		src.Memory = mem
	}
	if sessions != nil {
		src.Sessions = sessions
	}
	return src
}
