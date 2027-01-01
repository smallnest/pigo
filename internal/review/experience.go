package review

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// Only scheduling signals leave the run. Store no task text, paths, source,
// model messages, test output or reusable acceptance evidence here.
type Experience struct {
	ID        string    `json:"id"`
	Category  string    `json:"category"`
	Risk      string    `json:"risk"`
	Strategy  string    `json:"strategy"`
	Verdict   string    `json:"verdict"`
	Exhausted bool      `json:"exhausted"`
	Removed   int       `json:"removed"`
	At        time.Time `json:"at"`
}

func projectDir(cwd string) (string, error) {
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	home := os.Getenv("XDG_STATE_HOME")
	if home == "" {
		h, e := os.UserHomeDir()
		if e != nil {
			return "", e
		}
		home = filepath.Join(h, ".local", "state")
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("expected absolute state directory")
	}
	dir := filepath.Join(home, "pigo", "engineering", fmt.Sprintf("%x", sha256.Sum256([]byte(root))))
	if rel, e := filepath.Rel(root, dir); e == nil && filepath.IsLocal(rel) {
		return "", fmt.Errorf("project state must be outside the working directory")
	}
	return dir, nil
}

func privateJSON(file string, v any, exclusive bool) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".writing-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(v)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if exclusive {
		return os.Link(tmp.Name(), file)
	}
	return os.Rename(tmp.Name(), file)
}

func readPrivate(file string, limit int64, v any) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fmt.Errorf("invalid project state file")
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	return decodeBehavior(io.LimitReader(f, limit+1), v, true)
}

var eventFile = regexp.MustCompile(`^[a-f0-9]{64}\.json$`)

// One atomically installed event per input avoids read/modify/write races
// between sessions. Matching snapshots cannot inflate a recommendation.
func Experiences(cwd string, clear bool) ([]Experience, error) {
	dir, err := projectDir(cwd)
	if err != nil {
		return nil, err
	}
	dir = filepath.Join(dir, "outcomes")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Experience{}, nil
	}
	if err != nil {
		return nil, err
	}
	rows := []Experience{}
	now := time.Now()
	for _, item := range entries {
		if !eventFile.MatchString(item.Name()) {
			continue
		}
		file := filepath.Join(dir, item.Name())
		if clear {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			continue
		}
		var row Experience
		if e := readPrivate(file, 2048, &row); e != nil {
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			return nil, e
		}
		if row.ID+".json" != item.Name() || row.At.After(now) || now.Sub(row.At) > 90*24*time.Hour {
			continue
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b Experience) int { return b.At.Compare(a.At) })
	return rows[:min(len(rows), 128)], nil
}

func remember(cwd, identity, mode, verdict string, s Strategy, exhausted bool, removed int) error {
	if identity == "" || !slices.Contains([]string{"satisfied", "violated", "unknown"}, verdict) {
		return nil
	}
	dir, err := projectDir(cwd)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "outcomes")
	row := Experience{ID: fmt.Sprintf("%x", sha256.Sum256([]byte(identity))), At: time.Now().UTC(), Category: s.Category, Risk: s.Risk, Strategy: mode, Verdict: verdict, Exhausted: exhausted, Removed: removed}
	file := filepath.Join(dir, row.ID+".json")
	if err := privateJSON(file, row, false); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type stamp struct {
		file string
		at   time.Time
	}
	var events []stamp
	for _, e := range entries {
		if eventFile.MatchString(e.Name()) {
			if info, err := e.Info(); err == nil {
				events = append(events, stamp{e.Name(), info.ModTime()})
			}
		}
	}
	slices.SortFunc(events, func(a, b stamp) int { return b.at.Compare(a.at) })
	for i, e := range events {
		if i >= 128 || time.Since(e.at) > 90*24*time.Hour {
			if err := os.Remove(filepath.Join(dir, e.file)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
