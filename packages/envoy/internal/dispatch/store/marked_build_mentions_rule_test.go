package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const storeTaskFirst = "a store task runs such a statement once the catalog reads the index valid, never a migration"

type laterCase struct {
	files                 []string
	onEmbedded            bool
	base                  []string
	retired, noLongerOwed []string
	changeLists           []string
	listed                map[int]string
	owedOn                []string
}

func baseName(n int) string {
	return fmt.Sprintf("%d_base.up.sql", 20991230000000+n)
}

func laterRefusals(t *testing.T, c laterCase) []string {
	t.Helper()
	ctx := context.Background()
	fsys := fstest.MapFS{}
	for i, sql := range c.base {
		fsys[baseName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	var database *Store
	var err error
	var made map[uint32]string
	switch {
	case c.onEmbedded:
		template := seededEmbeddedTemplate(t)
		database, made = openTemplateCopy(t, adminDatabaseURL(t), template.name), template.made
	default:
		database = openEmptyTestStore(t)
		if len(c.base) > 0 {
			if database.migrations, err = pgmigrate.LoadBuilt(fsys, "."); err != nil {
				t.Fatalf("load the base: %v", err)
			}
			check := &madeKeys{}
			database.statementCheck = check
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("apply the base: %v", err)
			}
			database.statementCheck = nil
			if made, err = check.keys(ctx, database.Pool); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, sql := range c.files {
		fsys[addedName(i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	if c.onEmbedded {
		database.migrations, err = extendedMigrations(fsys)
	} else {
		database.migrations, err = pgmigrate.LoadBuilt(fsys, ".")
	}
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	database.noLongerOwed = slices.Concat(c.noLongerOwed, c.changeLists)
	for n, reason := range c.listed {
		database.admitted = append(database.admitted, pgmigrate.AdmittedText{Version: 20991231000000 + n, Checksum: tokenChecksum(t, c.files[n-1]), Reason: reason})
	}
	if c.onEmbedded {
		oweStanding(t, ctx, database, c.owedOn...)
	}
	return laterMigrationRefusals(t, ctx, database, c.retired, slices.Concat(NoLongerOwedIndexes(), c.noLongerOwed), made)
}

// An index left standing is built, so neither the rule's trial builds nor the job's build path
// build it again.
func oweStanding(t *testing.T, ctx context.Context, database *Store, tables ...string) {
	t.Helper()
	_, standing := standingOwableIndexes(t, database)
	if len(tables) > 0 {
		owable, err := database.OwableIndexes()
		if err != nil {
			t.Fatalf("read the owable indexes: %v", err)
		}
		standing = slices.DeleteFunc(standing, func(index pgx.Identifier) bool {
			return !slices.ContainsFunc(owable, func(o OwableIndex) bool {
				return o.Schema == index[0] && o.Index == index[1] && slices.Contains(tables, o.Table)
			})
		})
	}
	if len(standing) == 0 {
		return
	}
	names := make([]string, len(standing))
	for i, index := range standing {
		names[i] = index.Sanitize()
	}
	if _, err := database.Pool.Exec(ctx, "drop index "+strings.Join(names, ", ")); err != nil {
		t.Fatalf("drop the owed indexes: %v", err)
	}
}

// CI's check of a change: the migrations this binary embeds, the head, applied by the runner over a
// database migrated through the change base's set and seeded, on which each index of the head's
// owed set is owed, judged against the change base's list of indexes no longer owed. The rule
// refuses nothing the change adds.
func TestAddedMigrationsOfTheChangeKeepOffTheOwedIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	template := seededChangeBaseTemplate(t)
	database := openTemplateCopy(t, adminDatabaseURL(t), template.name)
	oweStanding(t, ctx, database)
	if got := laterMigrationRefusals(t, ctx, database, nil, changeBaseNoLongerOwed(t), template.made); len(got) != 0 {
		t.Errorf("the change's added migrations: %d refusals, want none:\n%s", len(got), strings.Join(got, "\n"))
	}
}

func changeBaseNoLongerOwed(t *testing.T) []string {
	t.Helper()
	if revision := os.Getenv("DISPATCH_MIGRATION_BASE"); revision != "" {
		root := testbaseline.Git(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		commit := testbaseline.Git(t, root, "rev-parse", "--verify", revision+"^{commit}")
		if testbaseline.Git(t, root, "ls-tree", commit, "--", NoLongerOwedIndexesFile) == "" {
			return nil
		}
		return NoLongerOwedIndexesIn(testbaseline.Git(t, root, "show", commit+":"+NoLongerOwedIndexesFile))
	}
	dir := changeBaseDirectory(t)
	paths, err := os.ReadFile(filepath.Join(dir, "paths"))
	if err != nil {
		t.Fatalf("read the paths @dispatch_migrations_base reads: %v", err)
	}
	if !slices.Contains(strings.Fields(string(paths)), NoLongerOwedIndexesFile) {
		t.Fatalf("@dispatch_migrations_base reads no %s, so the rule cannot read the change base's list of indexes no longer owed: add the path to its paths in MODULE.bazel", NoLongerOwedIndexesFile)
	}
	text, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(NoLongerOwedIndexesFile)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		t.Fatalf("read the change base's %s: %v", NoLongerOwedIndexesFile, err)
	}
	return NoLongerOwedIndexesIn(string(text))
}

// The change base's list of indexes no longer owed is read from the base input the migrations are
// read from, under the same state check: a base whose state is none names no base, so on GitHub
// Actions the read fails naming that state rather than reading its list, and a base whose state is
// base gives both its migrations and its list.
func TestChangeBaseReadersUseTheSameValidatedInput(t *testing.T) {
	const childEnv = "DISPATCH_CHANGE_BASE_READER_CHILD"
	if os.Getenv(childEnv) == "1" {
		changeBaseNoLongerOwed(t)
		return
	}
	root := t.TempDir()
	t.Setenv("RUNFILES_DIR", root)
	t.Setenv("DISPATCH_MIGRATION_BASE_STATE", "base/state")
	t.Setenv("DISPATCH_MIGRATION_BASE", "")
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(root, "base", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("paths", applyOrderPackage+"/migrations/\n"+NoLongerOwedIndexesFile+"\n")
	write("files/"+applyOrderPackage+"/migrations/0001_t.up.sql", "create table t (k integer)")
	write("files/"+NoLongerOwedIndexesFile, "# No longer read\npublic.t_k\n")

	write("state", "none\n")
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestChangeBaseReadersUseTheSameValidatedInput$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"=1", "GITHUB_ACTIONS=true", "TEST_TOTAL_SHARDS=")
	output, err := child.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "@dispatch_migrations_base's state is none") {
		t.Fatalf("a base whose state is none returned %v:\n%s\nwant a refusal naming its state", err, output)
	}

	write("state", "base\n")
	migrations, _ := changeBaseMigrations(t)
	text, err := fs.ReadFile(migrations, "migrations/0001_t.up.sql")
	if err != nil || string(text) != "create table t (k integer)" {
		t.Fatalf("read migrations %q, %v; want the base's migration", text, err)
	}
	if got := changeBaseNoLongerOwed(t); !slices.Equal(got, []string{"public.t_k"}) {
		t.Fatalf("read no-longer-owed indexes %q; want [public.t_k] from the same base", got)
	}
}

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
			return strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "LEGION_BASE_") ||
				strings.HasPrefix(name, "LEGION_INVENTORY_") || name == "CI_COMPARISON_KIND" ||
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
module_text = (root / "MODULE.bazel").read_text()
wanted = {"dispatch_migrations_base", "previous_release_lists"}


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
		"bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh",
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
	git("add", ".")
	git("commit", "-qm", "S")
	successful := git("rev-parse", "HEAD")
	git("tag", "legion-envoy-v30.11.0")
	write(filepath.Join(origin, NoLongerOwedIndexesFile), ibIndex+"\n", 0o644)
	write(filepath.Join(origin, ".bazelrc"), "test:ci --test_timeout=60,300,900,4200\ntest --test_env=FIXTURE=1\n", 0o644)
	git("add", ".")
	git("commit", "-qm", "U lists the index without a release")
	unreleased := git("rev-parse", "HEAD")
	git("commit", "--allow-empty", "-qm", "A releases the listing")
	listed := git("rev-parse", "HEAD")
	git("tag", "legion-envoy-v30.11.1")
	write(filepath.Join(origin, "retired.txt"), ibIndex+"\n", 0o644)
	git("add", ".")
	git("commit", "-qm", "B retires the index")
	head := git("rev-parse", "HEAD")
	git("tag", "legion-envoy-v30.11.2")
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
	if values["LEGION_BASE_SHA"] != listed || values["LEGION_INVENTORY_BASE_SHA"] != successful || values["LEGION_SELECT_ALL"] != "" {
		t.Fatalf("B's boundaries = %v; want change base A, inventory base S, and a usable comparison", values)
	}
	for key, value := range values {
		environment = append(environment, key+"="+value)
	}
	step("Select affected targets with bazel-diff", environment)
	selected, err := os.ReadFile(filepath.Join(runner, "affected-targets.txt"))
	if err != nil || string(selected) != "//...\n" {
		t.Fatalf("selected %q, %v; want every target because .bazelrc changed between S and A", selected, err)
	}
	snapshot := func(environment []string, directory string) (base, release []string) {
		t.Helper()
		step("Resolve the previous release the release-order check reads", environment)
		previous := readEnvironment()["LEGION_PREVIOUS_RELEASE_SHA"]
		environment = append(environment, "LEGION_PREVIOUS_RELEASE_SHA="+previous, "RUNNER_TEMP="+directory)
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		step("Stage the base files used by sandboxed tests", environment)
		output := run(checkout, environment, "python3", "-c", `
import json, sys, tarfile
from pathlib import Path
snapshots = Path(sys.argv[1]) / "change-base"
result = {}
for name in ("dispatch_migrations_base", "previous_release_lists"):
    with tarfile.open(snapshots / (name + ".tar")) as archive:
        manifest = json.load(archive.extractfile("snapshot.json"))
        result[name] = {
            "commit": manifest["commit"],
            "list": archive.extractfile("files/" + sys.argv[2]).read().decode(),
            "migrations": sorted(entry.name.rsplit("/", 1)[-1] for entry in archive
                                 if entry.name.startswith("files/" + sys.argv[3] + "/migrations/")),
        }
print(json.dumps(result))
`, directory, NoLongerOwedIndexesFile, applyOrderPackage)
		var snapshots map[string]struct {
			Commit     string
			List       string
			Migrations []string
		}
		if err := json.Unmarshal([]byte(output), &snapshots); err != nil {
			t.Fatal(err)
		}
		migrationBase, released := snapshots["dispatch_migrations_base"], snapshots["previous_release_lists"]
		current := map[string]string{}
		for _, value := range environment {
			key, value, _ := strings.Cut(value, "=")
			current[key] = value
		}
		if migrationBase.Commit != current["LEGION_BASE_SHA"] || released.Commit != previous ||
			!slices.Equal(migrationBase.Migrations, []string{baseName(1), baseName(2)}) {
			t.Fatalf("staged migration/release metadata = %s; want the declared commits and both base migrations", output)
		}
		if current["LEGION_BASE_SHA"] == listed && previous != listed {
			t.Fatalf("B's previous tagged release = %s; want A, not S or B", previous)
		}
		if current["LEGION_BASE_SHA"] == unreleased && previous != successful {
			t.Fatalf("an untagged listing's previous release = %s; want S, not the untagged listing", previous)
		}
		return NoLongerOwedIndexesIn(migrationBase.List), NoLongerOwedIndexesIn(released.List)
	}
	base, release := snapshot(environment, filepath.Join(scratch, "split"))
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
	untagged := append(slices.Clone(environment), "LEGION_BASE_SHA="+unreleased)
	base, release = snapshot(untagged, filepath.Join(scratch, "untagged"))
	if change, order := judge(base, release); len(change) != 0 || len(order) != 1 || !strings.Contains(order[0], releaseFirst) {
		t.Fatalf("B against an untagged listing: change refusals %q, release refusals %q; want release order to refuse", change, order)
	}
	control := append(slices.Clone(environment), "LEGION_BASE_SHA="+successful)
	base, release = snapshot(control, filepath.Join(scratch, "unified"))
	if change, order := judge(base, release); len(change) != 1 || len(order) != 1 ||
		!strings.Contains(change[0], listFirst) || !strings.Contains(order[0], releaseFirst) {
		t.Fatalf("old unified boundary: change refusals %q, release refusals %q; want both to refuse B against S", change, order)
	}
}

func laterMigrationRefusals(t *testing.T, ctx context.Context, database *Store, retired, noLongerOwed []string, made map[uint32]string) []string {
	t.Helper()
	set, err := database.migrationSet()
	if err != nil {
		t.Fatalf("load the set: %v", err)
	}
	recorded, err := database.prepareVersionTable(ctx, set)
	if err != nil {
		t.Fatalf("read the recorded versions: %v", err)
	}
	retired = slices.Concat(RetiredIndexes(), retired)
	check := newLaterCheck(set, func(version int) bool { return !recorded[version] }, retired, noLongerOwed, made)
	refusals := markedBuildRefusals(set, retired, noLongerOwed)
	database.statementCheck = check
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) {
		return database.LargeTableBytes() + 1, nil
	}
	ran := database.Migrate(ctx)
	if check.err != nil {
		t.Fatalf("the later-migrations rule's own read failed: %v", check.err)
	}
	refusals = append(refusals, check.refusals...)
	if ran != nil {
		refusals = append(refusals, check.failure(ran)...)
	} else {
		refusals = append(refusals, check.jobRefusals(t, ctx, database, cmp.Or(check.lastAdded(), "the base"))...)
	}
	refusals = append(refusals, retirementRefusals(check.builds, retired, noLongerOwed, listFirst)...)
	return withoutRepeats(refusals)
}

type laterConn interface {
	pgmigrate.Querier
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Begin(ctx context.Context) (pgx.Tx, error)
}

type indexKey struct {
	relid   uint32
	columns []int16
}

func (k indexKey) same(relid uint32, columns []int16) bool {
	return k.relid == relid && slices.Equal(slices.Sorted(slices.Values(k.columns)), slices.Sorted(slices.Values(columns)))
}

type laterCheck struct {
	set                   []pgmigrate.Migration
	added                 func(version int) bool
	retired, noLongerOwed []string
	builds                []*markedBuild
	calls                 *callLookup
	keys                  map[*markedBuild]indexKey
	declared              map[*markedBuild]declared
	made                  madeKeys
	failed                map[*markedBuild]bool
	started               bool
	at                    struct {
		migration pgmigrate.Migration
		piece     int
	}
	refusals []string
	err      error
}

type declared struct {
	relid   uint32
	attnums []int16
	names   []string
}

func newLaterCheck(set []pgmigrate.Migration, added func(version int) bool, retired, noLongerOwed []string, made map[uint32]string) *laterCheck {
	ordered := inVersionOrder(set)
	return &laterCheck{set: ordered, added: added, retired: retired, noLongerOwed: noLongerOwed, builds: markedBuildsOf(ordered), calls: newCallLookup(ordered),
		keys: map[*markedBuild]indexKey{}, declared: map[*markedBuild]declared{}, made: madeKeys{made: maps.Clone(made), started: true}, failed: map[*markedBuild]bool{}}
}

func (c *laterCheck) fault(err error) error {
	if err != nil && c.err == nil {
		c.err = err
	}
	return err
}

func (c *laterCheck) refuse(migration pgmigrate.Migration, line int, text string) {
	at := migration.Name
	if line > 0 {
		at = fmt.Sprintf("%s line %d", migration.Name, line)
	}
	c.refusals = append(c.refusals, at+": "+text)
}

func (c *laterCheck) lastAdded() string {
	for _, m := range slices.Backward(c.set) {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return ""
}

func (c *laterCheck) owed(b *markedBuild, version int) bool {
	return owedBefore(b, version) && !slices.Contains(c.retired, b.index) && !slices.Contains(c.noLongerOwed, b.index)
}

func (c *laterCheck) before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	conn, ok := q.(laterConn)
	if !ok {
		return c.fault(fmt.Errorf("the runner hands the statement check a %T, which begins no savepoint", q))
	}
	if !c.started {
		c.started = true
		if err := c.start(ctx, conn); err != nil {
			return c.fault(err)
		}
	}
	c.at.migration, c.at.piece = migration, piece
	if err := c.made.before(ctx, conn, migration, piece); err != nil {
		return c.fault(err)
	}
	if migration.NonTransactional || len(c.uniqueBefore(migration.Version)) == 0 {
		return nil
	}
	return c.fault(c.trial(ctx, conn, migration, piece))
}

func (c *laterCheck) after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	conn, ok := q.(laterConn)
	if !ok {
		return c.fault(fmt.Errorf("the runner hands the statement check a %T, which begins no savepoint", q))
	}
	if err := c.made.after(ctx, conn, migration, piece); err != nil {
		return c.fault(err)
	}
	if migration.NonTransactional {
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return b.Version == migration.Version }); i >= 0 {
			if err := c.declare(ctx, conn, c.builds[i]); err != nil {
				return c.fault(err)
			}
		}
	} else if piece < len(readLater(migration.SQL).pieces)-1 {
		return nil
	}
	return c.fault(c.tryOwedBuilds(ctx, conn, migration))
}

func (c *laterCheck) start(ctx context.Context, conn laterConn) error {
	for _, b := range c.builds {
		if c.added(b.Version) {
			continue
		}
		if err := c.declare(ctx, conn, b); err != nil {
			return err
		}
	}
	return nil
}

func (c *laterCheck) uniqueBefore(version int) []*markedBuild {
	var builds []*markedBuild
	for _, b := range c.builds {
		if _, ok := c.keys[b]; ok && b.Version < version {
			builds = append(builds, b)
		}
	}
	return builds
}

func (c *laterCheck) buildText(b *markedBuild) string {
	i := slices.IndexFunc(c.set, func(m pgmigrate.Migration) bool { return m.Version == b.Version })
	build := indexReadings.get(c.set[i].SQL, readIndexes).build
	var unique, only string
	if build.Unique {
		unique = "unique "
	}
	if build.Only {
		only = "only "
	}
	return fmt.Sprintf("create %sindex if not exists %s on %s%s %s", unique, pgx.Identifier{b.Index}.Sanitize(), only, sqlName(b.table), build.Definition)
}

func sqlName(n pgmigrate.RelationName) string {
	if n.Schema == "" {
		return pgx.Identifier{n.Name}.Sanitize()
	}
	return pgx.Identifier{n.Schema, n.Name}.Sanitize()
}

func (c *laterCheck) declare(ctx context.Context, conn laterConn, b *markedBuild) error {
	var relid *uint32
	if err := conn.QueryRow(ctx, `select to_regclass(format('%I.%I', $1::text, $2::text))::oid`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Table).Scan(&relid); err != nil {
		return fmt.Errorf("read the table of %s: %w", b.index, err)
	}
	var d declared
	if relid != nil {
		d.relid = *relid
	}
	c.declared[b] = d
	trial, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the read of %s's declaration: %w", b.index, err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	if _, err := trial.Exec(ctx, c.buildText(b)); err != nil {
		return nil
	}
	var key indexKey
	err = trial.QueryRow(ctx, `select i.indrelid, array(select k from unnest(i.indkey::int2[]) with ordinality u (k, n) where n <= i.indnkeyatts order by n),
			coalesce(array_agg(a.attnum order by a.attnum) filter (where a.attnum is not null), '{}'),
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.attnum is not null), '{}')
		from pg_index i join pg_class x on x.oid = i.indexrelid join pg_namespace s on s.oid = x.relnamespace
			left join pg_attribute a on a.attrelid = i.indrelid and a.attnum > 0 and not a.attisdropped
				and (a.attnum = any(i.indkey::int2[]) or exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = i.indexrelid
					and d.refclassid = 'pg_class'::regclass and d.refobjid = i.indrelid and d.refobjsubid = a.attnum))
		where s.nspname = $1 and x.relname = $2
		group by i.indexrelid, i.indrelid, i.indkey, i.indnkeyatts`, pgx.QueryExecModeSimpleProtocol, b.Schema, b.Index).Scan(&key.relid, &key.columns, &d.attnums, &d.names)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read %s's declaration: %w", b.index, err)
	}
	if key.relid == d.relid {
		c.declared[b] = d
	}
	if b.Unique {
		c.keys[b] = key
	}
	return nil
}

func (c *laterCheck) tryOwedBuilds(ctx context.Context, conn laterConn, migration pgmigrate.Migration) error {
	for _, b := range c.builds {
		if c.failed[b] || b.Version > migration.Version || !c.owed(b, migration.Version+1) {
			continue
		}
		trial, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin the trial build of %s: %w", b.index, err)
		}
		_, built := trial.Exec(ctx, c.buildText(b))
		if err := trial.Rollback(ctx); err != nil {
			return fmt.Errorf("roll back the trial build of %s: %w", b.index, err)
		}
		gone, how, err := c.moved(ctx, conn, b)
		switch {
		case err != nil:
			return err
		case gone:
		case built != nil:
			c.failed[b] = true
			c.refuse(migration, 0, fmt.Sprintf("after it, the build of the owed index %s fails (%v), so the job could not build it and the overdue check would report it; %s", b.described(), built, listFirst))
		case how != "":
			c.failed[b] = true
			c.refuse(migration, 0, fmt.Sprintf("after it, a table or a column that the owed index %s names is not the one its build declared (%s), so the job would build the index on what no build declared; %s", b.described(), how, listFirst))
		}
	}
	return nil
}

func (c *laterCheck) moved(ctx context.Context, conn laterConn, b *markedBuild) (gone bool, how string, err error) {
	d := c.declared[b]
	var now *string
	var renamed, named bool
	var columns []string
	if err := conn.QueryRow(ctx, `select n.now, coalesce(n.now <> format('%I.%I', $2::text, $3::text), false), to_regclass(format('%I.%I', $2::text, $3::text)) is not null,
			array(select case when a.attnum is null then format('the column %s is dropped', u.name) else format('the column %s is now %s', u.name, a.attname) end
				from unnest($4::int2[], $5::text[]) u (attnum, name)
				left join pg_attribute a on a.attrelid = $1 and a.attnum = u.attnum and not a.attisdropped
				where a.attname is distinct from u.name order by u.attnum)
		from (select (select format('%I.%I', s.nspname, t.relname) from pg_class t join pg_namespace s on s.oid = t.relnamespace where t.oid = $1) as now) n`,
		pgx.QueryExecModeSimpleProtocol, d.relid, b.Schema, b.Table, d.attnums, d.names).Scan(&now, &renamed, &named, &columns); err != nil {
		return false, "", fmt.Errorf("read what became of the table and the columns of %s: %w", b.index, err)
	}
	table := b.Schema + "." + b.Table
	switch {
	case now == nil && !named:
		return true, "", nil
	case now == nil:
		return false, fmt.Sprintf("its table %s is gone and another relation of its name stands", table), nil
	case renamed:
		return false, fmt.Sprintf("its table %s is now %s", table, *now), nil
	case len(columns) > 0:
		return false, fmt.Sprintf("of its table %s, %s", table, strings.Join(columns, ", ")), nil
	}
	return false, "", nil
}

func (c *laterCheck) trial(ctx context.Context, conn laterConn, migration pgmigrate.Migration, piece int) error {
	pieces := readLater(migration.SQL).pieces
	if piece >= len(pieces) {
		return nil
	}
	p := pieces[piece]
	unique := c.uniqueBefore(migration.Version)
	trial, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	defer func() { _ = trial.Rollback(ctx) }()
	taken := map[uint32]*markedBuild{}
	for _, b := range unique {
		oid, err := c.buildKey(ctx, trial, b)
		if err != nil {
			return err
		}
		if oid != 0 {
			taken[oid] = b
		}
	}
	var before []uint32
	if err := trial.QueryRow(ctx, `select array(select oid from pg_constraint)`, pgx.QueryExecModeSimpleProtocol).Scan(&before); err != nil {
		return fmt.Errorf("read the constraints before the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	statement, err := trial.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	if _, err := statement.Exec(ctx, p.text); err == nil {
		if err := c.judgeConstraints(ctx, statement, migration, p.line, before, unique, taken); err != nil {
			return err
		}
	} else if err := statement.Rollback(ctx); err != nil {
		return fmt.Errorf("roll back the trial of %s's statement %d: %w", migration.Name, piece, err)
	}
	statements := make([]pgmigrate.Statement, len(p.statements))
	for i, st := range p.statements {
		statements[i] = st.statement
	}
	followed, _ := c.calls.follow(p.calls, migration.Version)
	for _, st := range slices.Concat(statements, followed) {
		dml, ok := st.(pgmigrate.DML)
		if !ok {
			continue
		}
		for _, site := range dml.Conflicts {
			if err := c.judgeConflict(ctx, trial, migration, p.line, site, unique); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *laterCheck) buildKey(ctx context.Context, q pgx.Tx, b *markedBuild) (uint32, error) {
	key := c.keys[b]
	var statement, name string
	err := q.QueryRow(ctx, `select format('create unique index %I on %s (%s)', n.name, t.oid::regclass,
			(select string_agg(quote_ident(a.attname), ', ' order by u.n) from unnest($2::int2[]) with ordinality u (k, n)
				join pg_attribute a on a.attrelid = t.oid and a.attnum = u.k)), format('%I.%I', s.nspname, n.name)
		from pg_class t join pg_namespace s on s.oid = t.relnamespace,
			lateral (select case when not exists (select from pg_class r where r.relnamespace = t.relnamespace and r.relname = $3)
				then $3 else 'later_check_' || $3 end as name) n
		where t.oid = $1 and 0 <> all($2::int2[])
			and (select count(*) from pg_attribute a where a.attrelid = t.oid and a.attnum = any($2::int2[]) and not a.attisdropped) = cardinality($2::int2[])`,
		pgx.QueryExecModeSimpleProtocol, key.relid, key.columns, b.Index).Scan(&statement, &name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("write the trial build of %s's key: %w", b.index, err)
	}
	built, err := q.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin the trial build of %s's key: %w", b.index, err)
	}
	if _, err := built.Exec(ctx, statement); err != nil {
		return 0, built.Rollback(ctx)
	}
	if err := built.Commit(ctx); err != nil {
		return 0, fmt.Errorf("keep the trial build of %s's key: %w", b.index, err)
	}
	var oid uint32
	if err := q.QueryRow(ctx, `select $1::regclass::oid`, pgx.QueryExecModeSimpleProtocol, name).Scan(&oid); err != nil {
		return 0, fmt.Errorf("read the trial build of %s's key: %w", b.index, err)
	}
	return oid, nil
}

func (c *laterCheck) heldFor(ctx context.Context, q pgmigrate.Querier, key indexKey) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `select exists (select from pg_constraint c where c.oid = any($1::oid[]) and c.conrelid = $2
		and array(select k from unnest(c.conkey) k order by k) = array(select k from unnest($3::int2[]) k order by k))`,
		pgx.QueryExecModeSimpleProtocol, c.made.held(), key.relid, key.columns).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read whether a key that holds it for sure holds a key: %w", err)
	}
	return held, nil
}

func (c *laterCheck) judgeConstraints(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, before []uint32, unique []*markedBuild, taken map[uint32]*markedBuild) error {
	rows, err := q.Query(ctx, `select conname::text, contype::text, confrelid, coalesce(confkey, '{}'), conindid
		from pg_constraint where oid <> all($1::oid[]) order by oid`, pgx.QueryExecModeSimpleProtocol, before)
	if err != nil {
		return fmt.Errorf("read the constraints of the trial of %s: %w", migration.Name, err)
	}
	type made struct {
		name, kind      string
		relid, index    uint32
		referencedByKey []int16
	}
	constraints, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (made, error) {
		var m made
		err := row.Scan(&m.name, &m.kind, &m.relid, &m.referencedByKey, &m.index)
		return m, err
	})
	if err != nil {
		return fmt.Errorf("read the constraints of the trial of %s: %w", migration.Name, err)
	}
	for _, made := range constraints {
		if b, ok := taken[made.index]; ok && made.kind != "f" {
			c.refuse(migration, line, fmt.Sprintf("its constraint %s takes the index %s, a marked unique build's, by using index, and that index is not valid while it is owed; %s", made.name, b.described(), storeTaskFirst))
			continue
		}
		if made.kind != "f" {
			continue
		}
		for _, b := range unique {
			key := c.keys[b]
			if !key.same(made.relid, made.referencedByKey) {
				continue
			}
			held, err := c.heldFor(ctx, q, key)
			if err != nil {
				return err
			}
			if !held {
				c.refuse(migration, line, fmt.Sprintf("its foreign key %s references the key of the unique index %s: PostgreSQL takes no index that is not valid as a foreign key's target, and the index is not valid while it is owed; %s", made.name, b.described(), storeTaskFirst))
			}
		}
	}
	return nil
}

func (c *laterCheck) judgeConflict(ctx context.Context, q pgx.Tx, migration pgmigrate.Migration, line int, site pgmigrate.Conflict, unique []*markedBuild) error {
	plan, err := q.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the plan of an on conflict of %s: %w", migration.Name, err)
	}
	defer func() { _ = plan.Rollback(ctx) }()
	var text []byte
	if err := plan.QueryRow(ctx, "explain (verbose, format json) insert into "+sqlName(site.Table)+" default values on conflict "+site.Target+" do nothing",
		pgx.QueryExecModeSimpleProtocol).Scan(&text); err != nil {
		for _, b := range unique {
			c.refuse(migration, line, fmt.Sprintf("the catalog cannot resolve its insert … on conflict into %s (%v), so no check can tell whether it relies on the unique index %s, which is not valid while it is owed; %s", site.Table.String(), err, b.described(), storeTaskFirst))
		}
		return nil
	}
	var nodes []map[string]any
	if err := json.Unmarshal(text, &nodes); err != nil {
		return fmt.Errorf("read the plan of an on conflict of %s: %w", migration.Name, err)
	}
	for _, node := range conflictNodes(nodes) {
		schema, _ := node["Schema"].(string)
		relation, _ := node["Relation Name"].(string)
		var relid uint32
		if err := plan.QueryRow(ctx, `select format('%I.%I', $1::text, $2::text)::regclass::oid`, pgx.QueryExecModeSimpleProtocol, schema, relation).Scan(&relid); err != nil {
			return fmt.Errorf("resolve the table of an on conflict of %s: %w", migration.Name, err)
		}
		arbiters, _ := node["Conflict Arbiter Indexes"].([]any)
		if len(arbiters) == 0 {
			for _, b := range unique {
				if c.keys[b].relid == relid {
					c.refuse(migration, line, fmt.Sprintf("its insert … on conflict on %s.%s names no conflict target, so it relies on the unique index %s, which is not valid while it is owed; %s", schema, relation, b.described(), storeTaskFirst))
				}
			}
			continue
		}
		for _, arbiter := range arbiters {
			name, _ := arbiter.(string)
			var key indexKey
			if err := plan.QueryRow(ctx, `select i.indrelid, array(select k from unnest(i.indkey::int2[]) with ordinality u (k, n) where n <= i.indnkeyatts order by n)
				from pg_index i where i.indexrelid = format('%I.%I', $1::text, $2::text)::regclass`, pgx.QueryExecModeSimpleProtocol, schema, name).Scan(&key.relid, &key.columns); err != nil {
				return fmt.Errorf("read the arbiter %s of an on conflict of %s: %w", name, migration.Name, err)
			}
			for _, b := range unique {
				if !c.keys[b].same(key.relid, key.columns) {
					continue
				}
				held, err := c.heldFor(ctx, plan, key)
				if err != nil {
					return err
				}
				if !held {
					c.refuse(migration, line, fmt.Sprintf("its insert … on conflict on %s.%s has %s as an arbiter, whose key is the key of the unique index %s: PostgreSQL infers no arbiter from an index that is not valid, so the statement fails (SQLSTATE 42P10) while the index is owed; %s",
						schema, relation, name, b.described(), storeTaskFirst))
				}
			}
		}
	}
	return nil
}

func conflictNodes(value any) []map[string]any {
	var nodes []map[string]any
	switch v := value.(type) {
	case []map[string]any:
		for _, node := range v {
			nodes = append(nodes, conflictNodes(node)...)
		}
	case []any:
		for _, item := range v {
			nodes = append(nodes, conflictNodes(item)...)
		}
	case map[string]any:
		if _, ok := v["Conflict Resolution"]; ok {
			nodes = append(nodes, v)
		}
		for _, item := range v {
			nodes = append(nodes, conflictNodes(item)...)
		}
	}
	return nodes
}

func (c *laterCheck) failure(err error) []string {
	var refusals []string
	for _, refusal := range largeTableRefusals(err) {
		refusals = append(refusals, fmt.Sprintf("%s: the guard refuses it on every database before the rule reads it: %v", refusal.Migration, refusal))
	}
	if len(refusals) > 0 {
		return refusals
	}
	migration, line := c.at.migration, 0
	if migration.Name == "" {
		migration.Name = c.firstAdded()
	} else if pieces := readLater(migration.SQL).pieces; c.at.piece < len(pieces) {
		line = pieces[c.at.piece].line
	}
	at := migration.Name
	if line > 0 {
		at = fmt.Sprintf("%s line %d", migration.Name, line)
	}
	return []string{fmt.Sprintf("%s: it fails on a database where each owed index is absent, as on a deployed database while its build is owed: %v", at, err)}
}

func (c *laterCheck) firstAdded() string {
	for _, m := range c.set {
		if c.added(m.Version) {
			return m.Name
		}
	}
	return "the run"
}

func (c *laterCheck) jobRefusals(t *testing.T, ctx context.Context, database *Store, last string) []string {
	t.Helper()
	failed := map[string]bool{}
	var refusals []string
	for {
		_, err := database.BuildOwedIndexes(ctx, func(index string) bool { return failed[index] }, nil)
		if err == nil {
			return refusals
		}
		failure, ok := errors.AsType[*IndexBuildFailure](err)
		if !ok || failed[failure.Index] {
			t.Fatalf("the job's build path: %v", err)
		}
		failed[failure.Index] = true
		described := failure.Index
		if i := slices.IndexFunc(c.builds, func(b *markedBuild) bool { return b.index == failure.Index }); i >= 0 {
			described = c.builds[i].described()
		}
		refusals = append(refusals, fmt.Sprintf("%s: after it, the background job's build path refuses the owed index %s for good (%v), and the overdue check would report it", last, described, failure.Err))
	}
}
