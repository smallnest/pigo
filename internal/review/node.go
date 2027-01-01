package review

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Node resolves both package-local and hoisted dependencies. Give each
// worktree a private copy so package scripts cannot mutate the original cache.
func prepareNode(ctx context.Context, root, tree, dir string, copied map[string]error) error {
	for ; ; dir = filepath.Dir(dir) {
		rel := filepath.Join(dir, "node_modules")
		if _, ok := copied[rel]; !ok {
			copied[rel] = copyModules(ctx, root, tree, rel)
		}
		if err := copied[rel]; err != nil {
			return fmt.Errorf("prepare %s: %w", rel, err)
		}
		if dir == "." {
			return nil
		}
	}
}

func copyModules(ctx context.Context, root, tree, rel string) error {
	src := filepath.Join(root, rel)
	if _, err := os.Lstat(src); os.IsNotExist(err) {
		return nil
	}
	if err := validateWorkDir(root, src); err != nil {
		return err
	}
	// Never merge an installed tree with a tracked dependency directory.
	if _, err := os.Lstat(filepath.Join(tree, rel)); !os.IsNotExist(err) {
		return fmt.Errorf("destination already exists")
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(tree, name)
		if d.IsDir() {
			if d.Name() == ".cache" {
				return filepath.SkipDir
			}
			return os.Mkdir(dest, 0700)
		}
		if d.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if filepath.IsAbs(target) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), target)) {
				return fmt.Errorf("external dependency link: %s", name)
			}
			return os.Symlink(target, dest)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported dependency file: %s", name)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|info.Mode().Perm()&0111)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		closeErr := out.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
}
