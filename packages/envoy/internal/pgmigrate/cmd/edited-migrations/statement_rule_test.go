package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The base migration each store's directory holds in a storeRepository.
const firstName, firstText = "0001_first.up.sql", "create table first (id integer);\n"

// storeRepository is a repository of a test's own, whose base commit holds firstText as firstName
// in each store's directory (stores). The test runs from its root, as the check runs from the
// checkout, and the command reads the working tree as this tree's.
type storeRepository struct {
	t          *testing.T
	root, base string
}

// newStoreRepository makes a storeRepository. It takes every GIT_ variable out of the process's
// environment and names no configuration file (fixtureenv.Unset, t.Setenv), so that neither its
// own git nor run's reads the repository or the settings of the machine it runs on, and it calls
// t.Chdir, since run finds the repository from the process's working directory.
func newStoreRepository(t *testing.T) *storeRepository {
	t.Helper()
	var gitVariables []string
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "GIT_") {
			gitVariables = append(gitVariables, name)
		}
	}
	fixtureenv.Unset(t, gitVariables...)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	r := &storeRepository{t: t, root: t.TempDir()}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com",
			"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = r.root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for _, store := range stores {
		r.write(store.name, firstName, firstText)
	}
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	r.base = git("rev-parse", "HEAD")
	t.Chdir(r.root)
	return r
}

// path is the path of the file name in store's directory.
func (r *storeRepository) path(store, name string) string {
	r.t.Helper()
	for _, each := range stores {
		if each.name == store {
			return filepath.Join(r.root, filepath.FromSlash(each.dir), name)
		}
	}
	r.t.Fatalf("stores holds no store %s", store)
	return ""
}

// write writes text as the file name in store's directory.
func (r *storeRepository) write(store, name, text string) {
	r.t.Helper()
	file := r.path(store, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// remove removes the file name from store's directory.
func (r *storeRepository) remove(store, name string) {
	r.t.Helper()
	if err := os.Remove(r.path(store, name)); err != nil {
		r.t.Fatal(err)
	}
}

// check runs the command against the base, requires it to exit wantCode with each of want as a
// line of its standard output, and answers that output.
func (r *storeRepository) check(wantCode int, want ...string) string {
	r.t.Helper()
	var stdout, stderr strings.Builder
	code := run([]string{"--base", r.base}, &stdout, &stderr)
	r.t.Logf("edited-migrations exited %d:\n%s%s", code, stdout.String(), stderr.String())
	if code != wantCode {
		r.t.Errorf("run exited %d; want %d", code, wantCode)
	}
	for _, line := range want {
		if !strings.Contains(stdout.String(), line+"\n") {
			r.t.Errorf("stdout = %q; want it to hold the line %q", stdout.String(), line)
		}
	}
	return stdout.String()
}

// TestTheBrokersStoreKeepsTheReplacesRule runs the command over a storeRepository. A tree that
// changes the statement of each store's migration, with the replaces line that names the base's
// file, makes the command exit 1: it refuses Dispatch's file under the statement rule, naming the
// token, and counts the broker's file edited accepting what the base records under the replaces
// rule. With the broker's edit alone, the command exits 0.
func TestTheBrokersStoreKeepsTheReplacesRule(t *testing.T) {
	// Not parallel: newStoreRepository calls t.Chdir and t.Setenv, since run finds the repository
	// from the process's working directory and git reads the process's environment.
	r := newStoreRepository(t)
	edited := "create table first (id bigint);\n-- replaces: " + firstName + " sha256:" + pgmigrate.Checksum([]byte(firstText)) + "\n"
	brokerDeclared := "edited-migrations: broker: replaces rule: compared the 1 migrations the base holds: 0 unchanged, 1 edited accepting what the base records, 0 refused"
	r.write("dispatch", firstName, edited)
	r.write("broker", firstName, edited)
	r.check(1,
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 0 unchanged, 0 edited accepting what the base records, 1 refused",
		`edited-migrations: dispatch: statement rule: REFUSED 0001_first.up.sql changes a statement of a landed migration: its line 1 has the token "bigint" where the base's line 1 has "integer"; a database that applied the base's text keeps what that text made, while a fresh database applies this head's, and no replaces line makes the two agree: leave the file as the base has it, and write the change as a new migration`,
		brokerDeclared,
		"edited-migrations: NOT OK")

	r.write("dispatch", firstName, firstText)
	r.check(0,
		"edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused",
		"edited-migrations: dispatch: statement rule: read the 0 migrations this head adds: 0 refused",
		brokerDeclared,
		"edited-migrations: ok")
}

// TestTheDispatchStoreRefusesAnAddedPlainBuildOfAnExistingTable runs the command over a
// storeRepository. A tree that adds to Dispatch's store a migration that builds a plain index of
// first, a table the base created, makes the command exit 1 with a REFUSED line naming the file;
// the broker's store, whose added migrations the command does not judge, takes the same file and
// prints no line of it. The same file as a marked build exits 0, and so do two added files, one
// that creates a table and a second that builds a plain index of it, and the forward migration of
// the revert of 20261221081302 that store/README.md names, the three text_trees down files as this
// tree holds them in a rollback's order, which Dispatch's list of landed texts
// (store.AdmittedAnySize) admits by its checksum under a version of its own. With no list, the
// same revert exits 1.
func TestTheDispatchStoreRefusesAnAddedPlainBuildOfAnExistingTable(t *testing.T) {
	var revert strings.Builder
	for _, name := range []string{"20261221081302_text_trees_partitioned", "20261221081301_text_trees_legacy_validate", "20261221081300_text_trees_legacy_check"} {
		text, err := os.ReadFile(filepath.Join("..", "..", "..", "dispatch", "store", "migrations", name+".down.sql"))
		if err != nil {
			t.Fatalf("read the down file: %v", err)
		}
		revert.Write(text)
	}
	// Not parallel: newStoreRepository calls t.Chdir and t.Setenv, since run finds the repository
	// from the process's working directory and git reads the process's environment.
	r := newStoreRepository(t)
	const build = "0002_first_id.up.sql"
	dispatchUnchanged := "edited-migrations: dispatch: statement rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused"
	brokerUnchanged := "edited-migrations: broker: replaces rule: compared the 1 migrations the base holds: 1 unchanged, 0 edited accepting what the base records, 0 refused"
	r.write("dispatch", build, "create index first_id on first (id);\n")
	r.write("broker", build, "create index first_id on first (id);\n")
	stdout := r.check(1,
		dispatchUnchanged,
		"edited-migrations: dispatch: statement rule: read the 1 migrations this head adds: 1 refused",
		"edited-migrations: dispatch: statement rule: REFUSED 0002_first_id.up.sql runs create index first_id on first, a table of its base: an added migration builds no index of a table of its base without `concurrently`: write a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`",
		brokerUnchanged,
		"edited-migrations: NOT OK")
	if strings.Contains(stdout, "edited-migrations: broker: replaces rule: read the") {
		t.Errorf("stdout = %q; want no line of the broker's added migrations, which the command does not judge", stdout)
	}

	r.write("dispatch", build, "-- pgmigrate:non-transactional\ncreate index concurrently if not exists first_id on first (id);\n")
	r.check(0,
		dispatchUnchanged,
		"edited-migrations: dispatch: statement rule: read the 1 migrations this head adds: 0 refused",
		brokerUnchanged,
		"edited-migrations: ok")

	r.remove("dispatch", build)
	r.write("dispatch", "0002_second.up.sql", "create table second (id integer);\n")
	r.write("dispatch", "0003_second_id.up.sql", "create index second_id on second (id);\n")
	r.check(0,
		dispatchUnchanged,
		"edited-migrations: dispatch: statement rule: read the 2 migrations this head adds: 0 refused",
		brokerUnchanged,
		"edited-migrations: ok")

	r.remove("dispatch", "0002_second.up.sql")
	r.remove("dispatch", "0003_second_id.up.sql")
	r.write("dispatch", "0002_text_trees_unpartitioned.up.sql", revert.String())
	r.check(0,
		dispatchUnchanged,
		"edited-migrations: dispatch: statement rule: read the 1 migrations this head adds: 0 refused",
		brokerUnchanged,
		"edited-migrations: ok")

	saved := stores
	t.Cleanup(func() { stores = saved })
	stores = slices.Clone(stores)
	for i := range stores {
		stores[i].admitted = nil
	}
	r.check(1, dispatchUnchanged, "edited-migrations: NOT OK")
}
