package pgmigrate

import (
	"strings"
	"testing"
)

// A runner records, as the text it applied, the earlier text a store names for an edited file.
// Under FirstText, a file that declares replaces lines records its first text: a comment edit of a
// shipped file then records what the release before the edit records, and that release boots on a
// database the edit's runner created from empty; the edit's own text, as a runner recorded it
// before, is the control the release refuses. A file whose statements differ from its first text
// is listed with its own checksum, and records it, so the release before that edit still refuses
// such a database, whose schema its text did not make. A listed later text of a chain is recorded
// as listed. A file with no replaces line records its own text. Without FirstText, an unlisted
// file records its own text too.
func TestRecordEarlierTextsRecordsTheTextAStoreNamesForAnEditedFile(t *testing.T) {
	t.Parallel()
	first := "-- Creates second.\ncreate table second (id integer);\n"
	firstID := Identity{Name: "0002_second.up.sql", Checksum: sha256Hex(first)}
	commentEdit := "-- Creates second, whose rows each name one thing.\n-- replaces: " + firstID.String() + "\ncreate table second (id integer);\n"
	before := "create table third (id integer);\n"
	beforeID := Identity{Name: "0003_third.up.sql", Checksum: sha256Hex(before)}
	statementEdit := "-- replaces: " + beforeID.String() + "\ncreate table third (id bigint);\n"
	chainFirst := "create table fourth (id integer);\n"
	chainFirstID := Identity{Name: "0004_fourth.up.sql", Checksum: sha256Hex(chainFirst)}
	chainSecond := "-- replaces: " + chainFirstID.String() + "\ncreate table fourth (id integer, name text);\n"
	chainSecondID := Identity{Name: "0004_fourth.up.sql", Checksum: sha256Hex(chainSecond)}
	chainComment := "-- replaces: " + chainFirstID.String() + "\n-- replaces: " + chainSecondID.String() + "\n-- Adds a name.\ncreate table fourth (id integer, name text);\n"
	files := map[string]string{
		"0001_first.up.sql":  "create table first (id integer);\n",
		"0002_second.up.sql": commentEdit,
		"0003_third.up.sql":  statementEdit,
		"0004_fourth.up.sql": chainComment,
	}
	texts := EarlierTexts{FirstText: true, Versions: map[int]string{3: sha256Hex(statementEdit), 4: chainSecondID.Checksum}}
	set := loadSet(t, files)
	if err := RecordEarlierTexts(set, texts); err != nil {
		t.Fatalf("RecordEarlierTexts: %v", err)
	}
	want := map[int]string{1: sha256Hex(files["0001_first.up.sql"]), 2: firstID.Checksum, 3: sha256Hex(statementEdit), 4: chainSecondID.Checksum}
	for _, m := range set {
		if got := m.AppliedChecksum(); got != want[m.Version] {
			t.Errorf("version %d records the applied text %s, want %s", m.Version, got, want[m.Version])
		}
	}

	// The releases before each edit, judging the rows the edit's runner writes on an empty database.
	recorded := func(m Migration) Recorded {
		return Recorded{Version: m.Version, Identity: m.RecordedIdentity(), Applied: m.AppliedChecksum()}
	}
	releaseOfSecond := loadSet(t, map[string]string{"0002_second.up.sql": first})
	if _, err := Reconcile(releaseOfSecond, []Recorded{recorded(set[1])}); err != nil {
		t.Errorf("the release before the comment edit refuses the row the edit's runner records: %v", err)
	}
	ownText := Recorded{Version: 2, Identity: set[1].RecordedIdentity(), Applied: set[1].Checksum}
	if _, err := Reconcile(releaseOfSecond, []Recorded{ownText}); err == nil || !strings.Contains(err.Error(), "the text applied under it has sha256 "+set[1].Checksum) {
		t.Errorf("control: the release before the comment edit judged the edit's own text as %v; want it refused", err)
	}
	releaseOfThird := loadSet(t, map[string]string{"0003_third.up.sql": before})
	if _, err := Reconcile(releaseOfThird, []Recorded{recorded(set[2])}); err == nil || !strings.Contains(err.Error(), "the text applied under it has sha256 "+sha256Hex(statementEdit)) {
		t.Errorf("the release before the statement edit judged the row its runner records as %v; want the edit's own text refused", err)
	}
	releaseOfFourth := loadSet(t, map[string]string{"0004_fourth.up.sql": chainSecond})
	if _, err := Reconcile(releaseOfFourth, []Recorded{recorded(set[3])}); err != nil {
		t.Errorf("the release of the chain's second text refuses the row the comment edit's runner records: %v", err)
	}
	// Each file still accepts each row the others record of it: its own text and each it names.
	for _, m := range set {
		if _, err := Reconcile(set, []Recorded{recorded(m), {Version: m.Version, Identity: m.RecordedIdentity(), Applied: m.Checksum}}); err != nil {
			t.Errorf("version %d refuses a row of its own set: %v", m.Version, err)
		}
	}

	t.Run("without FirstText an unlisted file records its own text", func(t *testing.T) {
		t.Parallel()
		set := loadSet(t, files)
		if err := RecordEarlierTexts(set, EarlierTexts{Versions: map[int]string{4: chainSecondID.Checksum}}); err != nil {
			t.Fatalf("RecordEarlierTexts: %v", err)
		}
		if got := set[1].AppliedChecksum(); got != set[1].Checksum {
			t.Errorf("version 2 records %s, want its own text %s", got, set[1].Checksum)
		}
		if got := set[3].AppliedChecksum(); got != chainSecondID.Checksum {
			t.Errorf("version 4 records %s, want the listed %s", got, chainSecondID.Checksum)
		}
	})
}

// A listed version the set holds no file of, and a listed checksum the file neither is nor names,
// are refused, each named: a runner would record a text no build of the version accepts. The
// control is the same list naming the file's replaces line.
func TestRecordEarlierTextsRefusesAnEntryNoFileAccepts(t *testing.T) {
	t.Parallel()
	first := "create table second (id integer);\n"
	files := map[string]string{"0002_second.up.sql": "-- replaces: 0002_second.up.sql sha256:" + sha256Hex(first) + "\n" + first}
	other := strings.Repeat("e", 64)
	err := RecordEarlierTexts(loadSet(t, files), EarlierTexts{Versions: map[int]string{2: other, 9: sha256Hex(first)}})
	for _, want := range []string{
		"version 2 is to record the applied text sha256:" + other + ", which 0002_second.up.sql sha256:",
		"version 9 is to record an earlier applied text, and the set holds no file of it",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RecordEarlierTexts = %v, want a refusal saying %q", err, want)
		}
	}
	if err := RecordEarlierTexts(loadSet(t, files), EarlierTexts{Versions: map[int]string{2: sha256Hex(first)}}); err != nil {
		t.Errorf("control: RecordEarlierTexts refused the file's own replaces line: %v", err)
	}
}
