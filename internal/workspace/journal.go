package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Conflict describes a mismatch between a PatchSet's expected pre-state and
// the target directory's current on-disk state (invariant I5).
type Conflict struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// PreflightCheck verifies that every path touched by ps still matches its
// recorded pre-state in targetDir. Returns an empty slice when safe to apply.
func PreflightCheck(targetDir string, ps *PatchSet) ([]Conflict, error) {
	if ps == nil {
		return nil, nil
	}
	var conflicts []Conflict
	for _, c := range ps.Changes {
		switch c.Kind {
		case ChangeAdd:
			if _, exists, err := stateFromDisk(targetDir, c.Path); err != nil {
				return nil, err
			} else if exists {
				conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "target file already exists"})
			}
		case ChangeSymlink:
			if c.BeforeDig == "" {
				if _, exists, err := stateFromDisk(targetDir, c.Path); err != nil {
					return nil, err
				} else if exists {
					conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "target symlink path already exists"})
				}
				continue
			}
			cur, exists, err := stateFromDisk(targetDir, c.Path)
			if err != nil {
				return nil, err
			}
			if !exists || cur.Digest != c.BeforeDig {
				conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "target symlink changed since baseline"})
			}
		case ChangeRename:
			cur, exists, err := stateFromDisk(targetDir, c.OldPath)
			if err != nil {
				return nil, err
			}
			if !exists || cur.Digest != c.BeforeDig {
				conflicts = append(conflicts, Conflict{Path: c.OldPath, Reason: "rename source changed since baseline"})
			}
			if _, dstExists, err := stateFromDisk(targetDir, c.Path); err != nil {
				return nil, err
			} else if dstExists {
				conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "rename destination already exists"})
			}
		default: // Modify, Delete, ModeChange, TypeChange
			cur, exists, err := stateFromDisk(targetDir, c.Path)
			if err != nil {
				return nil, err
			}
			if !exists {
				conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "target file was deleted since baseline"})
				continue
			}
			if cur.Kind != c.BeforeKind || cur.Digest != c.BeforeDig {
				conflicts = append(conflicts, Conflict{Path: c.Path, Reason: "target file was modified since baseline"})
			}
		}
	}
	return conflicts, nil
}

// JournalRecord captures enough metadata to audit or roll back a patch apply.
type JournalRecord struct {
	PatchDigest string       `json:"patch_digest"`
	BaselineID  string       `json:"baseline_id"`
	CandidateID string       `json:"candidate_id"`
	TargetDir   string       `json:"target_dir"`
	AppliedAt   time.Time    `json:"applied_at"`
	Completed   bool         `json:"completed"`
	Applied     []FileChange `json:"applied"`
}

// ApplyWithJournal performs conflict preflight, writes a recovery journal,
// applies each change in ps, rolls back already-applied files if any step
// fails, and verifies every resulting on-disk digest matches ps.
//
// It explicitly does NOT claim multi-file atomic visibility across external
// processes; it provides conflict detection, failure recovery, and post-apply
// verification.
func ApplyWithJournal(targetDir string, ps *PatchSet, journalDir string) (*JournalRecord, error) {
	if ps == nil || ps.IsEmpty() {
		return &JournalRecord{TargetDir: targetDir, AppliedAt: time.Now().UTC(), Completed: true}, nil
	}
	conflicts, err := PreflightCheck(targetDir, ps)
	if err != nil {
		return nil, err
	}
	if len(conflicts) > 0 {
		return nil, fmt.Errorf("workspace: patch conflict on %s: %s", conflicts[0].Path, conflicts[0].Reason)
	}

	rec := &JournalRecord{
		PatchDigest: ps.Digest(),
		BaselineID:  ps.BaselineID,
		CandidateID: ps.CandidateID,
		TargetDir:   targetDir,
		AppliedAt:   time.Now().UTC(),
	}
	var journalPath string
	if journalDir != "" {
		if err := os.MkdirAll(journalDir, 0o700); err != nil {
			return nil, fmt.Errorf("workspace: create journal dir: %w", err)
		}
		journalPath = filepath.Join(journalDir, rec.PatchDigest+".json")
		_ = writeJournal(journalPath, rec)
	}

	var applyErr error
	for _, c := range ps.Changes {
		if err := applyChange(targetDir, c); err != nil {
			applyErr = fmt.Errorf("workspace: apply %s (%s): %w", c.Path, c.Kind, err)
			break
		}
		rec.Applied = append(rec.Applied, c)
		if journalPath != "" {
			_ = writeJournal(journalPath, rec)
		}
	}

	if applyErr != nil {
		rollbackChanges(targetDir, rec.Applied)
		return rec, applyErr
	}

	// Verify applied state digests match the PatchSet.
	for _, c := range ps.Changes {
		if c.Kind == ChangeDelete {
			if _, exists, err := stateFromDisk(targetDir, c.Path); err != nil {
				return rec, err
			} else if exists {
				rollbackChanges(targetDir, rec.Applied)
				return rec, fmt.Errorf("workspace: verify failed: %s still exists after delete", c.Path)
			}
			continue
		}
		cur, exists, err := stateFromDisk(targetDir, c.Path)
		if err != nil {
			return rec, err
		}
		if !exists || cur.Digest != c.AfterDig {
			rollbackChanges(targetDir, rec.Applied)
			return rec, fmt.Errorf("workspace: verify failed: %s digest mismatch after apply", c.Path)
		}
	}

	rec.Completed = true
	if journalPath != "" {
		_ = writeJournal(journalPath, rec)
	}
	return rec, nil
}

func applyChange(root string, c FileChange) error {
	dst := filepath.Join(root, filepath.FromSlash(c.Path))
	switch c.Kind {
	case ChangeDelete:
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case ChangeRename:
		oldAbs := filepath.Join(root, filepath.FromSlash(c.OldPath))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.Remove(oldAbs); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return writeRegularAtomic(dst, c.AfterBytes, c.AfterMode)
	case ChangeSymlink:
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		_ = os.Remove(dst)
		return os.Symlink(c.AfterLink, dst)
	case ChangeModeChange:
		return os.Chmod(dst, c.AfterMode)
	case ChangeTypeChange:
		if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if c.AfterKind == KindSymlink {
			return os.Symlink(c.AfterLink, dst)
		}
		return writeRegularAtomic(dst, c.AfterBytes, c.AfterMode)
	default: // Add, Modify
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return writeRegularAtomic(dst, c.AfterBytes, c.AfterMode)
	}
}

func rollbackChanges(root string, applied []FileChange) {
	for i := len(applied) - 1; i >= 0; i-- {
		c := applied[i]
		dst := filepath.Join(root, filepath.FromSlash(c.Path))
		switch c.Kind {
		case ChangeAdd:
			_ = os.Remove(dst)
		case ChangeRename:
			_ = os.Remove(dst)
			oldAbs := filepath.Join(root, filepath.FromSlash(c.OldPath))
			_ = os.MkdirAll(filepath.Dir(oldAbs), 0o755)
			_ = writeRegularAtomic(oldAbs, c.BeforeBytes, c.BeforeMode)
		case ChangeDelete, ChangeModify, ChangeTypeChange, ChangeSymlink, ChangeModeChange:
			if c.BeforeDig == "" {
				_ = os.Remove(dst)
				continue
			}
			_ = os.MkdirAll(filepath.Dir(dst), 0o755)
			if c.BeforeKind == KindSymlink {
				_ = os.Remove(dst)
				_ = os.Symlink(c.BeforeLink, dst)
			} else if c.Kind == ChangeModeChange {
				_ = os.Chmod(dst, c.BeforeMode)
			} else {
				_ = os.Remove(dst)
				_ = writeRegularAtomic(dst, c.BeforeBytes, c.BeforeMode)
			}
		}
	}
}

func writeRegularAtomic(dst string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0o644
	}
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".pigo-apply-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func writeJournal(path string, rec *JournalRecord) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}
