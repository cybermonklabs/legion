package pgmigrate

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// loadSet is the set Load gives of files, each name a file of the migrations directory and each
// value its text.
func loadSet(t *testing.T, files map[string]string) []Migration {
	t.Helper()
	set := fstest.MapFS{}
	for name, text := range files {
		set["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	migrations, err := Load(set, "migrations")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return migrations
}

// checkEdits runs CheckEdits under rule on base and head and requires the refusal count, the
// unchanged and the accepted count, and that the report says each of refused. It answers the
// report.
func checkEdits(t *testing.T, rule EditRule, base, head map[string]string, unchanged, declared int, refused ...string) string {
	t.Helper()
	check := CheckEdits("dispatch", rule, loadSet(t, base), loadSet(t, head))
	var report strings.Builder
	check.Write(&report)
	t.Logf("report:\n%s", report.String())
	refusals := 0
	if len(refused) > 0 {
		refusals = 1
	}
	if check.Compared != len(base) || check.Unchanged != unchanged || check.Declared != declared || len(check.Refusals) != refusals {
		t.Errorf("compared %d, unchanged %d, declared %d, refusals %v; want %d, %d, %d and %d refusal(s)",
			check.Compared, check.Unchanged, check.Declared, check.Refusals, len(base), unchanged, declared, refusals)
	}
	for _, want := range refused {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report = %q, want it to say %q", report.String(), want)
		}
	}
	return report.String()
}

// CheckEdits compares each file a base holds with the head's file of its version. The control is
// a head whose files are the base's own, which compares every file and refuses none. A
// comment-only edit, a rename and a deleted file are each refused alone, naming both identities
// and the line to put first; the same edit or rename with that line is accepted. The statement
// rule refuses the comment-only edit with no line as the replaces rule does: a comment is prose.
func TestCheckEditsRefusesAnEditOfAFileTheBaseHoldsThatDeclaresNothing(t *testing.T) {
	t.Parallel()
	const first, second = "create table first (id integer)", "create table second (id integer)"
	base := map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second}
	baseSecond := Identity{Name: "0002_second.up.sql", Checksum: sha256Hex(second)}
	declares := "\n-- replaces: " + baseSecond.String() + "\n"
	for name, tc := range map[string]struct {
		rule      EditRule
		head      map[string]string
		refused   []string
		unchanged int
		declared  int
	}{
		"control: the base's own files": {head: map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second, "0003_third.up.sql": "select 3"}, unchanged: 2},
		"a comment-only edit": {head: map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second + "\n-- a comment\n"}, unchanged: 1,
			refused: []string{"0002_second.up.sql is 0002_second.up.sql sha256:", "records version 2 as " + baseSecond.String(), "make this line its first replaces line, before any other: -- replaces: " + baseSecond.String()}},
		"a rename": {head: map[string]string{"0001_first.up.sql": first, "0002_renamed.up.sql": second}, unchanged: 1,
			refused: []string{"0002_renamed.up.sql is 0002_renamed.up.sql sha256:", "records version 2 as " + baseSecond.String()}},
		"a deleted file": {head: map[string]string{"0001_first.up.sql": first}, unchanged: 1,
			refused: []string{"the base holds " + baseSecond.String() + " and this head has no migration of version 2"}},
		"an edit that declares the base":  {head: map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second + "\n-- a comment" + declares}, unchanged: 1, declared: 1},
		"a rename that declares the base": {head: map[string]string{"0001_first.up.sql": first, "0002_renamed.up.sql": second + declares}, unchanged: 1, declared: 1},
		"a comment-only edit under the statement rule": {rule: StatementRule, head: map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second + "\n-- a comment\n"}, unchanged: 1,
			refused: []string{"records version 2 as " + baseSecond.String(), "make this line its first replaces line, before any other: -- replaces: " + baseSecond.String()}},
	} {
		t.Run(name, func(t *testing.T) {
			checkEdits(t, tc.rule, base, tc.head, tc.unchanged, tc.declared, tc.refused...)
		})
	}
	t.Run("a base that holds no migration compares nothing and says so", func(t *testing.T) {
		check := CheckEdits("broker", ReplacesRule, nil, nil)
		var report strings.Builder
		check.Write(&report)
		if check.Compared != 0 || !strings.Contains(report.String(), "NOTHING COMPARED") {
			t.Errorf("report = %q; want NOTHING COMPARED", report.String())
		}
	})
}

// A head that adds a baseline and keeps every file it covers changes no landed file, so the
// statement rule compares each and refuses none: the baseline is a file the base lacks.
func TestCheckEditsAcceptsAnAddedBaselineThatKeepsItsFiles(t *testing.T) {
	t.Parallel()
	covers := coveredRecords(loadSet(t, craftedOrdinary()), 1, 2, 3)
	checkEdits(t, StatementRule, craftedOrdinary(), withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "select 1;\n")), 3, 0)
}

// A head that deletes a file a landed baseline covers is refused as any deleted landed file is: a
// database may have applied it, and the baseline names it. Load refuses such a head too, since the
// baseline's covered file is missing; the comparison is held here on the sets as the base loaded
// them, the head's without that file.
func TestCheckEditsRefusesTheRemovalOfACoveredFile(t *testing.T) {
	t.Parallel()
	covers := coveredRecords(loadSet(t, craftedOrdinary()), 1, 2, 3)
	files := withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "select 1;\n"))
	base := loadSet(t, files)
	head := slices.DeleteFunc(slices.Clone(base), func(m Migration) bool { return m.Version == 3 })
	check := CheckEdits("dispatch", StatementRule, base, head)
	var report strings.Builder
	check.Write(&report)
	if want := "the base holds 0003_c.up.sql sha256:" + sha256Hex(craftedC) + " and this head has no migration of version 3"; len(check.Refusals) != 1 || !strings.Contains(report.String(), want) {
		t.Errorf("report = %q; want one refusal saying %q", report.String(), want)
	}
	if _, err := Load(mapFS(withFile(files, "0003_c.up.sql", "")), "migrations"); err == nil || !strings.Contains(err.Error(), "the set holds no file of version 3") {
		t.Errorf("Load of the head = %v, want the refusal of the baseline's missing covered file", err)
	}
}

// A base whose file already declares a replaces line. A database the base migrated records the
// first identity, and, where it applied the file, the base's own text. A second edit that keeps
// the base's line first and adds one naming the base's text is accepted. One that drops the base's
// line, or puts it after another, changes what a runner records, and one that keeps it first but
// names no text of the base's refuses a database that applied the base's file: each is refused,
// and the message says which line comes first. A revert to the original text is refused for the
// same reason: a database that applied the base's edit holds that text. The control is the base's
// own file. The second edit changes a comment alone, so the statement rule accepts it with the
// chain kept, as the replaces rule does.
func TestCheckEditsHoldsTheFirstReplacesLineOfAChain(t *testing.T) {
	t.Parallel()
	const original, firstEdit = "create table second (id integer)", "create table second (id integer, note text)"
	originalIdentity := Identity{Name: "0002_second.up.sql", Checksum: sha256Hex(original)}
	baseText := firstEdit + "\n-- replaces: " + originalIdentity.String() + "\n"
	baseIdentity := Identity{Name: "0002_second.up.sql", Checksum: sha256Hex(baseText)}
	secondEdit := firstEdit + "\n-- a second edit\n"
	base := map[string]string{"0002_second.up.sql": baseText}
	for name, tc := range map[string]struct {
		rule     EditRule
		head     string
		declared int
		refused  string
	}{
		"control: the base's own file":                      {head: baseText},
		"the chain kept in order":                           {head: secondEdit + "-- replaces: " + originalIdentity.String() + "\n-- replaces: " + baseIdentity.String() + "\n", declared: 1},
		"the base's first line dropped":                     {head: secondEdit + "-- replaces: " + baseIdentity.String() + "\n", refused: "make this line its first replaces line, before any other: -- replaces: " + originalIdentity.String()},
		"the base's first line put after":                   {head: secondEdit + "-- replaces: " + baseIdentity.String() + "\n-- replaces: " + originalIdentity.String() + "\n", refused: "records version 2 as " + originalIdentity.String()},
		"the base's own text not named":                     {head: secondEdit + "-- replaces: " + originalIdentity.String() + "\n", refused: "may have applied the base's text of version 2, " + baseIdentity.String() + ", which this head's file does not accept"},
		"a revert to the original text":                     {head: original, refused: "add these two lines, in this order: -- replaces: " + originalIdentity.String() + " and -- replaces: " + baseIdentity.String()},
		"the chain kept in order, under the statement rule": {rule: StatementRule, head: secondEdit + "-- replaces: " + originalIdentity.String() + "\n-- replaces: " + baseIdentity.String() + "\n", declared: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var refused []string
			if tc.refused != "" {
				refused = append(refused, tc.refused)
			}
			unchanged := 0
			if tc.head == baseText {
				unchanged = 1
			}
			checkEdits(t, tc.rule, base, map[string]string{"0002_second.up.sql": tc.head}, unchanged, tc.declared, refused...)
		})
	}
}

// A third edit of a file. The version shipped as original; the first edit declares it, and the
// base, the second edit, declares both. A head must begin its replaces lines with the base's, in
// their order, then the base file's own identity, name and checksum both. A database the first
// edit's release created from empty records the version's first identity and the first edit's
// text, and the base accepts it; a head that drops the first edit's line refuses it at its next
// boot. A database whose row records the base file's own identity, as the base accepts, is refused
// by a head that names the base's text only under another file name. CheckEdits refuses both heads,
// naming the line, and accepts one that keeps every line, which Reconcile accepts on both rows: on
// each row CheckEdits judges the head as Reconcile judges that database under it. A head that moves
// a line, a revert to the first edit's text and a head that puts another line before the base's own
// refuse no database, since Reconcile reads the lines as a set, but every edit keeps the lines
// before it in their order (Migration.RecordedIdentity), so CheckEdits refuses them too, naming
// the line. Each refusal gives the lines to begin with. The third edit changes a comment alone, so
// the statement rule refuses it for the line it drops, as the replaces rule does.
func TestCheckEditsHoldsEveryReplacesLineOfTheBase(t *testing.T) {
	t.Parallel()
	const name = "0002_second.up.sql"
	declares := func(lines ...Identity) string {
		var text strings.Builder
		for _, line := range lines {
			text.WriteString("-- replaces: " + line.String() + "\n")
		}
		return text.String()
	}
	originalIdentity := Identity{Name: name, Checksum: sha256Hex("create table second (id integer)")}
	firstEdit := "create table second (id integer, note text)\n" + declares(originalIdentity)
	firstEditIdentity := Identity{Name: name, Checksum: sha256Hex(firstEdit)}
	baseText := "create table second (id integer, note text, at timestamptz)\n" + declares(originalIdentity, firstEditIdentity)
	baseIdentity := Identity{Name: name, Checksum: sha256Hex(baseText)}
	thirdEdit := "create table second (id integer, note text, at timestamptz)\n-- a third edit\n"
	kept := thirdEdit + declares(originalIdentity, firstEditIdentity, baseIdentity)
	base := map[string]string{name: baseText}
	firstEditRow := Recorded{Version: 2, Identity: originalIdentity, Applied: firstEditIdentity.Checksum}
	baseRow := Recorded{Version: 2, Identity: baseIdentity, Applied: baseIdentity.Checksum}
	for _, row := range []Recorded{firstEditRow, baseRow} {
		if _, err := Reconcile(loadSet(t, base), []Recorded{row}); err != nil {
			t.Fatalf("the base's Reconcile of %+v = %v; want it accepted", row, err)
		}
	}
	keep := "make its first replaces lines these, in this order: -- replaces: " + originalIdentity.String() + ", -- replaces: " + firstEditIdentity.String() + " and -- replaces: " + baseIdentity.String()
	isHead := func(head string) string { return name + " is " + name + " sha256:" + sha256Hex(head) }
	dropped := thirdEdit + declares(originalIdentity, baseIdentity)
	elsewhere := thirdEdit + declares(originalIdentity, firstEditIdentity, Identity{Name: "0002_different.up.sql", Checksum: baseIdentity.Checksum})
	for rowName, tc := range map[string]struct {
		rule    EditRule
		head    string
		row     Recorded
		refused []string
	}{
		"the first edit's line dropped":                                     {head: dropped, row: firstEditRow, refused: []string{isHead(dropped), "drops the base's replaces line -- replaces: " + firstEditIdentity.String(), keep}},
		"the first edit's line dropped, under the statement rule":           {rule: StatementRule, head: dropped, row: firstEditRow, refused: []string{isHead(dropped), "drops the base's replaces line -- replaces: " + firstEditIdentity.String(), keep}},
		"every line of the base kept, in its order":                         {head: kept, row: firstEditRow},
		"the base's own text named under another file name":                 {head: elsewhere, row: baseRow, refused: []string{isHead(elsewhere), "names the text of the base's own identity -- replaces: " + baseIdentity.String() + " only under another file name", keep}},
		"every line of the base kept, against a row of the base's identity": {head: kept, row: baseRow},
	} {
		t.Run(rowName, func(t *testing.T) {
			declared := 1
			if len(tc.refused) > 0 {
				declared = 0
			}
			checkEdits(t, tc.rule, base, map[string]string{name: tc.head}, 0, declared, tc.refused...)
			if _, err := Reconcile(loadSet(t, map[string]string{name: tc.head}), []Recorded{tc.row}); (err != nil) != (len(tc.refused) > 0) {
				t.Errorf("the head's Reconcile of %+v = %v; want refused %t, as CheckEdits judges the head", tc.row, err, len(tc.refused) > 0)
			}
		})
	}
	outOfPlace := func(what string, line Identity) string {
		return "does not keep " + what + " -- replaces: " + line.String() + " at its place in the base's order"
	}
	for rowName, tc := range map[string]struct {
		head, refused string
	}{
		"the first edit's line moved after the base's":    {head: thirdEdit + declares(originalIdentity, baseIdentity, firstEditIdentity), refused: outOfPlace("the base's replaces line", firstEditIdentity)},
		"a revert to the first edit's text":               {head: firstEdit, refused: outOfPlace("the base's replaces line", firstEditIdentity)},
		"another line put before the base's own identity": {head: thirdEdit + declares(originalIdentity, firstEditIdentity, Identity{Name: name, Checksum: sha256Hex("another text")}, baseIdentity), refused: outOfPlace("the base's own identity", baseIdentity)},
	} {
		t.Run(rowName, func(t *testing.T) {
			checkEdits(t, ReplacesRule, base, map[string]string{name: tc.head}, 0, 0, tc.refused, keep)
		})
	}
}

// requireNoReplacesLine requires report, a check's report under the statement rule, to offer no
// replaces line: no replaces line mends a change of a statement or a directive line.
func requireNoReplacesLine(t *testing.T, report string) {
	t.Helper()
	if strings.Contains(report, "-- replaces:") {
		t.Errorf("report = %q; want no -- replaces: line in it, since no replaces line mends a changed statement", report)
	}
}

// A landed migration of Dispatch's store does not change: under the statement rule a head file
// that changes one of its statements is refused, also with the base's chain of replaces lines,
// since a database that applied the base's text keeps what that text made while a fresh database
// applies the head's. A changed word, a keyword in capitals (no case is folded), a changed string
// literal, a changed quoted identifier, an added statement and a removed one are each refused,
// naming the file, the line and the two tokens, or the one a side lacks, and asking for a new
// migration, with no replaces line offered. The changed word with no replaces line meets that
// refusal too, not the chain's. The control is the base's own file.
func TestAChangedStatementOfALandedMigrationIsRefused(t *testing.T) {
	t.Parallel()
	const name = "0002_second.up.sql"
	const baseText = "create table \"Second\" (id integer, note text);\ninsert into \"Second\" (id, note) values (1, 'one');\n"
	declares := "-- replaces: " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String() + "\n"
	base := map[string]string{name: baseText}
	changedWord := `its line 1 has the token "bigint" where the base's line 1 has "integer"`
	for rowName, tc := range map[string]struct{ head, difference string }{
		"control: the base's own file":              {head: baseText},
		"a changed word with the base's chain kept": {head: strings.Replace(baseText, "integer", "bigint", 1) + declares, difference: changedWord},
		"a changed word with no replaces line":      {head: strings.Replace(baseText, "integer", "bigint", 1), difference: changedWord},
		"a keyword in capitals":                     {head: strings.Replace(baseText, "create table", "CREATE TABLE", 1) + declares, difference: `its line 1 has the token "CREATE" where the base's line 1 has "create"`},
		"a changed string literal":                  {head: strings.Replace(baseText, "'one'", "'One'", 1) + declares, difference: `its line 2 has the token "'One'" where the base's line 2 has "'one'"`},
		"a changed quoted identifier":               {head: strings.Replace(baseText, `into "Second"`, `into "SECOND"`, 1) + declares, difference: `its line 2 has the token "\"SECOND\"" where the base's line 2 has "\"Second\""`},
		"an added statement":                        {head: baseText + "insert into \"Second\" (id, note) values (2, 'two');\n" + declares, difference: `its line 3 has the token "insert", after the base's last token`},
		"a removed statement":                       {head: "create table \"Second\" (id integer, note text);\n" + declares, difference: `it lacks the token "insert" of the base's line 2`},
	} {
		t.Run(rowName, func(t *testing.T) {
			if tc.difference == "" {
				checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 1, 0)
				return
			}
			report := checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 0, 0,
				name+" changes a statement of a landed migration: "+tc.difference,
				"a database that applied the base's text keeps what that text made, while a fresh database applies this head's",
				"leave the file as the base has it, and write the change as a new migration")
			requireNoReplacesLine(t, report)
		})
	}
}

// Under the statement rule an edit of prose passes with its replaces line: a changed comment, an
// added comment line and changed space between tokens leave every statement and directive line of
// the base as it is, so each is counted edited accepting what the base records. The same edit with
// no replaces line meets the chain's refusal, which names the line to add first.
func TestAProseOnlyEditWithItsReplacesLinePasses(t *testing.T) {
	t.Parallel()
	const name = "0002_second.up.sql"
	const baseText = "-- The second table.\ncreate table \"Second\" (id integer, note text);\ninsert into \"Second\" (id, note) values (1, 'one');\n"
	baseIdentity := Identity{Name: name, Checksum: sha256Hex(baseText)}
	base := map[string]string{name: baseText}
	for rowName, head := range map[string]string{
		"a changed comment":            strings.Replace(baseText, "-- The second table.", "-- The second table, which holds a note of each row.", 1),
		"an added comment line":        strings.Replace(baseText, "\ninsert", "\n-- One row to start with.\ninsert", 1),
		"changed space between tokens": strings.Replace(baseText, "(id integer, note text);", "(\n\tid  integer,\n\tnote text\n);", 1),
	} {
		t.Run(rowName+" with its replaces line", func(t *testing.T) {
			checkEdits(t, StatementRule, base, map[string]string{name: head + "-- replaces: " + baseIdentity.String() + "\n"}, 0, 1)
		})
		t.Run(rowName+" with no replaces line", func(t *testing.T) {
			checkEdits(t, StatementRule, base, map[string]string{name: head}, 0, 0,
				"records version 2 as "+baseIdentity.String(),
				"make this line its first replaces line, before any other: -- replaces: "+baseIdentity.String())
		})
	}
}

// A directive line of a landed migration does not change either: the runner reads it to decide how
// it applies the file, so a database that applied the base's file ran it one way, and a fresh
// database would run the head's another. Dispatch's 20261102233630_embeddings_window_owner builds
// its index outside a transaction under the -- pgmigrate:non-transactional directive on its first
// line. A head that drops that line, or changes its text, with a valid replaces line naming the
// base, is refused under the statement rule, naming the file and line 1 and asking for a new
// migration, with no replaces line offered. The control is the base's own file.
func TestARemovedDirectiveOfALandedMigrationIsRefused(t *testing.T) {
	t.Parallel()
	const name = "20261102233630_embeddings_window_owner.up.sql"
	text, err := os.ReadFile("../dispatch/store/migrations/" + name)
	if err != nil {
		t.Fatalf("read the landed migration: %v", err)
	}
	baseText := string(text)
	first, rest, _ := strings.Cut(baseText, "\n")
	if first != nonTransactionalMarker {
		t.Fatalf("the first line of %s is %q; want %q, the directive this test removes", name, first, nonTransactionalMarker)
	}
	declares := "\n-- replaces: " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String() + "\n"
	rest = strings.TrimSuffix(rest, "\n")
	base := map[string]string{name: baseText}
	for rowName, tc := range map[string]struct{ head, difference string }{
		"control: the base's own file": {head: baseText},
		"the directive line removed":   {head: rest + declares, difference: `it lacks the directive line "-- pgmigrate:non-transactional" of the base's line 1`},
		"the directive's text changed": {head: "-- pgmigrate:transactional\n" + rest + declares, difference: `its line 1 has the directive line "-- pgmigrate:transactional" where the base's line 1 has "-- pgmigrate:non-transactional"`},
	} {
		t.Run(rowName, func(t *testing.T) {
			if tc.difference == "" {
				checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 1, 0)
				return
			}
			report := checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 0, 0,
				name+" changes a directive line of a landed migration: "+tc.difference,
				"leave the file as the base has it, and write the change as a new migration")
			requireNoReplacesLine(t, report)
		})
	}
}

// A byte the runner reads on a directive's line is part of the directive. nonTransactionalHeader
// reads line 1 up to its line break less one carriage return, and the scanner ends the marker's
// comment at the first carriage return, so a head of Dispatch's
// 20261102233630_embeddings_window_owner whose marker is followed by \r\r\n, or by a bare \r and
// then the text of its next line, holds the base's tokens and the base's directive comment on
// line 1, and the runner applies it in a transaction. Each, with a valid replaces line naming the
// base, is refused under the statement rule for its directive line, naming the file and line 1
// and asking for a new migration, with no replaces line offered. So is the marker's line ending
// in CRLF, which the runner still reads as marked: a directive line is compared byte for byte.
// The control is the base's own file.
func TestAByteTheRunnerReadsOnTheMarkerLineIsRefused(t *testing.T) {
	t.Parallel()
	const name = "20261102233630_embeddings_window_owner.up.sql"
	text, err := os.ReadFile("../dispatch/store/migrations/" + name)
	if err != nil {
		t.Fatalf("read the landed migration: %v", err)
	}
	baseText := string(text)
	first, rest, _ := strings.Cut(baseText, "\n")
	if first != nonTransactionalMarker || !nonTransactionalHeader(baseText) {
		t.Fatalf("the first line of %s is %q; want %q, which the runner reads as marked", name, first, nonTransactionalMarker)
	}
	declares := "\n-- replaces: " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String() + "\n"
	rest = strings.TrimSuffix(rest, "\n")
	base := map[string]string{name: baseText}
	for rowName, tc := range map[string]struct {
		head       string
		marked     bool
		difference string
	}{
		"the base's own file": {head: baseText, marked: true},
		`the marker followed by \r\r\n`: {
			head:       nonTransactionalMarker + "\r\r\n" + rest + declares,
			difference: `its line 1 has the directive line "-- pgmigrate:non-transactional\r\r" where the base's line 1 has "-- pgmigrate:non-transactional"`,
		},
		`the marker and a bare \r before the next line's text`: {
			head:       nonTransactionalMarker + "\r" + rest + declares,
			difference: fmt.Sprintf("its line 1 has the directive line %q where the base's line 1 has %q", nonTransactionalMarker+"\r"+strings.SplitN(rest, "\n", 2)[0], nonTransactionalMarker),
		},
		"the marker's line ending in CRLF": {
			head:       nonTransactionalMarker + "\r\n" + rest + declares,
			marked:     true,
			difference: `its line 1 has the directive line "-- pgmigrate:non-transactional\r" where the base's line 1 has "-- pgmigrate:non-transactional"`,
		},
	} {
		t.Run(rowName, func(t *testing.T) {
			if got := nonTransactionalHeader(tc.head); got != tc.marked {
				t.Fatalf("nonTransactionalHeader(head) = %v; want %v", got, tc.marked)
			}
			if tc.difference == "" {
				checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 1, 0)
				return
			}
			report := checkEdits(t, StatementRule, base, map[string]string{name: tc.head}, 0, 0,
				name+" changes a directive line of a landed migration: "+tc.difference,
				"leave the file as the base has it, and write the change as a new migration")
			requireNoReplacesLine(t, report)
		})
	}
}

// A dollar-quoted body is one token, so a change inside a function's body is a change of a
// statement: a database that created the function from the base's text runs the base's body, and a
// fresh database runs the head's. A changed statement inside the body and a changed comment inside
// it are each refused under the statement rule, also with the base's replaces line, naming the
// file, the line the body begins on and both bodies. The control is the base's own file.
func TestAChangeInsideAFunctionBodyIsRefused(t *testing.T) {
	t.Parallel()
	const name = "0003_second_note.up.sql"
	const body = "$$\nbegin\n  -- The note of a row.\n  return (select note from second where second.id = $1);\nend\n$$"
	baseText := "create function second_note(id integer) returns text language plpgsql as " + body + ";\n"
	declares := "-- replaces: " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String() + "\n"
	base := map[string]string{name: baseText}
	for rowName, changed := range map[string]string{
		"control: the base's own file":        body,
		"a changed statement inside the body": strings.Replace(body, "select note", "select upper(note)", 1),
		"a changed comment inside the body":   strings.Replace(body, "-- The note of a row.", "-- The note of the row.", 1),
	} {
		t.Run(rowName, func(t *testing.T) {
			if changed == body {
				checkEdits(t, StatementRule, base, map[string]string{name: baseText}, 1, 0)
				return
			}
			report := checkEdits(t, StatementRule, base, map[string]string{name: strings.Replace(baseText, body, changed, 1) + declares}, 0, 0,
				fmt.Sprintf("%s changes a statement of a landed migration: its line 1 has the token %q where the base's line 1 has %q", name, changed, body),
				"leave the file as the base has it, and write the change as a new migration")
			requireNoReplacesLine(t, report)
		})
	}
}
