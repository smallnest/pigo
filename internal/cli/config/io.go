package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// WriteFile writes data atomically to path with 0600 permissions, creating the
// parent directory with 0700 permissions when it does not exist. The config file
// may contain credential references, so the restrictive mode is intentional.
func WriteFile(path string, data []byte) error {
	if path == "" {
		return fmt.Errorf("config path is empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".pigo-config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("set config permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace config %s: %w", path, err)
	}
	return nil
}

// BackupFile writes data to the first unused path of the form
// <path>.bak, <path>.bak.1, <path>.bak.2, ... and returns the chosen path.
func BackupFile(path string, data []byte) (string, error) {
	if path == "" {
		return "", fmt.Errorf("config path is empty")
	}
	backup := path + ".bak"
	for i := 1; ; i++ {
		if _, err := os.Stat(backup); os.IsNotExist(err) {
			break
		} else if err != nil {
			return "", fmt.Errorf("inspect backup path %s: %w", backup, err)
		}
		backup = fmt.Sprintf("%s.bak.%d", path, i)
	}
	if err := os.WriteFile(backup, data, 0o600); err != nil {
		return "", fmt.Errorf("write backup %s: %w", backup, err)
	}
	return backup, nil
}
