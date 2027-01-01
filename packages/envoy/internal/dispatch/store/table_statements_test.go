package store

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const tableStatementsPath = "packages/envoy/internal/dispatch/store/table_statements.txt"

var (
	thingKinds    = []string{"node", "text", "link", "judgement", "mark", "actor", "event", "delivery", "observation", "view", "duty", "setting"}
	temporaryPart = regexp.MustCompile(`^(.*\S), then ([A-Z][A-Z0-9]*-[0-9]+) deletes it$`)
)

type tableStatement struct {
	Table, Kind, Holds string
	From, Into         []string
	Temporary          bool
	Replaces, Nearest  string
}

func TestEveryTableStatesWhatItHolds(t *testing.T) {
	t.Parallel()
	stated, err := os.ReadFile("table_statements.txt")
	if err != nil {
		t.Fatal(err)
	}
	standing, err := os.ReadFile("testdata/standing_tables.txt")
	if err != nil {
		t.Fatal(err)
	}
	database := openTestStore(t)
	for _, problem := range statementProblems(string(stated), string(standing), readStatedRelations(t, database)) {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `create table aaa_second_posts (id bigint)`); err != nil {
		t.Fatal(err)
	}
	problems := statementProblems(string(stated), string(standing), readStatedRelations(t, database))
	if len(problems) != 1 || !strings.Contains(problems[0], "aaa_second_posts has no line") {
		t.Errorf("control, a table with no statement: %q, want it named alone", problems)
	}
}

func TestATableStatementIsRefused(t *testing.T) {
	t.Parallel()
	relations := map[string]statedRelation{
		"list":  {Name: "list", View: true, ReadsAsker: true},
		"old":   {Name: "old"},
		"part":  {Name: "part", Partition: true},
		"posts": {Name: "posts"},
	}
	const standing = "# names\ngone\nold\nposts\n"
	const old, posts = "old text | the posts of before | until posts holds its rows, then ABC-1 deletes it | into posts", "posts text | the posts"
	for _, row := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"every table has its statement", []string{old, posts}, ""},
		{"no statement", []string{posts}, "old has no line"},
		{"no words of what it holds", []string{old, "posts text |"}, "does not say what posts holds"},
		{"an unknown kind", []string{old, "posts thing | the posts"}, `gives posts the kind "thing"`},
		{"an unknown part", []string{old, posts + " | because of speed"}, `part "because of speed"`},
		{"a part twice", []string{old, posts + " | nearest old: it is old | nearest old: it is old"}, "gives posts the part nearest twice"},
		{"a table that is not there", []string{"away text | nothing", old, posts}, "names away, which is no table"},
		{"a view of the schema", []string{"list view | the list | from posts", old, posts}, "names list, which is no table"},
		{"a partition", []string{old, "part text | a part", posts}, "names part, which is no table"},
		{"the wrong order", []string{posts, old}, "out of order"},
		{"a name twice", []string{old, old, posts}, "twice"},

		{"the same thing as another table", []string{"old text | The  posts", posts}, "old and posts hold the same thing"},
		{"the same thing as the table that takes its rows", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it | into posts", posts}, ""},
		{"the same thing as the table that it replaces", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it", posts + " | replaces old"}, ""},
		{"it replaces a table that stays", []string{"old text | the posts of before", posts + " | replaces old"}, "posts replaces old, which has no end"},

		{"a view without its source", []string{old, "posts view | the posts"}, "posts is a view and names no table that it is made from"},
		{"a source without a view", []string{old, posts + " | from old"}, "posts is no view"},
		{"a source that is not there", []string{old, "posts view | the posts | from gone"}, "posts names gone"},

		{"a temporary table without an end", []string{"old text | the posts of before | until , then ABC-1 deletes it", posts}, "old is temporary"},
		{"a temporary table without an issue", []string{"old text | the posts of before | until posts holds its rows", posts}, "old is temporary"},
		{"its rows move and it has no end", []string{"old text | the posts of before | into posts", posts}, "old names the tables that take its rows, and no end"},
		{"its rows move to a table that is not there", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into gone", posts}, "old names gone"},
		{"its rows move to itself", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into old", posts}, "old names itself"},
	} {
		checkStatementProblems(t, row.name, strings.Join(row.lines, "\n"), standing, relations, row.want)
	}

	relations["added"] = statedRelation{Name: "added"}
	for _, row := range []struct{ name, line, want string }{
		{"a new table alone", "added text | the added posts", "added is a new table"},
		{"a new table with a nearest one", "added text | the added posts | nearest posts: a post there has an author", ""},
		{"a new table with a nearest one and no reason", "added text | the added posts | nearest posts", "added does not say why posts cannot hold"},
		{"a new table with a nearest one that never stood", "added text | the added posts | nearest never: it is small", "added names never"},
		{"a new table that replaces one", "added text | the posts of before | replaces old", ""},
		{"a new table that replaces one that is gone", "added text | the added posts | replaces gone", ""},
		{"a new table that replaces itself", "added text | the added posts | replaces added", "added names itself"},
	} {
		checkStatementProblems(t, row.name, strings.Join([]string{row.line, old, posts}, "\n"), standing, relations, row.want)
	}
}

func checkStatementProblems(t *testing.T, name, stated, standing string, relations map[string]statedRelation, want string) {
	t.Helper()
	problems := statementProblems(stated, standing, relations)
	if want == "" {
		if len(problems) != 0 {
			t.Errorf("%s: %q, want no refusal", name, problems)
		}
		return
	}
	if len(problems) != 1 || !strings.Contains(problems[0], want) {
		t.Errorf("%s: %q, want one refusal with %q", name, problems, want)
	}
}

func statementProblems(stated, standing string, relations map[string]statedRelation) []string {
	var problems, names []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	stood := map[string]bool{}
	for _, name := range statedLines(standing) {
		stood[name] = true
	}
	holdsRows := func(name string) bool {
		relation, made := relations[name]
		return made && !relation.View && !relation.Partition
	}

	statements := map[string]tableStatement{}
	for _, line := range statedLines(stated) {
		statement, found := readTableStatement(line)
		problems = append(problems, found...)
		names = append(names, statement.Table)
		if !holdsRows(statement.Table) {
			refuse("table_statements.txt names %s, which is no table of the schema with rows of its own: take the line out", statement.Table)
			continue
		}
		statements[statement.Table] = statement
	}
	if !slices.IsSorted(names) {
		refuse("table_statements.txt is out of order: keep the lines sorted by name")
	}
	slices.Sort(names)
	for i, name := range names {
		if i > 0 && names[i-1] == name {
			refuse("table_statements.txt names %s twice", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(relations)) {
		if holdsRows(name) && !slices.Contains(names, name) {
			refuse("%s has no line in %s. Look there first for a table that holds the same thing. If none does, add a line that says "+
				"what this one holds and which table is the nearest; the head of the file gives the form", name, tableStatementsPath)
		}
	}

	byHolds := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(statements)) {
		statement := statements[name]
		for _, named := range slices.Concat(statement.From, statement.Into, []string{statement.Replaces, statement.Nearest}) {
			if named == name {
				refuse("%s names itself: name another table", name)
			}
		}
		for _, named := range statement.From {
			if _, made := relations[named]; !made {
				refuse("%s names %s as a table that it is made from, and the schema has no such table", name, named)
			}
		}
		for _, named := range statement.Into {
			if !holdsRows(named) {
				refuse("%s names %s as a table that takes its rows, and the schema has no such table", name, named)
			}
		}
		for _, named := range []string{statement.Replaces, statement.Nearest} {
			if named != "" && !holdsRows(named) && !stood[named] {
				refuse("%s names %s, and the schema has no such table", name, named)
			}
		}
		if old, stands := statements[statement.Replaces]; stands && !old.Temporary && statement.Replaces != name {
			refuse("%s replaces %s, which has no end: give %[2]s the part \"until <end>, then <issue> deletes it\"", name, statement.Replaces)
		}
		if !stood[name] && statement.Replaces == "" && statement.Nearest == "" {
			refuse("%s is a new table: name the nearest one that exists and why that one cannot hold this, \"nearest <table>: <why>\", "+
				"or the one that it replaces, \"replaces <table>\"", name)
		}
		if statement.Holds == "" {
			continue
		}
		holds := strings.ToLower(strings.Join(strings.Fields(statement.Holds), " "))
		other, taken := byHolds[holds]
		if taken && !takesThePlaceOf(statement, statements[other]) && !takesThePlaceOf(statements[other], statement) {
			refuse("%s and %s hold the same thing, %q: keep one of them, or name in one which table takes its place", other, name, statement.Holds)
		}
		byHolds[holds] = name
	}
	return problems
}

func takesThePlaceOf(newer, older tableStatement) bool {
	return older.Temporary && (newer.Replaces == older.Table || slices.Contains(older.Into, newer.Table))
}

func statedLines(text string) []string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

func readTableStatement(line string) (tableStatement, []string) {
	var problems []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	fields := strings.Split(line, "|")
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	var statement tableStatement
	statement.Table, statement.Kind, _ = strings.Cut(fields[0], " ")
	if !slices.Contains(thingKinds, statement.Kind) {
		refuse("table_statements.txt gives %s the kind %q: write one of %v", statement.Table, statement.Kind, thingKinds)
	}
	if len(fields) > 1 {
		statement.Holds = fields[1]
	}
	if statement.Holds == "" {
		refuse("table_statements.txt does not say what %s holds", statement.Table)
	}
	seen := map[string]bool{}
	for _, field := range fields[min(2, len(fields)):] {
		part, text, _ := strings.Cut(field, " ")
		if seen[part] {
			refuse("table_statements.txt gives %s the part %s twice", statement.Table, part)
			continue
		}
		seen[part] = true
		switch part {
		case "from":
			statement.From = strings.Split(text, ", ")
		case "into":
			statement.Into = strings.Split(text, ", ")
		case "until":
			statement.Temporary = true
			if !temporaryPart.MatchString(text) {
				refuse("%s is temporary: say what ends it and which issue deletes it, \"until <end>, then <issue> deletes it\"", statement.Table)
			}
		case "replaces":
			statement.Replaces = text
		case "nearest":
			nearest, why, _ := strings.Cut(text, ":")
			statement.Nearest = nearest
			if strings.TrimSpace(why) == "" {
				refuse("%s does not say why %s cannot hold what it holds: \"nearest <table>: <why>\"", statement.Table, nearest)
			}
		default:
			refuse("table_statements.txt has for %s the part %q: a part begins with from, until, into, replaces or nearest", statement.Table, field)
		}
	}
	if isView := statement.Kind == "view"; isView && len(statement.From) == 0 {
		refuse("%s is a view and names no table that it is made from: add \"from <table>\"", statement.Table)
	} else if !isView && len(statement.From) != 0 {
		refuse("%s is no view, and only a view is made from other tables: take \"from\" out, or make its kind view", statement.Table)
	}
	if len(statement.Into) != 0 && !statement.Temporary {
		refuse("%s names the tables that take its rows, and no end: add \"until <end>, then <issue> deletes it\"", statement.Table)
	}
	return statement, problems
}
