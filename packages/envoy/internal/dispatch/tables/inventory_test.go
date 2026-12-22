package tables

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const sharedPackagesFile = PackageDir + "/shared-packages.txt"

// dispatchRoot is the repository whose notes and source tree the tests read. go test -args
// -dispatch-root=<checkout> points them at another checkout.
var dispatchRoot = flag.String("dispatch-root", "../../../../..", "the repository whose architecture notes and source tree the tests read")

// repositoryRoot is -dispatch-root as the tests read it, a relative one from the checkout's own
// directory of this package (testcheckout): under Bazel the runfiles tree holds only the files the
// target declares, each a link, and the notes' reader refuses a link.
func repositoryRoot(t testing.TB) string {
	t.Helper()
	return testcheckout.In(t, *dispatchRoot)
}

// outsidePaths are the 20 paths outside internal/dispatch, under packages/envoy: each is held by a
// module or is listed in shared-packages.txt, and not both.
var outsidePaths = []string{
	"going", "dispatchblocks", "dispatchbody", "steprecord",
	"cmd/dispatch-seed", "cmd/dispatch-route-adopt", "cmd/spec-check", "cmd/architecture-check",
	"internal/runnerlog", "loadtest", "loadtest/browsertype", "loadtest/listenerclient",
	"loadtest/cluster", "loadtest/vm", "internal/weborigin", "internal/principal", "internal/pglisten",
	"internal/tests3", "internal/explaintest", "cievidence",
}

// sharedFiles are the Go files of internal/cistore and internal/contracts, under packages/envoy,
// that no module claims. A non-test file is a module's file claim where only that module's
// packages use its exported names, and a test file goes with the file it is named for; each other
// Go file of the two packages is a module's file claim.
var sharedFiles = []string{
	"internal/cistore/aggregate.go", "internal/cistore/cached.go", "internal/cistore/cistore.go",
	"internal/cistore/combine.go", "internal/cistore/loop.go", "internal/cistore/read_requests.go",
	"internal/cistore/render.go", "internal/cistore/verify_held.go",
	"internal/cistore/verify.go", "internal/cistore/write.go",
	"internal/cistore/aggregate_test.go", "internal/cistore/burst_test.go",
	"internal/cistore/callers_loss_recovery_test.go", "internal/cistore/ci_ok_end_test.go",
	"internal/cistore/cistore_test.go", "internal/cistore/claim_takeover_test.go",
	"internal/cistore/e2e_test.go",
	"internal/cistore/empty_suite_test.go", "internal/cistore/expiry_test.go",
	"internal/cistore/failed_checks_running_test.go", "internal/cistore/grant_test.go",
	"internal/cistore/heap_bound_test.go", "internal/cistore/held_head_test.go",
	"internal/cistore/held_record_test.go", "internal/cistore/held_refusals_test.go",
	"internal/cistore/held_route_test.go",
	"internal/cistore/jetstream_twins_test.go", "internal/cistore/legacy_test.go",
	"internal/cistore/loop_test.go", "internal/cistore/merge_window_test.go",
	"internal/cistore/read_requests_test.go",
	"internal/cistore/record_bound_test.go", "internal/cistore/record_fields_test.go", "internal/cistore/record_runs_test.go",
	"internal/cistore/record_wait_bound_test.go",
	"internal/cistore/render_test.go", "internal/cistore/repeat_test.go", "internal/cistore/rewatch_bench_test.go",
	"internal/cistore/settlement_fixture_test.go", "internal/cistore/settlement_size_test.go",
	"internal/cistore/stale_copy_test.go", "internal/cistore/status_event_test.go",
	"internal/cistore/statuses_test.go", "internal/cistore/suite_request_test.go",
	"internal/cistore/summary_bench_test.go", "internal/cistore/summary_helpers_test.go",
	"internal/cistore/summary_loop_test.go", "internal/cistore/summary_request_context_test.go",
	"internal/cistore/verdict_app_suite_test.go", "internal/cistore/verify_held_test.go",
	"internal/cistore/verify_retire_test.go", "internal/cistore/verify_stop_label_test.go",
	"internal/cistore/verify_suite_test.go", "internal/cistore/verify_test.go",
	"internal/cistore/whole_reads_test.go", "internal/cistore/write_close_test.go",
	"internal/cistore/write_loss_recovery_test.go", "internal/cistore/writer_test.go",
	"internal/contracts/ci_lane.go", "internal/contracts/ci_observations.go", "internal/contracts/ci_ok.go",
	"internal/contracts/dedupe.go", "internal/contracts/dispatch_frame.go",
	"internal/contracts/dispatch_frame_generated.go", "internal/contracts/generated.go",
	"internal/contracts/github_check_run.go", "internal/contracts/github_check_run_ci.go",
	"internal/contracts/github_check_suite_ci.go", "internal/contracts/github_ci.go",
	"internal/contracts/github_github_app_authorization.go",
	"internal/contracts/github_installation.go", "internal/contracts/github_installation_repositories.go",
	"internal/contracts/github_issue_comment.go",
	"internal/contracts/github_issues.go", "internal/contracts/github_merge_group.go",
	"internal/contracts/github_pull_request.go", "internal/contracts/github_pull_request_review.go",
	"internal/contracts/github_pull_request_review_comment.go", "internal/contracts/github_push.go",
	"internal/contracts/github_repository.go",
	"internal/contracts/github_workflow_run.go", "internal/contracts/jsonbody.go",
	"internal/contracts/listenerwire.go", "internal/contracts/mappers.go", "internal/contracts/message_envelope.go",
	"internal/contracts/normalize.go", "internal/contracts/payload_author_generated.go",
	"internal/contracts/plan_rating.go", "internal/contracts/step_answers.go",
	"internal/contracts/step_place.go", "internal/contracts/subject_project.go",
	"internal/contracts/webhook_github.go", "internal/contracts/webhook_slack.go",
	"internal/contracts/approval_frame_test.go",
	"internal/contracts/ci_lane_test.go", "internal/contracts/ci_observations_test.go",
	"internal/contracts/ci_unattributed_test.go", "internal/contracts/dedupe_test.go",
	"internal/contracts/dispatch_frame_test.go", "internal/contracts/envelope_size_test.go",
	"internal/contracts/export_test.go", "internal/contracts/generated_test.go",
	"internal/contracts/github_ci_test.go",
	"internal/contracts/golden_test.go", "internal/contracts/mappers_test.go",
	"internal/contracts/message_envelope_test.go", "internal/contracts/normalize_fixtures_test.go",
	"internal/contracts/normalize_pushed_at_test.go",
	"internal/contracts/normalize_test.go", "internal/contracts/parallel_rule_test.go",
	"internal/contracts/plan_rating_test.go", "internal/contracts/push_subject_test.go",
	"internal/contracts/step_answers_test.go", "internal/contracts/subject_project_test.go",
	"internal/contracts/typed_events_test.go", "internal/contracts/verdict_app_test.go",
}

// TestTheLintCoversEveryDispatchPackageOfTheRepository reads the checkout's module
// (repositoryRoot), so tables_repository_test runs it, the one target that holds the module's
// files; TestTheLintCoversEveryDispatchPackage holds the same rules over fixture trees.
func TestTheLintCoversEveryDispatchPackageOfTheRepository(t *testing.T) {
	root := repositoryRoot(t)
	committed, err := ReadLintPackages(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := LintPackages(root)
	if err != nil {
		t.Fatal(err)
	}
	// go list takes most of this test's time, so it runs beside the reads below, which change
	// nothing in the checkout; its assertions wait for the test's end.
	eachPatternLoads := startEachPatternLoads(t, filepath.Join(root, EnvoyTree), generated)
	lint := readLintLists(t, root)
	for _, list := range []struct {
		name     string
		patterns []string
	}{{LintPackagesDir, committed}, {"LintPackages", generated}} {
		if problems := lint.problems(list.patterns); len(problems) > 0 {
			t.Errorf("%s; from packages/envoy run go run ./cmd/dispatch-modules write:\n%s", list.name, strings.Join(problems, "\n"))
		}
	}
	for _, pattern := range lintRoots {
		if !slices.Contains(generated, pattern) {
			t.Errorf("LintPackages() = %v, want %s among them", generated, pattern)
		}
	}

	for _, dropped := range []struct{ pattern, dir string }{
		{"./internal/cistore/...", EnvoyTree + "/internal/cistore"},
		{"./internal/contracts/...", EnvoyTree + "/internal/contracts"},
	} {
		if problems := lint.problems(without(committed, dropped.pattern)); !slices.ContainsFunc(problems, startsWith(dropped.dir+":")) {
			t.Errorf("%s without %s gives %v, want %s named", LintPackagesDir, dropped.pattern, problems, dropped.dir)
		}
	}
	differences, err := SameCoverage(root, without(committed, "./going/..."), generated)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(differences, startsWith(EnvoyTree+"/going:")) {
		t.Errorf("SameCoverage(%s without ./going/..., LintPackages()) = %v, want %s/going named", LintPackagesDir, differences, EnvoyTree)
	}
	swapped := slices.Clone(committed)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if differences, err := SameCoverage(root, committed, swapped); err != nil || len(differences) > 0 {
		t.Errorf("SameCoverage(%s, the same with two patterns swapped) = %v, %v, want none", LintPackagesDir, differences, err)
	}
	eachPatternLoads()
}

func TestTheLintCoversEveryDispatchPackage(t *testing.T) {
	t.Run("mixed note", func(t *testing.T) {
		root := t.TempDir()
		if err := os.CopyFS(root, os.DirFS(testcheckout.In(t, "testdata/lint-packages"))); err != nil {
			t.Fatal(err)
		}
		patterns, err := ClaimPatterns(root)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"./internal/dispatch/api/...", "./internal/dispatch/api/apicode/..."}; !slices.Equal(patterns, want) {
			t.Fatalf("ClaimPatterns() for the mixed note = %v, want %v", patterns, want)
		}
		patterns, err = LintPackages(root)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"./cmd/dispatch/...", "./internal/dispatch/...", "./internal/dispatch/api/...", "./internal/dispatch/api/apicode/..."}; !slices.Equal(patterns, want) {
			t.Fatalf("LintPackages() for the mixed note = %v, want %v", patterns, want)
		}
		t.Setenv("GOWORK", "off") // This temporary module is not a member of the repository workspace.
		requireEachPatternLoads(t, filepath.Join(root, EnvoyTree), patterns)
	})

	t.Run("a claim-to-pattern step that drops a claimed package", func(t *testing.T) {
		root := writeTree(t, lintFixture(map[string]string{
			ArchitectureDir + "/dispatch-going.md": noteText("dispatch-server", nil, EnvoyTree+"/going"),
			EnvoyTree + "/going/going.go":          "package going\n",
		}))
		patterns, err := LintPackages(root)
		if err != nil {
			t.Fatal(err)
		}
		lint := readLintLists(t, root)
		if problems := lint.problems(patterns); len(problems) > 0 {
			t.Errorf("LintPackages() = %v gives %v, want nothing", patterns, problems)
		}
		if problems := lint.problems(without(patterns, "./going/...")); !slices.ContainsFunc(problems, startsWith(EnvoyTree+"/going:")) {
			t.Errorf("the list without ./going/... gives %v, want %s/going named", problems, EnvoyTree)
		}
	})

	t.Run("a shared subpackage that no module claims", func(t *testing.T) {
		root := writeTree(t, lintFixture(map[string]string{
			ArchitectureDir + "/dispatch-deploys.md":   noteText("dispatch-server", nil, EnvoyTree+"/internal/cistore/reader.go"),
			EnvoyTree + "/internal/cistore/reader.go":  "package cistore\n",
			EnvoyTree + "/internal/cistore/cistore.go": "package cistore\n",
			EnvoyTree + "/internal/cistore/zzsub/z.go": "package zzsub\n",
		}))
		patterns, err := LintPackages(root)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(patterns, "./internal/cistore/...") {
			t.Errorf("LintPackages() = %v, want ./internal/cistore/... among them", patterns)
		}
		if problems := readLintLists(t, root).problems(patterns); len(problems) > 0 {
			t.Errorf("LintPackages() = %v gives %v, want nothing", patterns, problems)
		}
	})

	t.Run("a pattern of no claim and no fixed root", func(t *testing.T) {
		root := writeTree(t, lintFixture(map[string]string{EnvoyTree + "/internal/pglisten/pglisten.go": "package pglisten\n"}))
		patterns, err := LintPackages(root)
		if err != nil {
			t.Fatal(err)
		}
		if problems := readLintLists(t, root).problems(append(patterns, "./internal/pglisten/...")); !slices.ContainsFunc(problems, startsWith("./internal/pglisten/...:")) {
			t.Errorf("the list with ./internal/pglisten/... gives %v, want that pattern named", problems)
		}
	})

	claimed := func(dir string, files map[string]string) map[string]string {
		files[ArchitectureDir+"/dispatch-zzmodule.md"] = noteText("dispatch-server", nil, EnvoyTree+"/"+dir)
		return lintFixture(files)
	}
	for _, tc := range []struct {
		name  string
		dir   string
		files map[string]string
	}{
		{"a claim whose only package holds test files alone", "zztests", map[string]string{EnvoyTree + "/zztests/only_test.go": "package zztests\n"}},
		{"a claim whose only file carries go:build ignore", "zzignored", map[string]string{EnvoyTree + "/zzignored/ignored.go": "//go:build ignore\n\npackage zzignored\n"}},
		{"a claimed directory whose only source is in _child", "zzchild", map[string]string{EnvoyTree + "/zzchild/_child/p.go": "package child\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pattern := "./" + tc.dir + "/..."
			root := writeTree(t, claimed(tc.dir, tc.files))
			if patterns := claimPatterns(t, root); slices.Contains(patterns, pattern) {
				t.Errorf("ClaimPatterns() = %v, want no %s", patterns, pattern)
			}
		})
	}

	t.Run("the first non-test file of a claim with test files alone", func(t *testing.T) {
		root := writeTree(t, claimed("zztests", map[string]string{
			EnvoyTree + "/zztests/only_test.go": "package zztests\n",
			EnvoyTree + "/zztests/first.go":     "package zztests\n",
		}))
		if patterns := claimPatterns(t, root); !slices.Contains(patterns, "./zztests/...") {
			t.Errorf("ClaimPatterns() = %v, want ./zztests/...", patterns)
		}
	})

	t.Run("OrderProblems refuses the _child directory", func(t *testing.T) {
		files := claimed("zzchild", map[string]string{EnvoyTree + "/zzchild/_child/p.go": "package child\n"})
		problems := loadFixture(t, files).OrderProblems()
		if !hasProblem(problems, EnvoyTree+"/zzchild/_child", "starts with _") {
			t.Errorf("OrderProblems() = %v, want %s/zzchild/_child named", problems, EnvoyTree)
		}
	})

	for _, tc := range []struct {
		name  string
		dir   string
		files map[string]string
		want  []string
	}{
		{"a vendored descendant", "zzv", map[string]string{
			EnvoyTree + "/zzv/ok/ok.go":              "package ok\n",
			EnvoyTree + "/zzv/vendor/zzlib/zzlib.go": "package zzlib\n",
		}, []string{EnvoyTree + "/zzv/ok"}},
		{"a claimed directory whose only source is in a nested module", "zznest", map[string]string{
			EnvoyTree + "/zznest/sub/go.mod": "module example.com/nested\n\ngo 1.26\n",
			EnvoyTree + "/zznest/sub/sub.go": "package sub\n",
		}, nil},
		{"an ignore line over a claimed directory's only package", "zzignore", map[string]string{
			EnvoyTree + "/go.mod":        "module example.com/fixture\n\ngo 1.26\n\nignore ./zzignore\n",
			EnvoyTree + "/zzignore/p.go": "package zzignore\n",
		}, nil},
	} {
		t.Run(tc.name+" is covered as go list loads it", func(t *testing.T) {
			pattern := "./" + tc.dir + "/..."
			root := writeTree(t, claimed(tc.dir, tc.files))
			t.Setenv("GOWORK", "off") // This temporary module is not a member of the repository workspace.
			listed := goListDirs(t, root, pattern)
			if !slices.Equal(listed, tc.want) {
				t.Fatalf("go list %s = %v, want %v", pattern, listed, tc.want)
			}
			if got := coveredDirs(t, root, pattern); !slices.Equal(got, listed) {
				t.Errorf("the coverage rule's packages under %s = %v, want go list's %v", pattern, got, listed)
			}
			if patterns := claimPatterns(t, root); slices.Contains(patterns, pattern) != (len(tc.want) > 0) {
				t.Errorf("ClaimPatterns() = %v, want %s only where go list loads a package", patterns, pattern)
			}
		})
	}

	t.Run("a test file of an unrelated package name", func(t *testing.T) {
		files := claimed("zzpkg", map[string]string{EnvoyTree + "/zzpkg/pkg.go": "package zzpkg\n"})
		before := claimPatterns(t, writeTree(t, files))
		files[EnvoyTree+"/zzpkg/other_test.go"] = "package unrelated\n"
		if after := claimPatterns(t, writeTree(t, files)); !slices.Equal(after, before) || !slices.Contains(before, "./zzpkg/...") {
			t.Errorf("ClaimPatterns() = %v with the test file, %v without, want the same, with ./zzpkg/...", after, before)
		}
	})

	t.Run("a glob claim of test files beside a shared package", func(t *testing.T) {
		files := lintFixture(map[string]string{
			ArchitectureDir + "/dispatch-zzmodule.md":      noteText("dispatch-server", nil, EnvoyTree+"/internal/weborigin/dispatch_*_test.go"),
			EnvoyTree + "/internal/weborigin/weborigin.go": "package weborigin\n",
		})
		root := writeTree(t, files)
		before, beforeLint := claimPatterns(t, root), lintPackages(t, root)
		files[EnvoyTree+"/internal/weborigin/dispatch_x_test.go"] = "package weborigin\n"
		root = writeTree(t, files)
		if after, afterLint := claimPatterns(t, root), lintPackages(t, root); !slices.Equal(after, before) || !slices.Equal(afterLint, beforeLint) || slices.Contains(before, "./internal/weborigin/...") {
			t.Errorf("ClaimPatterns() and LintPackages() = %v and %v with the first matching test file, %v and %v without, want the same, with no ./internal/weborigin/...",
				after, afterLint, before, beforeLint)
		}
	})
}

// lintLists is what problems judges each lint list of one tree by, read from the tree once so that
// a test with several lists reads it once: the directories of the packages that the lint must load,
// the literal pattern of each, and the patterns that a list may hold, each claim's pattern and the
// lint's fixed roots.
type lintLists struct {
	targets, literal, allowed []string
}

// readLintLists reads the module notes and the tree in the repository at root, as SameCoverage
// does, for problems.
func readLintLists(t *testing.T, root string) lintLists {
	t.Helper()
	set, tree, err := readLintTree(root)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := set.lintTargets(tree)
	if err != nil {
		t.Fatal(err)
	}
	literal := make([]string, 0, len(targets))
	for _, dir := range targets {
		rel, _ := EnvoyRel(dir)
		literal = append(literal, "./"+rel)
	}
	return lintLists{targets: targets, literal: literal, allowed: append(set.claimCandidates(), lintRoots...)}
}

// problems names each package that the lint must load and the list does not cover, by
// SameCoverage's rule against the packages themselves, and each pattern of the list that is
// neither a claim's pattern nor one of the lint's fixed roots. A pattern that covers no package is
// no problem: check warns of it.
func (l lintLists) problems(list []string) []string {
	problems := sameCoverage(l.targets, list, l.literal)
	for _, pattern := range list {
		if !slices.Contains(l.allowed, pattern) {
			problems = append(problems, pattern+": the pattern is no claim's and no fixed root's")
		}
	}
	return problems
}

// lintFixture is a fixture repository with dispatch-server.md, packages/envoy/go.mod and a package
// under each of the lint's fixed roots, with files added.
func lintFixture(files map[string]string) map[string]string {
	fixture := map[string]string{
		ArchitectureDir + "/dispatch-server.md":    "---\ntitle: Dispatch server\n---\nDispatch.\n",
		EnvoyTree + "/go.mod":                      "module example.com/fixture\n\ngo 1.26\n",
		EnvoyTree + "/cmd/dispatch/main.go":        "package main\n",
		EnvoyTree + "/internal/dispatch/core/c.go": "package core\n",
	}
	for name, data := range files {
		fixture[name] = data
	}
	return fixture
}

func claimPatterns(t *testing.T, root string) []string {
	t.Helper()
	patterns, err := ClaimPatterns(root)
	if err != nil {
		t.Fatal(err)
	}
	return patterns
}

func lintPackages(t *testing.T, root string) []string {
	t.Helper()
	patterns, err := LintPackages(root)
	if err != nil {
		t.Fatal(err)
	}
	return patterns
}

// coveredDirs gives the directories of the packages under pattern that the coverage rule credits:
// the packages that go's ... wildcard loads, by the walk and the claimed files.
func coveredDirs(t *testing.T, root, pattern string) []string {
	t.Helper()
	set, tree, err := readLintTree(root)
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := set.loadable(tree)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, pkg := range pkgs {
		if rel, _ := EnvoyRel(pkg.Dir); covered(matchers([]string{pattern}), rel) {
			dirs = append(dirs, pkg.Dir)
		}
	}
	return dirs
}

// goListDirs gives the directories, from the repository's root, of the packages that go list
// loads for pattern in a fixture whose module is example.com/fixture.
func goListDirs(t *testing.T, root, pattern string) []string {
	t.Helper()
	pkgs, err := goList(t.Context(), filepath.Join(root, EnvoyTree), "ImportPath", []string{pattern})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, pkg := range pkgs {
		rel, ok := strings.CutPrefix(pkg.ImportPath, "example.com/fixture/")
		if !ok {
			t.Fatalf("go list %s gave %s, outside the fixture's module", pattern, pkg.ImportPath)
		}
		dirs = append(dirs, EnvoyTree+"/"+rel)
	}
	return dirs
}

// requireEachPatternLoads holds that go list finds at least one package for each pattern.
func requireEachPatternLoads(t *testing.T, dir string, patterns []string) {
	t.Helper()
	startEachPatternLoads(t, dir, patterns)()
}

// startEachPatternLoads starts go list over patterns in dir and returns a function that waits for
// it and holds that go list finds at least one package for each pattern. The test's goroutine calls
// that function, since only it may stop the test; the goroutine that runs go list only sends what
// go list gave, or the error that stopped it.
//
// That goroutine gives go list each local pattern, "." or one that starts with "./", as the same
// pattern under the path of dir's module, and gives each Match back as the pattern was written.
// dir's module is the one that go list -m prints with dir as its directory, since in a workspace
// go list -m prints each module of the workspace. On each pass of its loader, go turns each
// directory that a local pattern matches into an import path by reading the directory with
// go/build's ImportDir, once for each local pattern that matches it, so the lint's overlapping
// patterns read the same directories again and again; it matches an import path pattern against
// the module's directories, and takes a literal one as written, with no such reading (Go 1.27.3's
// cmd/go/internal/modload LoadPackages, whose updateMatches calls resolveLocalPackage for each
// directory of a local pattern). A local wildcard whose directory does not exist still fails, as go
// fails it when it walks that directory, where an import path pattern that matches no directory
// only draws a warning (cmd/go/internal/search (*Match).MatchDirs).
func startEachPatternLoads(t *testing.T, dir string, patterns []string) func() {
	t.Helper()
	type listed struct {
		matches []string
		err     error
	}
	done := make(chan listed, 1)
	ctx := t.Context()
	list := func() ([]string, error) {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		out, err := goOutput(ctx, dir, "go list -m", "list", "-m", "-f", "{{.Dir}}\t{{.Path}}")
		if err != nil {
			return nil, err
		}
		module := ""
		for line := range strings.Lines(string(out)) {
			if modDir, modPath, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); ok && modDir == abs {
				module = modPath
				break
			}
		}
		if module == "" {
			return nil, fmt.Errorf("go list -m in %s printed %q, want a module whose directory is %s", dir, out, abs)
		}
		args, local := []string{"-find"}, map[string]string{}
		for _, pattern := range patterns {
			arg, ok := strings.CutPrefix(pattern, "./")
			switch {
			case pattern == ".":
				arg = module
			case ok:
				if wild := strings.Index(pattern, "..."); wild >= 0 {
					walked := pattern[:strings.LastIndex(pattern[:wild], "/")+1]
					if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(walked))); err != nil {
						return nil, fmt.Errorf("go list: pattern %s: %w", pattern, err)
					}
				}
				arg = module + "/" + arg
			default:
				args = append(args, pattern)
				continue
			}
			args = append(args, arg)
			local[arg] = pattern
		}
		pkgs, err := goList(ctx, dir, "Match", args)
		if err != nil {
			return nil, err
		}
		var matches []string
		for _, pkg := range pkgs {
			for _, match := range pkg.Match {
				if pattern, ok := local[match]; ok {
					match = pattern
				}
				matches = append(matches, match)
			}
		}
		return matches, nil
	}
	go func() {
		matches, err := list()
		done <- listed{matches, err}
	}()
	return func() {
		t.Helper()
		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		for _, pattern := range patterns {
			if !slices.Contains(got.matches, pattern) {
				t.Errorf("go list finds no package for %s", pattern)
			}
		}
	}
}

func without(list []string, pattern string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(p string) bool { return p == pattern })
}

func startsWith(prefix string) func(string) bool {
	return func(s string) bool { return strings.HasPrefix(s, prefix) }
}

// listedPackage holds the fields of a package that goList's callers name: go list prints only the
// fields that -json names, so a field that the call does not name stays empty.
type listedPackage struct {
	ImportPath string
	Match      []string
}

// goList runs go list -json=<field>,EmbedFiles with args in dir and gives each package that go list
// prints, with field, ImportPath or Match, filled in, and empty where the package has none. It
// names the fields because, with -f or with a -json that names no field, go list fills every field
// of each package, the build info of each main package among them, for which it runs git status
// --porcelain and git log -1 on the checkout; where -json names neither Stale nor StaleReason it
// reads no build info (Go 1.27.3's cmd/go/internal/list runList, SuppressBuildInfo in its load
// options; cmd/go/internal/load (*Package).setBuildInfo; cmd/go/internal/vcs gitStatus). It names
// EmbedFiles, which no caller reads, because go list resolves a package's //go:embed patterns only
// where -json names EmbedFiles or names no field: there a pattern that matches no file is the
// package's error, and it fails the listing as it does under -f (cmd/go/internal/list runList,
// SuppressEmbedFiles, and cmd/go/internal/load (*Package).load, which calls resolveEmbed).
func goList(ctx context.Context, dir, field string, args []string) ([]listedPackage, error) {
	out, err := goOutput(ctx, dir, "go list", append([]string{"list", "-json=" + field + ",EmbedFiles"}, args...)...)
	if err != nil {
		return nil, err
	}
	var pkgs []listedPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg listedPackage
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			return pkgs, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list printed what does not parse: %w", err)
		}
		pkgs = append(pkgs, pkg)
	}
}

// goOutput runs go with args in dir and gives its standard output. Its error starts with name,
// and holds the standard error of a go command that exits with an error.
func goOutput(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil, fmt.Errorf("%s: %w: %s", name, err, exitErr.Stderr)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// TestEveryDispatchPackageOfTheRepositoryBelongsToOneModule reads the checkout's module
// (repositoryRoot), so tables_repository_test runs it, the one target that holds the module's
// files; TestEveryDispatchPackageBelongsToOneModule holds the same rules over fixture trees.
func TestEveryDispatchPackageOfTheRepositoryBelongsToOneModule(t *testing.T) {
	set, problems := inventoryProblems(t, os.DirFS(repositoryRoot(t)), inventoryLists{outside: outsidePaths, shared: sharedFiles})
	problems = append(problems, set.OrderProblems()...)
	if len(problems) > 0 {
		var lines []string
		for _, p := range problems {
			lines = append(lines, p.Message)
		}
		t.Errorf("%d problems:\n%s", len(problems), strings.Join(lines, "\n"))
	}
}

func TestEveryDispatchPackageBelongsToOneModule(t *testing.T) {
	t.Run("the GOOS/GOARCH pairs are go tool dist list's", func(t *testing.T) {
		out, err := exec.CommandContext(t.Context(), "go", "tool", "dist", "list").Output()
		if err != nil {
			t.Fatal(err)
		}
		if pairs := strings.Fields(string(out)); !maps.Equal(setOf(pairs...), distPairs) {
			t.Errorf("go tool dist list = %v, want distPairs %v", pairs, distPairs)
		}
	})

	const D = dispatchDir
	type named struct{ path, phrase string }
	for _, tc := range []struct {
		name      string
		files     map[string]string
		outside   []string
		inventory []named  // each is named by the inventory
		order     []named  // each is named by OrderProblems
		notOrder  []string // OrderProblems names none of these paths
		walked    []string // Packages walks each
		notWalked []string // Packages walks none
		exact     bool     // the inventory and OrderProblems name nothing else
	}{
		{name: "the fixture alone", exact: true, walked: []string{D + "/asks", EnvoyTree + "/zzclaimed"}},
		{name: "a package with no claim", files: map[string]string{D + "/zzorphan/orphan.go": "package zzorphan\n"},
			inventory: []named{{D + "/zzorphan", "no Dispatch module claim"}}, exact: true},
		{name: "a package whose one file a build constraint excludes", files: map[string]string{D + "/zzbuilt/built.go": "//go:build ignore\n\npackage zzbuilt\n"},
			inventory: []named{{D + "/zzbuilt", "no Dispatch module claim"}}, exact: true},
		{name: "a package in _newpkg", files: map[string]string{D + "/_newpkg/new.go": "package newpkg\n"},
			inventory: []named{{D + "/_newpkg", "starts with _"}}},
		{name: "a directory zz.v2 that holds only a test file", files: map[string]string{D + "/asks/zz.v2/only_test.go": "package zz\n"},
			inventory: []named{{D + "/asks/zz.v2", "regexp.QuoteMeta"}}, notOrder: []string{D + "/asks/zz.v2"}},
		{name: "an explicit claim of zz.v2 that holds only a test file",
			files: map[string]string{
				ArchitectureDir + "/dispatch-asks.md": noteText("dispatch-server", nil, D+"/asks", D+"/asks/zz.v2"),
				D + "/asks/zz.v2/only_test.go":        "package zz\n",
			},
			inventory: []named{{D + "/asks/zz.v2", "regexp.QuoteMeta"}}, notOrder: []string{D + "/asks/zz.v2"}},
		{name: "an explicit claim of zz.v2 with its first non-test file",
			files: map[string]string{
				ArchitectureDir + "/dispatch-asks.md": noteText("dispatch-server", nil, D+"/asks", D+"/asks/zz.v2"),
				D + "/asks/zz.v2/only_test.go":        "package zz\n",
				D + "/asks/zz.v2/first.go":            "package zz\n",
			},
			inventory: []named{{D + "/asks/zz.v2", "regexp.QuoteMeta"}}, order: []named{{D + "/asks/zz.v2", "regexp.QuoteMeta"}}},
		{name: "a package under an ignore line",
			files: map[string]string{
				EnvoyTree + "/go.mod":  "module example.com/fixture\n\ngo 1.26\n\nignore ./internal/dispatch/scratchpkg\n",
				D + "/scratchpkg/s.go": "package scratchpkg\n",
			},
			inventory: []named{{D + "/scratchpkg", "under the ignore line"}}},
		{name: "a package below vendor and a file whose name holds *",
			files:     map[string]string{D + "/asks/vendor/zzlib/zzlib.go": "package zzlib\n", D + "/asks/zz*.go": "package asks\n"},
			inventory: []named{{D + "/asks/vendor/zzlib", "the element vendor"}, {D + "/asks/zz*.go", "holds * or ?"}}},
		{name: "non-test files that go/build cannot read",
			files: map[string]string{
				D + "/asks/_part.go":              "package asks\n",
				D + "/asks/.part.go":              "package asks\n",
				D + "/asks/zzcgo.go":              "package asks\n\nimport \"C\"\n",
				D + "/asks/part_windows_s390x.go": "package asks\n",
			},
			inventory: []named{{D + "/asks/_part.go", `starts with "_"`}, {D + "/asks/.part.go", `starts with "."`}, {D + "/asks/zzcgo.go", `imports "C"`}, {D + "/asks/part_windows_s390x.go", "windows/s390x"}},
			order:     []named{{D + "/asks/_part.go", `starts with "_"`}, {D + "/asks/.part.go", `starts with "."`}, {D + "/asks/zzcgo.go", `imports "C"`}, {D + "/asks/part_windows_s390x.go", "windows/s390x"}}},
		{name: "test files that go/build cannot read",
			files: map[string]string{
				D + "/asks/_part_test.go":              "package asks\n",
				D + "/asks/.part_test.go":              "package asks\n",
				D + "/asks/zzcgo_test.go":              "package asks\n\nimport \"C\"\n",
				D + "/asks/part_windows_s390x_test.go": "package asks\n",
			},
			inventory: []named{{D + "/asks/_part_test.go", `starts with "_"`}, {D + "/asks/.part_test.go", `starts with "."`}, {D + "/asks/zzcgo_test.go", `imports "C"`}, {D + "/asks/part_windows_s390x_test.go", "windows/s390x"}},
			notOrder:  []string{D + "/asks/_part_test.go", D + "/asks/.part_test.go", D + "/asks/zzcgo_test.go", D + "/asks/part_windows_s390x_test.go"}},
		{name: "a package under a claimed directory outside the fixed roots", files: map[string]string{EnvoyTree + "/zzclaimed/sub/sub.go": "package sub\n"},
			walked: []string{EnvoyTree + "/zzclaimed/sub"}, exact: true},
		{name: "a directory under a fixed root with a go.mod of its own",
			files:     map[string]string{D + "/zznested/go.mod": "module example.com/nested\n\ngo 1.26\n", D + "/zznested/nested.go": "package nested\n"},
			notWalked: []string{D + "/zznested"}, exact: true},
		{name: "an unclaimed wire family", files: map[string]string{WireRoot + "/types/types.go": "package types\n"},
			inventory: []named{{WireRoot + "/types", "the wire family"}}, exact: true},
		{name: "an outside path in neither place and one in both",
			files: map[string]string{
				sharedPackagesFile:                     sharedPackagesText(EnvoyTree+"/internal/pglisten", EnvoyTree+"/going"),
				ArchitectureDir + "/dispatch-going.md": noteText("dispatch-server", nil, EnvoyTree+"/going"),
				EnvoyTree + "/going/going.go":          "package going\n",
			},
			outside:   []string{"internal/runnerlog", "going"},
			inventory: []named{{EnvoyTree + "/internal/runnerlog", "neither held by a module nor listed"}, {EnvoyTree + "/going", "listed as shared"}}, exact: true},
		{name: "a path in shared-packages.txt that does not exist",
			files: map[string]string{
				sharedPackagesFile: sharedPackagesText(EnvoyTree+"/internal/pglisten", EnvoyTree+"/internal/missing"),
			},
			inventory: []named{{EnvoyTree + "/internal/missing", "does not exist"}}, exact: true},
		{name: "a line in shared-packages.txt with no reason",
			files: map[string]string{
				sharedPackagesFile: sharedPackagesText(EnvoyTree+"/internal/pglisten") +
					EnvoyTree + "/internal/cistore\n" +
					EnvoyTree + "/internal/contracts\t\n" +
					EnvoyTree + "/internal/contracts\t   \n",
			},
			inventory: []named{
				{sharedPackagesFile, fmt.Sprintf(":2: %q has no tab and reason", EnvoyTree+"/internal/cistore")},
				{EnvoyTree + "/internal/contracts", fmt.Sprintf(":3: %s has no reason", EnvoyTree+"/internal/contracts")},
				{EnvoyTree + "/internal/contracts", fmt.Sprintf(":4: %s has no reason", EnvoyTree+"/internal/contracts")},
			}, exact: true},
		{name: "new files of internal/cistore and internal/contracts in neither place",
			files: map[string]string{
				EnvoyTree + "/internal/cistore/zz_new.go":        "package cistore\n",
				EnvoyTree + "/internal/cistore/zz_new_test.go":   "package cistore\n",
				EnvoyTree + "/internal/contracts/zz_new_test.go": "package contracts\n",
			},
			inventory: []named{
				{EnvoyTree + "/internal/cistore/zz_new.go", "no module's file claim"},
				{EnvoyTree + "/internal/cistore/zz_new_test.go", "no module's file claim"},
				{EnvoyTree + "/internal/contracts/zz_new_test.go", "no module's file claim"},
			}, exact: true},
		{name: "a claimed file of internal/cistore in the list of shared files",
			files:     map[string]string{ArchitectureDir + "/dispatch-deploys.md": noteText("dispatch-server", nil, EnvoyTree+"/internal/cistore/reader.go", EnvoyTree+"/internal/cistore/cistore.go")},
			inventory: []named{{EnvoyTree + "/internal/cistore/cistore.go", "in the test's list of shared files"}}, exact: true},
		{name: "two conflicting paths and a package with no claim",
			files: map[string]string{
				ArchitectureDir + "/dispatch-zzone.md": noteText("dispatch-server", nil, D+"/zzc1", D+"/zzc2"),
				ArchitectureDir + "/dispatch-zztwo.md": noteText("dispatch-server", nil, D+"/zzc1", D+"/zzc2"),
				D + "/zzc1/a.go":                       "package zzc1\n",
				D + "/zzc2/b.go":                       "package zzc2\n",
				D + "/zzorphan/orphan.go":              "package zzorphan\n",
			},
			inventory: []named{
				{"", fmt.Sprintf("%q is claimed by both dispatch-zzone.md and dispatch-zztwo.md", D+"/zzc1")},
				{"", fmt.Sprintf("%q is claimed by both dispatch-zzone.md and dispatch-zztwo.md", D+"/zzc2")},
				{D + "/zzorphan", "no Dispatch module claim"},
			}, exact: true},
		{name: "a package zz.v2", files: map[string]string{D + "/zz.v2/p.go": "package zz\n"},
			inventory: []named{{D + "/zz.v2", "regexp.QuoteMeta"}}, order: []named{{D + "/zz.v2", "regexp.QuoteMeta"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := inventoryFixture()
			for name, data := range tc.files {
				files[name] = data
			}
			lists := inventoryLists{outside: append([]string{"internal/pglisten"}, tc.outside...), shared: []string{"internal/cistore/cistore.go", "internal/contracts/contracts.go"}}
			set, problems := inventoryProblems(t, os.DirFS(writeTree(t, files)), lists)
			order := set.OrderProblems()
			for _, want := range tc.inventory {
				if !hasProblem(problems, want.path, want.phrase) {
					t.Errorf("the inventory names %v, want %s named with %q", problems, want.path, want.phrase)
				}
			}
			for _, want := range tc.order {
				if !hasProblem(order, want.path, want.phrase) {
					t.Errorf("OrderProblems() = %v, want %s named with %q", order, want.path, want.phrase)
				}
			}
			for _, name := range tc.notOrder {
				if hasProblem(order, name, "") {
					t.Errorf("OrderProblems() = %v, want no line for %s", order, name)
				}
			}
			if tc.exact && (len(problems) != len(tc.inventory) || len(order) != len(tc.order)) {
				t.Errorf("the inventory names %v and OrderProblems %v, want only the rows' own", problems, order)
			}
			pkgs, err := set.Packages()
			if err != nil {
				t.Fatal(err)
			}
			walked := func(dir string) bool { return slices.ContainsFunc(pkgs, func(p Package) bool { return p.Dir == dir }) }
			for _, dir := range tc.walked {
				if !walked(dir) || set.PackageModule(dir) == "" {
					t.Errorf("Packages() = %v, want %s walked and held", pkgs, dir)
				}
			}
			for _, dir := range tc.notWalked {
				if walked(dir) {
					t.Errorf("Packages() = %v, want %s not walked", pkgs, dir)
				}
			}
		})
	}
}

// inventoryFixture is a fixture repository whose inventory names nothing: a module that holds a
// package of internal/dispatch, one that holds a claimed directory outside the fixed roots, one
// that holds the wire root, one that claims a file of internal/cistore, and shared packages.
func inventoryFixture() map[string]string {
	return map[string]string{
		ArchitectureDir + "/dispatch-server.md":        "---\ntitle: Dispatch server\n---\n",
		ArchitectureDir + "/dispatch-lib.md":           noteText("dispatch-server", nil, WireRoot),
		ArchitectureDir + "/dispatch-asks.md":          noteText("dispatch-server", nil, dispatchDir+"/asks"),
		ArchitectureDir + "/dispatch-platform.md":      noteText("dispatch-server", nil, EnvoyTree+"/zzclaimed"),
		ArchitectureDir + "/dispatch-deploys.md":       noteText("dispatch-server", nil, EnvoyTree+"/internal/cistore/reader.go"),
		sharedPackagesFile:                             sharedPackagesText(EnvoyTree + "/internal/pglisten"),
		EnvoyTree + "/go.mod":                          "module example.com/fixture\n\ngo 1.26\n",
		dispatchDir + "/asks/asks.go":                  "package asks\n",
		EnvoyTree + "/zzclaimed/zzclaimed.go":          "package zzclaimed\n",
		EnvoyTree + "/internal/pglisten/p.go":          "package pglisten\n",
		EnvoyTree + "/internal/cistore/reader.go":      "package cistore\n",
		EnvoyTree + "/internal/cistore/cistore.go":     "package cistore\n",
		EnvoyTree + "/internal/contracts/contracts.go": "package contracts\n",
	}
}

// sharedPackagesText is a shared-packages.txt holding one path and reason per line.
func sharedPackagesText(shared ...string) string {
	var b strings.Builder
	for _, name := range shared {
		b.WriteString(name)
		b.WriteString("\ta reason.\n")
	}
	return b.String()
}

type inventoryLists struct {
	outside []string // Paths under packages/envoy, each held by a module or shared, and not both.
	shared  []string // The shared Go files of internal/cistore and internal/contracts, under packages/envoy.
}

// inventoryProblems reads the notes of repo with the reader, keeping every claim that does not
// conflict, and names every problem of the inventory, each once: each claim conflict with both of
// its notes; each package of the walk that no module holds; each package of a wire family that
// neither its own module nor dispatch-lib claims; each directory and Go file that the lint cannot
// read, test files among them; a shared-packages.txt that cannot be read, and each of its lines
// that has no tab and reason, an empty path or no reason, or a path that is listed more than once,
// does not exist or cannot be read; each outside path that is held and shared, or neither; and
// each Go file of internal/cistore and internal/contracts that is a module's file claim and in the
// shared list, or neither. It returns the set for its caller's OrderProblems.
func inventoryProblems(t *testing.T, repo fs.FS, lists inventoryLists) (*Set, []Problem) {
	t.Helper()
	model, err := readArchitectureNotes(repo)
	if err != nil {
		t.Fatal(err)
	}
	set := &Set{}
	var problems []Problem
	if err := set.setModules(repo, model); err != nil {
		joined, ok := err.(interface{ Unwrap() []error })
		if !ok {
			t.Fatal(err)
		}
		for _, err := range joined.Unwrap() {
			problems = append(problems, Problem{Message: err.Error()})
		}
	}
	pkgs, err := set.Packages()
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		if set.PackageModule(pkg.Dir) == "" {
			problems = append(problems, Problem{pkg.Dir, pkg.Dir + " has no Dispatch module claim"})
		}
		// A package below the wire root is held only where dispatch-lib or the module of its
		// family's name claims the family's directory.
		if rest, ok := strings.CutPrefix(pkg.Dir, WireRoot+"/"); ok {
			family, _, _ := strings.Cut(rest, "/")
			root := WireRoot + "/" + family
			if !slices.ContainsFunc(set.claims, func(c claim) bool {
				return c.kind == directoryClaim && c.path == root && (c.module == family || c.module == "lib")
			}) {
				problems = append(problems, Problem{pkg.Dir, fmt.Sprintf("%s: neither dispatch-%s.md nor dispatch-lib.md claims the wire family %s", pkg.Dir, family, root)})
			}
		}
	}
	problems = append(problems, set.treeProblems(true)...)

	shared, sharedProblems := sharedPackages(repo)
	problems = append(problems, sharedProblems...)
	for _, rel := range lists.outside {
		name := EnvoyTree + "/" + rel
		switch module := set.PackageModule(name); {
		case module != "" && shared[name]:
			problems = append(problems, Problem{name, fmt.Sprintf("%s belongs to dispatch-%s and is listed as shared", name, module)})
		case module == "" && !shared[name]:
			problems = append(problems, Problem{name, name + " is neither held by a module nor listed in " + sharedPackagesFile})
		}
	}

	listed := map[string]bool{}
	for _, rel := range lists.shared {
		listed[EnvoyTree+"/"+rel] = true
	}
	for _, dir := range []string{EnvoyTree + "/internal/cistore", EnvoyTree + "/internal/contracts"} {
		entries, err := fs.ReadDir(repo, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			file := path.Join(dir, entry.Name())
			switch module, err := set.ModuleOf(file); {
			case err != nil:
				problems = append(problems, Problem{file, err.Error()})
			case module != "" && listed[file]:
				problems = append(problems, Problem{file, fmt.Sprintf("%s is a file claim of the module %s and is in the test's list of shared files", file, module)})
			case module == "" && !listed[file]:
				problems = append(problems, Problem{file, file + " has no module's file claim and is not in the test's list of shared files"})
			}
		}
	}
	return set, problems
}

// sharedPackages reads packages/envoy/internal/dispatch/tables/shared-packages.txt (one
// "path\treason" per line) from repo and reports any unreadable file, malformed line, duplicate
// path, or path that does not exist in repo.
func sharedPackages(repo fs.FS) (map[string]bool, []Problem) {
	shared := map[string]bool{}
	data, err := fs.ReadFile(repo, sharedPackagesFile)
	if err != nil {
		return shared, []Problem{{sharedPackagesFile, fmt.Sprintf("%s: %v", sharedPackagesFile, err)}}
	}
	var problems []Problem
	lineNum := 0
	for raw := range strings.Lines(string(data)) {
		lineNum++
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		at := fmt.Sprintf("%s:%d", sharedPackagesFile, lineNum)
		p, reason, ok := strings.Cut(line, "\t")
		if !ok {
			problems = append(problems, Problem{sharedPackagesFile, fmt.Sprintf("%s: %q has no tab and reason", at, line)})
			continue
		}
		if strings.TrimSpace(p) == "" {
			problems = append(problems, Problem{sharedPackagesFile, fmt.Sprintf("%s: empty path in %q", at, line)})
			continue
		}
		if strings.TrimSpace(reason) == "" {
			problems = append(problems, Problem{p, fmt.Sprintf("%s: %s has no reason", at, p)})
			continue
		}
		if shared[p] {
			problems = append(problems, Problem{p, fmt.Sprintf("%s: %s is listed more than once", at, p)})
			continue
		}
		if _, err := fs.Stat(repo, p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				problems = append(problems, Problem{p, fmt.Sprintf("%s: %s does not exist", at, p)})
			} else {
				problems = append(problems, Problem{p, fmt.Sprintf("%s: %s: %v", at, p, err)})
			}
			continue
		}
		shared[p] = true
	}
	return shared, problems
}
