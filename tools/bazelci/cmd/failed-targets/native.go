package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/legion/tools/bazelci/repositoryinputs"
)

// A native leg of ci.yaml (the envoy-go and race-docs legs of
// .github/workflows/ci-job-envoy-go*.yaml) runs `go test -json` itself, so its failed targets come
// from its events: each package that failed is a target, named by its import path. Its inputs are
// what go builds into its test binary from this repository (`go list -deps -test`: each listed
// package's source, test, embedded and other compiled files, and its directory's BUILD file, so a
// file removed there reaches it), every file under its own directory (its testdata and what else
// it reads as it runs), and what CI executes (repositoryinputs.ExecutedByCI, which follows ci.yaml
// into the native workflows). go.mod, go.sum and go.work reach every target as global names.
//
// nativeIncomplete is why such a file is never complete, so the merge bot never lands a group on
// it: a member a failed package names alone still leaves.
const nativeIncomplete = "a native leg runs its packages' tests at once against one Postgres and one NATS, so a change in one package can fail another package's test through state no input list shows, and a test's reads outside its package's directory are listed nowhere: the leg's failures cannot show that no member reaches them"

func (o *failedOptions) runNative(ctx context.Context, stdout, stderr io.Writer) error {
	if o.leg != "" || o.part != "" {
		return usageError{errors.New("--go-events reads a native leg's go test events, so --leg and --part, a Bazel leg's evidence, are refused beside it")}
	}
	if o.goModule == "" || o.out == "" {
		return usageError{errors.New("--go-events needs --go-module and --out")}
	}
	workspace, err := filepath.Abs(fromWorkingDirectory(o.workspace))
	if err != nil {
		return err
	}
	var events []string
	for _, p := range o.goEvents {
		events = append(events, fromWorkingDirectory(p))
	}
	module := filepath.Join(workspace, filepath.FromSlash(o.goModule))
	file := nativeFailedTargets(workspace, events, func(pkg string) ([]goPackage, error) {
		return goList(ctx, o.gocmd, o.goFlags, module, pkg, stderr)
	})
	data, file, err := limited(file, o.limit)
	if err != nil {
		return err
	}
	out := fromWorkingDirectory(o.out)
	if err := writeEvidence(out, data); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "failed-targets: %d failed target(s), complete=%t; wrote %s\n", len(file.Targets), file.Complete, out)
	return nil
}

// goPackage is a package as `go list -json` prints it: the fields that name the files go builds.
type goPackage struct {
	ImportPath, Dir string
	Standard        bool
	GoFiles, CgoFiles, CFiles, CXXFiles, MFiles, HFiles, FFiles, SFiles, SwigFiles, SwigCXXFiles,
	SysoFiles, TestGoFiles, XTestGoFiles, EmbedFiles, TestEmbedFiles, XTestEmbedFiles []string
	Error *struct{ Err string }
}

// files is each file of p that go builds or embeds, as a path of the workspace at root, or nil
// with false where p is outside it (the standard library, a module of the module cache).
func (p goPackage) files(root string) ([]string, bool) {
	if p.Standard || p.Dir == "" {
		return nil, false
	}
	dir, err := filepath.Rel(root, p.Dir)
	if err != nil || dir == ".." || strings.HasPrefix(dir, "../") {
		return nil, false
	}
	dir = filepath.ToSlash(dir)
	var files []string
	for _, list := range [][]string{p.GoFiles, p.CgoFiles, p.CFiles, p.CXXFiles, p.MFiles, p.HFiles, p.FFiles, p.SFiles,
		p.SwigFiles, p.SwigCXXFiles, p.SysoFiles, p.TestGoFiles, p.XTestGoFiles, p.EmbedFiles, p.TestEmbedFiles, p.XTestEmbedFiles} {
		for _, name := range list {
			// The test main go generates lives in the build cache, where no change reaches it.
			if !filepath.IsAbs(name) {
				files = append(files, path.Join(dir, name))
			}
		}
	}
	for _, name := range []string{"BUILD.bazel", "BUILD"} {
		if info, err := os.Stat(filepath.Join(p.Dir, name)); err == nil && info.Mode().IsRegular() {
			files = append(files, path.Join(dir, name))
		}
	}
	return files, true
}

// nativeFailedTargets is the failed-target file of a native leg whose test step failed: each
// failed package of the events at paths, with the inputs list answers for it, and never complete.
func nativeFailedTargets(root string, paths []string, list func(string) ([]goPackage, error)) cievidence.FailedTargetsFile {
	file := cievidence.FailedTargetsFile{Version: cievidence.FailedTargetsVersion, GlobalNames: repositoryinputs.GlobalNames, GlobalSuffixes: []string{}, GlobalDirs: []string{}}
	report := readGoEvents(paths)
	why := append([]string{nativeIncomplete}, report.problems...)
	for _, pkg := range report.unfinished {
		why = append(why, fmt.Sprintf("package %s started and never ended, so the step stopped before every package it ran had a result", pkg))
	}
	if len(report.failed) == 0 {
		why = append(why, "the step failed and its go test events name no failed package")
	}
	var err error
	file.Packages, err = workspacePackages(root, nil)
	if err != nil {
		why = append(why, fmt.Sprintf("the workspace's packages do not read: %v", err))
	}
	execution, executionErr := repositoryinputs.ExecutedByCI(root)
	if executionErr != nil {
		why = append(why, fmt.Sprintf("CI execution inputs do not read: %v", executionErr))
	}
	resolver := newResolver(root)
	extra, extraErr := resolver.inputs(append(slices.Clone(execution.Files), execution.Data...))
	if extraErr != nil {
		why = append(why, fmt.Sprintf("what CI executes does not resolve: %v", extraErr))
	}
	left := 0
	for _, pkg := range slices.Sorted(maps.Keys(report.failed)) {
		inputs, err := packageInputs(root, pkg, list)
		if err == nil && executionErr == nil && extraErr == nil {
			inputs, err = resolver.inputs(inputs)
		}
		if err != nil || executionErr != nil || extraErr != nil {
			if err != nil {
				why = append(why, fmt.Sprintf("%s: %v", pkg, err))
			}
			left++
			continue
		}
		inputs = append(inputs, extra...)
		slices.Sort(inputs)
		file.Targets = append(file.Targets, cievidence.FailedTarget{Label: pkg, Status: report.failed[pkg], Inputs: slices.Compact(inputs)})
	}
	if left > 0 {
		why = append(why, fmt.Sprintf("%d of the leg's %d failed packages are left out, as the files they read do not read whole", left, len(report.failed)))
	}
	file.Complete, file.Reason = false, strings.Join(why, "; ")
	return file
}

// packageInputs is what the failed package pkg reads, as workspace paths: the files go builds of
// each package of the repository that `go list -deps -test pkg` lists, and pkg's own directory,
// which the resolver reads as every file under it.
func packageInputs(root, pkg string, list func(string) ([]goPackage, error)) ([]string, error) {
	packages, err := list(pkg)
	if err != nil {
		return nil, err
	}
	var inputs []string
	own := ""
	for _, p := range packages {
		if p.Error != nil {
			return nil, fmt.Errorf("go list: %s: %s", p.ImportPath, p.Error.Err)
		}
		files, inside := p.files(root)
		inputs = append(inputs, files...)
		if inside && p.ImportPath == pkg {
			dir, _ := filepath.Rel(root, p.Dir)
			own = filepath.ToSlash(dir)
		}
	}
	if own == "" {
		return nil, fmt.Errorf("go list names no directory of the repository for %s", pkg)
	}
	return append(inputs, own), nil
}

// goList runs `go list -deps -test -json <flags> pkg` in the module's directory.
func goList(ctx context.Context, gocmd string, flags []string, module, pkg string, stderr io.Writer) ([]goPackage, error) {
	args := append([]string{"list", "-deps", "-test", "-json"}, flags...)
	cmd := exec.CommandContext(ctx, gocmd, append(args, pkg)...)
	cmd.Dir = module
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s list: %w", gocmd, err)
	}
	var packages []goPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p goPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("%s list: %w", gocmd, err)
		}
		packages = append(packages, p)
	}
	return packages, nil
}

// goReport is what a native leg's go test events say: each package that failed, FAILED where its
// last result failed and FLAKY where a fail of it was followed by a pass, each that started and
// never ended, sorted, and each line or file that does not read.
type goReport struct {
	failed               map[string]string
	unfinished, problems []string
}

// readGoEvents reads go test -json reports (test2json events, one a line). A package's own
// events, those with no Test, end it: pass, fail or skip (a package with no test file).
func readGoEvents(paths []string) goReport {
	report := goReport{failed: map[string]string{}}
	started, last, failedOnce := map[string]bool{}, map[string]string{}, map[string]bool{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			report.problems = append(report.problems, fmt.Sprintf("the go test events do not read: %v", err))
			continue
		}
		in := bufio.NewScanner(bytes.NewReader(data))
		in.Buffer(nil, len(data)+1)
		for n := 1; in.Scan(); n++ {
			line := bytes.TrimSpace(in.Bytes())
			if len(line) == 0 {
				continue
			}
			var e struct{ Action, Package, Test string }
			if err := json.Unmarshal(line, &e); err != nil {
				report.problems = append(report.problems, fmt.Sprintf("line %d of %s is no go test event: %v", n, p, err))
				continue
			}
			if e.Package == "" {
				continue
			}
			started[e.Package] = true
			failedOnce[e.Package] = failedOnce[e.Package] || e.Action == "fail"
			if e.Test == "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip") {
				last[e.Package] = e.Action
			}
		}
	}
	for pkg := range started {
		switch {
		case last[pkg] == "fail":
			report.failed[pkg] = "FAILED"
		case last[pkg] == "pass" && failedOnce[pkg]:
			report.failed[pkg] = "FLAKY"
		case last[pkg] == "":
			report.unfinished = append(report.unfinished, pkg)
		}
	}
	slices.Sort(report.unfinished)
	return report
}
