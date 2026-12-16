package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// goModule is one Go module of the workspace: the repository directory it is rooted at and the
// module path its go.mod declares.
type goModule struct{ directory, importPath string }

// moduleLayout is the workspace's Go modules at one commit, the most specific directory first: the
// modules that commit's go.work uses, each named by its own go.mod. A report's package is read
// against the layout of the commit it ran on, so a module go.work gains needs no edit here, and a
// commit knows only the modules it had.
type moduleLayout []goModule

// layout reads the module layout at sha, once per commit.
func (r *sourceRepo) layout(ctx context.Context, sha string) (moduleLayout, error) {
	if r == nil {
		return nil, fmt.Errorf("commit %s: the module layout is read from the commit's go.work, and no source repository is bound", sha)
	}
	if l, ok := r.layouts[sha]; ok {
		return l, nil
	}
	work, err := r.fileAt(ctx, sha, "go.work")
	if err != nil {
		return nil, err
	}
	var parsed struct{ Use []struct{ DiskPath string } }
	if err := goEditJSON(ctx, "work", "go.work", work, &parsed); err != nil {
		return nil, fmt.Errorf("commit %s: go.work: %w", sha, err)
	}
	var l moduleLayout
	for _, use := range parsed.Use {
		directory := path.Clean(use.DiskPath)
		if !validMember(directory) {
			return nil, fmt.Errorf("commit %s: go.work uses %q, which is no directory of the repository", sha, use.DiskPath)
		}
		gomod, err := r.fileAt(ctx, sha, directory+"/go.mod")
		if err != nil {
			return nil, err
		}
		var module struct{ Module struct{ Path string } }
		if err := goEditJSON(ctx, "mod", "go.mod", gomod, &module); err != nil {
			return nil, fmt.Errorf("commit %s: %s/go.mod: %w", sha, directory, err)
		}
		if module.Module.Path == "" {
			return nil, fmt.Errorf("commit %s: %s/go.mod declares no module path", sha, directory)
		}
		l = append(l, goModule{directory, module.Module.Path})
	}
	if len(l) == 0 {
		return nil, fmt.Errorf("commit %s: go.work uses no module", sha)
	}
	slices.SortFunc(l, func(a, b goModule) int {
		return cmp.Or(cmp.Compare(len(b.directory), len(a.directory)), strings.Compare(a.directory, b.directory))
	})
	if r.layouts == nil {
		r.layouts = make(map[string]moduleLayout)
	}
	r.layouts[sha] = l
	return l, nil
}

// goEditJSON is `go <kind> edit -json` over content, the go command's own reading of a go.work or
// go.mod file, decoded into into. The file is written to a directory of its own, and the command
// runs there with the local toolchain and no network.
func goEditJSON(ctx context.Context, kind, name string, content []byte, into any) error {
	dir, err := os.MkdirTemp("", "ci-test-results-layout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, name)
	if err := os.WriteFile(file, content, 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", kind, "edit", "-json", file)
	cmd.Dir = dir
	cmd.Env = childEnv("GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go %s edit -json: %w: %s", kind, err, strings.TrimSpace(stderr.String()))
	}
	return json.Unmarshal(out, into)
}

// packageForLabel is the import path of a Go target's package: its directory under the module that
// holds it.
func (l moduleLayout) packageForLabel(label string) (string, error) {
	directory, err := labelDirectory(label)
	if err != nil {
		return "", err
	}
	for _, module := range l {
		if directory == module.directory {
			return module.importPath, nil
		}
		if suffix, ok := strings.CutPrefix(directory, module.directory+"/"); ok {
			return module.importPath + "/" + suffix, nil
		}
	}
	return "", fmt.Errorf("target %s is in no module the commit's go.work uses (%s)", label, l)
}

// packageDirectory is the repository directory of a comparator package name: a full import path
// under the module whose path is its longest prefix, or else an Envoy package relative to
// envoyPrefix.
func (l moduleLayout) packageDirectory(pkg string) (string, error) {
	directory, ok := l.directoryOf(pkg)
	if !ok {
		directory, ok = l.directoryOf(envoyPrefix + pkg)
	}
	if !ok {
		return "", fmt.Errorf("package %s is in no module the commit's go.work uses (%s)", pkg, l)
	}
	if !validMember(directory) {
		return "", fmt.Errorf("package %s has no valid repository directory", pkg)
	}
	return directory, nil
}

// The longest matching module path wins: one module's path can be a prefix of another's
// (github.com/sjawhar/envoy and github.com/sjawhar/envoy/infra), and the outer holds no package of
// the inner.
func (l moduleLayout) directoryOf(pkg string) (string, bool) {
	best, directory := "", ""
	for _, module := range l {
		if len(module.importPath) <= len(best) {
			continue
		}
		if pkg == module.importPath {
			best, directory = module.importPath, module.directory
		} else if suffix, ok := strings.CutPrefix(pkg, module.importPath+"/"); ok {
			best, directory = module.importPath, module.directory+"/"+suffix
		}
	}
	return directory, best != ""
}

// String names each module by its directory, for a refusal.
func (l moduleLayout) String() string {
	names := make([]string, len(l))
	for i, module := range l {
		names[i] = module.directory
	}
	return strings.Join(names, ", ")
}
