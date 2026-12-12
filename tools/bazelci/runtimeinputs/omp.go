package runtimeinputs

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

func (r *runner) home() string {
	if r.host.Home != "" {
		return r.host.Home
	}
	if home, set := os.LookupEnv("HOME"); set {
		if home == "" {
			return "/"
		}
		return home
	}
	if account, err := user.Current(); err == nil {
		return account.HomeDir
	}
	return ""
}

func normalizedPath(path string) string {
	if real, err := resolve(path); err == nil {
		return real
	}
	absolute, _ := filepath.Abs(path)
	return absolute
}

func (r *runner) broadRoot(root string) bool {
	for _, path := range []string{"/", "/usr", "/usr/local", "/lib", "/opt", r.home()} {
		if path != "" && root == normalizedPath(path) {
			return true
		}
	}
	return false
}

func (r *runner) omp(selection string) (any, error) {
	if selection == "" {
		return nil, nil
	}
	original := selection
	if strings.HasPrefix(original, "~") {
		owner, suffix, _ := strings.Cut(original[1:], "/")
		home := r.home()
		if owner != "" {
			account, err := user.Lookup(owner)
			if err != nil {
				return nil, errors.New("LEGION_TEST_OMP must name an existing executable")
			}
			home = account.HomeDir
		}
		original = strings.TrimRight(home, "/") + "/" + suffix
	}
	exe, err := resolve(original)
	if err != nil || !isRegular(exe) || !isExecutable(exe) {
		return nil, errors.New("LEGION_TEST_OMP must name an existing executable")
	}
	candidates := []string{exe}
	if info, err := os.Lstat(original); err == nil && info.Mode()&os.ModeSymlink != 0 {
		absolute := original
		if !filepath.IsAbs(absolute) {
			wd, err := os.Getwd()
			if err != nil {
				return nil, err
			}
			absolute = wd + "/" + absolute
		}
		candidates = []string{absolute, exe}
	}
	var tree any
	for _, candidate := range candidates {
		parent := pathParent(candidate)
		if filepath.Base(parent) != "bin" {
			continue
		}
		root := normalizedPath(pathParent(parent))
		shared := false
		for _, path := range []string{"/", "/usr", "/usr/local", "/bin", r.home(), filepath.Join(r.home(), ".local")} {
			if root == normalizedPath(path) {
				shared = true
				break
			}
		}
		if !shared {
			tree, err = r.tree(root)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	executable, err := r.executableInputs(exe)
	if err != nil {
		return nil, err
	}
	return map[string]any{"executable": executable, "install_tree": tree}, nil
}

// pathParent preserves ".." until resolve has followed the symlink before it.
func pathParent(path string) string {
	dir, _ := filepath.Split(strings.TrimRight(path, "/"))
	if dir == "" {
		return "."
	}
	if dir == "/" {
		return dir
	}
	return strings.TrimRight(dir, "/")
}
