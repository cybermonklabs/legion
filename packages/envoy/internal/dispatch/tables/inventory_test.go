package tables

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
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
	"internal/contracts/ci_lane.go", "internal/contracts/ci_observations.go",
	"internal/contracts/ci_ok.go", "internal/contracts/dedupe.go",
	"internal/contracts/dispatch_frame.go",
	"internal/contracts/dispatch_frame_generated.go", "internal/contracts/generated.go",
	"internal/contracts/github_check_run.go", "internal/contracts/github_check_run_ci.go",
	"internal/contracts/github_check_suite_ci.go", "internal/contracts/github_github_app_authorization.go",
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
	"internal/contracts/ci_lane_test.go", "internal/contracts/ci_observations_test.go", "internal/contracts/dedupe_test.go",
	"internal/contracts/dispatch_frame_test.go", "internal/contracts/envelope_size_test.go",
	"internal/contracts/export_test.go", "internal/contracts/generated_test.go",
	"internal/contracts/golden_test.go", "internal/contracts/mappers_test.go",
	"internal/contracts/message_envelope_test.go", "internal/contracts/normalize_fixtures_test.go",
	"internal/contracts/normalize_pushed_at_test.go",
	"internal/contracts/normalize_test.go", "internal/contracts/parallel_rule_test.go",
	"internal/contracts/plan_rating_test.go", "internal/contracts/push_subject_test.go",
	"internal/contracts/step_answers_test.go", "internal/contracts/subject_project_test.go",
	"internal/contracts/typed_events_test.go", "internal/contracts/verdict_app_test.go",
}

func TestEveryDispatchPackageBelongsToOneModule(t *testing.T) {
	t.Run("repository", func(t *testing.T) {
		set, problems := inventoryProblems(t, os.DirFS(repositoryRoot(t)), inventoryLists{outside: outsidePaths, shared: sharedFiles})
		problems = append(problems, set.OrderProblems()...)
		if len(problems) > 0 {
			var lines []string
			for _, p := range problems {
				lines = append(lines, p.Message)
			}
			t.Errorf("%d problems:\n%s", len(problems), strings.Join(lines, "\n"))
		}
	})

	t.Run("the GOOS/GOARCH pairs are go tool dist list's", func(t *testing.T) {
		out, err := testgo.Output(exec.CommandContext(t.Context(), "go", "tool", "dist", "list"))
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
