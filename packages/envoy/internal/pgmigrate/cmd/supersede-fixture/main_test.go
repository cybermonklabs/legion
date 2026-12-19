package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// This store is only a build/command control. Its changed Migrate body must reach the executable;
// it does not stand in for the old-reader or migration compatibility proofs.
const controlStore = `package store
import ("context"; "fmt")
type pool struct{}
func (*pool) Close() {}
type Store struct{ Pool *pool }
func Open(context.Context, string) (*Store, error) { return &Store{Pool: &pool{}}, nil }
func (*Store) Migrate(context.Context) error { fmt.Println(%q); return nil }
func (*Store) MigrateThrough(context.Context, int) error { return nil }
`

const controlMigrationName = "20261201000000_control.up.sql"
const controlMigration = "select 1;\n"

func fixtureForCommand(t *testing.T) pgmigratetest.SupersedeFixture {
	t.Helper()
	tree := func(commit string) pgmigratetest.SupersedeTree {
		return pgmigratetest.SupersedeTree{
			Source:     pgmigratetest.SupersedeSource{Commit: commit, Module: "example.com/envoy"},
			Migrations: map[string][]byte{controlMigrationName: []byte(controlMigration)},
			Store:      map[string][]byte{"store.go": []byte(fmt.Sprintf(controlStore, "initial"))},
		}
	}
	f, err := pgmigratetest.NewSupersedeFixture(tree("base"), tree("candidate"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func putCommandFile(t *testing.T, file, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func TestFixtureBuildRebuildsDirtyCandidateAndComposesItsControl(t *testing.T) {
	// Not parallel: build finds the candidate through the process's working directory and git
	// environment; the candidate overlay is inherited through the process environment too.
	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "JJ_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_") || strings.HasPrefix(name, "LEGION_") || strings.HasPrefix(name, "OMP_SESSION_") || name == "SSH_AUTH_SOCK" || name == "SSH_ASKPASS" || name == "ENVOY_TEST_GO_OVERLAY" {
			inherited = append(inherited, name)
		}
	}
	fixtureenv.Unset(t, inherited...)
	home := t.TempDir()
	// Keep Go's actual cache when HOME changes, including an explicit GOCACHE=off.
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("read the Go build cache before isolating HOME: %v", err)
	}
	t.Setenv("GOCACHE", strings.TrimSpace(string(cache)))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	root := t.TempDir()
	init := exec.Command("git", "init", "--quiet")
	init.Dir = root
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("initialize the disposable checkout: %v\n%s", err, out)
	}
	// COMMIT is the extracted-source path; no test commit or change to the issue's refs is needed.
	putCommandFile(t, filepath.Join(root, "COMMIT"), "candidate\n", 0o644)
	tree := filepath.Join(root, "packages", "envoy")
	putCommandFile(t, filepath.Join(tree, "go.mod"), "module example.com/envoy\n\ngo 1.23\n", 0o644)
	putCommandFile(t, filepath.Join(tree, "go.work"), "go 1.23\n\nuse .\n", 0o644)
	putCommandFile(t, filepath.Join(tree, pgmigratetest.SupersedeStoreMigrations, controlMigrationName), controlMigration, 0o644)
	storeFile := filepath.Join(tree, "internal", "dispatch", "store", "store.go")
	putCommandFile(t, storeFile, fmt.Sprintf(controlStore, "initial"), 0o644)
	f := fixtureForCommand(t)
	manifest := filepath.Join(root, "manifest.json")
	text, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	putCommandFile(t, manifest, string(text), 0o644)
	out := filepath.Join(root, "builds")
	t.Chdir(root)
	buildAndRead := func() string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run([]string{"build", "--manifest", manifest, "--out", out, "--variant", pgmigratetest.SupersedeHeadDriver}, &stdout, &stderr); code != 0 {
			t.Fatalf("build exited %d:\n%s", code, &stderr)
		}
		binary := exec.Command(filepath.Join(out, pgmigratetest.SupersedeHeadDriver, "supersede-migrate"))
		binary.Dir, binary.Env = tree, []string{}
		answer, err := binary.CombinedOutput()
		if err != nil {
			t.Fatalf("run the built candidate: %v\n%s", err, answer)
		}
		return string(answer)
	}
	if got := buildAndRead(); !strings.Contains(got, "initial\n") {
		t.Fatalf("initial candidate: %q", got)
	}
	putCommandFile(t, storeFile, fmt.Sprintf(controlStore, "dirty-current-source"), 0o644)
	if got := buildAndRead(); !strings.Contains(got, "dirty-current-source\n") || strings.Contains(got, "initial\n") {
		t.Fatalf("reused a stale candidate artifact: %q", got)
	}
	control := filepath.Join(root, "injected.go")
	putCommandFile(t, control, fmt.Sprintf(controlStore, "injected-candidate-control"), 0o644)
	overlay := filepath.Join(root, "inherited-overlay.json")
	mapping, err := json.Marshal(map[string]any{"Replace": map[string]string{storeFile: control}})
	if err != nil {
		t.Fatal(err)
	}
	putCommandFile(t, overlay, string(mapping), 0o644)
	t.Setenv("ENVOY_TEST_GO_OVERLAY", overlay)
	if got := buildAndRead(); !strings.Contains(got, "injected-candidate-control\n") {
		t.Fatalf("the fixture overlay hid the inherited candidate control: %q", got)
	}
	// A complete immutable base driver still reuses its recorded artifact. Its fake source
	// commit is intentionally unavailable: any attempt to rebuild it must fail this control.
	baseDir := filepath.Join(out, pgmigratetest.SupersedeOldDriver)
	putCommandFile(t, filepath.Join(baseDir, "supersede-migrate"), "immutable base driver\n", 0o755)
	baseRecord, err := f.NewBuildRecord(pgmigratetest.SupersedeOldDriver, f.Base.Commit, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := pgmigratetest.WriteSupersedeBuildRecord(baseDir, baseRecord); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"build", "--manifest", manifest, "--out", out, "--variant", pgmigratetest.SupersedeOldDriver}, &stdout, &stderr); code != exitDone {
		t.Fatalf("immutable base reuse: exit %d, %s", code, &stderr)
	}
	if _, err := f.VerifyBuild(baseDir, pgmigratetest.SupersedeOldDriver); err != nil {
		t.Fatal(err)
	}
}

func TestFixtureBrowserPreparationRefusesUnsafeNativeHostsBeforeEffects(t *testing.T) {
	// Not parallel: prepare reads the process's database environment.
	f := fixtureForCommand(t)
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.json")
	encoded, err := f.Encode()
	if err != nil {
		t.Fatal(err)
	}
	putCommandFile(t, manifest, string(encoded), 0o644)
	builds := filepath.Join(dir, "builds")
	marker := filepath.Join(dir, "driver-ran")
	for _, variant := range []string{pgmigratetest.SupersedeOldDriver, pgmigratetest.SupersedeHeadDriver} {
		build := filepath.Join(builds, variant)
		putCommandFile(t, filepath.Join(build, "supersede-migrate"), "#!/bin/sh\nprintf 'ran' > "+fmt.Sprintf("%q", marker)+"\n", 0o755)
		record, err := f.NewBuildRecord(variant, f.Source(variant).Commit, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := pgmigratetest.WriteSupersedeBuildRecord(build, record); err != nil {
			t.Fatal(err)
		}
	}
	const secret = "browser-fence-password-must-not-print"
	for _, database := range []string{
		"postgres://u:" + secret + "@db.example.com/d",
		"host=127.0.0.1,db.example.com dbname=d password=" + secret,
		"postgres://u:" + secret + "@127.0.0.1/d?host=db.example.com",
		"host=app:" + secret + " dbname=d",
		"postgres://u:" + secret + "@[broken/d",
	} {
		t.Setenv(databaseVariable, database)
		witness := filepath.Join(dir, "witness.json")
		var stdout, stderr bytes.Buffer
		code := run([]string{"prepare", "--loopback-only", "--manifest", manifest, "--history", "before-l", "--builds", builds, "--witness", witness}, &stdout, &stderr)
		if code != exitFailed || !strings.Contains(stderr.String(), "loopback database") || strings.Contains(stderr.String(), secret) || stdout.Len() != 0 {
			t.Fatalf("unsafe preparation: exit %d, stdout %q, stderr %q", code, &stdout, &stderr)
		}
		for _, file := range []string{marker, witness} {
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("unsafe preparation wrote %s: %v", filepath.Base(file), err)
			}
		}
	}
	// A reachable local primary must not hide a remote fallback. The real disposable database
	// remains empty, not merely free of the driver marker.
	server, set, err := testdb.Server()
	if err != nil {
		t.Fatal(err)
	}
	if !set {
		testdb.SkipOutsideCI(t, "%s must name the isolated server for the database-effects control", testdb.ServerVariable())
	}
	database := testdb.DatabaseOn(t, server, "", "supersede_fence")
	config, err := pgx.ParseConfig(database)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	withFallback, err := url.Parse(database)
	if err != nil {
		t.Fatal("parse the isolated database URL for the remote-fallback control")
	}
	// pgx takes the last host query value. Keep credentials and every original option intact,
	// including their raw escaping, while adding the reachable primary and a remote fallback.
	if withFallback.RawQuery != "" {
		withFallback.RawQuery += "&"
	}
	withFallback.RawQuery += "host=" + strings.ReplaceAll(url.QueryEscape(config.Host+",db.example.com"), "+", "%20")
	t.Setenv(databaseVariable, withFallback.String())
	var stdout, stderr bytes.Buffer
	if code := run([]string{"prepare", "--loopback-only", "--manifest", manifest, "--history", "before-l", "--builds", builds, "--witness", filepath.Join(dir, "witness.json")}, &stdout, &stderr); code != exitFailed || !strings.Contains(stderr.String(), "db.example.com") {
		t.Fatalf("reachable primary and remote fallback: exit %d, %s", code, &stderr)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("unsafe preparation ran a driver against the reachable primary: %v", err)
	}
	var migrated bool
	if err := conn.QueryRow(context.Background(), "select to_regclass('schema_migrations') is not null").Scan(&migrated); err != nil || migrated {
		t.Fatalf("unsafe preparation changed the database: migrated %t, %v", migrated, err)
	}
}
