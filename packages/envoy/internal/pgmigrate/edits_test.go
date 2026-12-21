package pgmigrate

import (
	"fmt"
	"maps"
	"os"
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

// The words of CheckAdded's refusals that a test holds: the route of each rule, and the waiver.
const (
	buildRoute   = "an added migration builds no index of a table of its base without `concurrently`: write a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`"
	uniqueRoute  = "an added migration builds no index of a table of its base without `concurrently`: drop the constraint if it exists, then write a marked unique build"
	reindexRoute = "write a marked build of the same definition under a new name"
	dynamicRoute = "an added migration runs through a dynamic `execute` only SQL that the reader can read: write each statement out with its names in a string literal; a `format` template may use a bare `%I` or `%L` only for a part no check judges (such as an `alter role`'s role), never for a table's or an index's name, which the later-migrations rule refuses in a placeholder; it may use a bare `%s` only for a variable declared `smallint`, `integer`, `int`, `int2`, `int4`, `int8` or `bigint` by the nearest enclosing block or for loop that declares it, and only where a number can stand: after a space, tab or line break, `(` or `,`, before a space, tab or line break, `)`, `,` or the template's end, and outside a string, a quoted name and a comment"
	waiverRoute  = "merge it only with a -- pgmigrate:large-table-reviewed <reason> line before the statement"
	noWaiver     = "no waiver admits it"
	waiver       = "-- pgmigrate:large-table-reviewed t stays below 64 MiB in production\n"
)

// requireAdded holds Dispatch's store's check of the head that adds added to base, as the command
// makes it: CheckEdits, which counts the migrations the head adds, with CheckAdded's refusals of
// them. With refused empty, CheckAdded refuses nothing; otherwise it refuses count migrations'
// statements (1 where count is 0) and its report says each of refused. The broker's store, whose
// added migrations the command does not judge, refuses nothing of the same head and prints no line
// of its added migrations.
func requireAdded(t *testing.T, base, added map[string]string, count int, refused ...string) {
	t.Helper()
	head := maps.Clone(base)
	maps.Copy(head, added)
	baseSet, headSet := loadSet(t, base), loadSet(t, head)
	check := CheckEdits("dispatch", StatementRule, baseSet, headSet)
	check.ChecksAdded, check.AddedRefusals = true, CheckAdded(baseSet, headSet)
	var report strings.Builder
	check.Write(&report)
	t.Logf("report:\n%s", report.String())
	if check.Added != len(added) || len(check.Refusals) != 0 {
		t.Errorf("Added = %d, edit refusals %v; want %d, the migrations the head adds, and none", check.Added, check.Refusals, len(added))
	}
	if count == 0 && len(refused) > 0 {
		count = 1
	}
	if len(check.AddedRefusals) != count {
		t.Errorf("CheckAdded refused %d statements, %v; want %d", len(check.AddedRefusals), check.AddedRefusals, count)
	}
	summary := fmt.Sprintf("edited-migrations: dispatch: statement rule: read the %d migrations this head adds: %d refused\n", len(added), count)
	for _, want := range append(refused, summary) {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report = %q, want it to say %q", report.String(), want)
		}
	}
	broker := CheckEdits("broker", ReplacesRule, baseSet, headSet)
	var brokerReport strings.Builder
	broker.Write(&brokerReport)
	if len(broker.Refusals) != 0 || strings.Contains(brokerReport.String(), "this head adds") {
		t.Errorf("the broker's report = %q; want no refusal and no line of the migrations the head adds", brokerReport.String())
	}
}

// CheckAdded reads each migration a head adds to Dispatch's store, one whose version the base
// lacks, against the tables of the base: t, r renamed to r2, and the partitioned p. Each row is a
// head of its own that adds the row's files. A plain build, a unique constraint or an inline
// unique, or a plain reindex of a table of the base (one the change does not create, a renamed,
// moved or placeholder table among them) is refused with a marked build as its route, whatever
// -- squawk-ignore or waiver line stands before it; so is dynamic SQL the reader cannot read, a
// statement it does not know, a composite type's attribute change and a rename of a function or a
// schema. A rewrite form, cluster, a primary key, attach partition and an index alter other than
// set or reset of a base table's index are refused unless a -- pgmigrate:large-table-reviewed line
// with a reason stands right before the statement or before the do block that holds it. A table
// the change creates takes every form, and a trigger's execute function and the alter role
// template run nothing the reader cannot read.
func TestCheckAddedRefusesAMigrationThatBuildsAnIndexOfABaseTablePlainly(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int, k int);\ncreate table r (c int);\nalter table r rename to r2;\ncreate table p (id int) partition by list (id);\n"}
	const name, marker = "0002_added.up.sql", nonTransactionalMarker + "\n"
	one := func(text string) map[string]string { return map[string]string{name: text} }
	refusedAt := "REFUSED " + name + " "
	const ibF = "0002_f.up.sql"
	withIbF := func(text string) map[string]string {
		return map[string]string{ibF: "create function ib_f() returns int language plpgsql as $f$ begin create index t_f on t (c); return 1; end $f$;\n", "0003_call.up.sql": text}
	}
	for _, row := range []struct {
		name    string
		added   map[string]string
		count   int
		refused []string
	}{
		{name: "the map moves the base's t into s", added: one("create table s (c int);\nalter table s rename to s_old;\nalter index t rename to s;\ncreate index s_c on s (c);\n"), refused: []string{refusedAt + "runs create index s_c on s, a table of its base", buildRoute}},
		{name: "an if not exists over a table of the base", added: one("create table if not exists t (c int);\ncreate index t_c2 on t (c);\n"), refused: []string{refusedAt + "runs create index t_c2 on t,", buildRoute}},
		{name: "a composite type's attribute change", added: one("alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp", noWaiver}},
		{name: "a waived composite type's attribute change", added: one(waiver + "alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp", noWaiver}},
		{name: "a statement the reader does not know", added: one("refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized", a statement the reader does not know`, noWaiver, "classify the head in pgmigrate's statement reader, with its libpg_query row"}},
		{name: "a waived statement the reader does not know", added: one(waiver + "refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized", a statement the reader does not know`, noWaiver}},
		{name: "an index alter of a base table's index", added: one("alter index t_c set tablespace pg_default;\n"), refused: []string{refusedAt + "runs alter index t_c", waiverRoute}},
		{name: "a plain build", added: one("create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under the waiver", added: one(waiver + "create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build of a renamed table of the base", added: one("create index r2_c on r2 (c);\n"), refused: []string{refusedAt + "runs create index r2_c on r2,", buildRoute}},
		{name: "on only an ordinary table", added: one("create index t_c on only t (c);\n"), refused: []string{refusedAt + "runs create index t_c on only t,", buildRoute}},
		{name: "a rename in one added file and a build in a later one", added: map[string]string{"0002_t3.up.sql": "alter table t rename to t3;\n", "0003_t3_c.up.sql": "create index t3_c on t3 (c);\n"}, refused: []string{"REFUSED 0003_t3_c.up.sql runs create index t3_c on t3,", buildRoute}},
		{name: "a set schema and a build in the new schema", added: one("create schema s2;\nalter table t set schema s2;\ncreate index s2_t_c on s2.t (c);\n"), refused: []string{refusedAt + "runs create index s2_t_c on s2.t,", buildRoute}},
		{name: "a unique constraint", added: one("alter table t add constraint t_k unique (k);\n"), refused: []string{refusedAt + "adds a unique constraint t_k to t,", uniqueRoute}},
		{name: "an inline unique", added: one("alter table t add column u int unique;\n"), refused: []string{refusedAt + "adds the column u with an inline unique to t,", uniqueRoute}},
		{name: "a reindex of a table", added: one("reindex table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a reindex with concurrently false", added: one("reindex (concurrently false) table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a unique constraint with its index's tablespace", added: one("alter table t add constraint t_u unique (c) using index tablespace pg_default;\n"), refused: []string{refusedAt + "adds a unique constraint t_u to t,", uniqueRoute}},
		{name: "a reindex of an index of the base", added: one("reindex index t_pkey;\n"), refused: []string{refusedAt + "runs reindex index t_pkey,", reindexRoute}},
		{name: "a reindex of a marked build's index of a base table", added: map[string]string{"0002_t_new.up.sql": marker + "create index concurrently if not exists t_new on t (c);\n", "0003_reindex.up.sql": "reindex index t_new;\n"}, refused: []string{"REFUSED 0003_reindex.up.sql runs reindex index t_new,", reindexRoute}},
		{name: "a build of a template's table", added: one("do $$ begin execute format('create index t_c on %I (c)', 't'); end $$;\n"), refused: []string{refusedAt + "runs create index t_c on the table an execute template names with %I,", buildRoute}},
		{name: "a function's rename", added: one("alter function ib_f() rename to ib_safe;\n"), refused: []string{refusedAt + "renames or moves the function ib_f", noWaiver, "write a new create function under the new name"}},
		{name: "a schema's rename", added: one("alter schema ib rename to ib2;\n"), refused: []string{refusedAt + "renames the schema ib to ib2", noWaiver, "write a new create function under the new name"}},
		{name: "an attach of a base table to a new parent", added: one("create table p2 (id int primary key) partition by list (id);\nalter table p2 attach partition t for values in (1);\n"), refused: []string{refusedAt + "attaches to p2 the partition t, a table of its base", waiverRoute}},
		{name: "a template's volatile default", added: one("do $$ begin execute format('alter table t add column u uuid default %s', 'gen_random_uuid()'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's new table name", added: one("do $$ begin execute format('alter table t rename to %I', 't2'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template's %s call of an added function", added: withIbF("do $$ begin execute format('select %s', 'ib_f()'); end $$;\n"), count: 2, refused: []string{"REFUSED 0002_f.up.sql runs create index t_f on t,", "REFUSED 0003_call.up.sql runs through a dynamic execute", dynamicRoute}},
		{name: "a for loop over a template's %s call", added: withIbF("do $$ declare r record; begin for r in execute format('select %s', 'ib_f()') loop end loop; end $$;\n"), count: 2, refused: []string{"REFUSED 0003_call.up.sql runs through a dynamic execute", dynamicRoute}},
		{name: "a cursor opened for an execute that calls an added function", added: withIbF("do $$ declare c refcursor; x text; begin open c no scroll for execute 'select ib_f()'; fetch c into x; end $$;\n"), count: 2, refused: []string{"REFUSED 0003_call.up.sql calls ib_f, whose body runs create index t_f on t,", buildRoute}},
		{name: "a for loop over an execute that calls an added function", added: withIbF("do $$ declare a text; b int; begin for a, b in execute 'select ib_f(), 1' loop end loop; end $$;\n"), count: 2, refused: []string{"REFUSED 0003_call.up.sql calls ib_f, whose body runs create index t_f on t,", buildRoute}},
		{name: "a positional placeholder", added: one("do $$ begin execute format('create index t_n on %1$I (c)', 't'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "an escaped literal", added: one("do $$ begin execute E'\\x63reate index t_n on t (c)'; end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a do block of a quoted body", added: one("do 'begin create index t_n on t (c); end';\n"), refused: []string{refusedAt + "runs create index t_n on t,", buildRoute}},
		{name: "a do block a template writes", added: one("do $$ begin execute format('do %L', 'begin create index t_n on t (c); end'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template that is the whole statement", added: one("do $$ begin execute format('%s', 'create index t_c on t (c)'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template whose placeholder makes a build unique", added: one("do $$ begin execute format('create %s index t_c on t (c)', 'unique'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template whose placeholder picks a reindex's kind", added: one("do $$ begin execute format('reindex %s t', 'table'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a function that executes SQL that is not a literal", added: one("create function f() returns void language plpgsql as $f$ declare q text; begin q := 'select 1'; execute q; end $f$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a function whose body builds an index of a base table", added: one("create function ib_b() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a cluster", added: one("cluster t using t_pkey;\n"), refused: []string{refusedAt + "runs cluster on t,", waiverRoute}},
		{name: "a set logged", added: one("alter table t set logged;\n"), refused: []string{refusedAt + "runs set logged on t,", waiverRoute}},
		{name: "a volatile default", added: one("alter table t add column w timestamptz default clock_timestamp();\n"), refused: []string{refusedAt + "runs add column w with a default that calls clock_timestamp on t,", waiverRoute}},
		{name: "a waiver with no reason", added: one("-- pgmigrate:large-table-reviewed\ncluster t using t_pkey;\n"), refused: []string{refusedAt + "runs cluster on t,", waiverRoute}},
		{name: "a waiver of the statement before", added: one(waiver + "select 1;\ncluster t using t_pkey;\n"), refused: []string{refusedAt + "runs cluster on t,", waiverRoute}},
		{name: "a marked build", added: one(marker + "create index concurrently if not exists t_c on t (c);\n")},
		{name: "on only a partitioned table of the base", added: one("create index p_c on only p (c);\n")},
		{name: "a waived primary key", added: one(waiver + "alter table t add primary key (k);\n")},
		{name: "a waived type change", added: one(waiver + "alter table t alter column c type bigint;\n")},
		{name: "a waived volatile default", added: one(waiver + "alter table t add column v uuid default gen_random_uuid();\n")},
		{name: "a waived cluster", added: one(waiver + "cluster t using t_pkey;\n")},
		{name: "a waived index alter", added: one(waiver + "alter index t_c set tablespace pg_default;\n")},
		{name: "a waiver before a do block", added: one(waiver + "do $$ begin cluster t using t_pkey; end $$;\n")},
		{name: "a default of now", added: one("alter table t add column w timestamptz default now();\n")},
		{name: "a default of current_timestamp", added: one("alter table t add column w2 timestamptz default current_timestamp;\n")},
		{name: "a trigger's execute function", added: one("create trigger g before insert on t for each row execute function f();\n")},
		{name: "a trigger's execute procedure", added: one("create trigger g before insert on t for each row execute procedure f();\n")},
		{name: "the alter role template", added: one("do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;\n")},
		{name: "a plain build of a table the migration creates", added: one("create table u (c int);\ncreate index u_c on u (c);\n")},
		{name: "a reindex of an index the migration builds on a table it creates", added: one("create table u (c int);\ncreate index u_c on u (c);\nreindex index u_c;\n")},
		{name: "a reindex of an index the migration builds and renames", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_c2;\nreindex index u_c2;\n")},
		{name: "a reindex after a swap of index names", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_old;\nalter index t_c rename to u_c;\nreindex index u_c;\n"), refused: []string{refusedAt + "runs reindex index u_c,", reindexRoute}},
		{name: "a plain build of a table an earlier added migration creates", added: map[string]string{"0002_u.up.sql": "create table u (c int);\n", "0003_u_c.up.sql": "create index u_c on u (c);\n"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, row.added, row.count, row.refused...)
		})
	}
}

// A reindex index passes only where its index is known and the change builds an index of that name
// on a table it creates: an unnamed build matches no name, so a template's reindex of the base's
// things_pkey after it is refused, naming the placeholder. The control builds u_c_idx by name.
func TestCheckAddedMatchesNoUnknownIndex(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table things (c int primary key);\n"}
	t.Run("a template's reindex after an unnamed build", func(t *testing.T) {
		t.Parallel()
		requireAdded(t, base, map[string]string{"0002_u.up.sql": "create table u (c int);\ncreate index on u (c);\ndo $$ begin execute format('reindex index %I', 'things_pkey'); end $$;\n"}, 1,
			"REFUSED 0002_u.up.sql runs reindex index %I,", reindexRoute)
	})
	t.Run("a reindex of the index built by name", func(t *testing.T) {
		t.Parallel()
		requireAdded(t, base, map[string]string{"0002_u.up.sql": "create table u (c int);\ncreate index u_c_idx on u (c);\nreindex index u_c_idx;\n"}, 0)
	})
}

// A call of a function or procedure an earlier migration defines is judged as its body's
// statements, as the calling migration's own: the last definition below the caller's version, so a
// redefinition after the call, or in the calling migration itself, leaves the earlier body judged.
// An unqualified call reaches a definition of the name in another schema. A call of a function no
// migration defines reads nothing.
func TestCheckAddedFollowsACallOfAnEarlierFunction(t *testing.T) {
	t.Parallel()
	const builds = "create function ib_g() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"
	const buildsNothing = "create or replace function ib_g() returns void language plpgsql as $f$ begin perform 1; end $f$;\n"
	base := map[string]string{"0010_t.up.sql": "create table t (c int);\n", "0020_f.up.sql": builds}
	withBase := func(name, text string) map[string]string {
		set := maps.Clone(base)
		set[name] = text
		return set
	}
	calls := "REFUSED 0040_call.up.sql calls ib_g, whose body runs create index t_c on t,"
	for _, row := range []struct {
		name    string
		base    map[string]string
		added   map[string]string
		refused []string
	}{
		{name: "a call of an earlier function", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n"}, refused: []string{calls, buildRoute}},
		{name: "a redefinition before the call", base: base, added: map[string]string{"0030_f.up.sql": buildsNothing, "0040_call.up.sql": "select ib_g();\n"}},
		{name: "a redefinition after the call", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n", "0050_f.up.sql": buildsNothing}, refused: []string{calls}},
		{name: "a redefinition in the calling migration", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n" + buildsNothing}, refused: []string{calls}},
		{name: "a call of a function no migration defines", base: base, added: map[string]string{"0040_call.up.sql": "select now();\n"}},
		{
			name:    "an unqualified call of a function of another schema",
			base:    withBase("0025_s.up.sql", "create schema s;\ncreate function s.ib_s() returns void language plpgsql as $f$ begin create index t_s on t (c); end $f$;\n"),
			added:   map[string]string{"0045_call.up.sql": "set local search_path = s, public;\nselect ib_s();\n"},
			refused: []string{"REFUSED 0045_call.up.sql calls s.ib_s, whose body runs create index t_s on t,", buildRoute},
		},
		{
			name:    "a call of an earlier procedure",
			base:    withBase("0025_p.up.sql", "create procedure ib_q() language plpgsql as $p$ begin create index t_q on t (c); end $p$;\n"),
			added:   map[string]string{"0045_call.up.sql": "call ib_q();\n"},
			refused: []string{"REFUSED 0045_call.up.sql calls ib_q, whose body runs create index t_q on t,", buildRoute},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, row.base, row.added, 0, row.refused...)
		})
	}
}

// A migration the base and the head both hold is landed, not added, whatever it runs: a plain
// build of a table of the base in it is neither counted nor refused. The control is a head that
// adds the same migration to a base that lacks it, which is counted and refused.
func TestTheEditCheckReadsNoLandedMigrationAsAdded(t *testing.T) {
	t.Parallel()
	landed := map[string]string{"0001_t.up.sql": "create table t (c int);\n", "0002_t_c.up.sql": "create index t_c on t (c);\n"}
	set := loadSet(t, landed)
	check := CheckEdits("dispatch", StatementRule, set, set)
	if refusals := CheckAdded(set, set); check.Added != 0 || len(refusals) != 0 {
		t.Errorf("Added = %d, CheckAdded refused %v; want 0 and nothing refused", check.Added, refusals)
	}
	t.Run("control: the same migration added", func(t *testing.T) {
		t.Parallel()
		requireAdded(t, map[string]string{"0001_t.up.sql": landed["0001_t.up.sql"]}, map[string]string{"0002_t_c.up.sql": landed["0002_t_c.up.sql"]}, 1,
			"REFUSED 0002_t_c.up.sql runs create index t_c on t,", buildRoute)
	})
}
