package main

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// TestMain takes every GIT_ variable out of the process's environment and names no git
// configuration file, so that neither a test's own git nor the command's reads the repository,
// the settings or the credentials of the machine it runs on: a Legion pod hands every process
// GIT_ variables of its own. It sets them here, before any test, so the tests can run beside each
// other. It also makes the directory of the source builds the embedded set's proofs share
// (embeddedSources), which outlives each test, and removes it after the last. The stores the
// command's own code opens (cut.go's replay, prove.go's proof.migrate), which no test can reach,
// take the binary's give-up, where it has one, as their default migration deadline.
func TestMain(m *testing.M) {
	pgmigrate.DefaultDeadlineForTest(testwait.MainGiveUpAt())
	for _, variable := range os.Environ() {
		if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "GIT_") {
			_ = os.Unsetenv(name)
		}
	}
	_ = os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Exit(runBaselineTests(m))
}

func runBaselineTests(m *testing.M) int {
	dir, err := os.MkdirTemp(os.Getenv("TEST_TMPDIR"), "baseline-sources-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "make the shared source builds' directory: %v\n", err)
		return 1
	}
	embeddedSources.dir = dir
	defer os.RemoveAll(dir)
	if history := os.Getenv("BASELINE_HISTORY"); history != "" {
		if err := useBaselineHistory(history, dir); err != nil {
			fmt.Fprintf(os.Stderr, "prepare the baseline history fixture: %v\n", err)
			return 1
		}
	}
	return testwait.Run(m)
}

func useBaselineHistory(history, scratch string) error {
	root := os.Getenv("TEST_SRCDIR")
	if !filepath.IsAbs(root) || !filepath.IsLocal(history) {
		return fmt.Errorf("BASELINE_HISTORY must name a runfile under TEST_SRCDIR")
	}
	history = filepath.Join(root, history)
	archive, err := os.Open(filepath.Join(history, "repo.tar"))
	if err != nil {
		return err
	}
	defer archive.Close()
	if err := extractTar(archive, scratch); err != nil {
		return err
	}
	embeddedHistoryRepo = filepath.Join(scratch, "repo")
	embeddedHistoryDrivers = filepath.Join(history, "drivers")
	return embeddedSources.takeBuilt(context.Background(), embeddedHistoryDrivers)
}

const sourceDriverPrefix, releaseDriverPrefix = "source-", "release-"

func (b *sourceBuilds) takeBuilt(ctx context.Context, dir string) error {
	drivers, err := filepath.Glob(filepath.Join(dir, sourceDriverPrefix+"*"))
	if err != nil {
		return err
	}
	b.built = make(map[string]sourceBuild, len(drivers))
	for _, driver := range drivers {
		commit := strings.TrimPrefix(filepath.Base(driver), sourceDriverPrefix)
		if err := requireDriverOf(driver, commit); err != nil {
			return err
		}
		applied, err := driverAppliedTexts(ctx, driver)
		if err != nil {
			return err
		}
		b.built[commit] = sourceBuild{driver: driver, applied: applied}
	}
	return nil
}

func requireDriverOf(driver, commit string) error {
	info, err := buildinfo.ReadFile(driver)
	if err != nil {
		return fmt.Errorf("read which commit a driver of the fixture baseline_history is of: %w", err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" && setting.Value == "commit_"+commit {
			return nil
		}
	}
	return fmt.Errorf("the fixture's driver %s is not built from %s: %v", filepath.Base(driver), commit, info.Settings)
}

func testServer(t *testing.T) string {
	t.Helper()
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server the cut's and the proof's databases are made on, as the target's postgres service does", databaseURLEnv)
	}
	return server
}

func testDatabase(t *testing.T, server string) testdb.Scratch {
	t.Helper()
	return copyOf(t, server, "template1")
}

// copyDatabase is a file copy of from, which no session may hold, dropped when the test ends.
func copyDatabase(t *testing.T, server string, from testdb.Scratch) testdb.Scratch {
	t.Helper()
	return copyOf(t, server, from.Name)
}

func copyOf(t *testing.T, server, template string) testdb.Scratch {
	t.Helper()
	database, err := testdb.CreateScratch(context.Background(), server, template, "baseline_test")
	if err != nil {
		t.Fatalf("copy the database %s: %v", template, err)
	}
	t.Cleanup(func() {
		if err := database.Drop(context.Background(), server); err != nil {
			t.Error(err)
		}
	})
	return database
}

func migrateWithTexts(t *testing.T, databaseURL string, set crafted) error {
	t.Helper()
	ctx := context.Background()
	opened, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	storetest.WithTestDeadline(t, opened)
	defer opened.Pool.Close()
	return opened.MigrateSetWithAppliedTexts(ctx, set.fs(), set.appliedTexts(t))
}

func migrated(t *testing.T, server string, set crafted) testdb.Scratch {
	t.Helper()
	database := testDatabase(t, server)
	if err := migrateWithTexts(t, database.URL(), set); err != nil {
		t.Fatalf("migrate the crafted set: %v", err)
	}
	return database
}

type crafted map[string]string

func (c crafted) with(more crafted) crafted {
	merged := maps.Clone(c)
	maps.Copy(merged, more)
	return merged
}

func (c crafted) without(names ...string) crafted {
	left := maps.Clone(c)
	for _, name := range names {
		delete(left, name)
	}
	return left
}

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

func buildDriver(ctx context.Context, repo, commit, dir string) (string, error) {
	return buildDriverMain(ctx, repo, commit, dir, driverMain, "auto")
}

func buildSourceDriver(ctx context.Context, repo, commit, dir string) (string, error) {
	return buildDriverMain(ctx, repo, commit, dir, sourceDriverMain, "auto")
}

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

func (r *scratchRepo) setMain(commit string) {
	r.t.Helper()
	r.git("update-ref", "refs/remotes/origin/main", commit)
}

func (r *scratchRepo) sideCommit(parent string, set crafted) string {
	r.t.Helper()
	r.git("checkout", "-q", "-b", "side", parent)
	commit := r.commit(set)
	r.git("checkout", "-q", "main")
	return commit
}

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

func runCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	t.Logf("baseline %s exited %d\nstdout:\n%sstderr:\n%s", args[0], code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

func findingsOf(findings []finding) string {
	var text strings.Builder
	for _, f := range findings {
		fmt.Fprintf(&text, "\n  %s: %s", f.check, f.text)
	}
	return text.String()
}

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

// updatesBeforeThePostData is text, a baseline, with its UPDATE statements moved to right before
// its post-data section, the first dump after its last row of data, so every index is built after
// them.
func updatesBeforeThePostData(t *testing.T, text string) string {
	t.Helper()
	var updates, rest strings.Builder
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "UPDATE ") {
			updates.WriteString(line)
		} else {
			rest.WriteString(line)
		}
	}
	const postData = "--\n-- PostgreSQL database dump\n--\n"
	kept := rest.String()
	data := strings.LastIndex(kept, "\nINSERT INTO ")
	at := strings.Index(kept[data+1:], postData)
	if updates.Len() == 0 || data < 0 || at < 0 {
		t.Fatalf("the baseline holds no UPDATE statement or no post-data dump after a row to put them before:\n%s", text)
	}
	at += data + 1
	return kept[:at] + updates.String() + kept[at:]
}

// indexesWithCheckXmin is the name of each index of the database databaseURL names that has
// pg_index.indcheckxmin, in name order.
func indexesWithCheckXmin(t *testing.T, databaseURL string) []string {
	t.Helper()
	names, err := indexesHoldingXmin(context.Background(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return names
}
