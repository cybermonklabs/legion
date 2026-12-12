package proxyreplay

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
)

// VerifyTree checks every recorded file's SHA-256 and rejects unrecorded regular
// files and non-regular entries whose names end in suffix. Diagnostics are sorted
// by path. A recorded path counts only where the directory walk, which follows no
// symlink, reaches a regular file: os.Root's own containment is not relied on,
// because under gVisor an openat with O_DIRECTORY|O_NOFOLLOW follows a link to a
// directory, so a path below a symlinked directory would read bytes outside rootDir.
// The tree must remain read-only.
func VerifyTree(record Record, rootDir, suffix string) error {
	if err := record.validate(); err != nil {
		return err
	}
	if suffix == "" {
		return fmt.Errorf("suffix must not be empty")
	}
	type problem struct {
		path string
		err  error
	}
	var problems []problem
	add := func(path string, err error) {
		problems = append(problems, problem{path, err})
	}
	result := func() error {
		if len(problems) == 0 {
			return nil
		}
		slices.SortStableFunc(problems, func(a, b problem) int { return strings.Compare(a.path, b.path) })
		failures := make([]error, len(problems))
		for i, problem := range problems {
			failures[i] = fmt.Errorf("path %q: %w", problem.path, problem.err)
		}
		return errors.Join(failures...)
	}
	for _, response := range record.Responses {
		if response.Status != http.StatusOK {
			add(response.Path, fmt.Errorf("status %d, want 200", response.Status))
		}
		if response.File != "" {
			add(response.Path, fmt.Errorf("file must be empty, got %q", response.File))
		}
	}
	if len(problems) != 0 {
		return result()
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return fmt.Errorf("root %q: %w", rootDir, err)
	}
	defer root.Close()
	locked := make(map[string]bool, len(record.Responses))
	for _, response := range record.Responses {
		locked[response.Path] = true
	}
	// The kind of each recorded path as the walk reaches it, through real directories alone.
	reached := make(map[string]fs.FileMode, len(record.Responses))
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			add("/"+name, walkErr)
			return nil
		}
		if name == "." {
			return nil
		}
		path := "/" + name
		if locked[path] {
			reached[path] = entry.Type()
			return nil
		}
		if !strings.HasSuffix(entry.Name(), suffix) {
			return nil
		}
		if !entry.Type().IsRegular() {
			add(path, fmt.Errorf("not a regular file (type %s)", entry.Type()))
		} else {
			add(path, fmt.Errorf("regular file has no record row"))
		}
		return nil
	})
	if err != nil {
		add(rootDir, err)
	}
	for _, response := range record.Responses {
		kind, ok := reached[response.Path]
		if !ok {
			add(response.Path, fmt.Errorf("no file at this path below the root's real directories: %w", fs.ErrNotExist))
			continue
		}
		if !kind.IsRegular() {
			add(response.Path, fmt.Errorf("not a regular file (type %s)", kind))
			continue
		}
		body, err := verifyBody(root, strings.TrimPrefix(response.Path, "/"), response.SHA256)
		if err != nil {
			add(response.Path, err)
			continue
		}
		if err := body.file.Close(); err != nil {
			add(response.Path, err)
		}
	}
	return result()
}
