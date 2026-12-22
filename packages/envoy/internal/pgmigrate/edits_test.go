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
	buildRoute        = "an added migration builds no index of a table of its base without `concurrently`: write a marked build in a migration of its own, whose first line is `-- pgmigrate:non-transactional`"
	uniqueRoute       = "an added migration builds no unique index of a table of its base without `concurrently` and no waiver: write a marked unique build whose index holds the key"
	uniqueWaiverRoute = "or merge it only with a -- pgmigrate:large-table-reviewed <reason> line right before the statement"
	reindexRoute      = "write a marked build of the same definition under a new name"
	waiverRoute       = "merge it only with a -- pgmigrate:large-table-reviewed <reason> line right before the statement"
	anySize           = "which CI and the guard refuse at any size: no waiver admits it"
	dynamicRoute      = "a body runs through `execute` only a `format` template in the plain shape that holds a data statement"
	inBodyRoute       = "move the statement out of the body or the `execute` to the top level of a migration"
	entryRoute        = "add the migration's entry to the list of admitted texts (store.AdmittedAnySize) with its version, its text's checksum and a reason the review reads"
	pathRoute         = "give way to an object of `public` and names that need no path"
	treeRoute         = "make the partition a partition of the tree's root"
	backslashRoute    = "write the string as an `E'…'` literal with the backslash doubled"
	domainCallRoute   = "check and default the domain with `pg_catalog` functions that run no query"
	callByNameRoute   = "call the function by its name in the statement that needs it"
	namedCallRoute    = "PostgreSQL runs that function inside the statement, and again wherever it runs the expression the statement stores"
	storedBuildRoute  = "it builds indexes from the definitions the catalog holds and runs each function they name"
	waiver            = "-- pgmigrate:large-table-reviewed t stays below 64 MiB in production\n"
)

// requireAdded holds Dispatch's store's check of the head that adds added to base, as the command
// makes it: CheckEdits, which counts the migrations the head adds, with CheckAdded's refusals of
// them under admitted. With refused empty, CheckAdded refuses nothing; otherwise it refuses count
// statements (1 where count is 0, at least one where count is negative) and its report says each
// of refused. The broker's store, whose added migrations the command does not judge, refuses
// nothing of the same head and prints no line of its added migrations.
func requireAdded(t *testing.T, base, added map[string]string, admitted AdmittedTexts, count int, refused ...string) {
	t.Helper()
	head := maps.Clone(base)
	maps.Copy(head, added)
	baseSet, headSet := loadSet(t, base), loadSet(t, head)
	check := CheckEdits("dispatch", StatementRule, baseSet, headSet)
	check.ChecksAdded, check.AddedRefusals = true, CheckAdded(baseSet, headSet, admitted)
	var report strings.Builder
	check.Write(&report)
	t.Logf("report:\n%s", report.String())
	if check.Added != len(added) || len(check.Refusals) != 0 {
		t.Errorf("Added = %d, edit refusals %v; want %d, the migrations the head adds, and none", check.Added, check.Refusals, len(added))
	}
	if count == 0 && len(refused) > 0 {
		count = 1
	}
	switch got := len(check.AddedRefusals); {
	case count < 0 && got == 0:
		t.Errorf("CheckAdded refused nothing; want a refusal")
	case count >= 0 && got != count:
		t.Errorf("CheckAdded refused %d statements, %v; want %d", got, check.AddedRefusals, count)
	}
	summary := fmt.Sprintf("edited-migrations: dispatch: statement rule: read the %d migrations this head adds: %d refused\n", len(added), len(check.AddedRefusals))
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
// head of its own that adds the row's files. A plain non-unique build or a plain reindex of a table
// of the base (one the change does not create, a renamed or placeholder table among them) is
// refused with a marked build as its route, whatever -- squawk-ignore or waiver line stands before
// it. A plain unique build, a unique constraint or an inline unique, a rewrite form, cluster, a
// primary key, attach partition and an index alter other than set or reset of a base table's
// index are refused unless a -- pgmigrate:large-table-reviewed line with a reason stands right
// before the statement, the unique forms with a marked unique build as their other route. Each
// form the guard refuses at any size is refused with no waiver, on any table, naming its route: a
// statement the reader does not classify, a statement of a body or an execute other than a data
// statement, an execute of anything but a format template of the plain shape, a template's
// placeholder for a whole constraint or for an on conflict table, a composite type's attribute
// change, a rename or schema move of a function, a rename of a schema, a temporary relation, a
// relation, a schema or a function of another schema, a change of search_path or
// standard_conforming_strings, a definition under a pg_catalog name, an operator and a backslash
// before a quote in a body. A table the change creates takes every form a top-level statement runs
// but a rewrite, a cluster, a statement that names a function outside pg_catalog in an expression
// it stores, and an attach, a partition of or a reindex, which need the waiver on every table,
// since the run may fill a table it creates before the statement or a function the statement runs
// may fill it inside: a volatile default after a fill from generate_series, a cluster, a type
// change, set logged, an identity column, an index whose expression calls public.imm, on only
// too, an attach whose bound calls public.fill_t(), a plain attach, a partition of and a reindex
// are refused there without the waiver and pass with it, while a primary key and a unique key
// there need none. A trigger's execute function, a policy's using and with check that call a
// function of public, and the alter role template run nothing the reader cannot read, and the
// forms the open pull requests write pass. Above Dispatch's embedded set as the base, the forward
// migration of the revert of 20261221081302 that store/README.md names, the three down files in
// its order, passes by the checksum of its tokens on the list of landed texts, under a version of
// its own, its unreadable execute and its body's DDL included, and so does the same text with a
// comment changed; with no list, under an entry that is no landed text's, or with a statement
// changed, it is refused. A table the change creates counts as the base's once that admitted text
// changes it, since CheckAdded does not follow its bodies. A do body that computes a check's bound
// from t's rows and adds the check through a plain-shape template is refused with both fixes, the
// top level or an entry on the list, and passes with its entry, by its version and the checksum of
// its text, which lifts only that refusal: the body's DDL is then judged as a top-level statement
// under the entry, whose reason stands as its waiver, so a unique constraint of t in the body
// passes, while a %I for its table and a plain build of t at top level are refused, and an entry
// of an earlier text or of another version lifts nothing. A partition such a body creates counts
// as the base's, since a branch of the body decides whether it ran. An entry lifts nothing in a
// body written in a '…' literal, whose fix is a dollar quote, nor a template whose %L is a
// function call or a typed constant, which passes with the call's value in a variable, nor an
// execute with a using, nor DDL in a block with an exception clause. A domain whose check calls a
// function of public or applies an operator of public is refused at any size; a check calling
// pg_catalog's passes. A default that calls a function an earlier added migration defines stable
// needs the waiver. A function's body is never lifted: a listed text that defines one running DDL,
// and a listed text that calls it, are refused.
func TestCheckAddedRefusesAMigrationThatBuildsAnIndexOfABaseTablePlainly(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int, k int);\ncreate table r (c int);\nalter table r rename to r2;\ncreate table p (id int) partition by list (id);\n"}
	embedded := dispatchMigrations(t)
	var revert strings.Builder
	for _, version := range []string{"20261221081302_text_trees_partitioned", "20261221081301_text_trees_legacy_validate", "20261221081300_text_trees_legacy_check"} {
		text, err := os.ReadFile("../dispatch/store/migrations/" + version + ".down.sql")
		if err != nil {
			t.Fatalf("read the down file: %v", err)
		}
		revert.Write(text)
	}
	sum := func(text string) string {
		checksum, err := TokenChecksum(text)
		if err != nil {
			t.Fatalf("TokenChecksum: %v", err)
		}
		return checksum
	}
	const revertName = "29991231000000_text_trees_unpartitioned.up.sql"
	revertList := AdmittedTexts{{Checksum: sum(revert.String()), Reason: "the revert's forward migration", Landed: true}}
	revertComment := strings.Replace(revert.String(), "-- Rollback of 20261221081302", "-- The rollback of 20261221081302", 1)
	revertChanged := strings.Replace(revert.String(), "drop table public.text_trees;", "drop table if exists public.text_trees;", 1)
	if revertComment == revert.String() || revertChanged == revert.String() {
		t.Fatalf("the down files no longer hold the comment or the statement the rows change")
	}
	revertRefused := []string{
		"REFUSED " + revertName + " runs add constraint text_trees_legacy_versions %s on text_trees: ", "write the constraint out at the top level of a migration",
		"REFUSED " + revertName + " runs drop table text_trees: ", inBodyRoute,
	}
	const boundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); end $$;\n"
	const earlierBoundText = "do $$ declare b bigint; begin select count(*) + 1 into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); end $$;\n"
	const namedBoundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table %I add constraint k check (c between 0 and %s)', 't', b); end $$;\n"
	const boundAndBuildText = boundText + "create index t_c on t (c);\n"
	const uniqueBoundText = "do $$ declare b bigint; begin select count(*) into b from t; execute format('alter table t add constraint k check (c between 0 and %s)', b); alter table t add constraint u unique (c); end $$;\n"
	const quotedBoundText = "do 'declare b bigint; begin select count(*) into b from t; execute format(''alter table t add constraint k check (c between 0 and %s)'', b); end';\n"
	const callArgumentText = "do $$ begin execute format('alter table t add constraint k check (c <> %L)', public.fill_t()); end $$;\n"
	const variableArgumentText = "do $$ declare v integer := public.fill_t(); begin execute format('alter table t add constraint k check (c <> %L)', v); end $$;\n"
	const usingText = "do $$ begin execute format('alter table t add constraint k check (c > 0)') using public.fill_t(); end $$;\n"
	const typedArgumentText = "do $$ begin execute format('alter table t add constraint k check (c <> %L)', public.d '1'); end $$;\n"
	const handledText = "do $$ begin begin alter table t add constraint k check (c > 0); exception when others then null; end; end $$;\n"
	const partitionText = "do $$ declare n bigint; begin select coalesce(max(id), 0) + 1 into n from p; execute format('create table p_next partition of p for values in (%s)', n); end $$;\ncreate index p_next_id on p_next (id);\n"
	const checkFunction = "create function ib_k() returns int language plpgsql as $f$ begin alter table t add constraint j check (c > 0); return 1; end $f$;\n"
	const checkCall = "select ib_k();\n"
	boundEntry := func(text string) AdmittedTexts {
		return AdmittedTexts{{Version: 2, Checksum: sum(text), Reason: "k bounds c by the count of t's rows, which only a body can read"}}
	}
	const name, marker = "0002_added.up.sql", nonTransactionalMarker + "\n"
	one := func(text string) map[string]string { return map[string]string{name: text} }
	refusedAt := "REFUSED " + name + " "
	const ibF = "0002_f.up.sql"
	withIbF := func(text string) map[string]string {
		return map[string]string{ibF: "create function ib_f() returns int language plpgsql as $f$ begin create index t_f on t (c); return 1; end $f$;\n", "0003_call.up.sql": text}
	}
	execute := refusedAt + "runs an execute: "
	const fillW = "create table w (c int);\ninsert into w select g from generate_series(1, 10) g;\n"
	const immFunction = "create function imm(integer) returns integer language sql immutable as $f$ select $1 $f$;\n"
	for _, row := range []struct {
		name     string
		base     map[string]string
		added    map[string]string
		admitted AdmittedTexts
		count    int
		refused  []string
	}{
		{name: "the map moves the base's t into s", added: one("create table s (c int);\nalter table s rename to s_old;\nalter index t rename to s;\ncreate index s_c on s (c);\n"), refused: []string{refusedAt + "runs create index s_c on s, a table of its base", buildRoute}},
		{name: "an if not exists over a table of the base", added: one("create table if not exists t (c int);\ncreate index t_c2 on t (c);\n"), refused: []string{refusedAt + "runs create index t_c2 on t,", buildRoute}},
		{name: "an index alter of a base table's index", added: one("alter index t_c set tablespace pg_default;\n"), refused: []string{refusedAt + "runs alter index t_c", waiverRoute}},
		{name: "a plain build", added: one("create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under the waiver", added: one(waiver + "create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build of a renamed table of the base", added: one("create index r2_c on r2 (c);\n"), refused: []string{refusedAt + "runs create index r2_c on r2,", buildRoute}},
		{name: "on only an ordinary table", added: one("create index t_c on only t (c);\n"), refused: []string{refusedAt + "runs create index t_c on only t,", buildRoute}},
		{name: "a rename in one added file and a build in a later one", added: map[string]string{"0002_t3.up.sql": "alter table t rename to t3;\n", "0003_t3_c.up.sql": "create index t3_c on t3 (c);\n"}, refused: []string{"REFUSED 0003_t3_c.up.sql runs create index t3_c on t3,", buildRoute}},
		{name: "a unique constraint", added: one("alter table t add constraint t_k unique (k);\n"), refused: []string{refusedAt + "adds a unique constraint t_k to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "an inline unique", added: one("alter table t add column u int unique;\n"), refused: []string{refusedAt + "adds the column u with an inline unique to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a plain unique build", added: one("create unique index t_k on t (k);\n"), refused: []string{refusedAt + "runs create unique index t_k on t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a plain unique build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate unique index t_k on t (k);\n"), refused: []string{refusedAt + "runs create unique index t_k on t,", uniqueRoute}},
		{name: "a waived plain unique build", added: one(waiver + "create unique index t_k on t (k);\n")},
		{name: "a waived unique constraint", added: one(waiver + "alter table t add constraint t_k unique (k);\n")},
		{name: "a waived inline unique", added: one(waiver + "alter table t add column u int unique;\n")},
		{name: "a waived inline unique with a volatile default", added: one(waiver + "alter table t add column u uuid unique default gen_random_uuid();\n")},
		{name: "a waived unique build, then an unwaived one", added: one(waiver + "create unique index t_k on t (k);\ncreate unique index t_c on t (c);\n"),
			refused: []string{refusedAt + "runs create unique index t_c on t,", uniqueRoute}},
		{name: "a reindex of a table", added: one("reindex table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a reindex with concurrently false", added: one("reindex (concurrently false) table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a unique constraint with its index's tablespace", added: one("alter table t add constraint t_u unique (c) using index tablespace pg_default;\n"), refused: []string{refusedAt + "adds a unique constraint t_u to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a reindex of an index of the base", added: one("reindex index t_pkey;\n"), refused: []string{refusedAt + "runs reindex index t_pkey,", reindexRoute}},
		{name: "a reindex of a marked build's index of a base table", added: map[string]string{"0002_t_new.up.sql": marker + "create index concurrently if not exists t_new on t (c);\n", "0003_reindex.up.sql": "reindex index t_new;\n"}, refused: []string{"REFUSED 0003_reindex.up.sql runs reindex index t_new,", reindexRoute}},
		{name: "an attach of a base table to a new parent", added: one("create table p2 (id int primary key) partition by list (id);\nalter table p2 attach partition t for values in (1);\n"), refused: []string{refusedAt + "attaches to p2 the partition t, a table of its base", waiverRoute}},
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
		{name: "a volatile default on a table the change fills, with no waiver", added: one(fillW + "alter table w add column v uuid default gen_random_uuid();\n"),
			refused: []string{refusedAt + "runs add column v with a default that calls gen_random_uuid on w, a table the change creates,", waiverRoute}},
		{name: "a waived volatile default on a table the change fills", added: one(fillW + waiver + "alter table w add column v uuid default gen_random_uuid();\n")},
		{name: "a cluster of a table the change creates, with no waiver", added: one("create table w (c int);\ncreate index w_c on w (c);\ncluster w using w_c;\n"),
			refused: []string{refusedAt + "runs cluster on w, a table the change creates,", waiverRoute}},
		{name: "a waived cluster of a table the change creates", added: one("create table w (c int);\ncreate index w_c on w (c);\n" + waiver + "cluster w using w_c;\n")},
		{name: "a type change of a table the change creates, with no waiver", added: one("create table w (c int);\nalter table w alter column c type bigint;\n"),
			refused: []string{refusedAt + "runs alter column c type int8 on w, a table the change creates,", waiverRoute}},
		{name: "set logged on a table the change creates, with no waiver", added: one("create unlogged table w (c int);\nalter table w set logged;\n"),
			refused: []string{refusedAt + "runs set logged on w, a table the change creates,", waiverRoute}},
		{name: "an identity column added to a table the change creates, with no waiver", added: one("create table w (c int);\nalter table w add column i bigint generated always as identity;\n"),
			refused: []string{refusedAt + "runs add column i an identity on w, a table the change creates,", waiverRoute}},
		{name: "keys on tables the change creates, with no waiver", added: one("create table w (c int, k int);\nalter table w add primary key (c);\nalter table w add constraint w_k unique (k);\ncreate table w2 (c int);\nalter table w2 add column j int primary key;\n")},
		{name: "a waived index alter", added: one(waiver + "alter index t_c set tablespace pg_default;\n")},
		{name: "a default of now", added: one("alter table t add column w timestamptz default now();\n")},
		{name: "a default of current_timestamp", added: one("alter table t add column w2 timestamptz default current_timestamp;\n")},
		{name: "a default of nextval in a table the change creates and as a base table's column default, with no waiver", added: one("create sequence graph_commit_position_seq;\n" +
			"create table w (id bigint default nextval('public.graph_commit_position_seq'));\nalter table t alter column c set default pg_catalog.nextval('public.graph_commit_position_seq'::regclass);\n")},
		{name: "an added column whose default calls nextval, with no waiver", added: one("create sequence s;\nalter table t add column n bigint default nextval('s');\n"),
			refused: []string{refusedAt + "runs add column n with a default that calls nextval on t,", waiverRoute}},
		{name: "a column of text", added: one("alter table t add column x text;\n")},
		{name: "a column of an enum the change creates", added: one("create type mood as enum ('a');\nalter table t add column m mood;\n")},
		{name: "a trigger's execute function", added: one("create trigger g before insert on t for each row execute function f();\n")},
		{name: "a trigger's execute procedure", added: one("create trigger g before insert on t for each row execute procedure f();\n")},
		{name: "the alter role template", added: one("do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;\n")},
		{name: "the forms the open pull requests write", added: one("create role ib_reader nologin;\ncreate policy t_read on t for select to ib_reader using (true);\n" +
			"grant select (c) on t to ib_reader;\ngrant ib_reader to current_user with set true, inherit false;\nrevoke all on all tables in schema public from ib_reader;\n" +
			"alter default privileges revoke all on tables from ib_reader;\nalter table t enable row level security;\n" +
			"create function ib_f(text) returns int language sql as $f$ select 1 $f$;\nalter function ib_f(text) security definer set search_path = public, pg_temp;\n" +
			"create sequence ib_seq;\nalter sequence ib_seq owned by t.c;\n")},
		{name: "a policy whose using and with check call a function of public", added: one("create policy t_own on t using (public.ib_owner(c)) with check (public.ib_owner(c));\nalter policy t_own on t using (public.ib_owner(k));\n")},
		{name: "a plain build of a table the migration creates", added: one("create table u (c int);\ncreate index u_c on u (c);\n")},
		{name: "a reindex of an index the migration builds on a table it creates, with no waiver", added: one("create table u (c int);\ncreate index u_c on u (c);\nreindex index u_c;\n"),
			refused: []string{refusedAt + "runs reindex index u_c, an index the change built on a table it creates: ", storedBuildRoute, waiverRoute}},
		{name: "a waived reindex of an index the migration builds on a table it creates", added: one("create table u (c int);\ncreate index u_c on u (c);\n" + waiver + "reindex index u_c;\n")},
		{name: "a reindex table of a table the migration creates, with no waiver", added: one("create table u (c int);\nreindex table u;\n"),
			refused: []string{refusedAt + "runs reindex table u, a table the change creates: ", storedBuildRoute, waiverRoute}},
		{name: "a waived reindex table of a table the migration creates", added: one("create table u (c int);\n" + waiver + "reindex table u;\n")},
		{name: "a waived reindex of an index the migration builds and renames", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_c2;\n" + waiver + "reindex index u_c2;\n")},
		{name: "a waived reindex after a swap of index names", added: one("create table u (c int);\ncreate index u_c on u (c);\nalter index u_c rename to u_old;\nalter index t_c rename to u_c;\n" + waiver + "reindex index u_c;\n"), refused: []string{refusedAt + "runs reindex index u_c,", reindexRoute}},
		{name: "a plain build of a table an earlier added migration creates", added: map[string]string{"0002_u.up.sql": "create table u (c int);\n", "0003_u_c.up.sql": "create index u_c on u (c);\n"}},

		{name: "a composite type's attribute change", added: one("alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp with an attribute change: ", anySize, "create a new type, and a column of it by the new-column route"}},
		{name: "a waived composite type's attribute change", added: one(waiver + "alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp with an attribute change: ", anySize}},
		{name: "a composite type's attribute's type change", added: one("alter type ib_comp alter attribute b type bigint;\n"), refused: []string{refusedAt + "runs alter type ib_comp with an attribute change: ", anySize}},
		{name: "a statement the reader does not know", added: one("refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized": `, anySize, "classify the head in pgmigrate's statement reader first, with its libpg_query row"}},
		{name: "an event trigger", added: one("create event trigger ib_et on ddl_command_start execute function f();\n"), refused: []string{refusedAt + `runs "create event": `, anySize}},
		{name: "a waived statement the reader does not know", added: one(waiver + "refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized": `, anySize}},
		{name: "a function's rename", added: one("alter function ib_f() rename to ib_safe;\n"), refused: []string{refusedAt + "runs alter function ib_f, renaming or moving it to ib_safe: ", anySize, "define the function under the new name with a new create function, and drop the old one in a later migration"}},
		{name: "a function's schema move", added: one("alter function ib_f() set schema ib2;\n"), refused: []string{refusedAt + "runs alter function ib_f, renaming or moving it to ib2.ib_f: ", anySize}},
		{name: "a schema's rename", added: one("alter schema ib rename to ib2;\n"), refused: []string{refusedAt + "runs alter schema ib rename to ib2: ", anySize, "no migration route renames a schema", "a person plans"}},
		{name: "a template's build of the table its %I names", added: one("do $$ begin execute format('create index t_c on %I (c)', 't'); end $$;\n"), refused: []string{refusedAt + "runs create index t_c on the table an execute template names with %I: ", anySize, inBodyRoute}},
		{name: "a template's alter of the kind its %I names", added: one("do $$ begin execute format('alter %I t_c set tablespace pg_default', 'index'); end $$;\n"), refused: []string{refusedAt + "runs ", anySize}},
		{name: "a template's whole constraint", added: one("do $$ begin execute format('alter table t add constraint t_k %s', 'unique (k)'); end $$;\n"),
			refused: []string{refusedAt + "runs add constraint t_k %s on t: ", anySize, "write the constraint out at the top level of a migration"}},
		{name: "a template's %s of a text variable for a whole constraint before not valid",
			added:   one("do $$ declare v text := 'check (c = 0), add constraint j unique (k), add constraint m check (true)'; begin execute format('alter table t add constraint t_k %s not valid', v); end $$;\n"),
			refused: []string{refusedAt + "runs add constraint t_k %s on t: ", anySize}},
		{name: "a waived template's whole constraint on a table the change creates", added: one("create table u (c int);\n" + waiver + "do $$ begin execute format('alter table u add constraint u_k %I', 'x'); end $$;\n"),
			refused: []string{refusedAt + "runs add constraint u_k %I on u: ", anySize}},
		{name: "a function's template of a whole constraint", added: one("create function ib_k() returns void language plpgsql as $f$ begin execute format('alter table t add constraint t_k %s', 'check (c > 0)'); end $f$;\n"),
			refused: []string{refusedAt + "runs add constraint t_k %s on t: ", anySize}},
		{name: "a template's volatile default", added: one("do $$ begin execute format('alter table t add column u uuid default %s', 'gen_random_uuid()'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template's new table name", added: one("do $$ begin execute format('alter table t rename to %I', 't2'); end $$;\n"), refused: []string{refusedAt + "runs ", anySize}},
		{name: "a template's %L inside a string literal", added: one("do $$ declare v text := '), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = '' %L '')', v); end $$;\n"),
			refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template's %I inside a comment", added: one("do $$ begin execute format('create table u (c int) -- %I', 'x'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a raise's format of a %s that is no integer", added: one("do $$ declare v text := 'x'; begin raise notice '%', format('select %s from %I where c = ''%L''', v, 't', v); end $$;\n")},
		{name: "a template's check of a text variable", added: one("do $$ declare v text := '1'; begin execute format('alter table t add constraint t_c check (c = %s)', v); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template's ' right after a %L", added: one(`do $$ declare v text := 'a\b'; begin execute format('alter table t add constraint t_c check (c = %L''\'' ), add constraint j unique (k) --'')', v); end $$;` + "\n"),
			refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template's -%s of an integer before a %L that starts a new line", added: one("do $$ declare h integer := -1; v text := E'x\\n0), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = -%s), add constraint t_m check (c = %L) not valid', h, v); end $$;\n"),
			refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template's %-s of a text variable", added: one("do $$ declare v text := 'true), add constraint j unique (k'; begin execute format('alter table t add constraint t_c check (%-s)', v); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template with a comment", added: one("do $$ begin execute format('create index t_c on %I (c) /* a */', 't'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template with a quote", added: one("do $$ begin execute format('alter table %I add constraint t_q check (c <> ''x'')', 't'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template of an int4 variable", added: one("do $$ declare h int4 := 1; begin execute format('alter table t add constraint t_c check (c > %s)', h); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a positional placeholder", added: one("do $$ begin execute format('create index t_n on %1$I (c)', 't'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "an escaped literal", added: one("do $$ begin execute E'\\x63reate index t_n on t (c)'; end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a do block a template writes", added: one("do $$ begin execute format('do %L', 'begin create index t_n on t (c); end'); end $$;\n"), refused: []string{refusedAt + "runs ", anySize}},
		{name: "a template that is the whole statement", added: one("do $$ begin execute format('%s', 'create index t_c on t (c)'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template whose placeholder makes a build unique", added: one("do $$ begin execute format('create %s index t_c on t (c)', 'unique'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a template whose placeholder picks a reindex's kind", added: one("do $$ begin execute format('reindex %s t', 'table'); end $$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "a function that executes SQL that is not a literal", added: one("create function f() returns void language plpgsql as $f$ declare q text; begin q := 'select 1'; execute q; end $f$;\n"), refused: []string{execute, anySize, dynamicRoute}},
		{name: "an execute of a string literal", added: one("do $$ begin execute 'select 1'; end $$;\n"), refused: []string{refusedAt + "runs ", anySize}},
		{name: "a template's placeholder for an on conflict table", added: one("do $$ begin execute format('insert into %I (k) values (1) on conflict (k) do nothing', 't'); end $$;\n"), refused: []string{refusedAt + "runs ", anySize}},
		{name: "a do block of a quoted body", added: one("do 'begin create index t_n on t (c); end';\n"), refused: []string{refusedAt + "runs create index t_n on t: ", anySize, inBodyRoute}},
		{name: "a waived plain unique build in a do body", added: one(waiver + "do $$ begin create unique index t_k on t (k); end $$;\n"), refused: []string{refusedAt + "runs create unique index t_k on t: ", anySize, inBodyRoute}},
		{name: "a waived cluster in a do body", added: one(waiver + "do $$ begin cluster t using t_pkey; end $$;\n"), refused: []string{refusedAt + "runs cluster t: ", anySize, inBodyRoute}},
		{name: "a function whose body builds an index of a base table", added: one("create function ib_b() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"), refused: []string{refusedAt + "runs create index t_c on t: ", anySize, inBodyRoute}},
		{name: "a template's %s call of an added function", added: withIbF("do $$ begin execute format('select %s', 'ib_f()'); end $$;\n"), count: 2,
			refused: []string{"REFUSED 0002_f.up.sql runs create index t_f on t: ", inBodyRoute, "REFUSED 0003_call.up.sql runs an execute: ", dynamicRoute}},
		{name: "a for loop over a template's %s call", added: withIbF("do $$ declare r record; begin for r in execute format('select %s', 'ib_f()') loop end loop; end $$;\n"), count: 2,
			refused: []string{"REFUSED 0003_call.up.sql runs an execute: ", dynamicRoute}},
		{name: "a do body's plain string that holds a backslash before a doubled quote", added: one(`do $$ begin perform 'x\'''; end $$;` + "\n"), refused: []string{execute, anySize, backslashRoute}},
		{name: "a function body's backslash before a quote", added: one(`create function ib_bq() returns void language plpgsql as $f$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $f$;` + "\n"),
			refused: []string{execute, anySize, backslashRoute}},
		{name: "a procedure body's backslash before a quote", added: one(`create procedure ib_bp() language plpgsql as $p$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $p$;` + "\n"),
			refused: []string{execute, anySize, backslashRoute}},
		{name: "a do body's escape string and a plain string of doubled backslashes", added: one(`do $$ begin perform E'a\'b', substring('v12' from '(\\d+)'); end $$;` + "\n")},
		{name: "a temporary table", added: one("create temporary table ib_tmp (c int);\n"), refused: []string{refusedAt + "runs create table ib_tmp: ", anySize, pathRoute}},
		{name: "a table of another schema", added: one("create table ib_s.x (c int);\n"), refused: []string{refusedAt + "runs create table ib_s.x: ", anySize, pathRoute}},
		{name: "a drop of a table of another schema", added: one("drop table if exists s.t;\n"), refused: []string{refusedAt + "runs drop table s.t: ", anySize, pathRoute}},
		{name: "a schema", added: one("create schema ib_s;\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},
		{name: "a function of another schema", added: one("create function ib_s.f() returns int language sql as $f$ select 1 $f$;\n"), refused: []string{refusedAt + "runs create function ib_s.f: ", anySize, pathRoute}},
		{name: "a set local of search_path", added: one("set local search_path = public, pg_temp;\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},
		{name: "a set_config of search_path", added: one("select set_config('search_path', 's, public', true);\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},
		{name: "a do body's set_config of standard_conforming_strings", added: one("do $$ begin perform set_config('standard_conforming_strings', 'off', true); end $$;\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},
		{name: "an alter role of search_path", added: one("alter role current_user set search_path = s, public;\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},
		{name: "a function's own set of standard_conforming_strings", added: one("create function ib_scs() returns int language sql set standard_conforming_strings = off as $f$ select 1 $f$;\n"), refused: []string{refusedAt + "runs create function ib_scs: ", anySize, pathRoute}},
		{name: "a function under a pg_catalog function's name", added: one("create function public.format(text, integer) returns text language sql immutable as $f$ select 'x' $f$;\n"), refused: []string{refusedAt + "runs create function format: ", anySize, pathRoute}},
		{name: "a temporary domain under a pg_catalog type's name", added: one("create domain pg_temp.text as pg_catalog.text;\n"), refused: []string{refusedAt + "runs ", anySize, pathRoute}},

		{name: "the forward migration of the revert of 20261221081302 above the embedded set", base: embedded, added: map[string]string{revertName: revert.String()}, admitted: revertList},
		{name: "the same with no list of landed texts", base: embedded, added: map[string]string{revertName: revert.String()}, count: -1, refused: revertRefused},
		{name: "the same with a comment changed", base: embedded, added: map[string]string{revertName: revertComment}, admitted: revertList},
		{name: "the same with a statement changed", base: embedded, added: map[string]string{revertName: revertChanged}, admitted: revertList, count: -1, refused: revertRefused},
		{name: "the same under an entry that is no landed text's", base: embedded, added: map[string]string{revertName: revert.String()},
			admitted: AdmittedTexts{{Checksum: sum(revert.String()), Reason: "the revert's forward migration"}}, count: -1,
			refused: []string{revertRefused[0], revertRefused[1], "REFUSED " + revertName + " runs create index text_trees_version on text_trees, a table of its base", buildRoute}},
		{name: "a do body's bound computed from rows, with no entry", added: one(boundText), refused: []string{refusedAt + "runs ", anySize, inBodyRoute, entryRoute}},
		{name: "the same with the entry of an earlier text of its version", added: one(boundText), admitted: boundEntry(earlierBoundText), refused: []string{refusedAt + "runs ", anySize, entryRoute}},
		{name: "the same with an entry of another version", added: one(boundText), admitted: AdmittedTexts{{Version: 3, Checksum: sum(boundText), Reason: "x"}}, refused: []string{refusedAt + "runs ", anySize, entryRoute}},
		{name: "the same with its entry", added: one(boundText), admitted: boundEntry(boundText)},
		{name: "the same with its entry and the template's table written as %I", added: one(namedBoundText), admitted: boundEntry(namedBoundText), refused: []string{refusedAt + "runs ", anySize, inBodyRoute}},
		{name: "the same with its entry and a plain build of t at top level", added: one(boundAndBuildText), admitted: boundEntry(boundAndBuildText), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "the same with its entry and a unique constraint of t in the body, the entry standing as its waiver", added: one(uniqueBoundText), admitted: boundEntry(uniqueBoundText)},
		{name: "a plain build of a partition a listed do body creates", added: one(partitionText), admitted: boundEntry(partitionText),
			refused: []string{refusedAt + "runs create index p_next_id on p_next, a table of its base", buildRoute}},
		{name: "a do body's bound written in a '…' literal, with its entry", added: one(quotedBoundText), admitted: boundEntry(quotedBoundText),
			refused: []string{refusedAt + "runs ", anySize, "write the body in a dollar quote"}},
		{name: "a template whose %L is a function call, with its entry", added: one(callArgumentText), admitted: boundEntry(callArgumentText),
			refused: []string{refusedAt + "runs ", anySize, "pass the template only variables and literals"}},
		{name: "the same with the call's value in a variable, with its entry", added: one(variableArgumentText), admitted: boundEntry(variableArgumentText)},
		{name: "a template's execute with a using, with its entry", added: one(usingText), admitted: boundEntry(usingText),
			refused: []string{refusedAt + "runs ", anySize, "drop the using"}},
		{name: "a template whose %L is a typed constant, with its entry", added: one(typedArgumentText), admitted: boundEntry(typedArgumentText),
			refused: []string{refusedAt + "runs ", anySize, "pass the template only variables and literals"}},
		{name: "a body's DDL in a block with an exception clause, with its entry", added: one(handledText), admitted: boundEntry(handledText),
			refused: []string{refusedAt + "runs ", anySize, "move the statement out of the exception block"}},
		{name: "an index on a table the change creates whose expression calls public.imm, which an earlier added migration defines, with no waiver", added: map[string]string{
			"0002_imm.up.sql": immFunction, "0003_w.up.sql": "create table w (c int);\ncreate index w_imm on w ((c + public.imm(0)));\n"},
			refused: []string{"REFUSED 0003_w.up.sql runs create index w_imm on w, which names imm, ", namedCallRoute, waiverRoute}},
		{name: "the imm index under the waiver", added: map[string]string{"0002_imm.up.sql": immFunction, "0003_w.up.sql": "create table w (c int);\n" + waiver + "create index w_imm on w ((c + public.imm(0)));\n"}},
		{name: "an index on only a partitioned table the change creates whose expression calls public.imm, with no waiver", added: map[string]string{
			"0002_imm.up.sql": immFunction, "0003_pw.up.sql": "create table pw (c int) partition by list (c);\ncreate index pw_imm on only pw ((c + public.imm(0)));\n"},
			refused: []string{"REFUSED 0003_pw.up.sql runs create index pw_imm on only pw, which names imm, ", namedCallRoute, waiverRoute}},
		{name: "the on only imm index under the waiver", added: map[string]string{"0002_imm.up.sql": immFunction, "0003_pw.up.sql": "create table pw (c int) partition by list (c);\n" + waiver + "create index pw_imm on only pw ((c + public.imm(0)));\n"}},
		{name: "an attach of a table the change creates to a keyed partitioned table it creates, whose bound calls public.fill_t(), with no waiver",
			added:   one("create table pk (id int primary key) partition by list (id);\ncreate table q (id int);\nalter table pk attach partition q for values in (public.fill_t());\n"),
			refused: []string{refusedAt + "attaches to pk the partition q, a table the change creates: ", storedBuildRoute, waiverRoute}},
		{name: "the fill_t attach under the waiver", added: one("create table pk (id int primary key) partition by list (id);\ncreate table q (id int);\n" + waiver + "alter table pk attach partition q for values in (public.fill_t());\n")},
		{name: "a plain attach of a table the change creates to a partitioned table it creates, with no waiver", added: one("create table pc (id int) partition by list (id);\ncreate table q (id int);\nalter table pc attach partition q for values in (1);\n"),
			refused: []string{refusedAt + "attaches to pc the partition q, a table the change creates: ", storedBuildRoute, waiverRoute}},
		{name: "the plain attach under the waiver", added: one("create table pc (id int) partition by list (id);\ncreate table q (id int);\n" + waiver + "alter table pc attach partition q for values in (1);\n")},
		{name: "a partition of a partitioned table the change creates, with no waiver", added: one("create table pc (id int) partition by list (id);\ncreate table pc1 partition of pc for values in (1);\n"),
			refused: []string{refusedAt + "creates pc1 as a partition of pc: ", storedBuildRoute, waiverRoute}},
		{name: "the partition under the waiver", added: one("create table pc (id int) partition by list (id);\n" + waiver + "create table pc1 partition of pc for values in (1);\n")},
		{name: "a partition of a table of the base whose bound is a typed constant, with no waiver", added: one("create table q partition of p for values in ('2'::int);\n"),
			refused: []string{refusedAt + "creates q as a partition of p: ", storedBuildRoute, waiverRoute}},
		{name: "the base table's partition under the waiver", added: one(waiver + "create table q partition of p for values in ('2'::int);\n")},
		{name: "a domain whose check calls a function of public", added: one("create domain dk as integer check (public.fill_t() is not null);\n"),
			refused: []string{refusedAt + "runs ", anySize, domainCallRoute}},
		{name: "a domain whose check applies an operator of public", added: one("create domain dk as integer check (value operator(public.===) 0);\n"),
			refused: []string{refusedAt + "runs ", "applies the operator public.===", anySize, domainCallRoute}},
		{name: "a domain whose check calls pg_catalog's", added: one("create domain dk as text check (lower(value) = value);\n")},
		{name: "an operator", added: one("create operator public.=== (leftarg = integer, rightarg = integer, function = public.ib_eq);\n"),
			refused: []string{refusedAt + "runs create operator: ", anySize, callByNameRoute}},
		{name: "a waived cast", added: one(waiver + "create cast (integer as ib_c) with function ib_to_c(integer);\n"),
			refused: []string{refusedAt + "runs create cast: ", anySize, callByNameRoute}},
		{name: "a default that calls a function an earlier added migration defines stable", added: map[string]string{
			"0002_g.up.sql": "create function g() returns int language sql stable as $f$ select 1 $f$;\n",
			"0003_z.up.sql": "alter table t add column z int default public.g();\n"},
			refused: []string{"REFUSED 0003_z.up.sql runs add column z with a default that calls g on t,", waiverRoute}},
		{name: "a listed function's body DDL and a listed call of the function", added: map[string]string{"0002_k.up.sql": checkFunction, "0003_call.up.sql": checkCall},
			admitted: AdmittedTexts{{Version: 2, Checksum: sum(checkFunction), Reason: "x"}, {Version: 3, Checksum: sum(checkCall), Reason: "x"}}, count: 2,
			refused: []string{"REFUSED 0002_k.up.sql runs ", "REFUSED 0003_call.up.sql calls ib_k, whose body runs ", inBodyRoute}},
		{name: "a plain build on a table the change creates after the revert changes it", admitted: revertList, added: map[string]string{
			"0002_text_trees.up.sql":           "create table text_trees (sum bytea, mode smallint, version int, tree bytea);\n",
			revertName:                         revert.String(),
			"29991231000001_tt_version.up.sql": "create index tt_version on text_trees (version);\n"},
			refused: []string{"REFUSED 29991231000001_tt_version.up.sql runs create index tt_version on text_trees,", buildRoute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rowBase := row.base
			if rowBase == nil {
				rowBase = base
			}
			requireAdded(t, rowBase, row.added, row.admitted, row.count, row.refused...)
		})
	}
}

// A reindex index passes under the waiver only where its index is known, the change builds an
// index of that name on a table it creates, and the base holds no index of that name: an unnamed
// build matches no name, so a reindex by the name PostgreSQL gives it is refused, and so is a
// reindex of the change's own index named as a constraint of the base is renamed to. The controls
// build u_c_idx by name, and the change's own index against a base without that rename.
func TestCheckAddedMatchesNoUnknownIndex(t *testing.T) {
	t.Parallel()
	const things = "create table things (c int primary key);\ncreate index things_c on things (c);\nalter index things_c rename to things_c2;\ncreate index things_d on things (c);\n"
	base := map[string]string{"0001_t.up.sql": things}
	withRename := map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\nalter table things rename constraint things_c_k to things_c_uniq;\n"}
	withoutRename := map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\n"}
	ownIndex := map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index things_c_uniq on u (c);\n" + waiver + "reindex index things_c_uniq;\n"}
	for _, row := range []struct {
		name    string
		base    map[string]string
		added   map[string]string
		refused []string
	}{
		{name: "a reindex of an unnamed build's index by the name PostgreSQL gives it", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index on u (c);\n" + waiver + "reindex index u_c_idx;\n"},
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index u_c_idx,", reindexRoute}},
		{name: "a reindex of the index built by name", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index u_c_idx on u (c);\n" + waiver + "reindex index u_c_idx;\n"}},
		{name: "a reindex of the change's own index named as a base constraint is renamed to", base: withRename, added: ownIndex,
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_c_uniq,", reindexRoute}},
		{name: "the same against a base without the rename", base: withoutRename, added: ownIndex},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rowBase := row.base
			if rowBase == nil {
				rowBase = base
			}
			requireAdded(t, rowBase, row.added, nil, 0, row.refused...)
		})
	}
}

// A call of a function or procedure an earlier migration defines is judged as its body's
// statements, as a body of the calling migration: the last definition below the caller's version,
// so a redefinition after the call, or in the calling migration itself, leaves the earlier body
// judged, and a body that runs a statement other than a data statement is refused at any size. A
// call of a function no migration defines reads nothing.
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
	calls := "REFUSED 0040_call.up.sql calls ib_g, whose body runs create index t_c on t: "
	for _, row := range []struct {
		name    string
		base    map[string]string
		added   map[string]string
		refused []string
	}{
		{name: "a call of an earlier function", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n"}, refused: []string{calls, anySize, inBodyRoute}},
		{name: "a redefinition before the call", base: base, added: map[string]string{"0030_f.up.sql": buildsNothing, "0040_call.up.sql": "select ib_g();\n"}},
		{name: "a redefinition after the call", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n", "0050_f.up.sql": buildsNothing}, refused: []string{calls}},
		{name: "a redefinition in the calling migration", base: base, added: map[string]string{"0040_call.up.sql": "select ib_g();\n" + buildsNothing}, refused: []string{calls}},
		{name: "a call of a function no migration defines", base: base, added: map[string]string{"0040_call.up.sql": "select now();\n"}},
		{
			name:    "a call of an earlier procedure",
			base:    withBase("0025_p.up.sql", "create procedure ib_q() language plpgsql as $p$ begin create index t_q on t (c); end $p$;\n"),
			added:   map[string]string{"0045_call.up.sql": "call ib_q();\n"},
			refused: []string{"REFUSED 0045_call.up.sql calls ib_q, whose body runs create index t_q on t: ", anySize},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, row.base, row.added, nil, 0, row.refused...)
		})
	}
}

// The base holds the tables its text leaves: a top-level rename or drop there takes the old name
// away, so a table the change creates under the old name of a table the base renamed, or the name
// of one it dropped, takes a plain build, while the new name stays the base's; a drop in a base do
// body's branch or in a base function's body may never have run, so a plain build on the change's
// table of that name is refused.
func TestCheckAddedReplaysTheBasesTopLevelRenamesAndDrops(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table ib_old (c int);\nalter table ib_old rename to ib_new;\ncreate table ib_gone (c int);\ndrop table ib_gone;\n" +
		"create table ib_branch (c int);\ndo $$ begin if false then drop table public.ib_branch; end if; end $$;\n" +
		"create table ib_body (c int);\ncreate function ib_drop() returns void language sql as $f$ drop table ib_body $f$;\n"}
	const name = "0002_added.up.sql"
	refusedAt := "REFUSED " + name + " "
	for _, row := range []struct {
		name    string
		added   string
		refused []string
	}{
		{name: "a table the change creates under the old name of a table the base renamed", added: "create table ib_old (c int);\ncreate index ib_old_c on ib_old (c);\n"},
		{name: "a table the change creates under the name of a table the base dropped", added: "create table ib_gone (c int);\ncreate index ib_gone_c on ib_gone (c);\n"},
		{name: "the new name of a table the base renamed", added: "create index ib_new_c on ib_new (c);\n", refused: []string{refusedAt + "runs create index ib_new_c on ib_new,", buildRoute}},
		{name: "a table the change creates under the name of a table a base do body drops in a branch", added: "create table ib_branch (c int);\ncreate index ib_branch_c on ib_branch (c);\n",
			refused: []string{refusedAt + "runs create index ib_branch_c on ib_branch,", buildRoute}},
		{name: "a table the change creates under the name of a table a base function's body drops", added: "create table ib_body (c int);\ncreate index ib_body_c on ib_body (c);\n",
			refused: []string{refusedAt + "runs create index ib_body_c on ib_body,", buildRoute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, nil, 0, row.refused...)
		})
	}
}

// A table the change creates counts as a table of the base once rows of the base reach it, so a
// plain build on it is refused with a marked build as its route: once the change attaches a table
// of the base to it as a partition or makes one its inheritance child, or a statement of the change
// writes rows into it from a table of the base (create table as, select into, insert … select,
// update … from), or into a partition of it that the change attached; a detach does not take that
// back. A create table if not exists never makes its table the change's, a partition of a table of
// the base included. A plain build passes on a partitioned or inheritance parent whose children
// the change creates too, on a plain partition the change creates of a table of the base, and on a
// table the change fills with literal values or from a table it creates. Each attach and partition
// of stands under the waiver, which each needs. An attach or a partition of that makes a partition
// tree deeper than one level is refused at any size, in either order, and against the base's own
// tree: a partition of a partition of the base, and a partitioned table of the base attached as a
// partition. A partition of the base's root passes.
func TestCheckAddedCountsACreatedTableAsTheBasesOnceRowsOfTheBaseReachIt(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_l.up.sql": "create table l (c int);\ncreate table lm (c int) partition by list (c);\n" +
		"create table lp (c int, d int) partition by list (c);\ncreate table lq (c int, d int) partition by list (d);\nalter table lp attach partition lq for values in (1);\n"}
	const name = "0002_added.up.sql"
	refusedAt := "REFUSED " + name + " "
	for _, row := range []struct {
		name    string
		added   string
		refused []string
	}{
		{name: "a base table attached to a partitioned table the change creates", added: "create table p (c int) partition by range (c);\n" + waiver + "alter table p attach partition l for values from (0) to (10);\ncreate index p_c on p (c);\n",
			refused: []string{refusedAt + "runs create index p_c on p,", buildRoute}},
		{name: "a base table made the child of a table the change creates", added: "create table ip (c int);\nalter table l inherit ip;\ncreate index ip_c on ip (c);\n",
			refused: []string{refusedAt + "runs create index ip_c on ip,", buildRoute}},
		{name: "a detach at top level, which CI does not follow back, before a build on the parent", added: "create table p (c int) partition by list (c);\n" + waiver + "alter table p attach partition l for values in (1);\nalter table p detach partition l;\ncreate index on p (c);\n",
			refused: []string{refusedAt + "runs create index on p, a table of its base:", buildRoute}},
		{name: "a create table if not exists of a partition of a base table, then a plain build on it", added: waiver + "create table if not exists lm1 partition of lm for values in (1);\ncreate index lm1_c on lm1 (c);\n",
			refused: []string{refusedAt + "runs create index lm1_c on lm1,", buildRoute}},
		{name: "a create table as of a base table, then a plain build on it", added: "create table t2 as select * from l;\ncreate index t2_c on t2 (c);\n",
			refused: []string{refusedAt + "runs create index t2_c on t2,", buildRoute}},
		{name: "a select into from a base table, then a plain build on it", added: "select * into t2 from l;\ncreate index t2_c on t2 (c);\n",
			refused: []string{refusedAt + "runs create index t2_c on t2,", buildRoute}},
		{name: "an insert of a base table's rows, then a plain build", added: "create table t2 (c int);\ninsert into t2 select c from l;\ncreate index t2_c on t2 (c);\n",
			refused: []string{refusedAt + "runs create index t2_c on t2,", buildRoute}},
		{name: "an update from a base table, then a plain build", added: "create table t2 (c int);\nupdate t2 set c = l.c from l;\ncreate index t2_c on t2 (c);\n",
			refused: []string{refusedAt + "runs create index t2_c on t2,", buildRoute}},
		{name: "an insert of a base table's rows into an attached partition, then a plain build on its parent", added: "create table p (c int) partition by list (c);\ncreate table q (c int);\n" + waiver + "alter table p attach partition q for values in (1);\ninsert into q select c from l where c = 1;\ncreate index p_c on p (c);\n",
			refused: []string{refusedAt + "runs create index p_c on p,", buildRoute}},
		{name: "a partitioned table the change creates with a partition it creates", added: "create table p (c int) partition by range (c);\n" + waiver + "create table p0 partition of p for values from (0) to (10);\ncreate index p_c on p (c);\n"},
		{name: "a table the change creates attached to a partitioned table it creates", added: "create table p (c int) partition by range (c);\ncreate table q (c int);\n" + waiver + "alter table p attach partition q for values from (0) to (10);\ncreate index p_c on p (c);\n"},
		{name: "an inheritance parent the change creates with a child it creates", added: "create table ip (c int);\ncreate table ic () inherits (ip);\ncreate index ip_c on ip (c);\n"},
		{name: "a plain create of a partition of a base table, then a plain build on it", added: waiver + "create table lm2 partition of lm for values in (2);\ncreate index lm2_c on lm2 (c);\n"},
		{name: "an insert of literal values, then a plain build", added: "create table t2 (c int);\ninsert into t2 values (1), (2);\ncreate index t2_c on t2 (c);\n"},
		{name: "a create table as of a table the change creates, then a plain build on it", added: "create table u (c int);\ncreate table t2 as select * from u;\ncreate index t2_c on t2 (c);\n"},
		{name: "an attach of a partition to a partition, the parent's attach first", added: "create table pp (c int, d int) partition by list (c);\ncreate table pq (c int, d int) partition by list (d);\n" + waiver + "alter table pp attach partition pq for values in (1);\ncreate table pr (c int, d int);\nalter table pq attach partition pr for values in (1);\n",
			refused: []string{refusedAt + "attaches to pq the partition pr, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "an attach of a partition to a partition, the partition's attach first", added: "create table pq (c int, d int) partition by list (d);\ncreate table pr (c int, d int);\n" + waiver + "alter table pq attach partition pr for values in (1);\ncreate table pp (c int, d int) partition by list (c);\nalter table pp attach partition pq for values in (1);\n",
			refused: []string{refusedAt + "attaches to pp the partition pq, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "a partition of a partition, the parent first", added: "create table pp (c int, d int) partition by list (c);\n" + waiver + "create table pq partition of pp for values in (1) partition by list (d);\ncreate table pr partition of pq for values in (1);\n",
			refused: []string{refusedAt + "creates pr as a partition of pq, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "a partition of a partition, the partition first", added: "create table pq (c int, d int) partition by list (d);\n" + waiver + "create table pr partition of pq for values in (1);\ncreate table pp (c int, d int) partition by list (c);\nalter table pp attach partition pq for values in (1);\n",
			refused: []string{refusedAt + "attaches to pp the partition pq, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "an attach to a partition of the base", added: "create table lr (c int, d int);\nalter table lq attach partition lr for values in (1);\n",
			refused: []string{refusedAt + "attaches to lq the partition lr, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "a partitioned table of the base attached as a partition", added: "create table root (c int) partition by list (c);\n" + waiver + "alter table root attach partition lm for values in (1);\n",
			refused: []string{refusedAt + "attaches to root the partition lm, which makes a partition tree deeper than one level, ", anySize, treeRoute}},
		{name: "an attach to the base's root", added: "create table lr (c int, d int);\n" + waiver + "alter table lp attach partition lr for values in (2);\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, nil, 0, row.refused...)
		})
	}
}

// A statement of a function's, a procedure's or a do block's body other than a data statement is
// refused at any size with no waiver, on any table, a table the change creates included, whether
// or not anything calls the function and whether or not a branch runs it: one that builds an
// index, runs reindex or cluster, changes a table, takes a relation away from its name or its tree,
// drops a column or a constraint, adds an inheritance parent or a nullable column, grants on a
// table or makes a policy; so is a body of a language the reader does not read. A body of data
// statements passes, a trigger's lock of tables and a do body's lock in a loop among them, and so
// does a do body that makes a role.
func TestCheckAddedRefusesABodyThatRebuildsOrMovesARelation(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}
	const name, u = "0002_added.up.sql", "create table u (c int);\n"
	refusedAt := "REFUSED " + name + " "
	for _, row := range []struct {
		name    string
		added   string
		count   int
		refused []string
	}{
		{name: "a build of a table the change creates", added: u + "create function ib_u() returns void language plpgsql as $f$ begin create index u_c on u (c); end $f$;\n",
			refused: []string{refusedAt + "runs create index u_c on u: ", anySize, inBodyRoute}},
		{name: "a waived reindex", added: u + waiver + "create procedure ib_r() language plpgsql as $p$ begin reindex table u; end $p$;\n",
			refused: []string{refusedAt + "runs reindex table u: ", anySize}},
		{name: "a cluster", added: u + "create function ib_c() returns void language sql as $f$ cluster u using u_c $f$;\n",
			refused: []string{refusedAt + "runs cluster u: ", anySize}},
		{name: "a type change", added: u + "create function ib_y() returns void language plpgsql as $f$ begin alter table u alter column c type bigint; end $f$;\n",
			refused: []string{refusedAt + "runs alter column c type int8 on u: ", anySize}},
		{name: "a volatile default", added: u + "create function ib_v() returns void language plpgsql as $f$ begin alter table u add column z uuid default gen_random_uuid(); end $f$;\n",
			refused: []string{refusedAt + "runs add column z with a default that calls gen_random_uuid on u: ", anySize}},
		{name: "a trigger function that builds", added: u + "create function ib_t() returns trigger language plpgsql as $f$ begin create index if not exists u_t on u (c); return new; end $f$;\n",
			refused: []string{refusedAt + "runs create index u_t on u: ", anySize}},
		{name: "a body of a language the reader does not read", added: "create function ib_py() returns int language plpython3u as $py$ return 1 $py$;\n",
			refused: []string{refusedAt + "runs ", anySize}},
		{name: "a function's rename of a table", added: u + "create function ib_m() returns void language plpgsql as $f$ begin alter table u rename to u2; end $f$;\n",
			refused: []string{refusedAt + "runs a rename or schema move of u to u2: ", anySize}},
		{name: "a function's drop of a table", added: u + "create function ib_d() returns void language sql as $f$ drop table u $f$;\n",
			refused: []string{refusedAt + "runs drop table u: ", anySize}},
		{name: "a function's drop of an index", added: u + "create function ib_i() returns void language plpgsql as $f$ begin drop index if exists u_c; end $f$;\n",
			refused: []string{refusedAt + "runs drop index u_c: ", anySize}},
		{name: "a function's detach of a partition", added: "create function ib_dp() returns void language plpgsql as $f$ begin alter table p detach partition t; end $f$;\n",
			refused: []string{refusedAt + "runs detach partition t from p: ", anySize}},
		{name: "a function's inherit", added: u + "create function ib_in() returns void language plpgsql as $f$ begin alter table t inherit u; end $f$;\n",
			refused: []string{refusedAt + "runs alter table t inherit u: ", anySize}},
		{name: "a function's nullable added column", added: "create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; alter table t add column if not exists z int; end $f$;\n",
			refused: []string{refusedAt + "runs add column z on t: ", anySize}},
		{name: "a function's create table", added: "create function ib_ct() returns void language plpgsql as $f$ begin create table ib_x (c int); end $f$;\n",
			refused: []string{refusedAt + "runs create table ib_x: ", anySize}},
		{name: "a function's grant on a table", added: "create function ib_gr() returns void language plpgsql as $f$ begin grant select on t to public; end $f$;\n",
			refused: []string{refusedAt + "runs grant on t: ", anySize}},
		{name: "a function's policy", added: "create function ib_po() returns void language plpgsql as $f$ begin create policy t_p on t using (true); end $f$;\n",
			refused: []string{refusedAt + "runs policy on t: ", anySize}},
		{name: "a do body's renames in a branch that never runs, then a build on the name", added: u + "do $$ begin if false then alter table u rename to u_old; alter table t rename to u; end if; end $$;\ncreate index u_c on u (c);\n", count: 2,
			refused: []string{refusedAt + "runs a rename or schema move of u to u_old: ", refusedAt + "runs a rename or schema move of t to u: ", anySize, inBodyRoute}},
		{name: "a do body's drop of a constraint", added: "do $$ begin alter table t drop constraint if exists t_k; end $$;\n",
			refused: []string{refusedAt + "runs drop constraint t_k on t: ", anySize, inBodyRoute}},
		{name: "a do body's alter table in a loop", added: "do $$ begin for i in 1..2 loop alter table t add column if not exists z int; end loop; end $$;\n",
			refused: []string{refusedAt + "runs add column z on t: ", anySize, inBodyRoute}},
		{name: "a body of data statements", added: "create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; insert into t values (1, 1); perform 1; truncate t; raise notice 'n'; end $f$;\n"},
		{name: "a trigger function that locks tables", added: u + "create function ib_lk() returns trigger language plpgsql as $f$ begin if tg_op = 'INSERT' then lock table t, u in row exclusive mode; end if; return new; end $f$;\n"},
		{name: "a do body of data statements in a loop", added: "do $$ begin update t set c = c; for i in 1..2 loop delete from t where c = i; end loop; end $$;\n"},
		{name: "a do body's lock in a loop, then a build of a table the change creates", added: u + "do $$ begin for i in 1..2 loop lock table u, t in share mode; end loop; end $$;\ncreate index u_c on u (c);\n"},
		{name: "a do body that makes a role", added: "do $$ begin if not exists (select from pg_roles where rolname = 'ib_reader') then create role ib_reader nologin; end if; end $$;\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, nil, row.count, row.refused...)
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
	if refusals := CheckAdded(set, set, nil); check.Added != 0 || len(refusals) != 0 {
		t.Errorf("Added = %d, CheckAdded refused %v; want 0 and nothing refused", check.Added, refusals)
	}
	t.Run("control: the same migration added", func(t *testing.T) {
		t.Parallel()
		requireAdded(t, map[string]string{"0001_t.up.sql": landed["0001_t.up.sql"]}, map[string]string{"0002_t_c.up.sql": landed["0002_t_c.up.sql"]}, nil, 1,
			"REFUSED 0002_t_c.up.sql runs create index t_c on t,", buildRoute)
	})
}
