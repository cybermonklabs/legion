package pgmigrate

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/testpg"
)

// catalogTypes, the names CheckAdded counts as pg_catalog's types, are the test server's
// pg_catalog base, range and multirange types, array types left out.
func TestCheckAddedKnowsTheServersCatalogTypeNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	rows, err := conn.Query(ctx, `select typname::text from pg_type
		where typnamespace = 'pg_catalog'::regnamespace and typtype in ('b', 'r', 'm') and typname not like '\_%'
		order by typname`)
	if err != nil {
		t.Fatal(err)
	}
	var server []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		server = append(server, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if checked := slices.Sorted(maps.Keys(catalogTypes)); !slices.Equal(checked, server) {
		t.Fatalf("CheckAdded's pg_catalog type names %q, the server's %q", checked, server)
	}
}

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
	uniqueWaiverRoute = "or merge it only with a -- pgmigrate:large-table-reviewed <reason> line before the statement"
	reindexRoute      = "write a marked build of the same definition under a new name"
	dynamicRoute      = "an added migration runs through a dynamic `execute` only SQL that the reader can read: write each statement out with its names in a string literal; a `format` template holds no quote of either kind, no backslash, no comment and no dollar quote, and each of its placeholders is a plain `%I` or `%L`, only for a part no check judges (such as an `alter role`'s role) and never for a table's or an index's name, which the later-migrations rule refuses in a placeholder, or a plain `%s` of a variable declared with the keyword type `smallint`, `integer`, `int` or `bigint` by the nearest enclosing block or for loop that declares it, standing between a space, `(`, `,` or `.` and a space, `)`, `,`, `.` or the template's end, where the base and the change define no function named `format` outside `pg_catalog`, which PostgreSQL would call in its place; and no do body, function body or execute string holds a backslash right before a `'` in a plain string, which ends the string elsewhere once `standard_conforming_strings` is off: write the string as an `E'…'` literal with the backslash doubled, which reads alike whatever that setting says"
	waiverRoute       = "merge it only with a -- pgmigrate:large-table-reviewed <reason> line before the statement"
	noWaiver          = "no waiver admits it"
	waiver            = "-- pgmigrate:large-table-reviewed t stays below 64 MiB in production\n"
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
// head of its own that adds the row's files. A plain non-unique build or a plain reindex of a table
// of the base (one the change does not create, a renamed, moved or placeholder table among them)
// is refused with a marked build as its route, whatever -- squawk-ignore or waiver line stands
// before it; so is dynamic SQL the reader cannot read, a statement it does not know, a template's
// placeholder for a whole constraint, on any table, a composite type's attribute change and a
// rename of a function or a schema, each naming its own route. A plain unique build, a unique
// constraint or an inline unique, a rewrite form, cluster, a primary key, attach partition and an
// index alter other than set or reset of a base table's index are refused unless a
// -- pgmigrate:large-table-reviewed line with a reason stands right before the statement or before
// the do block that holds it, the unique forms with a marked unique build as their other route. A
// table the change creates takes every form; a trigger's execute function and the alter role
// template run nothing the reader cannot read; and a role, its grants, default privileges, a
// policy and a function's options pass, at top level and in a do body. Above Dispatch's embedded
// set as the base, the forward migration of the revert of 20261221081302 that store/README.md
// names, the three down files in its order, passes: its build on text_trees follows its own create
// of the table in the same arm, and the base's swap of names left one table of that name.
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
	const name, marker = "0002_added.up.sql", nonTransactionalMarker + "\n"
	one := func(text string) map[string]string { return map[string]string{name: text} }
	refusedAt := "REFUSED " + name + " "
	const ibF = "0002_f.up.sql"
	withIbF := func(text string) map[string]string {
		return map[string]string{ibF: "create function ib_f() returns int language plpgsql as $f$ begin create index t_f on t (c); return 1; end $f$;\n", "0003_call.up.sql": text}
	}
	for _, row := range []struct {
		name    string
		base    map[string]string
		added   map[string]string
		count   int
		refused []string
	}{
		{name: "the map moves the base's t into s", added: one("create table s (c int);\nalter table s rename to s_old;\nalter index t rename to s;\ncreate index s_c on s (c);\n"), refused: []string{refusedAt + "runs create index s_c on s, a table of its base", buildRoute}},
		{name: "an if not exists over a table of the base", added: one("create table if not exists t (c int);\ncreate index t_c2 on t (c);\n"), refused: []string{refusedAt + "runs create index t_c2 on t,", buildRoute}},
		{name: "a composite type's attribute change", added: one("alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp", noWaiver, "create a new type, and a column of it by the new-column route"}},
		{name: "a waived composite type's attribute change", added: one(waiver + "alter type ib_comp add attribute b int;\n"), refused: []string{refusedAt + "runs alter type ib_comp", noWaiver}},
		{name: "a statement the reader does not know", added: one("refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized", a statement the reader does not know`, noWaiver, "classify the head in pgmigrate's statement reader, with its libpg_query row"}},
		{name: "an event trigger", added: one("create event trigger ib_et on ddl_command_start execute function f();\n"), refused: []string{refusedAt + "runs ", "a statement the reader does not know", noWaiver}},
		{name: "a waived statement the reader does not know", added: one(waiver + "refresh materialized view m;\n"), refused: []string{refusedAt + `runs "refresh materialized", a statement the reader does not know`, noWaiver}},
		{name: "an index alter of a base table's index", added: one("alter index t_c set tablespace pg_default;\n"), refused: []string{refusedAt + "runs alter index t_c", waiverRoute}},
		{name: "a plain build", added: one("create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build under the waiver", added: one(waiver + "create index t_c on t (c);\n"), refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a plain build of a renamed table of the base", added: one("create index r2_c on r2 (c);\n"), refused: []string{refusedAt + "runs create index r2_c on r2,", buildRoute}},
		{name: "on only an ordinary table", added: one("create index t_c on only t (c);\n"), refused: []string{refusedAt + "runs create index t_c on only t,", buildRoute}},
		{name: "a rename in one added file and a build in a later one", added: map[string]string{"0002_t3.up.sql": "alter table t rename to t3;\n", "0003_t3_c.up.sql": "create index t3_c on t3 (c);\n"}, refused: []string{"REFUSED 0003_t3_c.up.sql runs create index t3_c on t3,", buildRoute}},
		{name: "a set schema and a build in the new schema", added: one("create schema s2;\nalter table t set schema s2;\ncreate index s2_t_c on s2.t (c);\n"), refused: []string{refusedAt + "runs create index s2_t_c on s2.t,", buildRoute}},
		{name: "a unique constraint", added: one("alter table t add constraint t_k unique (k);\n"), refused: []string{refusedAt + "adds a unique constraint t_k to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "an inline unique", added: one("alter table t add column u int unique;\n"), refused: []string{refusedAt + "adds the column u with an inline unique to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a plain unique build", added: one("create unique index t_k on t (k);\n"), refused: []string{refusedAt + "runs create unique index t_k on t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a plain unique build under squawk-ignore", added: one("-- squawk-ignore require-concurrent-index-creation\ncreate unique index t_k on t (k);\n"), refused: []string{refusedAt + "runs create unique index t_k on t,", uniqueRoute}},
		{name: "a waived plain unique build", added: one(waiver + "create unique index t_k on t (k);\n")},
		{name: "a waived unique constraint", added: one(waiver + "alter table t add constraint t_k unique (k);\n")},
		{name: "a waived inline unique", added: one(waiver + "alter table t add column u int unique;\n")},
		{name: "a waived plain unique build in a do body", added: one(waiver + "do $$ begin create unique index t_k on t (k); end $$;\n")},
		{name: "a waived inline unique with a volatile default", added: one(waiver + "alter table t add column u uuid unique default gen_random_uuid();\n")},
		{name: "a waived unique build, then an unwaived one", added: one(waiver + "create unique index t_k on t (k);\ncreate unique index t_c on t (c);\n"),
			refused: []string{refusedAt + "runs create unique index t_c on t,", uniqueRoute}},
		{name: "a reindex of a table", added: one("reindex table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a reindex with concurrently false", added: one("reindex (concurrently false) table t;\n"), refused: []string{refusedAt + "runs reindex table t,", reindexRoute}},
		{name: "a unique constraint with its index's tablespace", added: one("alter table t add constraint t_u unique (c) using index tablespace pg_default;\n"), refused: []string{refusedAt + "adds a unique constraint t_u to t,", uniqueRoute, uniqueWaiverRoute}},
		{name: "a reindex of an index of the base", added: one("reindex index t_pkey;\n"), refused: []string{refusedAt + "runs reindex index t_pkey,", reindexRoute}},
		{name: "a reindex of a marked build's index of a base table", added: map[string]string{"0002_t_new.up.sql": marker + "create index concurrently if not exists t_new on t (c);\n", "0003_reindex.up.sql": "reindex index t_new;\n"}, refused: []string{"REFUSED 0003_reindex.up.sql runs reindex index t_new,", reindexRoute}},
		{name: "a build of a template's table", added: one("do $$ begin execute format('create index t_c on %I (c)', 't'); end $$;\n"), refused: []string{refusedAt + "runs create index t_c on the table an execute template names with %I,", buildRoute}},
		{name: "a function's rename", added: one("alter function ib_f() rename to ib_safe;\n"), refused: []string{refusedAt + "renames or moves the function ib_f", noWaiver, "define the function under the new name with a new create function, and drop the old one in a later migration"}},
		{name: "a schema's rename", added: one("alter schema ib rename to ib2;\n"), refused: []string{refusedAt + "renames the schema ib to ib2", noWaiver, "no migration route renames a schema", "a person plans"}},
		{name: "a template's whole constraint", added: one("do $$ begin execute format('alter table t add constraint t_k %s', 'unique (k)'); end $$;\n"),
			refused: []string{refusedAt + "runs alter table t add constraint t_k %s, a template whose %s stands for the whole constraint,", noWaiver, "write the constraint out in the template's text"}},
		{name: "a template's %s of a text variable for a whole constraint before not valid",
			added:   one("do $$ declare v text := 'check (c = 0), add constraint j unique (k), add constraint m check (true)'; begin execute format('alter table t add constraint t_k %s not valid', v); end $$;\n"),
			refused: []string{refusedAt + "runs alter table t add constraint t_k %s, a template whose %s stands for the whole constraint,", noWaiver, "write the constraint out in the template's text"}},
		{name: "a waived template's whole constraint on a table the change creates", added: one("create table u (c int);\n" + waiver + "do $$ begin execute format('alter table u add constraint u_k %I', 'x'); end $$;\n"),
			refused: []string{refusedAt + "runs alter table u add constraint u_k %I, a template whose %I stands for the whole constraint,", noWaiver}},
		{name: "a function's template of a whole constraint", added: one("create function ib_k() returns void language plpgsql as $f$ begin execute format('alter table t add constraint t_k %s', 'check (c > 0)'); end $f$;\n"), count: 2,
			refused: []string{refusedAt + "runs alter table t add constraint t_k %s,", refusedAt + "defines the function ib_k, whose body runs add constraint t_k %s on t,", definitionRoute}},
		{name: "a role, its grants, default privileges, a policy and a function's options", added: one("create role ib_reader nologin;\ngrant usage on schema public to ib_reader;\n" +
			"grant select (c) on t to ib_reader;\nrevoke all on all tables in schema public from ib_reader;\nalter default privileges revoke all on tables from ib_reader;\n" +
			"create policy t_read on t for select to ib_reader using (true);\nalter function ib_f(text) security definer;\nalter function ib_f(text) set search_path = public, pg_temp;\n")},
		{name: "a role made in a do body where it does not exist", added: one("do $$ begin if not exists (select from pg_roles where rolname = 'ib_reader') then create role ib_reader nologin; end if; end $$;\n")},
		{name: "an attach of a base table to a new parent", added: one("create table p2 (id int primary key) partition by list (id);\nalter table p2 attach partition t for values in (1);\n"), refused: []string{refusedAt + "attaches to p2 the partition t, a table of its base", waiverRoute}},
		{name: "a template's volatile default", added: one("do $$ begin execute format('alter table t add column u uuid default %s', 'gen_random_uuid()'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's new table name", added: one("do $$ begin execute format('alter table t rename to %I', 't2'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template's %L inside a string literal", added: one("do $$ declare v text := '), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = '' %L '')', v); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's %I inside a comment", added: one("do $$ begin execute format('create table u (c int) -- %I', 'x'); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a raise's format of a %s that is no integer", added: one("do $$ declare v text := 'x'; begin raise notice '%', format('select %s from %I where c = ''%L''', v, 't', v); end $$;\n")},
		{name: "a template's check of a text variable", added: one("do $$ declare v text := '1'; begin execute format('alter table t add constraint t_c check (c = %s)', v); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's ' right after a %L", added: one(`do $$ declare v text := 'a\b'; begin execute format('alter table t add constraint t_c check (c = %L''\'' ), add constraint j unique (k) --'')', v); end $$;` + "\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's -%s of an integer before a %L that starts a new line", added: one("do $$ declare h integer := -1; v text := E'x\\n0), add constraint j unique (k) --'; begin execute format('alter table t add constraint t_c check (c = -%s), add constraint t_m check (c = %L) not valid', h, v); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template's %-s of a text variable", added: one("do $$ declare v text := 'true), add constraint j unique (k'; begin execute format('alter table t add constraint t_c check (%-s)', v); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template with a comment", added: one("do $$ begin execute format('create index t_c on %I (c) /* a */', 't'); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template with a quote", added: one("do $$ begin execute format('alter table %I add constraint t_q check (c <> ''x'')', 't'); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "an execute string's backslash before a quote after standard_conforming_strings off", added: one(`do $$ begin perform set_config('standard_conforming_strings', 'off', true); execute $e$select 'a\'' ; alter table t add constraint j unique (k); --'$e$; end $$;` + "\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a do body's backslash before a quote after a set local", added: one("set local standard_conforming_strings = off;\n" + `do $$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $$;` + "\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a function body's backslash before a quote", added: one(`create function ib_bq() returns void language plpgsql as $f$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $f$;` + "\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a do body's escape string and a plain string of doubled backslashes", added: one(`do $$ begin perform E'a\'b', substring('v12' from '(\\d+)'); end $$;` + "\n")},
		{name: "a procedure body's backslash before a quote", added: one(`create procedure ib_bp() language plpgsql as $p$ begin perform 'a\'' ; alter table t add constraint j unique (k); --'; end $p$;` + "\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", "write the string as an `E'…'` literal with the backslash doubled"}},
		{name: "a template after a format function of the change", added: map[string]string{
			"0002_format.up.sql":   "create function public.format(text, integer) returns text language sql immutable as $$ select 'alter table public.t add constraint j unique (k)' $$;\n",
			"0003_template.up.sql": "do $$ declare h integer := 1; begin execute format('alter table t add constraint t_c check (c > %s)', h); end $$;\n"},
			refused: []string{"REFUSED 0003_template.up.sql runs through a dynamic execute a `format` template that public.format, a function named `format` outside `pg_catalog`, may run in place of `pg_catalog.format`", dynamicRoute}},
		{name: "a template of an int4 variable after a temporary table named int4", added: one("create temporary table int4 (a text, b text);\n" +
			"do $$ declare h int4 := row('0) not valid, add constraint j unique (k', ''); begin execute format('alter table t add constraint t_c check (c = %s) not valid', h); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a template of an integer variable after a domain named int4", added: map[string]string{
			"0002_int4.up.sql":     "create domain public.int4 as text;\n",
			"0003_template.up.sql": "do $$ declare h integer := 1; begin execute format('alter table t add constraint t_c check (c > %s)', h); end $$;\n"}},
		{name: "a template of an int4 variable", added: one("do $$ declare h int4 := 1; begin execute format('alter table t add constraint t_c check (c > %s)', h); end $$;\n"),
			refused: []string{refusedAt + "runs through a dynamic execute SQL the reader cannot read", dynamicRoute}},
		{name: "a column of text after a temporary domain named text", added: one("create domain pg_temp.text as pg_catalog.text check (value is distinct from 'x');\nalter table t add column x text;\n"),
			refused: []string{refusedAt + "runs add column x of the type text, which may name pg_temp.text, a type outside `pg_catalog`, on t, a table of its base:", waiverRoute}},
		{name: "a column of int4 after a temporary table named int4", added: one("create temporary table int4 (a text);\nalter table t add column x int4;\n"),
			refused: []string{refusedAt + "runs add column x of the type int4, which may name pg_temp.int4, a type outside `pg_catalog`, on t, a table of its base:", waiverRoute}},
		{name: "a default of now() after a function public.now of the change", added: map[string]string{
			"0002_now.up.sql":    "create function public.now() returns timestamptz language sql volatile as $$ select clock_timestamp() $$;\n",
			"0003_column.up.sql": "set local search_path = public, pg_catalog;\nalter table t add column y timestamptz default now();\n"},
			refused: []string{"REFUSED 0003_column.up.sql runs add column y with a default that calls now, which may name public.now, a function outside `pg_catalog`, on t, a table of its base:", waiverRoute}},
		{name: "a waived column of text after a temporary domain named text", added: one("create domain pg_temp.text as pg_catalog.text check (value is distinct from 'x');\n" + waiver + "alter table t add column x text;\n")},
		{name: "a column of text", added: one("alter table t add column x text;\n")},
		{name: "a column of pg_catalog.text after a temporary domain named text", added: one("create domain pg_temp.text as pg_catalog.text check (value is not null);\nalter table t add column x pg_catalog.text;\n")},
		{name: "a column of int after a temporary domain named int4", added: one("create domain pg_temp.int4 as pg_catalog.text check (value is not null);\nalter table t add column x int;\n")},
		{name: "a column of an enum the change creates", added: one("create type mood as enum ('a');\nalter table t add column m mood;\n")},
		{name: "a default of now()", added: one("alter table t add column y timestamptz default now();\n")},
		{name: "a template's %s call of an added function", added: withIbF("do $$ begin execute format('select %s', 'ib_f()'); end $$;\n"), count: 3, refused: []string{"REFUSED 0002_f.up.sql runs create index t_f on t,", "REFUSED 0002_f.up.sql defines the function ib_f, whose body runs create index t_f on t,", "REFUSED 0003_call.up.sql runs through a dynamic execute", dynamicRoute}},
		{name: "a for loop over a template's %s call", added: withIbF("do $$ declare r record; begin for r in execute format('select %s', 'ib_f()') loop end loop; end $$;\n"), count: 3, refused: []string{"REFUSED 0003_call.up.sql runs through a dynamic execute", dynamicRoute}},
		{name: "a cursor opened for an execute that calls an added function", added: withIbF("do $$ declare c refcursor; x text; begin open c no scroll for execute 'select ib_f()'; fetch c into x; end $$;\n"), count: 3, refused: []string{"REFUSED 0003_call.up.sql calls ib_f, whose body runs create index t_f on t,", buildRoute}},
		{name: "a for loop over an execute that calls an added function", added: withIbF("do $$ declare a text; b int; begin for a, b in execute 'select ib_f(), 1' loop end loop; end $$;\n"), count: 3, refused: []string{"REFUSED 0003_call.up.sql calls ib_f, whose body runs create index t_f on t,", buildRoute}},
		{name: "a positional placeholder", added: one("do $$ begin execute format('create index t_n on %1$I (c)', 't'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "an escaped literal", added: one("do $$ begin execute E'\\x63reate index t_n on t (c)'; end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a do block of a quoted body", added: one("do 'begin create index t_n on t (c); end';\n"), refused: []string{refusedAt + "runs create index t_n on t,", buildRoute}},
		{name: "a do block a template writes", added: one("do $$ begin execute format('do %L', 'begin create index t_n on t (c); end'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template that is the whole statement", added: one("do $$ begin execute format('%s', 'create index t_c on t (c)'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template whose placeholder makes a build unique", added: one("do $$ begin execute format('create %s index t_c on t (c)', 'unique'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a template whose placeholder picks a reindex's kind", added: one("do $$ begin execute format('reindex %s t', 'table'); end $$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a function that executes SQL that is not a literal", added: one("create function f() returns void language plpgsql as $f$ declare q text; begin q := 'select 1'; execute q; end $f$;\n"), refused: []string{refusedAt + "runs through a dynamic execute", dynamicRoute}},
		{name: "a function whose body builds an index of a base table", added: one("create function ib_b() returns void language plpgsql as $f$ begin create index t_c on t (c); end $f$;\n"), count: 2, refused: []string{refusedAt + "runs create index t_c on t,", buildRoute, refusedAt + "defines the function ib_b, whose body runs create index t_c on t,", definitionRoute}},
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
		{name: "the forward migration of the revert of 20261221081302 above the embedded set", base: embedded,
			added: map[string]string{"29991231000000_text_trees_unpartitioned.up.sql": revert.String()}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rowBase := row.base
			if rowBase == nil {
				rowBase = base
			}
			requireAdded(t, rowBase, row.added, row.count, row.refused...)
		})
	}
}

// A reindex index passes only where its index is known, the change builds an index of that name on
// a table it creates, and the base holds no index of that last name, in any schema: an unnamed
// build matches no name, so a template's reindex of the base's things_pkey after it is refused,
// naming the placeholder; and a temporary table's index that takes the name of an index of the base
// (one a base statement builds or renames to, or renames a constraint to, or the name PostgreSQL
// gives a base table's primary key) leaves that name the base's, so its reindex, qualified or not,
// is refused, and so is an alter index of it with no waiver. The control builds u_c_idx by name, a
// temporary table's index of a new name, and an index of the change's own table named as a
// constraint of the base is renamed to, against a base without that rename.
func TestCheckAddedMatchesNoUnknownIndex(t *testing.T) {
	t.Parallel()
	const things = "create table things (c int primary key);\ncreate index things_c on things (c);\nalter index things_c rename to things_c2;\ncreate index things_d on things (c);\n"
	base := map[string]string{"0001_t.up.sql": things}
	withRename := map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\nalter table things rename constraint things_c_k to things_c_uniq;\n"}
	withoutRename := map[string]string{"0001_t.up.sql": things, "0002_k.up.sql": "alter table things add constraint things_c_k unique (c);\n"}
	shadow := func(index, then string) map[string]string {
		return map[string]string{"0003_u.up.sql": "create temp table x (c int);\ncreate index " + index + " on x (c);\n" + then}
	}
	ownIndex := map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index things_c_uniq on u (c);\nreindex index things_c_uniq;\n"}
	for _, row := range []struct {
		name    string
		base    map[string]string
		added   map[string]string
		refused []string
	}{
		{name: "a template's reindex after an unnamed build", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index on u (c);\ndo $$ begin execute format('reindex index %I', 'things_pkey'); end $$;\n"},
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index %I,", reindexRoute}},
		{name: "a reindex of the index built by name", added: map[string]string{"0003_u.up.sql": "create table u (c int);\ncreate index u_c_idx on u (c);\nreindex index u_c_idx;\n"}},
		{name: "a reindex of a temporary table's index named like a base build", added: shadow("things_d", "reindex index things_d;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_d,", reindexRoute}},
		{name: "a reindex of public's name of it", added: shadow("things_d", "reindex index public.things_d;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_d,", reindexRoute}},
		{name: "a reindex of a temporary table's index named like a base index's new name", added: shadow("things_c2", "reindex index things_c2;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_c2,", reindexRoute}},
		{name: "a reindex of a temporary table's index named like a base primary key's", added: shadow("things_pkey", "reindex index things_pkey;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_pkey,", reindexRoute}},
		{name: "an alter index of a temporary table's index named like a base build", added: shadow("things_d", "alter index things_d set tablespace pg_default;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs alter index things_d,", waiverRoute}},
		{name: "the same, unqualified under public first", added: shadow("things_d", "set local search_path = public, pg_temp;\nreindex index things_d;\n"),
			refused: []string{"REFUSED 0003_u.up.sql runs reindex index things_d,", reindexRoute}},
		{name: "a reindex of a temporary table's index of a new name", added: shadow("x_c", "reindex index x_c;\n")},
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
			requireAdded(t, rowBase, row.added, 0, row.refused...)
		})
	}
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

// CheckAdded reads a name as every table of its last name the base and the change hold, in any
// schema: a temporary table, or a table the change creates in another schema or through its
// search_path (set local, set_config, a do body's set_config of a search_path it computes, or a
// session's search_path an earlier added migration set), that takes the name of a table of the base
// leaves that name the base's, so a plain build on it is refused, qualified or not, in the same
// migration or a later one; and a table the change creates beside a base table of its name in
// another schema is the base's too. A temporary table of a name the base lacks is the change's.
// The base holds the tables its text leaves: a top-level rename or drop there takes one table of
// its name away, so the base's rename of ib_x.t leaves public.t the base's, and a table the change
// creates under the old name of a table the base renamed, or the name of one it dropped, takes a
// plain build; a drop in a base do body's branch or in a base function's body may never have run,
// so a plain build on the change's table of that name is refused.
func TestCheckAddedReadsANameAsEveryTableOfItsLastName(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int);\ncreate schema ib_x;\ncreate table ib_x.big (n int);\n" +
		"create table ib_x.t (c int);\nalter table ib_x.t rename to t9;\ncreate table ib_old (c int);\nalter table ib_old rename to ib_new;\ncreate table ib_gone (c int);\ndrop table ib_gone;\n" +
		"create table ib_branch (c int);\ndo $$ begin if false then drop table public.ib_branch; end if; end $$;\n" +
		"create table ib_body (c int);\ncreate function ib_drop() returns void language sql as $f$ drop table ib_body $f$;\n"}
	const name, next = "0002_added.up.sql", "0003_next.up.sql"
	refusedAt, refusedNext := "REFUSED "+name+" ", "REFUSED "+next+" "
	for _, row := range []struct {
		name        string
		added, then string
		refused     []string
	}{
		{name: "a temporary table shadows a base table, then a plain build on public.t", added: "create temp table t (c int) on commit drop;\ncreate index t_c on public.t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a temporary table shadows a base table, then an unqualified build", added: "create temp table t (c int) on commit drop;\ncreate index t_c on t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a temporary table under public first, then an unqualified build", added: "set local search_path = public, pg_temp;\ncreate temp table t (c int);\ncreate index t_c on t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a table created through search_path shadows a base table", added: "create schema ib_y;\nset local search_path = ib_y, public;\ncreate table t (c int);\ncreate index t_c on public.t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a table created through set_config's search_path shadows a base table", added: "create schema ib_y;\nselect set_config('search_path', 'ib_y, public', true);\ncreate table t (c int);\ncreate index t_c on public.t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a table created through a do body's set_config of a computed search_path shadows a base table", added: "create schema ib_y;\ndo $$ begin perform set_config('search_path', 'ib_y' || ', public', true); end $$;\ncreate table t (c int);\ncreate index t_c on public.t (c);\n",
			refused: []string{refusedAt + "runs create index t_c on t,", buildRoute}},
		{name: "a temporary table one added migration makes, then an unqualified build in the next", added: "create temp table t (c int);\n", then: "create index t_c on t (c);\n",
			refused: []string{refusedNext + "runs create index t_c on t,", buildRoute}},
		{name: "a table one added migration makes under a session search_path, then an unqualified build in the next", added: "create schema ib_y;\nset search_path = ib_y, public;\ncreate table t (c int);\n", then: "create index t_c on t (c);\n",
			refused: []string{refusedNext + "runs create index t_c on t,", buildRoute}},
		{name: "a table the change creates in public beside a base table of its name in another schema", added: "create table big (n int);\nset local search_path = ib_x, public;\ncreate index big_n on big (n);\n",
			refused: []string{refusedAt + "runs create index big_n on big,", buildRoute}},
		{name: "a temporary table of a new name", added: "create temp table u (c int) on commit drop;\ncreate index u_c on u (c);\n"},
		{name: "a table the change creates under the old name of a table the base renamed", added: "create table ib_old (c int);\ncreate index ib_old_c on ib_old (c);\n"},
		{name: "a table the change creates under the name of a table the base dropped", added: "create table ib_gone (c int);\ncreate index ib_gone_c on ib_gone (c);\n"},
		{name: "a table the change creates under the name of a table a base do body drops in a branch", added: "create table ib_branch (c int);\ncreate index ib_branch_c on ib_branch (c);\n",
			refused: []string{refusedAt + "runs create index ib_branch_c on ib_branch,", buildRoute}},
		{name: "a table the change creates under the name of a table a base function's body drops", added: "create table ib_body (c int);\ncreate index ib_body_c on ib_body (c);\n",
			refused: []string{refusedAt + "runs create index ib_body_c on ib_body,", buildRoute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			added := map[string]string{name: row.added}
			if row.then != "" {
				added[next] = row.then
			}
			requireAdded(t, base, added, 0, row.refused...)
		})
	}
}

// A table the change creates counts as a table of the base once the change attaches a table of the
// base to it as a partition (under a waiver) or makes one its inheritance child, so a plain build
// on it, which reaches the base table's rows, is refused with a marked build as its route. A plain
// build on a partitioned or inheritance parent the change creates whose children the change
// creates too passes.
func TestCheckAddedCountsACreatedTableAsTheBasesOnceABaseTableJoinsItsTree(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_l.up.sql": "create table l (c int);\n"}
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
		{name: "a partitioned table the change creates with a partition it creates", added: "create table p (c int) partition by range (c);\ncreate table p0 partition of p for values from (0) to (10);\ncreate index p_c on p (c);\n"},
		{name: "a table the change creates attached to a partitioned table it creates", added: "create table p (c int) partition by range (c);\ncreate table q (c int);\nalter table p attach partition q for values from (0) to (10);\ncreate index p_c on p (c);\n"},
		{name: "an inheritance parent the change creates with a child it creates", added: "create table ip (c int);\ncreate table ic () inherits (ip);\ncreate index ip_c on ip (c);\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, 0, row.refused...)
		})
	}
}

// A definition of a function or a procedure whose body runs a statement other than a data
// statement (a row write, a read, a truncate or a lock) is refused with no waiver, on any table, a
// table the change creates included, whether or not anything calls it: one that builds an index,
// runs reindex or cluster, changes a table, takes a relation away from its name or its tree, drops a
// column or a constraint, adds an inheritance parent or a nullable column, grants, makes a policy
// or a role; so is a body of a language the reader does not read. A body of data statements, a
// trigger's lock of tables among them, passes.
func TestCheckAddedRefusesABodyThatRebuildsOrMovesARelation(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}
	const name, u = "0002_added.up.sql", "create table u (c int);\n"
	refusedAt := "REFUSED " + name + " "
	for _, row := range []struct {
		name    string
		added   string
		refused []string
	}{
		{name: "a build of a table the change creates", added: u + "create function ib_u() returns void language plpgsql as $f$ begin create index u_c on u (c); end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_u, whose body runs create index u_c on u,", noWaiver}},
		{name: "a waived reindex", added: u + waiver + "create procedure ib_r() language plpgsql as $p$ begin reindex table u; end $p$;\n",
			refused: []string{refusedAt + "defines the function ib_r, whose body runs reindex table u,", noWaiver}},
		{name: "a cluster", added: u + "create function ib_c() returns void language sql as $f$ cluster u using u_c $f$;\n",
			refused: []string{refusedAt + "defines the function ib_c, whose body runs cluster u,"}},
		{name: "a type change", added: u + "create function ib_y() returns void language plpgsql as $f$ begin alter table u alter column c type bigint; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_y, whose body runs alter column c type int8 on u,"}},
		{name: "a volatile default", added: u + "create function ib_v() returns void language plpgsql as $f$ begin alter table u add column z uuid default gen_random_uuid(); end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_v, whose body runs add column z with a default that calls gen_random_uuid on u,"}},
		{name: "a trigger function that builds", added: u + "create function ib_t() returns trigger language plpgsql as $f$ begin create index if not exists u_t on u (c); return new; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_t, whose body runs create index u_t on u,"}},
		{name: "a body of a language the reader does not read", added: "create function ib_py() returns int language plpython3u as $py$ return 1 $py$;\n",
			refused: []string{refusedAt + "defines the function ib_py, whose body runs a body of language plpython3u, which the reader does not read,"}},
		{name: "a function's rename of a table", added: u + "create function ib_m() returns void language plpgsql as $f$ begin alter table u rename to u2; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_m, whose body runs a rename or schema move of u to u2,", noWaiver}},
		{name: "a procedure's schema move of a table", added: u + "create procedure ib_s() language plpgsql as $p$ begin alter table u set schema s; end $p$;\n",
			refused: []string{refusedAt + "defines the function ib_s, whose body runs a rename or schema move of u to s.u,"}},
		{name: "a function's drop of a table", added: u + "create function ib_d() returns void language sql as $f$ drop table u $f$;\n",
			refused: []string{refusedAt + "defines the function ib_d, whose body runs drop table u,"}},
		{name: "a function's drop of an index", added: u + "create function ib_i() returns void language plpgsql as $f$ begin drop index if exists u_c; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_i, whose body runs drop index u_c,"}},
		{name: "a function's detach of a partition", added: "create function ib_dp() returns void language plpgsql as $f$ begin alter table p detach partition t; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_dp, whose body runs detach partition t from p,", noWaiver}},
		{name: "a function's drop of a constraint", added: "create function ib_dc() returns void language plpgsql as $f$ begin alter table t drop constraint if exists t_k; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_dc, whose body runs drop constraint t_k on t,", noWaiver}},
		{name: "a function's inherit", added: u + "create function ib_in() returns void language plpgsql as $f$ begin alter table t inherit u; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_in, whose body runs alter table t inherit u,", noWaiver}},
		{name: "a function's nullable added column", added: "create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; alter table t add column if not exists z int; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_ok, whose body runs add column z on t,", noWaiver}},
		{name: "a function's create table", added: "create function ib_ct() returns void language plpgsql as $f$ begin create table ib_x (c int); end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_ct, whose body runs create table ib_x,", noWaiver}},
		{name: "a function's grant", added: "create function ib_gr() returns void language plpgsql as $f$ begin grant select on t to public; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_gr, whose body runs grant on t,", noWaiver}},
		{name: "a function's policy and role", added: "create function ib_po() returns void language plpgsql as $f$ begin create policy t_p on t using (true); create role ib_r; end $f$;\n",
			refused: []string{refusedAt + "defines the function ib_po, whose body runs policy on t, create role,", noWaiver}},
		{name: "a body of data statements", added: "create function ib_ok() returns void language plpgsql as $f$ begin update t set c = c; insert into t values (1, 1); perform 1; truncate t; raise notice 'n'; end $f$;\n"},
		{name: "a trigger function that locks tables", added: u + "create function ib_lk() returns trigger language plpgsql as $f$ begin if tg_op = 'INSERT' then lock table t, u in row exclusive mode; end if; return new; end $f$;\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, 0, row.refused...)
		})
	}
}

// A do body's statement other than a data statement is judged where it stands, and then each name
// it touches is unknown, and so a table of the base, for each later statement; inside a loop, from
// the loop's first statement. A plain create of the name with its schema written makes it the
// change's again for later statements of its arm, not past the arm's end, not in its block's
// exception handler, which runs once the rollback restores the old table, and never from inside
// a loop. So a build or a column change on a name that a do body renamed, detached from, dropped a
// constraint or a column of, or gave a primary key, in a branch that may never run, is refused, and
// so is a loop's volatile default on a table the change creates, and a loop's build on a table the
// change creates that the loop attaches a base table to; a build in the same arm as the
// plain create passes, and so does a do body of data statements, in a loop too, a lock among them,
// and a loop of grants, revokes, a policy, a role and default privileges on a table the change
// creates, which touch nothing either check reads, before a build of that table. A detach at top
// level is not refused, though a build after it on a parent that held a table of the base still
// is: CI does not follow the detach back.
func TestCheckAddedCountsADoBodysNamesAsTheBases(t *testing.T) {
	t.Parallel()
	base := map[string]string{"0001_t.up.sql": "create table t (c int, k int);\n"}
	const name = "0002_added.up.sql"
	refusedAt := "REFUSED " + name + " "
	for _, row := range []struct {
		name    string
		added   string
		refused []string
	}{
		{name: "a rename in a branch that never runs, then a build on the name", added: "create table u (c int);\ndo $$ begin if false then alter table u rename to u_old; alter table t rename to u; end if; end $$;\ncreate index u_c on u (c);\n",
			refused: []string{refusedAt + "runs create index u_c on u, a table of its base:", buildRoute}},
		{name: "a detach in a branch, then a build on the parent", added: "create table p (c int) partition by list (c);\ncreate table q (c int);\nalter table p attach partition q for values in (1);\ndo $$ begin if false then alter table p detach partition q; end if; end $$;\ncreate index on p (c);\n",
			refused: []string{refusedAt + "runs create index on p, a table of its base:", buildRoute}},
		{name: "a drop of a constraint in a branch, then a type change", added: "create table u (c int unique);\ndo $$ begin if false then alter table u drop constraint u_c_key; end if; end $$;\nalter table u alter column c type bigint;\n",
			refused: []string{refusedAt + "runs alter column c type int8 on u, a table of its base:", waiverRoute}},
		{name: "a drop of a column in a branch, then a build", added: "create table u (c int, k int);\ndo $$ begin if false then alter table u drop column k; end if; end $$;\ncreate index u_c on u (c);\n",
			refused: []string{refusedAt + "runs create index u_c on u, a table of its base:", buildRoute}},
		{name: "a primary key using an index in a branch, then an attach to a keyed parent", added: "create table l (id int not null);\ncreate unique index l_a on l (id);\ndo $$ begin if false then alter table l add constraint l_a primary key using index l_a; end if; end $$;\ncreate table p (id int not null, primary key (id)) partition by range (id);\nalter table p attach partition l for values from (0) to (10);\n",
			refused: []string{refusedAt + "attaches to p the partition l, a table of its base:", waiverRoute}},
		{name: "a body's rename of another table to the partition's name, then an attach", added: "create table l (id int not null);\ncreate index l_id on l (id);\ncreate table m (id int not null);\ndo $$ begin alter table public.l rename to l_old; alter table public.m rename to l; end $$;\ncreate table p (id int not null) partition by range (id);\ncreate index p_id on p (id);\nalter table p attach partition l for values from (0) to (10);\n",
			refused: []string{refusedAt + "attaches to p the partition l, a table of its base:", waiverRoute}},
		{name: "a loop's volatile default on a table the change creates", added: "create table u (c int);\ndo $$ begin for i in 1..2 loop alter table u add column if not exists z uuid default gen_random_uuid(); end loop; end $$;\n",
			refused: []string{refusedAt + "runs add column z with a default that calls gen_random_uuid on u, a table of its base:", waiverRoute}},
		{name: "a loop's build on a table the change creates and waived attach of a base table to it", added: "create table p (c int) partition by list (c);\n" + waiver + "do $$ begin for i in 1..2 loop create index if not exists p_c on p (c); alter table p attach partition t for values in (1); end loop; end $$;\n",
			refused: []string{refusedAt + "runs create index p_c on p, a table of its base:", buildRoute}},
		{name: "a plain create past its arm", added: "do $$ begin if false then drop table public.t; create table public.t (c int); end if; create index t_c on public.t (c); end $$;\n",
			refused: []string{refusedAt + "runs create index t_c on t, a table of its base:", buildRoute}},
		{name: "a plain create in a loop", added: "do $$ begin for i in 1..2 loop drop table if exists public.u2; create table public.u2 (c int); create index u2_c on public.u2 (c); end loop; end $$;\n",
			refused: []string{refusedAt + "runs create index u2_c on u2, a table of its base:", buildRoute}},
		{name: "a plain create in a block, then a build in its exception handler", added: "do $$ begin begin drop table public.t; create table public.t (c int); raise exception 'x'; exception when others then create index t_c on public.t (c); end; end $$;\n",
			refused: []string{refusedAt + "runs create index t_c on t, a table of its base:", buildRoute}},
		{name: "a build in the same arm as a plain create", added: "do $$ begin if true then drop table public.t; create table public.t (c int); create index t_c on public.t (c); end if; end $$;\n"},
		{name: "a do body of data statements", added: "do $$ begin update t set c = c; for i in 1..2 loop delete from t where c = i; end loop; end $$;\n"},
		{name: "a do body's lock in a loop, then a build of a table the change creates", added: "create table u (c int);\ndo $$ begin for i in 1..2 loop lock table u, t in share mode; end loop; end $$;\ncreate index u_c on u (c);\n"},
		{name: "a do body's grants, policy, role and default privileges in a loop, then a build of a table the change creates", added: "create table u (c int);\n" +
			"do $$ begin for i in 1..2 loop grant select on u to public; revoke select on u from public; create policy u_p on u using (true); create role ib_r; alter default privileges grant select on tables to public; end loop; end $$;\n" +
			"create index u_c on u (c);\n"},
		{name: "a detach at top level, which CI does not follow back, before a build on the parent", added: "create table p (c int) partition by list (c);\n" + waiver + "alter table p attach partition t for values in (1);\nalter table p detach partition t;\ncreate index on p (c);\n",
			refused: []string{refusedAt + "runs create index on p, a table of its base:", buildRoute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireAdded(t, base, map[string]string{name: row.added}, 0, row.refused...)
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
