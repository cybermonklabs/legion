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

// outsidePaths are the 19 paths outside internal/dispatch, under packages/envoy: each is held by a
// module or is listed in shared-packages.txt, and not both.
var outsidePaths = []string{
	"going", "dispatchblocks", "dispatchbody", "steprecord",
	"cmd/dispatch-seed", "cmd/dispatch-route-adopt", "cmd/spec-check", "cmd/architecture-check",
	"internal/runnerlog", "loadtest", "loadtest/browsertype", "loadtest/listenerclient",
	"loadtest/cluster", "loadtest/vm", "internal/weborigin", "internal/principal", "internal/pglisten",
	"internal/tests3", "internal/explaintest",
}

// sharedFiles are the Go files of internal/cistore and internal/contracts, under packages/envoy,
// that no module claims. A non-test file is a module's file claim where only that module's
// packages use its exported names, and a test file goes with the file it is named for; each other
// Go file of the two packages is a module's file claim.
var sharedFiles = []string{
	"internal/cistore/cached.go", "internal/cistore/cistore.go", "internal/cistore/combine.go",
	"internal/cistore/loop.go", "internal/cistore/read_requests.go", "internal/cistore/render.go",
	"internal/cistore/verify.go", "internal/cistore/write.go",
	"internal/cistore/burst_test.go", "internal/cistore/callers_loss_recovery_test.go",
	"internal/cistore/cistore_test.go", "internal/cistore/e2e_test.go",
	"internal/cistore/empty_suite_test.go", "internal/cistore/expiry_test.go",
	"internal/cistore/failed_checks_running_test.go", "internal/cistore/grant_test.go",
	"internal/cistore/heap_bound_test.go", "internal/cistore/held_head_test.go", "internal/cistore/legacy_test.go",
	"internal/cistore/loop_test.go", "internal/cistore/read_requests_test.go",
	"internal/cistore/record_bound_test.go", "internal/cistore/record_fields_test.go", "internal/cistore/record_runs_test.go",
	"internal/cistore/render_test.go", "internal/cistore/rewatch_bench_test.go",
	"internal/cistore/settlement_fixture_test.go", "internal/cistore/settlement_size_test.go",
	"internal/cistore/stale_copy_test.go", "internal/cistore/status_event_test.go",
	"internal/cistore/statuses_test.go", "internal/cistore/suite_request_test.go",
	"internal/cistore/summary_bench_test.go", "internal/cistore/summary_helpers_test.go",
	"internal/cistore/summary_loop_test.go", "internal/cistore/verdict_app_suite_test.go",
	"internal/cistore/verify_suite_test.go", "internal/cistore/verify_test.go",
	"internal/cistore/whole_reads_test.go", "internal/cistore/write_close_test.go",
	"internal/cistore/write_loss_recovery_test.go", "internal/cistore/writer_test.go",
	"internal/contracts/dedupe.go", "internal/contracts/dispatch_frame.go",
	"internal/contracts/dispatch_frame_generated.go", "internal/contracts/generated.go",
	"internal/contracts/listenerwire.go", "internal/contracts/message_envelope.go",
	"internal/contracts/normalize.go", "internal/contracts/plan_rating.go", "internal/contracts/step_answers.go",
	"internal/contracts/step_place.go", "internal/contracts/subject_project.go",
	"internal/contracts/ci_observations_test.go", "internal/contracts/dedupe_test.go",
	"internal/contracts/dispatch_frame_test.go", "internal/contracts/envelope_size_test.go",
	"internal/contracts/export_test.go", "internal/contracts/generated_test.go",
	"internal/contracts/golden_test.go", "internal/contracts/message_envelope_test.go",
	"internal/contracts/normalize_test.go", "internal/contracts/parallel_rule_test.go",
	"internal/contracts/plan_rating_test.go", "internal/contracts/push_subject_test.go",
	"internal/contracts/step_answers_test.go", "internal/contracts/subject_project_test.go",
	"internal/contracts/verdict_app_test.go",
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
		out, err := exec.CommandContext(t.Context(), "go", "tool", "dist", "list").Output()
		if err != nil {
			t.Fatal(err)
		}
		if pairs := strings.Fields(string(out)); !maps.Equal(setOf(pairs...), distPairs) {
			t.Errorf("go tool dist list = %v, want distPairs %v", pairs, distPairs)
		}
	})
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
