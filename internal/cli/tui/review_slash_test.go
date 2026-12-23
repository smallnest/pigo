package tui

import (
	"testing"

	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/reviewcmd"
)

func TestTUISlashRegistryIncludesReviewAndSpeculateWhenEnabled(t *testing.T) {
	features := config.DefaultResolvedFeatures()
	features.ReviewEnabled = true
	features.WorkspaceMode = config.WorkspaceModeWorktree
	features.SpeculateEnabled = true

	opts := Options{
		NoPromptTemplates: true,
		Review:            reviewcmd.NewSessionState(t.TempDir(), features, nil, nil),
	}
	reg := newSlashRegistry(opts, &cli.LiveConfig{Model: "test", ProviderName: "test"})

	if _, ok := reg.Lookup("review"); !ok {
		t.Fatal("expected /review registered in TUI slash registry when review.enabled=true")
	}
	if _, ok := reg.Lookup("speculate"); !ok {
		t.Fatal("expected /speculate registered in TUI slash registry when speculate.enabled=true")
	}

	menu := newSlashMenu(Theme{})
	menu.refresh("/rev", reg)
	if !menu.active || len(menu.filtered) == 0 || menu.filtered[0].Name != "review" {
		t.Fatalf("expected /rev autocomplete to include review, got active=%v filtered=%+v", menu.active, menu.filtered)
	}
	menu.refresh("/spec", reg)
	if !menu.active || len(menu.filtered) == 0 || menu.filtered[0].Name != "speculate" {
		t.Fatalf("expected /spec autocomplete to include speculate, got active=%v filtered=%+v", menu.active, menu.filtered)
	}
}

func TestTUISlashRegistryOmitsReviewAndSpeculateWhenDisabled(t *testing.T) {
	opts := Options{NoPromptTemplates: true}
	reg := newSlashRegistry(opts, &cli.LiveConfig{Model: "test", ProviderName: "test"})

	if _, ok := reg.Lookup("review"); ok {
		t.Fatal("/review must not be registered when review.enabled=false")
	}
	if _, ok := reg.Lookup("speculate"); ok {
		t.Fatal("/speculate must not be registered when speculate.enabled=false")
	}
}
