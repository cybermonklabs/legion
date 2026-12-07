package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// tagsFromScript is the tags_from value of an entry whose tag sets are the lines
// .github/scripts/go_build_tags.py prints for its module and platform, as the go_vet_darwin
// targets read them (bazel/go/defs.bzl).
const tagsFromScript = "go_build_tags.py"

// hostGoEntry is one go command a required target runs with the host go (hostgo.json): a cross
// build, a go vet or a build with more tags, which no Bazel configuration shows.
type hostGoEntry struct {
	Target   string     `json:"target"`      // the required target whose command runs it
	Why      string     `json:"why"`         // where its command is written
	Module   string     `json:"module"`      // the directory it runs in, from the root
	Packages []string   `json:"packages"`    // the patterns it names
	GOOS     string     `json:"goos"`        // "" for the runner's
	GOARCH   string     `json:"goarch"`      // "" for the runner's
	Cgo      string     `json:"cgo_enabled"` // CGO_ENABLED, "" for go's own default
	Tags     [][]string `json:"tags"`        // its tag sets, one go command each
	TagsFrom string     `json:"tags_from"`   // go_build_tags.py: its sets are the script's lines
	Race     bool       `json:"race"`        // -race
	Tests    bool       `json:"tests"`       // it compiles the named packages' _test.go files
}

func readHostGo(file string) ([]hostGoEntry, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var list struct {
		Entries []hostGoEntry `json:"entries"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	for _, e := range list.Entries {
		switch {
		case e.Target == "" || e.Module == "" || len(e.Packages) == 0:
			return nil, fmt.Errorf("%s: an entry names no target, module or package: %+v", file, e)
		case (len(e.Tags) == 0) == (e.TagsFrom == ""):
			return nil, fmt.Errorf("%s: %s: an entry gives its tag sets either as tags or as tags_from", file, e.Target)
		case e.TagsFrom != "" && e.TagsFrom != tagsFromScript:
			return nil, fmt.Errorf("%s: %s: tags_from is %q, and the one source of tag sets is %s", file, e.Target, e.TagsFrom, tagsFromScript)
		}
	}
	return list.Entries, nil
}

// scriptTagSets runs .github/scripts/go_build_tags.py for the module and platform, as the
// go_vet_darwin targets run it, and reads each `-tags=a,b` line it prints.
func scriptTagSets(root, module, goos, goarch string) ([][]string, error) {
	cmd := exec.Command("python3", filepath.Join(root, ".github", "scripts", "go_build_tags.py"), ".", goos, goarch)
	cmd.Dir = filepath.Join(root, filepath.FromSlash(module))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go_build_tags.py in %s for %s/%s: %v: %s", module, goos, goarch, err, strings.TrimSpace(stderr.String()))
	}
	var sets [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		flag, ok := strings.CutPrefix(line, "-tags=")
		if !ok {
			return nil, fmt.Errorf("go_build_tags.py in %s printed %q, which is no -tags= line", module, line)
		}
		set := []string{}
		if flag != "" {
			set = strings.Split(flag, ",")
		}
		sets = append(sets, set)
	}
	return sets, nil
}

// goListFiles is the files, as absolute paths, that the entry's go command compiles under one tag
// set: `go list -deps` of its packages for its platform (with -test when it compiles their test
// files): each listed package's Go files, and the test files of each package it names.
func goListFiles(root string, e hostGoEntry, goos, goarch string, tags []string) ([]string, error) {
	args := []string{"list", "-e", "-deps", "-tags=" + strings.Join(tags, ",")}
	if e.Tests {
		args = append(args, "-test")
	}
	if e.Race {
		args = append(args, "-race")
	}
	args = append(args, "-json=Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,DepOnly,Error")
	args = append(args, e.Packages...)
	cmd := exec.Command("go", args...)
	cmd.Dir = filepath.Join(root, filepath.FromSlash(e.Module))
	env := append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "GOFLAGS=")
	if e.Cgo != "" {
		env = append(env, "CGO_ENABLED="+e.Cgo)
	}
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s in %s (GOOS=%s GOARCH=%s): %v: %s", strings.Join(args, " "), e.Module, goos, goarch, err, lastLines(stderr.String(), 5))
	}
	var files []string
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			Dir                                          string
			GoFiles, CgoFiles, TestGoFiles, XTestGoFiles []string
			DepOnly                                      bool
			Error                                        *struct{ Err string }
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list in %s: %v", e.Module, err)
		}
		if pkg.Error != nil && !strings.Contains(pkg.Error.Err, "build constraints exclude all Go files") {
			return nil, fmt.Errorf("go list in %s (GOOS=%s GOARCH=%s, tags %q): %s", e.Module, goos, goarch, tags, pkg.Error.Err)
		}
		if pkg.Dir == "" {
			continue
		}
		names := append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...)
		if e.Tests && !pkg.DepOnly {
			names = append(append(names, pkg.TestGoFiles...), pkg.XTestGoFiles...)
		}
		for _, name := range names {
			if !filepath.IsAbs(name) {
				name = filepath.Join(pkg.Dir, name)
			}
			files = append(files, name)
		}
	}
	return files, nil
}
