package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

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

func TestCheckEditsAcceptsAnAddedBaselineThatKeepsItsFiles(t *testing.T) {
	t.Parallel()
	covers := coveredRecords(loadSet(t, craftedOrdinary()), 1, 2, 3)
	checkEdits(t, StatementRule, craftedOrdinary(), withFile(craftedOrdinary(), "0004_baseline.up.sql", baselineText(covers, "select 1;\n")), 3, 0)
}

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

func requireNoReplacesLine(t *testing.T, report string) {
	t.Helper()
	if strings.Contains(report, "-- replaces:") {
		t.Errorf("report = %q; want no -- replaces: line in it, since no replaces line mends a changed statement", report)
	}
}

func TestCheckEditsRefusesAChangedStatementOfALandedMigration(t *testing.T) {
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

func TestCheckEditsAcceptsAProseOnlyEditWithItsReplacesLine(t *testing.T) {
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

func TestCheckEditsRefusesARemovedDirectiveOfALandedMigration(t *testing.T) {
	t.Parallel()
	const name = "0001_index.up.sql"
	const rest = "create index concurrently if not exists things_kind on things (kind);\n"
	const baseText = nonTransactionalMarker + "\n" + rest
	declares := "-- replaces: " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String() + "\n"
	base := map[string]string{name: baseText}
	for rowName, tc := range map[string]struct{ head, difference string }{
		"control: the base's own file":        {head: baseText},
		"the directive line removed":          {head: rest + declares, difference: `it lacks the directive line "-- pgmigrate:non-transactional" of the base's line 1`},
		"the directive's text changed":        {head: "-- pgmigrate:statement-timeout 1s\n" + rest + declares, difference: `its line 1 has the directive line "-- pgmigrate:statement-timeout 1s" where the base's line 1 has "-- pgmigrate:non-transactional"`},
		"the directive's line ending changed": {head: nonTransactionalMarker + "\r\n" + rest + declares, difference: `its line 1 has the directive line "-- pgmigrate:non-transactional\r" where the base's line 1 has "-- pgmigrate:non-transactional"`},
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

func TestCheckEditsRefusesAChangeInsideAFunctionBody(t *testing.T) {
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

func TestCheckEditsKeepsLandedSupersedesLines(t *testing.T) {
	t.Parallel()
	const first, second, next = "0001_first.up.sql", "0002_second.up.sql", "0003_next.up.sql"
	const firstText, secondText, nextText = "select 1;\n", "select 2;\n", "select 3;\n"
	firstLine := "-- pgmigrate:supersedes " + Identity{Name: first, Checksum: sha256Hex(firstText)}.String()
	secondLine := "-- pgmigrate:supersedes " + Identity{Name: second, Checksum: sha256Hex(secondText)}.String()
	ordinary := map[string]string{first: firstText, second: secondText, next: nextText}
	for _, rule := range []EditRule{StatementRule, ReplacesRule} {
		t.Run(rule.String(), func(t *testing.T) {
			t.Run("a new superseding file passes", func(t *testing.T) {
				head := withFile(ordinary, "0004_superseding.up.sql", firstLine+"\nselect 4;\n")
				checkEdits(t, rule, ordinary, head, 3, 0)
			})
			for name, tc := range map[string]struct {
				base, head string
				line       string
			}{
				"added":               {base: nextText, head: firstLine + "\n" + nextText, line: firstLine},
				"removed":             {base: firstLine + "\n" + nextText, head: nextText, line: firstLine},
				"changed target":      {base: firstLine + "\n" + nextText, head: secondLine + "\n" + nextText, line: secondLine},
				"changed line ending": {base: firstLine + "\n" + nextText, head: firstLine + "\r\n" + nextText, line: firstLine},
				"moved":               {base: firstLine + "\n" + nextText, head: "-- A header.\n" + firstLine + "\n" + nextText, line: firstLine},
			} {
				t.Run(name+" with valid replaces lines", func(t *testing.T) {
					base := withFile(ordinary, next, tc.base)
					head := withFile(ordinary, next, tc.head+"-- replaces: "+Identity{Name: next, Checksum: sha256Hex(tc.base)}.String()+"\n")
					report := checkEdits(t, rule, base, head, 2, 0, next, "line", tc.line, "leave the file as the base has it", "ordinary new migration")
					requireNoReplacesLine(t, report)
				})
			}
		})
	}
}

func TestCheckEditsGivesAnEligibleSupersedesLine(t *testing.T) {
	t.Parallel()
	const name, baseText = "0001_first.up.sql", "select 1;\n"
	base := map[string]string{name: baseText}
	head := withFile(base, name, "select 2;\n-- replaces: "+Identity{Name: name, Checksum: sha256Hex(baseText)}.String()+"\n")
	line := "-- pgmigrate:supersedes " + Identity{Name: name, Checksum: sha256Hex(baseText)}.String()
	for _, rule := range []EditRule{StatementRule, ReplacesRule} {
		t.Run(rule.String(), func(t *testing.T) {
			if rule == StatementRule {
				report := checkEdits(t, rule, base, head, 0, 0, "write the change as a new migration", line)
				requireNoReplacesLine(t, report)
			} else {
				checkEdits(t, rule, base, head, 0, 1)
			}
			checkEdits(t, rule, base, withFile(base, "0002_next.up.sql", line+"\nselect 2;\n"), 1, 0)
		})
	}
}

func TestCheckEditsAsksForAnOrdinaryMigrationWhenSupersedingIsIneligible(t *testing.T) {
	t.Parallel()
	const first, second = "0001_first.up.sql", "0002_second.up.sql"
	const firstText, secondText = "select 1;\n", "select 2;\n"
	pair := map[string]string{first: firstText, second: secondText}
	superseding := "-- pgmigrate:supersedes " + Identity{Name: first, Checksum: sha256Hex(firstText)}.String() + "\n" + secondText
	covered := withFile(pair, "0003_baseline.up.sql", baselineText(coveredRecords(loadSet(t, pair), 1, 2), "select 3;\n"))
	for name, tc := range map[string]struct {
		base     map[string]string
		head     map[string]string
		file     string
		deferred bool
	}{
		"covered by a landed baseline": {base: covered, file: first},
		"covered by a new baseline":    {base: pair, head: covered, file: first},
		"already superseded":           {base: withFile(pair, second, superseding), file: first},
		"superseded by a new file":     {base: pair, head: withFile(pair, "0003_next.up.sql", "-- pgmigrate:supersedes "+Identity{Name: first, Checksum: sha256Hex(firstText)}.String()+"\nselect 3;\n"), file: first},
		"supersedes another":           {base: withFile(pair, second, superseding), file: second},
		"baseline itself":              {base: covered, file: "0003_baseline.up.sql"},
		"deferred index":               {base: pair, file: first, deferred: true},
	} {
		t.Run(name, func(t *testing.T) {
			head := tc.head
			if head == nil {
				head = tc.base
			}
			text := tc.base[tc.file]
			changed := strings.Replace(text, "select ", "select 10 + ", 1)
			head = withFile(head, tc.file, changed+"-- replaces: "+Identity{Name: tc.file, Checksum: sha256Hex(text)}.String()+"\n")
			baseSet, headSet := loadSet(t, tc.base), loadSet(t, head)
			check := CheckEdits("dispatch", StatementRule, baseSet, headSet, func(version int) bool {
				return tc.deferred && version == 1
			})
			var report strings.Builder
			check.Write(&report)
			t.Logf("report:\n%s", report.String())
			if len(check.Refusals) != 1 || !strings.Contains(report.String(), "ordinary new migration") || strings.Contains(report.String(), "-- pgmigrate:supersedes") {
				t.Errorf("report = %q; want one refusal asking for an ordinary new migration and no supersedes line", report.String())
			}
			requireNoReplacesLine(t, report.String())
			checkEdits(t, StatementRule, tc.base, withFile(tc.base, "0004_repair.up.sql", "select 4;\n"), len(tc.base), 0)
		})
	}
}
