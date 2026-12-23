package agenttool

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ErrVersionConflict is returned by MutationService.WriteFile when the file's
// on-disk SHA-256 digest no longer matches ExpectedDigest.
var ErrVersionConflict = errors.New("mutation: file modified since it was read")

// MutationEvent describes a completed file mutation emitted to listeners
// (for example, evidence invalidation under invariant I3 and semantic
// diagnostic invalidation).
type MutationEvent struct {
	Path      string
	Action    string // "create" | "modify" | "delete"
	OldDigest string
	NewDigest string
}

// MutationListener receives notifications after a successful mutation.
type MutationListener func(ev MutationEvent)

// MutationRequest specifies a single file mutation routed through
// MutationService.
type MutationRequest struct {
	Path           string
	Content        []byte
	Perm           os.FileMode
	ExpectedDigest string // optional; when non-empty, must match current file SHA-256
	RequireExists  bool
}

// MutationResult reports the outcome of a completed mutation.
type MutationResult struct {
	Path      string
	Action    string
	OldDigest string
	NewDigest string
	Overwrote bool
}

// MutationService centralizes file mutations with explicit read/write root
// separation, optional optimistic version checks, pre-mutation snapshot
// recording, atomic single-file replacement (temp file + rename), and
// post-mutation invalidation listeners.
type MutationService struct {
	WritableRoots []string
	ReadableRoots []string
	Snap          *FileSnapshotRecorder

	mu        sync.RWMutex
	listeners []MutationListener
}

// NewMutationService builds a MutationService rooted at writableRoot. Read-only
// roots may be passed via readableRoots and are never admitted for writes.
func NewMutationService(writableRoot string, readableRoots []string, snap *FileSnapshotRecorder) *MutationService {
	var writable []string
	if writableRoot != "" {
		writable = []string{writableRoot}
	}
	return &MutationService{
		WritableRoots: writable,
		ReadableRoots: append([]string(nil), readableRoots...),
		Snap:          snap,
	}
}

// OnMutate registers a listener notified after every committed file write.
func (s *MutationService) OnMutate(fn MutationListener) {
	if s == nil || fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

func (s *MutationService) emit(ev MutationEvent) {
	s.mu.RLock()
	listeners := append([]MutationListener(nil), s.listeners...)
	s.mu.RUnlock()
	for _, fn := range listeners {
		fn(ev)
	}
}

// ResolveWritable verifies that path resolves inside WritableRoots only.
// ReadableRoots are intentionally excluded so trusted read-only directories
// (such as skills) cannot be mutated unless explicitly added to WritableRoots.
func (s *MutationService) ResolveWritable(path string) (string, error) {
	if s == nil || len(s.WritableRoots) == 0 {
		return "", errors.New("mutation: no writable roots configured")
	}
	if len(s.WritableRoots) == 1 {
		return resolveWithin(s.WritableRoots[0], path)
	}
	return resolveWithinAny(s.WritableRoots, path)
}

// DigestFile returns the hex SHA-256 digest of a regular file, or "" when the
// file does not exist.
func DigestFile(absPath string) (string, bool, error) {
	data, err := os.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), true, nil
}

// BytesDigest returns the hex SHA-256 digest of data.
func BytesDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// WriteFile validates write permission and optional version expectation, records
// a pre-mutation snapshot, replaces the file via temp+rename, and notifies
// registered listeners.
func (s *MutationService) WriteFile(req MutationRequest) (MutationResult, error) {
	full, err := s.ResolveWritable(req.Path)
	if err != nil {
		return MutationResult{}, err
	}
	info, statErr := os.Stat(full)
	exists := false
	perm := req.Perm
	if perm == 0 {
		perm = filePerm
	}
	if statErr == nil {
		if info.IsDir() {
			return MutationResult{}, fmt.Errorf("%q is a directory, not a file", req.Path)
		}
		exists = true
		if req.Perm == 0 {
			perm = info.Mode().Perm()
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return MutationResult{}, fmt.Errorf("stat %q: %w", req.Path, statErr)
	}

	if req.RequireExists && !exists {
		return MutationResult{}, fmt.Errorf("file %q does not exist: %w", req.Path, os.ErrNotExist)
	}

	oldDigest := ""
	if exists {
		var derr error
		oldDigest, _, derr = DigestFile(full)
		if derr != nil {
			return MutationResult{}, fmt.Errorf("digest %q: %w", req.Path, derr)
		}
	}
	if req.ExpectedDigest != "" && oldDigest != req.ExpectedDigest {
		return MutationResult{}, fmt.Errorf("%w: %s", ErrVersionConflict, req.Path)
	}

	if dir := filepath.Dir(full); dir != "" {
		if err := os.MkdirAll(dir, dirPerm); err != nil {
			return MutationResult{}, fmt.Errorf("create parent directories for %q: %w", req.Path, err)
		}
	}

	s.Snap.Record(full)

	if err := writeFileAtomic(full, req.Content, perm); err != nil {
		return MutationResult{}, err
	}

	newDigest := BytesDigest(req.Content)
	action := "create"
	if exists {
		action = "modify"
	}
	res := MutationResult{
		Path:      full,
		Action:    action,
		OldDigest: oldDigest,
		NewDigest: newDigest,
		Overwrote: exists,
	}
	s.emit(MutationEvent{
		Path:      full,
		Action:    action,
		OldDigest: oldDigest,
		NewDigest: newDigest,
	})
	return res, nil
}

// writeFileAtomic writes content to a sibling temp file and renames it into
// place so a single file is never observed half-written.
func writeFileAtomic(full string, content []byte, perm os.FileMode) error {
	dir := filepath.Dir(full)
	tmp, err := os.CreateTemp(dir, ".pigo-write-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file for %q: %w", full, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp file for %q: %w", full, err)
	}
	if _, err := tmp.Write(content); err != nil {
		cleanup()
		return fmt.Errorf("write temp file for %q: %w", full, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file for %q: %w", full, err)
	}
	if err := os.Rename(tmpPath, full); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename temp file into %q: %w", full, err)
	}
	return nil
}
