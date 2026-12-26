package store

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestMainCacheKeepsInventoryHistoryApartFromTheReleaseBoundary(t *testing.T) {
	t.Parallel()
	root := testcheckout.RepositoryRoot(t)
	scratch := t.TempDir()
	run := func(directory string, environment []string, command string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), command, args...)
		cmd.Dir = directory
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(value string) bool {
			name, _, _ := strings.Cut(value, "=")
			return strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "LEGION_") ||
				strings.HasPrefix(name, "REGISTRY_") || name == "CI_COMPARISON_KIND" ||
				name == "TWO_BUILDS_PREVIOUS"
		}), environment...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %q: %v\n%s", command, args, err, output)
		}
		return string(output)
	}
	write := func(path, text string, mode fs.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	source := func(path string) string {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	var steps map[string]string
	extracted := run(root, nil, "python3", "-c", `
import ast, json, sys, yaml
from pathlib import Path
root = Path(sys.argv[1])
steps = yaml.safe_load((root / ".github/workflows/main-cache.yaml").read_text())["jobs"]["main-cache"]["steps"]
result = {step["name"]: step["run"] for step in steps if "name" in step and "run" in step}
result["pull request comparison"] = next(
    step["run"] for step in yaml.safe_load((root / ".github/workflows/ci.yaml").read_text())["jobs"]["ci"]["steps"]
    if step.get("name") == "Find the comparison base"
)
module_text = (root / "MODULE.bazel").read_text()
wanted = {"daemon_migrations_base", "dispatch_migrations_base", "envoy_migrations_base", "previous_release_lists", "sleep_rule_base"}


def declared(stmt):
    return next(ast.literal_eval(keyword.value) for keyword in stmt.value.keywords if keyword.arg == "name")


result["module"] = 'module(name = "fixture")\n' + "\n".join(
    ast.get_source_segment(module_text, stmt)
    for stmt in ast.parse(module_text).body
    if isinstance(stmt, ast.Expr) and isinstance(stmt.value, ast.Call)
    and isinstance(stmt.value.func, ast.Name) and stmt.value.func.id == "change_base"
    and declared(stmt) in wanted
) + "\n"
print(json.dumps(result))
`, root)
	if err := json.Unmarshal([]byte(extracted), &steps); err != nil {
		t.Fatal(err)
	}
	origin := filepath.Join(scratch, "origin")
	run(scratch, nil, "git", "init", "-q", "-b", "main", origin)
	git := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(run(origin, nil, "git", append([]string{
			"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
			"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false",
		}, args...)...))
	}
	git("config", "uploadpack.allowFilter", "true")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	for _, path := range []string{
		"bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh", "bazel/change_base.bzl",
		".github/scripts/ci-selection-inputs.py", "packages/envoy/scripts/dispatch-build-prepare.sh",
		"packages/envoy/scripts/build-dispatch-build.sh",
	} {
		write(filepath.Join(origin, path), source(path), 0o755)
	}
	write(filepath.Join(origin, "MODULE.bazel"), steps["module"], 0o644)
	write(filepath.Join(origin, ".bazelversion"), "8.9.0\n", 0o644)
	write(filepath.Join(origin, ".bazelrc"), "test:ci --test_timeout=60,300,900,4200\n", 0o644)
	write(filepath.Join(origin, "bazel/bazel_patterns.py"), "", 0o644)
	write(filepath.Join(origin, "bazel/test-inventory.sh"), "", 0o644)
	for i, sql := range []string{ibTables, ibBuild} {
		write(filepath.Join(origin, applyOrderPackage, "migrations", baseName(i+1)), sql, 0o644)
	}
	write(filepath.Join(origin, NoLongerOwedIndexesFile), "", 0o644)
	sleepList := "packages/test-fixtures/sleep-rule/bun-sleep-allowlist.json"
	moveMap := "tools/moves/registry/fixture.json"
	write(filepath.Join(origin, sleepList), "{}\n", 0o644)
	write(filepath.Join(origin, moveMap), "[]\n", 0o644)
	git("add", ".")
	git("commit", "-qm", "S")
	successful := git("rev-parse", "HEAD")
	git("tag", "legion-envoy-v30.11.0")
	write(filepath.Join(origin, NoLongerOwedIndexesFile), ibIndex+"\n", 0o644)
	write(filepath.Join(origin, ".bazelrc"), "test:ci --test_timeout=60,300,900,4200\ntest --test_env=FIXTURE=1\n", 0o644)
	write(filepath.Join(origin, sleepList), "{\"fixture\":1}\n", 0o644)
	write(filepath.Join(origin, moveMap), "[\"fixture\"]\n", 0o644)
	git("add", ".")
	git("commit", "-qm", "U lists the index without a release")
	unreleased := git("rev-parse", "HEAD")
	git("commit", "--allow-empty", "-qm", "A releases the listing")
	listed := git("rev-parse", "HEAD")
	git("tag", "legion-envoy-v30.11.1")
	write(filepath.Join(origin, "retired.txt"), ibIndex+"\n", 0o644)
	git("add", ".")
	git("commit", "-qm", "B retires the index")
	git("tag", "legion-envoy-v30.11.2")
	git("commit", "--allow-empty", "-qm", "the same push also advances beyond B")
	head := git("rev-parse", "HEAD")
	checkout := filepath.Join(scratch, "checkout")
	run(scratch, nil, "git", "clone", "-q", "--depth=1", "--no-tags", "file://"+origin, checkout)
	bin := filepath.Join(scratch, "bin")
	write(filepath.Join(bin, "gh"), "#!/usr/bin/env bash\n[[ \"$1\" == api && \"$2\" == *'page=1' ]] || exit 2\nprintf '1\\n%s\\n' \"$FIXTURE_SUCCESSFUL\"\n", 0o755)
	write(filepath.Join(bin, "bazel"), "#!/usr/bin/env bash\nprintf 'unexpected Bazel invocation\\n' >&2\nexit 2\n", 0o755)
	write(filepath.Join(bin, "bazel-diff"), "#!/usr/bin/env bash\nprintf 'unexpected bazel-diff invocation\\n' >&2\nexit 2\n", 0o755)
	environment := []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"PYTHONDONTWRITEBYTECODE=1", "PUSH_HEAD=" + head, "PUSH_BEFORE=" + listed,
		"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/main", "GITHUB_SHA=" + head,
		"GITHUB_REPOSITORY=example/project", "FIXTURE_SUCCESSFUL=" + successful,
		"GITHUB_WORKSPACE=" + checkout,
	}
	envFile := filepath.Join(scratch, "environment")
	write(envFile, "", 0o644)
	runner := filepath.Join(scratch, "runner")
	if err := os.MkdirAll(runner, 0o755); err != nil {
		t.Fatal(err)
	}
	environment = append(environment, "RUNNER_TEMP="+runner, "GITHUB_ENV="+envFile, "TMPDIR="+scratch)
	step := func(name string, environment []string) string {
		t.Helper()
		script, ok := steps[name]
		if !ok {
			t.Fatalf("main-cache has no run step %q", name)
		}
		return run(checkout, environment, "bash", "-c", script)
	}
	step("Find the comparison base", environment)
	readEnvironment := func() map[string]string {
		t.Helper()
		values := map[string]string{}
		text, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(text)) {
			key, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			if !ok {
				t.Fatalf("unreadable workflow environment line %q", line)
			}
			values[key] = value
		}
		return values
	}
	values := readEnvironment()
	if values["LEGION_BASE_SHA"] != successful || values["LEGION_MIGRATION_BASE_SHA"] != listed ||
		values["REGISTRY_BASE_SHA"] != successful || values["LEGION_SELECT_ALL"] != "" {
		t.Fatalf("B's boundaries = %v; want comparisons from S, migrations from A, and a usable comparison", values)
	}
	for key, value := range values {
		environment = append(environment, key+"="+value)
	}
	if changed := strings.Fields(run(checkout, environment, "git", "diff", "--name-only", values["REGISTRY_BASE_SHA"], head, "--", moveMap)); !slices.Equal(changed, []string{moveMap}) {
		t.Fatalf("registry changes since the passed run = %q; want the skipped move-map edit at A", changed)
	}
	step("Select affected targets with bazel-diff", environment)
	selected, err := os.ReadFile(filepath.Join(runner, "affected-targets.txt"))
	if err != nil || string(selected) != "//...\n" {
		t.Fatalf("selected %q, %v; want every target because .bazelrc changed between S and A", selected, err)
	}
	snapshot := func(environment []string, directory, wantBase, wantRelease string, stageFlags ...string) (base, release []string) {
		t.Helper()
		step("Resolve the previous release the release-order check reads", environment)
		previous := readEnvironment()["LEGION_PREVIOUS_RELEASE_SHA"]
		if previous != wantRelease {
			t.Fatalf("previous tagged release = %s; want %s", previous, wantRelease)
		}
		environment = append(slices.Clone(environment), "LEGION_PREVIOUS_RELEASE_SHA="+previous, "RUNNER_TEMP="+directory)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if len(stageFlags) > 0 {
			run(checkout, environment, "python3", append([]string{"bazel/stage-change-base.py", "--fetch-missing-blobs"}, stageFlags...)...)
		} else {
			step("Stage the base files used by sandboxed tests", environment)
		}
		output := run(checkout, environment, "python3", "-c", `
import json, os, sys, tarfile
from pathlib import Path
from types import SimpleNamespace
snapshots = Path(sys.argv[1]) / "change-base"
namespace = {
    "attr": SimpleNamespace(**{name: lambda **kwargs: None for name in ("string", "bool", "string_list")}),
    "json": SimpleNamespace(decode=json.loads),
    "repository_rule": lambda **kwargs: None,
}


def fail(message):
    raise ValueError(message)


namespace["fail"] = fail
exec(Path("bazel/change_base.bzl").read_text(), namespace)
configs = __import__("runpy").run_path("bazel/stage-change-base.py")["declarations"](Path("MODULE.bazel"))


class RepositoryPath:
    def __init__(self, path):
        self.path = Path(path)

    @property
    def exists(self):
        return self.path.exists()

    def get_child(self, name):
        return RepositoryPath(self.path / name)

    def __fspath__(self):
        return str(self.path)

    def __str__(self):
        return str(self.path)


class RepositoryContext:
    def __init__(self, name, config):
        self.original_name = name
        self.attr = SimpleNamespace(**config)
        self.directory = Path(sys.argv[1]) / "resolved" / name
        self.directory.mkdir(parents=True)

    def getenv(self, name, default=None):
        if name == "LEGION_BASE_SNAPSHOTS":
            return str(snapshots)
        return os.environ.get(name, default)

    def path(self, value):
        return RepositoryPath(self.directory / value)

    def watch(self, path):
        pass

    def extract(self, archive, **kwargs):
        with tarfile.open(archive) as source:
            source.extractall(self.directory, filter="data")

    def read(self, path, **kwargs):
        return Path(path).read_text()

    def delete(self, path):
        Path(path).unlink()

    def file(self, path, text, **kwargs):
        (self.directory / path).write_text(text)


result = {}
for name, config in configs.items():
    with tarfile.open(snapshots / (name + ".tar")) as archive:
        commit = json.load(archive.extractfile("snapshot.json"))["commit"]
    context = RepositoryContext(name, config)
    namespace["_change_base_impl"](context)
    files = context.directory / "files"
    result[name] = {
        "commit": commit,
        "state": (context.directory / "state").read_text(),
        "list": (files / sys.argv[2]).read_text() if (files / sys.argv[2]).exists() else "",
        "migrations": sorted(path.name for path in (files / sys.argv[3] / "migrations").glob("*")),
    }
    if name == "dispatch_migrations_base" and os.environ.get("LEGION_MIGRATION_BASE_SHA") not in (None, "", os.environ["LEGION_BASE_SHA"]):
        context.directory = context.directory.parent / "mismatched"
        context.directory.mkdir()
        context.attr.commit_variable = "LEGION_BASE_SHA"
        try:
            namespace["_change_base_impl"](context)
        except ValueError as error:
            if "wrong snapshot" not in str(error):
                raise
        else:
            raise AssertionError("a snapshot from another commit was accepted")
    if name == "sleep_rule_base":
        result[name]["list"] = (files / sys.argv[4]).read_text()
print(json.dumps(result))
`, directory, NoLongerOwedIndexesFile, applyOrderPackage, sleepList)
		var snapshots map[string]struct {
			Commit     string
			State      string
			List       string
			Migrations []string
		}
		if err := json.Unmarshal([]byte(output), &snapshots); err != nil {
			t.Fatal(err)
		}
		migrationBase, released := snapshots["dispatch_migrations_base"], snapshots["previous_release_lists"]
		if migrationBase.Commit != wantBase || released.Commit != wantRelease ||
			migrationBase.State != "base\n" || released.State != "base\n" ||
			!slices.Equal(migrationBase.Migrations, []string{baseName(1), baseName(2)}) {
			t.Fatalf("staged migration/release metadata = %s; want the selected commits and both base migrations", output)
		}
		for _, name := range []string{"daemon_migrations_base", "envoy_migrations_base"} {
			if got := snapshots[name]; got.Commit != wantBase || got.State != "base\n" {
				t.Fatalf("%s = %+v; want migration boundary %s", name, got, wantBase)
			}
		}
		comparisonBase := successful
		for _, entry := range environment {
			if value, ok := strings.CutPrefix(entry, "LEGION_BASE_SHA="); ok {
				comparisonBase = value
			}
		}
		if got := snapshots["sleep_rule_base"]; got.Commit != comparisonBase || got.State != "base\n" ||
			(comparisonBase == successful && got.List != "{}\n") {
			t.Fatalf("sleep comparison = %+v; want the original comparison snapshot at %s", got, comparisonBase)
		}
		return NoLongerOwedIndexesIn(migrationBase.List), NoLongerOwedIndexesIn(released.List)
	}
	base, release := snapshot(environment, filepath.Join(scratch, "split"), listed, listed)
	set, err := pgmigrate.Load(os.DirFS(filepath.Join(checkout, applyOrderPackage, "migrations")), ".")
	if err != nil {
		t.Fatal(err)
	}
	retiredText, err := os.ReadFile(filepath.Join(checkout, "retired.txt"))
	if err != nil {
		t.Fatal(err)
	}
	retired := strings.Fields(string(retiredText))
	judge := func(base, release []string) (change, order []string) {
		change = laterRuleVerdict(readLaterMigrations(set), retired, base)
		return change, ReleaseOrderRefusals(set, retired, release)
	}
	if change, order := judge(base, release); len(change) != 0 || len(order) != 0 {
		t.Fatalf("B against A: change refusals %q, release refusals %q; want neither", change, order)
	}
	untagged := append(slices.Clone(environment), "LEGION_MIGRATION_BASE_SHA="+unreleased)
	base, release = snapshot(untagged, filepath.Join(scratch, "untagged"), unreleased, successful)
	if change, order := judge(base, release); len(change) != 0 || len(order) != 1 || !strings.Contains(order[0], releaseFirst) {
		t.Fatalf("B against an untagged listing: change refusals %q, release refusals %q; want release order to refuse", change, order)
	}
	local := slices.DeleteFunc(slices.Clone(environment), func(entry string) bool {
		return strings.HasPrefix(entry, "LEGION_MIGRATION_BASE_SHA=")
	})
	local = append(local, "LEGION_BASE_SHA="+listed)
	legacyDir := filepath.Join(scratch, "legacy")
	base, release = snapshot(local, legacyDir, listed, listed,
		"--commit", "LEGION_PREVIOUS_RELEASE_SHA="+listed, listed, filepath.Join(legacyDir, "change-base"))
	if change, order := judge(base, release); len(change) != 0 || len(order) != 0 {
		t.Fatalf("a caller with only LEGION_BASE_SHA: change refusals %q, release refusals %q; want neither", change, order)
	}
	control := append(slices.Clone(environment), "LEGION_MIGRATION_BASE_SHA="+successful)
	base, release = snapshot(control, filepath.Join(scratch, "unified"), successful, successful)
	if change, order := judge(base, release); len(change) != 1 || len(order) != 1 ||
		!strings.Contains(change[0], listFirst) || !strings.Contains(order[0], releaseFirst) {
		t.Fatalf("old unified boundary: change refusals %q, release refusals %q; want both to refuse B against S", change, order)
	}
	t.Run("trusted resolver reads proposed history", func(t *testing.T) {
		trusted := filepath.Join(scratch, "trusted")
		run(scratch, nil, "git", "clone", "-q", origin, trusted)
		run(trusted, nil, "git", "checkout", "-q", successful)
		marker := filepath.Join(scratch, "proposed-resolver-ran")
		for _, helper := range []string{"dispatch-build-prepare.sh", "build-dispatch-build.sh"} {
			write(filepath.Join(checkout, "packages/envoy/scripts", helper),
				"#!/usr/bin/env bash\nprintf proposed > '"+marker+"'\nprintf 'proposed resolver executed\\n' >&2\nexit 1\n", 0o755)
		}
		current := append(slices.Clone(environment), "GITHUB_WORKSPACE="+trusted)
		write(envFile, "", 0o644)
		step("Resolve the previous release the release-order check reads", current)
		if got := readEnvironment()["LEGION_PREVIOUS_RELEASE_SHA"]; got != listed {
			t.Errorf("trusted resolver over proposed history = %s, want release %s, not trusted checkout's %s", got, listed, successful)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("proposed resolver or companion executed: %v", err)
		}
		t.Run("refuses environment injection", func(t *testing.T) {
			write(filepath.Join(trusted, "packages/envoy/scripts/dispatch-build-prepare.sh"),
				"#!/usr/bin/env bash\nprintf '%s\\n' '"+listed+"' 'INJECTED=1'\n", 0o755)
			write(envFile, "", 0o644)
			cmd := exec.CommandContext(testwait.Context(t), "bash", "-c", steps["Resolve the previous release the release-order check reads"])
			cmd.Dir = checkout
			cmd.Env = append(os.Environ(), current...)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("resolver accepted an extra environment assignment:\n%s", output)
			}
			if got := readEnvironment(); len(got) != 0 {
				t.Fatalf("refused resolver output changed the workflow environment: %v\n%s", got, output)
			}
		})
	})
	t.Run("event base differs from comparison base", func(t *testing.T) {
		git("checkout", "-qb", "proposal")
		write(filepath.Join(origin, "proposal"), "proposed\n", 0o644)
		git("add", ".")
		git("commit", "-qm", "proposal")
		prHead := git("rev-parse", "HEAD")
		git("checkout", "-q", "main")
		git("merge", "-q", "--no-ff", "proposal", "-m", "tested merge")
		merge := git("rev-parse", "HEAD")
		proposed := filepath.Join(scratch, "pr-checkout")
		run(scratch, nil, "git", "clone", "-q", "--depth=1", "--no-tags", "file://"+origin, proposed)
		prRunner := filepath.Join(scratch, "pr-runner")
		if err := os.MkdirAll(prRunner, 0o755); err != nil {
			t.Fatal(err)
		}
		prEnv := filepath.Join(prRunner, "environment")
		write(prEnv, "", 0o644)
		run(proposed, []string{
			"PR_HEAD=" + prHead, "PR_NUMBER=7", "PR_BASE_REF=main", "PR_BASE=" + listed,
			"GITHUB_EVENT_NAME=pull_request", "GITHUB_REF=refs/pull/7/merge", "GITHUB_SHA=" + merge,
			"RUNNER_TEMP=" + prRunner, "GITHUB_ENV=" + prEnv,
		}, "bash", "-c", steps["pull request comparison"])
		text, err := os.ReadFile(filepath.Join(prRunner, "bazel-bep/event.json"))
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			BaseSHA string `json:"base_sha"`
			Base    string `json:"base"`
		}
		if err := json.Unmarshal(text, &event); err != nil {
			t.Fatal(err)
		}
		if event.BaseSHA != listed || event.Base != head {
			t.Errorf("event = %s; want event base %s and computed comparison base %s", text, listed, head)
		}
	})
}
