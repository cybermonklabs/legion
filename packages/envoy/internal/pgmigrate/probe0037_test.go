package pgmigrate

import (
	"os"
	"testing"
)

// TestProbe0037WhichDatabasesBoot is a measurement probe for INFRA-10246, not a proposal. It loads
// each candidate text of broker migration 0037 as the image's file and runs Reconcile, the judgment
// a broker start makes before it applies anything, against the rows a database can hold.
func TestProbe0037WhichDatabasesBoot(t *testing.T) {
	const name = "0037_pod_carry_launcher.up.sql"
	const old = "9382607793b735d7910f78bf00df2af1568a2d2a2eb231a7a5f868bc0e686f56"
	const cur = "bdd3721402b7e470b9a633b359484aac89289a72c8380dc9edef9044dd8b3769"
	read := func(candidate string) string {
		text, err := os.ReadFile("testdata/probe0037/" + candidate + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	load := func(candidate string, texts EarlierTexts) Migration {
		set := loadSet(t, map[string]string{name: read(candidate)})
		if err := RecordEarlierTexts(set, texts); err != nil {
			t.Fatalf("candidate %s: RecordEarlierTexts: %v", candidate, err)
		}
		return set[0]
	}
	rows := []struct {
		db  string
		row Recorded
	}{
		{"recorded 9382607 (applied before 17:17Z)", Recorded{Version: 37, Identity: Identity{Name: name, Checksum: old}, Applied: old}},
		{"recorded bdd37214 (applied from a build after 17:17Z)", Recorded{Version: 37, Identity: Identity{Name: name, Checksum: cur}, Applied: cur}},
	}
	releases := []struct {
		name string
		file Migration
	}{
		{"a pre-#16529 release (file 9382607)", load("A", EarlierTexts{})},
		{"a release built from main after 17:17Z (file bdd37214)", load("CUR", EarlierTexts{})},
	}
	if releases[0].file.Checksum != old || releases[1].file.Checksum != cur {
		t.Fatalf("the release files are %s and %s, want %s and %s", releases[0].file.Checksum, releases[1].file.Checksum, old, cur)
	}
	verdict := func(err error) string {
		if err == nil {
			return "BOOTS"
		}
		return "REFUSED: " + err.Error()
	}
	for _, c := range []struct {
		label, candidate string
		texts            EarlierTexts
	}{
		{"CUR (main today)", "CUR", EarlierTexts{}},
		{"A (pre-#16529 bytes)", "A", EarlierTexts{}},
		{"B ([9382607, bdd37214])", "B", EarlierTexts{}},
		{"B ([9382607, bdd37214]) + EarlierTexts 37=9382607", "B", EarlierTexts{Versions: map[int]string{37: old}}},
		{"C ([bdd37214, 9382607])", "C", EarlierTexts{}},
		{"C ([bdd37214, 9382607]) + EarlierTexts 37=bdd37214", "C", EarlierTexts{Versions: map[int]string{37: cur}}},
	} {
		m := load(c.candidate, c.texts)
		set := []Migration{m}
		t.Logf("PROBE %s: file sha256:%s, replaces %v", c.label, m.Checksum, m.Replaces)
		for _, r := range rows {
			_, err := Reconcile(set, []Recorded{r.row})
			t.Logf("PROBE %s | db %s | %s", c.label, r.db, verdict(err))
		}
		_, err := Reconcile(set, nil)
		t.Logf("PROBE %s | db fresh, first start (no row of version 37) | %s", c.label, verdict(err))
		fresh := Recorded{Version: 37, Identity: m.RecordedIdentity(), Applied: m.AppliedChecksum()}
		_, err = Reconcile(set, []Recorded{fresh})
		t.Logf("PROBE %s | db fresh, records %s applied %s; its next start | %s", c.label, fresh.Identity, fresh.Applied, verdict(err))
		for _, rel := range releases {
			_, err := Reconcile([]Migration{rel.file}, []Recorded{fresh})
			t.Logf("PROBE %s | db fresh, rolled back to %s | %s", c.label, rel.name, verdict(err))
		}
	}

	// Controls: the instrument must refuse what main refuses today and accept what it accepts.
	if _, err := Reconcile([]Migration{releases[1].file}, []Recorded{rows[0].row}); err == nil {
		t.Errorf("control: main's file accepted a database that recorded 9382607; want the refusal main gives today")
	}
	if _, err := Reconcile([]Migration{releases[0].file}, []Recorded{rows[0].row}); err != nil {
		t.Errorf("control: the pre-#16529 file refused its own row: %v", err)
	}
}
