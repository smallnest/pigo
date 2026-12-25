package cli

import (
	"testing"

	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/session"
)

func TestPredictStyleSourcesNilSafe(t *testing.T) {
	// Both stores disabled: the sources carry no typed-nil interfaces, so the
	// predictor's `src.Memory == nil` / `src.Sessions == nil` checks hold.
	src := PredictStyleSources(nil, nil, "/work/proj", "sess-1")
	if src.Memory != nil {
		t.Errorf("Memory = %#v, want nil interface for a nil store", src.Memory)
	}
	if src.Sessions != nil {
		t.Errorf("Sessions = %#v, want nil interface for a nil store", src.Sessions)
	}
	if src.ProjectDir != "/work/proj" || src.CurrentSessionID != "sess-1" {
		t.Errorf("src = %+v", src)
	}

	// Enabled stores are passed through.
	mem := &memory.Store{}
	sessions := &session.Store{}
	src = PredictStyleSources(mem, sessions, "/work/proj", "sess-1")
	if src.Memory != mem {
		t.Errorf("Memory = %#v, want the provided store", src.Memory)
	}
	if src.Sessions != sessions {
		t.Errorf("Sessions = %#v, want the provided store", src.Sessions)
	}
}
