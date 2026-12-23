package verification

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EvidenceStore holds runtime-observed evidence and enforces automatic
// invalidation whenever candidate files change (invariants I2, I3, I4).
type EvidenceStore struct {
	mu    sync.RWMutex
	items []Evidence
	seq   atomic.Int64
}

// NewEvidenceStore returns an empty thread-safe store.
func NewEvidenceStore() *EvidenceStore {
	return &EvidenceStore{}
}

// NextID returns a unique evidence ID.
func (s *EvidenceStore) NextID(prefix string) string {
	if prefix == "" {
		prefix = "ev"
	}
	return fmt.Sprintf("%s-%d", prefix, s.seq.Add(1))
}

// Record appends an evidence item to the store.
func (s *EvidenceStore) Record(ev Evidence) Evidence {
	if s == nil {
		return ev
	}
	if ev.ID == "" {
		ev.ID = s.NextID("ev")
	}
	if ev.ToolchainVersion == "" {
		ev.ToolchainVersion = runtime.Version()
	}
	s.mu.Lock()
	s.items = append(s.items, ev)
	s.mu.Unlock()
	return ev
}

// RecordAll appends multiple evidence items atomically.
func (s *EvidenceStore) RecordAll(evs ...Evidence) {
	if s == nil {
		return
	}
	s.mu.Lock()
	for _, ev := range evs {
		if ev.ID == "" {
			ev.ID = s.NextID("ev")
		}
		if ev.ToolchainVersion == "" {
			ev.ToolchainVersion = runtime.Version()
		}
		s.items = append(s.items, ev)
	}
	s.mu.Unlock()
}

// All returns a snapshot copy of all recorded evidence items.
func (s *EvidenceStore) All() []Evidence {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Evidence, len(s.items))
	copy(out, s.items)
	return out
}

// ForCandidate returns every evidence item recorded for candidateSnapID.
func (s *EvidenceStore) ForCandidate(candidateSnapID string) []Evidence {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Evidence
	for _, ev := range s.items {
		if ev.CandidateSnapshotID == candidateSnapID {
			out = append(out, ev)
		}
	}
	return out
}

// InvalidateCandidate marks every passed/inconclusive evidence item bound to
// candidateSnapID as StatusStale (invariant I3).
func (s *EvidenceStore) InvalidateCandidate(candidateSnapID string) int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i := range s.items {
		if s.items[i].CandidateSnapshotID == candidateSnapID && s.items[i].Status != StatusStale {
			s.items[i].Status = StatusStale
			n++
		}
	}
	return n
}

// InvalidateAll marks every non-stale evidence item as StatusStale. Wire this
// directly to agenttool.MutationService.OnMutate so any file edit instantly
// invalidates prior test claims.
func (s *EvidenceStore) InvalidateAll() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for i := range s.items {
		if s.items[i].Status != StatusStale {
			s.items[i].Status = StatusStale
			n++
		}
	}
	return n
}

// HasEffectivePass returns true only when at least one runtime-observed,
// non-stale StatusPassed evidence exists for criterionID on candidateSnapID.
func (s *EvidenceStore) HasEffectivePass(candidateSnapID, criterionID string) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, ev := range s.items {
		if ev.CriterionID == criterionID && ev.IsEffectivePass(candidateSnapID) {
			return true
		}
	}
	return false
}

// Save writes all evidence items as indented JSON.
func (s *EvidenceStore) Save(path string) error {
	data, err := json.MarshalIndent(s.All(), "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// Load reads evidence items previously saved with Save.
func (s *EvidenceStore) Load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var items []Evidence
	if err := json.Unmarshal(data, &items); err != nil {
		return err
	}
	s.mu.Lock()
	s.items = items
	s.mu.Unlock()
	return nil
}

// EnvironmentDigest hashes the sorted subset of environment variables relevant
// to deterministic verification output.
func EnvironmentDigest(env []string) string {
	filtered := make([]string, 0, len(env))
	for _, kv := range env {
		key := kv
		if idx := strings.IndexByte(kv, '='); idx >= 0 {
			key = kv[:idx]
		}
		switch key {
		case "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN":
			filtered = append(filtered, kv)
		}
	}
	sort.Strings(filtered)
	sum := sha256.Sum256([]byte(runtime.GOOS + "/" + runtime.GOARCH + "\n" + strings.Join(filtered, "\n")))
	return "env-" + hex.EncodeToString(sum[:])[:12]
}

// WriteArtifact persists raw verifier output into artifactDir (when non-empty)
// and returns the SHA-256 digest and written path.
func WriteArtifact(artifactDir, name string, raw []byte) (digest, path string) {
	sum := sha256.Sum256(raw)
	digest = "sha256:" + hex.EncodeToString(sum[:])[:16]
	if artifactDir == "" {
		return digest, ""
	}
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return digest, ""
	}
	safe := strings.ReplaceAll(name, "/", "_")
	path = filepath.Join(artifactDir, fmt.Sprintf("%d-%s.log", time.Now().UnixNano(), safe))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return digest, ""
	}
	return digest, path
}
