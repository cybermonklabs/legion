package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// TestMain takes every GIT_ variable out of the process's environment and names no git
// configuration file, so that neither a test's own git nor the command's reads the repository,
// the settings or the credentials of the machine it runs on: a Legion pod hands every process
// GIT_ variables of its own. It sets them here, before any test, so the tests can run beside each
// other.
func TestMain(m *testing.M) {
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "GIT_") {
			_ = os.Unsetenv(name)
		}
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Exit(m.Run())
}

// testServer is the server DISPATCH_TEST_DATABASE_URL names; a test without it skips outside CI.
func testServer(t *testing.T) string {
	t.Helper()
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server the cut's and the proof's databases are made on, as the target's postgres service does", databaseURLEnv)
	}
	return server
}

// testDatabase is an empty database of the test's own on server, made as the command makes each of
// its databases (createDatabase), and dropped when the test ends.
func testDatabase(t *testing.T, server string) scratchDatabase {
	t.Helper()
	database, err := createDatabase(context.Background(), server, "baseline_test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.drop(context.Background(), server); err != nil {
			t.Error(err)
		}
	})
	return database
}

// copyDatabase is a file copy of from, which no session may hold, dropped when the test ends.
func copyDatabase(t *testing.T, server string, from scratchDatabase) scratchDatabase {
	t.Helper()
	ctx := context.Background()
	name, err := testdb.NewDatabaseName("baseline_test")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin(ctx, server, "create database "+name+" template "+from.name+" strategy file_copy"); err != nil {
		t.Fatalf("copy the database %s: %v", from.name, err)
	}
	copied := scratchDatabase{name: name, url: databaseURLOf(server, name)}
	t.Cleanup(func() {
		if err := copied.drop(context.Background(), server); err != nil {
			t.Error(err)
		}
	})
	if err := admin(ctx, server, testdb.WithoutJIT(name)); err != nil {
		t.Fatal(err)
	}
	return copied
}

func migrateWithTexts(t *testing.T, databaseURL string, set crafted) error {
	t.Helper()
	ctx := context.Background()
	opened, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Pool.Close()
	return opened.MigrateSetWithAppliedTexts(ctx, set.fs(), set.appliedTexts(t))
}

func migrated(t *testing.T, server string, set crafted) scratchDatabase {
	t.Helper()
	database := testDatabase(t, server)
	if err := migrateWithTexts(t, database.url, set); err != nil {
		t.Fatalf("migrate the crafted set: %v", err)
	}
	return database
}

// crafted is a crafted migration set, each file's text by its name.
type crafted map[string]string

// with is c and more, more's file where both hold one name.
func (c crafted) with(more crafted) crafted {
	merged := maps.Clone(c)
	maps.Copy(merged, more)
	return merged
}

// without is c without each of names.
func (c crafted) without(names ...string) crafted {
	left := maps.Clone(c)
	for _, name := range names {
		delete(left, name)
	}
	return left
}

// fs is c laid out as the store's embedded set is, its files under migrations/.
func (c crafted) fs() fstest.MapFS {
	files := fstest.MapFS{}
	for name, text := range c {
		files["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	return files
}

// The fixture's recording rule is independent of this head's policy for shipped migrations.
func (c crafted) load(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.Load(c.fs(), "migrations")
	if err != nil {
		t.Fatalf("load the crafted set: %v", err)
	}
	if err := pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true}); err != nil {
		t.Fatalf("record the earlier texts of the crafted set: %v", err)
	}
	return set
}

func (c crafted) appliedTexts(t *testing.T) map[int]string {
	t.Helper()
	set := c.load(t)
	applied := make(map[int]string, len(set))
	for _, m := range set {
		applied[m.Version] = m.AppliedChecksum()
	}
	return applied
}

// migration is the migration of set named name.
func migration(t *testing.T, set []pgmigrate.Migration, name string) pgmigrate.Migration {
	t.Helper()
	for _, m := range set {
		if m.Name == name {
			return m
		}
	}
	t.Fatalf("the set holds no migration %s", name)
	return pgmigrate.Migration{}
}

func editedFixtureFile() crafted {
	const name = "0010_edited.up.sql"
	const original = "select 1;\n"
	return crafted{name: "-- replaces: " + name + " sha256:" + pgmigrate.Checksum([]byte(original)) + "\n" + original + "-- an accepted comment edit\n"}
}

// scratchRepo is a git repository of the test's own, under its temporary directory, whose commits
// hold crafted sets where a checkout of this repository holds the store's migrations.
type scratchRepo struct {
	t   *testing.T
	dir string
}

func newScratchRepo(t *testing.T) *scratchRepo {
	t.Helper()
	repo := &scratchRepo{t: t, dir: t.TempDir()}
	repo.git("init", "-q", "-b", "main")
	if err := writeFixtureModule(repo.dir, true); err != nil {
		t.Fatal(err)
	}
	return repo
}

// git runs git in the repository, with an identity and no hooks of the machine's, and answers its
// output trimmed.
func (r *scratchRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit makes the repository's migrations directory hold set alone, commits it on the branch
// checked out, and answers the commit.
func (r *scratchRepo) commit(set crafted) string {
	r.t.Helper()
	dir := filepath.Join(r.dir, filepath.FromSlash(migrationsPath))
	if err := os.RemoveAll(dir); err != nil {
		r.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	for name, text := range set {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", "a crafted set")
	return r.git("rev-parse", "HEAD")
}

// setMain points the repository's refs/remotes/origin/main, which the command reads as main, at
// commit.
func (r *scratchRepo) setMain(commit string) {
	r.t.Helper()
	r.git("update-ref", "refs/remotes/origin/main", commit)
}

// sideCommit commits set on a branch of its own from parent, which main never reaches, and checks
// main out again.
func (r *scratchRepo) sideCommit(parent string, set crafted) string {
	r.t.Helper()
	r.git("checkout", "-q", "-b", "side", parent)
	commit := r.commit(set)
	r.git("checkout", "-q", "main")
	return commit
}

// testLog is an io.Writer that logs each line written to it on t.
type testLog struct {
	t       *testing.T
	pending bytes.Buffer
}

func (l *testLog) Write(p []byte) (int, error) {
	l.pending.Write(p)
	for {
		line, err := l.pending.ReadString('\n')
		if err != nil {
			l.pending.WriteString(line)
			return len(p), nil
		}
		l.t.Log(strings.TrimSuffix(line, "\n"))
	}
}

// runCommand runs the command over args and answers its exit and what it wrote to stdout and
// stderr, which it logs.
func runCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	t.Logf("baseline %s exited %d\nstdout:\n%sstderr:\n%s", args[0], code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// findingsOf names each finding, for a failure's message.
func findingsOf(findings []finding) string {
	var text strings.Builder
	for _, f := range findings {
		fmt.Fprintf(&text, "\n  %s: %s", f.check, f.text)
	}
	return text.String()
}

// hasFinding says whether findings hold one of check whose text holds each of words.
func hasFinding(findings []finding, check string, words ...string) bool {
	for _, f := range findings {
		if f.check != check {
			continue
		}
		all := true
		for _, word := range words {
			all = all && strings.Contains(f.text, word)
		}
		if all {
			return true
		}
	}
	return false
}
