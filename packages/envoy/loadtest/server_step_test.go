package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestServerStepListsBeforeInsertBeforeOtherDecisions(t *testing.T) {
	t.Parallel()
	catalog := serverStepCatalog{
		ServerCommit: strings.Repeat("b", 40),
		Tables: map[string]serverStepTable{"workflow_run_launches": {}, "unruled": {}},
		Columns: map[string]serverStepColumn{"unruled.secret": {Type: "text"}},
		Triggers: map[string]serverStepTrigger{
			"workflow_run_launches.workflow_run_launch_team_lifecycle": {
				Definition: "CREATE TRIGGER workflow_run_launch_team_lifecycle BEFORE INSERT ON public.workflow_run_launches FOR EACH ROW EXECUTE FUNCTION record_launch_team_lifecycle()",
			},
		},
		Indexes: map[string]json.RawMessage{"unruled_key": json.RawMessage(`{"definition":"CREATE INDEX unruled_key ON public.unruled USING btree (secret)"}`)},
	}
	migrations := []pgmigrate.Migration{{Name: "20261225214125_launch.up.sql", SQL: "create trigger workflow_run_launch_team_lifecycle\nbefore insert on workflow_run_launches for each row execute function record_launch_team_lifecycle();\ncreate table unruled(secret text);\ncreate index unruled_key on unruled(secret);"}}
	lines := serverStepDecisions(catalog, serverStepCatalog{ServerCommit: strings.Repeat("a", 40)}, migrations)
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "BEFORE_INSERT\tworkflow_run_launches.workflow_run_launch_team_lifecycle\t") {
		t.Fatalf("first decision must name the insert overwrite hazard: %q", lines)
	}
	for _, want := range []string{"20261225214125_launch.up.sql:1", "TABLE\tunruled\t", "INDEX\tunruled_key\t"} {
		if !strings.Contains(strings.Join(lines, "\n"), want) {
			t.Errorf("decisions omit %q: %q", want, lines)
		}
	}
}

func TestServerStepChecksRecordedAppliedTextsWithoutAddingReplacements(t *testing.T) {
	t.Parallel()
	old := strings.Repeat("1", 64)
	current := strings.Repeat("2", 64)
	m := pgmigrate.Migration{Version: 1, Name: "0001_one.up.sql", Checksum: current, Replaces: []pgmigrate.Identity{{Name: "0001_one.up.sql", Checksum: old}}}
	previous := serverStepCatalog{Migrations: []serverStepMigration{{Version: 1, Name: m.Name, Checksum: old, AppliedChecksum: old}}}
	lines, refused := serverStepMigrationChanges(previous, []pgmigrate.Migration{{Version: 1, Name: m.Name, Checksum: old}}, []pgmigrate.Migration{m})
	if refused != 0 || len(lines) != 1 || !strings.HasPrefix(lines[0], "ACCEPTED\t0001_one.up.sql\t") {
		t.Fatalf("declared earlier text not accepted: %q, refused %d", lines, refused)
	}
	m.Replaces = nil
	lines, refused = serverStepMigrationChanges(previous, []pgmigrate.Migration{{Version: 1, Name: m.Name, Checksum: old}}, []pgmigrate.Migration{m})
	if refused != 1 || len(lines) != 1 || !strings.HasPrefix(lines[0], "REFUSED\t0001_one.up.sql\t") {
		t.Fatalf("undeclared text not refused by name: %q, refused %d", lines, refused)
	}
}

func TestServerStepPublishesOnlyACompleteRepeatableDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inputs := filepath.Join(root, "input")
	if err := os.Mkdir(inputs, 0755); err != nil { t.Fatal(err) }
	commit := strings.Repeat("b", 40)
	catalog := serverStepCatalog{ServerCommit: commit, Tables: map[string]serverStepTable{"unruled": {}}, Columns: map[string]serverStepColumn{"unruled.secret": {Type: "text"}}, Migrations: []serverStepMigration{{Version: 1, Name: "0001_one.up.sql", Checksum: strings.Repeat("1", 64)}}}
	for _, name := range serverStepFixtureFiles {
		if err := os.WriteFile(filepath.Join(inputs, name), []byte("fixture "+name+"\n"), 0644); err != nil { t.Fatal(err) }
	}
	var first []byte
	for _, name := range []string{"first", "second"} {
		out := filepath.Join(root, name)
		count, err := writeServerStep(out, inputs, catalog, serverStepCatalog{ServerCommit: strings.Repeat("a", 40)}, nil, nil)
		if err != nil || count == 0 { t.Fatalf("open decisions must still publish: %d, %v", count, err) }
		sums, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
		if err != nil { t.Fatal(err) }
		if first != nil && string(first) != string(sums) { t.Fatalf("repeat changed output checksums:\n%s\n%s", first, sums) }
		first = sums
		report, err := os.ReadFile(filepath.Join(out, "report.txt"))
		if err != nil || !strings.HasPrefix(string(report), "server "+commit+" previous "+strings.Repeat("a", 40)+"\n") { t.Fatalf("report identity: %s, %v", report, err) }
	}
	if err := os.Remove(filepath.Join(inputs, "search-items.json")); err != nil { t.Fatal(err) }
	out := filepath.Join(root, "unfinished")
	if _, err := writeServerStep(out, inputs, catalog, serverStepCatalog{}, nil, nil); err == nil { t.Fatal("missing worker rows accepted") }
	if _, err := os.Stat(out); !os.IsNotExist(err) { t.Fatalf("unfinished run published a directory: %v", err) }
}
