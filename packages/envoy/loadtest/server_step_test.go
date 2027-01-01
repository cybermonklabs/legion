package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func serverStepSide(t *testing.T, raw string, migrations ...pgmigrate.Migration) *serverSide {
	t.Helper()
	side := &serverSide{fixture: t.TempDir(), migrations: migrations}
	if err := json.Unmarshal([]byte(raw), &side.serverCatalog); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		side.sql = append(side.sql, pgmigrate.WithoutComments(migration.SQL))
	}
	return side
}

func TestServerStepListsBeforeInsertBeforeOtherDecisions(t *testing.T) {
	t.Parallel()
	now := serverStepSide(t, `{"server_commit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","tables":{"workflow_run_launches":{},"unruled":{},"issues":{}},"columns":{"unruled.secret":{"type":"text"},"issues.private_note":{"type":"text"}},"triggers":{"workflow_run_launches.workflow_run_launch_team_lifecycle":{"definition":"CREATE TRIGGER workflow_run_launch_team_lifecycle BEFORE INSERT ON public.workflow_run_launches FOR EACH ROW EXECUTE FUNCTION record_launch_team_lifecycle()"}},"indexes":{"unruled_key":{"table":"unruled","definition":"CREATE INDEX unruled_key ON public.unruled USING btree (secret)","valid":true}}}`,
		pgmigrate.Migration{Name: "20261225214125_launch.up.sql", SQL: "create trigger workflow_run_launch_team_lifecycle\nbefore insert on workflow_run_launches for each row execute function record_launch_team_lifecycle();\ncreate table unruled(secret text);\ncreate index unruled_key on unruled(secret);\nalter table issues add column private_note text;"})
	before := serverStepSide(t, `{"server_commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	step := newServerStep(now, before)
	if len(step.open) == 0 || !strings.HasPrefix(step.open[0], "before-insert-trigger\tworkflow_run_launches.workflow_run_launch_team_lifecycle\t20261225214125_launch.up.sql\t") {
		t.Fatalf("first decision must name the insert overwrite hazard and its migration: %q", step.open)
	}
	for _, want := range []string{"table\tunruled\t20261225214125_launch.up.sql", "column\tissues.private_note\t20261225214125_launch.up.sql", "index\tunruled.unruled_key\t20261225214125_launch.up.sql"} {
		if !strings.Contains(strings.Join(step.open, "\n"), want) {
			t.Errorf("decisions omit %q: %q", want, step.open)
		}
	}
	before.Triggers = maps.Clone(now.Triggers)
	step = newServerStep(now, before)
	if !strings.Contains(strings.Join(step.open, "\n"), "before-insert-trigger\tworkflow_run_launches.workflow_run_launch_team_lifecycle\t") {
		t.Fatal("an unchanged unlisted BEFORE INSERT trigger disappeared")
	}
}

func TestServerStepChecksRecordedAppliedTextsWithoutAddingReplacements(t *testing.T) {
	t.Parallel()
	old := strings.Repeat("1", 64)
	current := strings.Repeat("2", 64)
	m := pgmigrate.Migration{Version: 1, Name: "0001_one.up.sql", Checksum: current, Replaces: []pgmigrate.Identity{{Name: "0001_one.up.sql", Checksum: old}}}
	previous := serverStepSide(t, fmt.Sprintf(`{"migrations":[{"version":1,"name":"0001_one.up.sql","checksum":%q,"applied_checksum":%q}]}`, old, old), pgmigrate.Migration{Version: 1, Name: m.Name, Checksum: old})
	now := serverStepSide(t, `{}`, m)
	step := &serverStep{server: now, previous: previous}
	step.migrationTexts()
	if len(step.open) != 0 || len(step.settled) != 1 || !strings.HasPrefix(step.settled[0], "changed-migration\t0001_one.up.sql\t") {
		t.Fatalf("declared earlier text not accepted: open %q, settled %q", step.open, step.settled)
	}
	now.migrations[0].Replaces = nil
	step = &serverStep{server: now, previous: previous}
	step.migrationTexts()
	if len(step.open) != 1 || !strings.HasPrefix(step.open[0], "refused-migration\t0001_one.up.sql\t") {
		t.Fatalf("undeclared identity not refused by name: %q", step.open)
	}
	now.migrations[0].Replaces = m.Replaces
	previous.Migrations[0].Applied = strings.Repeat("3", 64)
	step = &serverStep{server: now, previous: previous}
	step.migrationTexts()
	if len(step.open) != 1 || !strings.Contains(step.open[0], "text applied under it") {
		t.Fatalf("accepted identity hid an undeclared applied text: %q", step.open)
	}
}

func TestServerStepKeepsGoneRulesAndIgnoresOnlyFunctionComments(t *testing.T) {
	t.Parallel()
	previous := serverStepSide(t, `{"tables":{"issues":{}},"columns":{"issues.title":{"type":"text"}},"triggers":{"issues.changed":{"definition":"CREATE TRIGGER changed AFTER INSERT ON public.issues FOR EACH ROW EXECUTE FUNCTION changed()","function":"changed()","enabled":"O"}},"functions":{"changed()":{"definition":"CREATE FUNCTION changed() RETURNS trigger AS $$ begin -- before\nreturn new; end $$ LANGUAGE plpgsql"}}}`)
	now := serverStepSide(t, `{"tables":{"issues":{}},"triggers":{"issues.changed":{"definition":"CREATE TRIGGER changed AFTER INSERT ON public.issues FOR EACH ROW EXECUTE FUNCTION changed()","function":"changed()","enabled":"O"}},"functions":{"changed()":{"definition":"CREATE FUNCTION changed() RETURNS trigger AS $$ begin return new; end $$ LANGUAGE plpgsql"}}}`,
		pgmigrate.Migration{Name: "0002_drop.up.sql", SQL: "alter table issues drop column title;"})
	step := &serverStep{server: now, previous: previous}
	step.goneRules()
	step.otherTriggers()
	if !strings.Contains(strings.Join(step.open, "\n"), "gone-rule\tissues.title\t0002_drop.up.sql") {
		t.Fatalf("gone column not named with its migration: %q", step.open)
	}
	if strings.Contains(strings.Join(step.open, "\n"), "trigger\tissues.changed") {
		t.Fatalf("comment-only function edit became an open decision: %q", step.open)
	}
	now.Functions["changed()"] = struct {
		Definition string `json:"definition"`
	}{"CREATE FUNCTION changed() RETURNS trigger AS $$ begin perform 'one  two'; return new; end $$ LANGUAGE plpgsql"}
	previous.Functions["changed()"] = struct {
		Definition string `json:"definition"`
	}{"CREATE FUNCTION changed() RETURNS trigger AS $$ begin perform 'one two'; return new; end $$ LANGUAGE plpgsql"}
	step = &serverStep{server: now, previous: previous}
	step.otherTriggers()
	if len(step.open) != 1 || !strings.Contains(step.open[0], "its function changed") {
		t.Fatalf("a changed literal in the trigger's function was not named: %q", step.open)
	}
}

func TestServerStepPublishesOnlyACompleteRepeatableDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := serverStepSide(t, `{"server_commit":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","tables":{"unruled":{}},"columns":{"unruled.secret":{"type":"text"}},"migrations":[{"version":1,"name":"0001_one.up.sql","checksum":"checksum"}]}`)
	before := serverStepSide(t, `{"server_commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	if err := os.WriteFile(filepath.Join(now.fixture, "search-items.json"), []byte("worker rows\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	build := []byte("    embedsrcs = [\n        \"copy-ledger-aaaaaaaaa.json\",\n        \"copy-ledger-fffffffff.json\",\n    ],\n")
	var first map[string][]byte
	for _, name := range []string{"first", "second"} {
		step := newServerStep(now, before)
		files, err := step.files(build)
		if err != nil || len(step.open) == 0 {
			t.Fatalf("open decisions must still produce every file: %d, %v", len(step.open), err)
		}
		for _, path := range []string{"report.txt", "SHA256SUMS", "tree/packages/envoy/loadtest/BUILD.bazel", "tree/packages/envoy/loadtest/copy-ledger-bbbbbbbbb.json", "tree/packages/envoy/loadtest/testdata/fillcompat/bbbbbbb/refusals.txt", "tree/packages/envoy/loadtest/testdata/fillcompat/bbbbbbb/search-items.json"} {
			if _, exists := files[path]; !exists {
				t.Errorf("output omits %s", path)
			}
		}
		for _, path := range slices.Sorted(maps.Keys(files)) {
			if path != "SHA256SUMS" && !strings.Contains(string(files["SHA256SUMS"]), fmt.Sprintf("%x  %s\n", sha256.Sum256(files[path]), path)) {
				t.Errorf("checksum list omits %s", path)
			}
		}
		if first != nil && !maps.EqualFunc(first, files, bytes.Equal) {
			t.Fatal("the second run changed output bytes")
		}
		first = files
		out := filepath.Join(root, name)
		if err := publishDirectory(out, files); err != nil {
			t.Fatal(err)
		}
		if err := publishDirectory(out, files); err == nil {
			t.Fatal("existing directory was replaced")
		}
		content, err := os.ReadFile(filepath.Join(out, "report.txt"))
		if err != nil || !strings.HasPrefix(string(content), "server bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb against aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:") {
			t.Fatalf("report identity: %s, %v", content, err)
		}
	}
	out := filepath.Join(root, "unfinished")
	if err := publishDirectory(out, map[string][]byte{"file": []byte("one"), "file/child": []byte("two")}); err == nil {
		t.Fatal("a directory with a file/directory collision was published")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("unfinished run published a directory: %v", err)
	}
}

func TestServerStepCommandWritesWithExitThreeAndRefusesWrongInput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = root
		cmd.Env = slices.DeleteFunc(os.Environ(), func(value string) bool {
			return strings.HasPrefix(value, "GIT_INDEX_FILE=") || strings.HasPrefix(value, "GIT_DIR=") || strings.HasPrefix(value, "GIT_WORK_TREE=")
		})
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, raw)
		}
		return strings.TrimSpace(string(raw))
	}
	write := func(path, value string) {
		t.Helper()
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write(serverStepMigrationsDir+"/0001_init.up.sql", "create table unruled(secret text);")
	git("add", ".")
	git("commit", "-qm", "before")
	previous := git("rev-parse", "HEAD")
	write(serverStepMigrationsDir+"/0002_next.up.sql", "alter table unruled add column more text;")
	git("add", ".")
	git("commit", "-qm", "after")
	server := git("rev-parse", "HEAD")
	write(serverStepLoadtestDir+"/BUILD.bazel", "    embedsrcs = [\n        \"copy-ledger-aaaaaaaaa.json\",\n    ],\n")
	for _, commit := range []string{server, previous} {
		catalog := fmt.Sprintf(`{"server_commit":%q,"tables":{"unruled":{}},"columns":{"unruled.secret":{"type":"text"}},"migrations":[{"version":1,"name":"0001_init.up.sql","checksum":"checksum"}],"indexes":{"unruled_key":{"table":"unruled","definition":"CREATE INDEX unruled_key ON public.unruled(secret)","valid":true}}}`, commit)
		write("fixtures/"+commit[:7]+"/catalog.json", catalog)
		write("fixtures/"+commit[:7]+"/search-items.json", "[]\n")
	}
	out := filepath.Join(root, "out")
	var stdout, stderr bytes.Buffer
	args := []string{"server-step", "-root", root, "-server", server, "-previous", previous, "-fixtures", filepath.Join(root, "fixtures"), "-out", out}
	code, _ := runLoadgen(args, &stdout, &stderr)
	if code != 3 {
		t.Fatalf("complete open run: exit %d: %s", code, &stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "SHA256SUMS")); err != nil {
		t.Fatal(err)
	}
	args[4] = "wrong"
	args[len(args)-1] = filepath.Join(root, "wrong")
	code, _ = runLoadgen(args, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("wrong input: exit %d: %s", code, &stderr)
	}
	if _, err := os.Stat(args[len(args)-1]); !os.IsNotExist(err) {
		t.Fatalf("wrong input published output: %v", err)
	}
}

// loadgen copy -image-migrated refuses a dump whose migrations no ledger lists, so a tree with a new
// migration needs the ledger of the server that runs it.
func TestACopyLedgerListsThisTreesMigrations(t *testing.T) {
	migrations, err := pgmigrate.LoadBuilt(store.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var want []copySchemaMigration
	for _, migration := range migrations {
		recorded := migration.RecordedIdentity()
		want = append(want, copySchemaMigration{Version: int64(migration.Version), Name: recorded.Name, Checksum: recorded.Checksum})
	}
	ledgers, err := supportedCopyLedgers()
	if err != nil {
		t.Fatal(err)
	}
	var failures []string
	for _, ledger := range ledgers {
		differences := copyLedgerDifferences(want, ledger.Migrations)
		if len(differences) == 0 {
			return
		}
		failures = append(failures, ledger.ServerCommit+": "+strings.Join(differences, "; "))
	}
	t.Fatalf("no copy-ledger-*.json lists the %d migrations of this tree: write the served commit's with testdata/fillcompat/server-step.sh:\n%s", len(want), strings.Join(failures, "\n"))
}
