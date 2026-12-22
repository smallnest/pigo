package tui

import (
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func newTrustTestSession(t *testing.T, opts Options) *runSession {
	t.Helper()
	t.Setenv("PIGO_HOME", t.TempDir())
	s, _, err := newRunSessionWithStore(newTestStore(t), opts)
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	if s.trust == nil {
		t.Fatal("trust manager is nil, want enabled for temp PIGO_HOME")
	}
	return s
}

func TestBuildConfigTrustGateBlocksUntilTrusted(t *testing.T) {
	s := newTrustTestSession(t, Options{})
	seam := s.buildConfig().Batch.ToolExecutorConfig.BeforeToolCall
	if seam == nil {
		t.Fatal("BeforeToolCall is nil, want trust gate")
	}
	if dec := seam(t.Context(), agentcore.AgentToolCall{Name: "bash"}); dec == nil || !dec.Block {
		t.Fatalf("untrusted bash = %+v, want block", dec)
	}
	if dec := seam(t.Context(), agentcore.AgentToolCall{Name: "read"}); dec != nil {
		t.Errorf("read-only tool = %+v, want allow", dec)
	}
	s.trust.SetSessionTrust(s.cwd)
	if dec := seam(t.Context(), agentcore.AgentToolCall{Name: "bash"}); dec != nil {
		t.Errorf("trusted bash = %+v, want allow", dec)
	}
}

func TestApproveGrantsTUITrust(t *testing.T) {
	s := newTrustTestSession(t, Options{Approve: true})
	if !s.trust.IsTrusted(s.cwd) {
		t.Fatalf("IsTrusted(%q) = false after --approve, want true", s.cwd)
	}
	seam := s.buildConfig().Batch.ToolExecutorConfig.BeforeToolCall
	if dec := seam(t.Context(), agentcore.AgentToolCall{Name: "bash"}); dec != nil {
		t.Errorf("approved bash = %+v, want allow", dec)
	}
}
