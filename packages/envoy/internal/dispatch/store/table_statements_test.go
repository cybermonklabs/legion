package store

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	tableStatementsPath = "packages/envoy/internal/dispatch/store/table_statements.txt"
	standingTablesPath  = "packages/envoy/internal/dispatch/store/testdata/standing_tables.txt"
	standingTablesSum   = "2a4b60e71f832f2d8dea48c30f7f30b8f7fbfbd1ceb7af9fc1550da1f64b4846"
)

var (
	concepts      = []string{"node", "text", "link", "judgement", "mark", "actor", "event", "delivery", "observation", "view", "duty", "setting"}
	temporaryPart = regexp.MustCompile(`^(.*\S), then ([A-Z][A-Z0-9]*-[0-9]+) deletes it$`)
)

type tableStatement struct {
	Table, Concept, Holds string
	From, Into            []string
	Temporary             bool
	Replaces, Nearest     string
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
	if problem := standingTablesProblem(standing); problem != "" {
		t.Error(problem)
	}
	if standingTablesProblem(append(slices.Clone(standing), "aaa_second_posts\n"...)) == "" {
		t.Errorf("control, a table added to %s: no refusal", standingTablesPath)
	}
	database := openTestStore(t)
	for _, problem := range statementProblems(string(stated), string(standing), readCatalogRelations(t, database)) {
		t.Error(problem)
	}
	if t.Failed() {
		return
	}

	if _, err := database.Pool.Exec(t.Context(), `create table aaa_second_posts (id bigint)`); err != nil {
		t.Fatal(err)
	}
	problems := statementProblems(string(stated), string(standing), readCatalogRelations(t, database))
	if len(problems) != 1 || !strings.Contains(problems[0], "aaa_second_posts has no line") {
		t.Errorf("control, a table with no statement: %q, want it named alone", problems)
	}
}

func TestATableStatementIsRefused(t *testing.T) {
	t.Parallel()
	relations := map[string]catalogRelation{
		"list":  {Name: "list", View: true},
		"old":   {Name: "old"},
		"part":  {Name: "part", PartitionOf: "posts"},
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
		{"an unknown concept", []string{old, "posts thing | the posts"}, `gives posts the concept "thing"`},
		{"an unknown part", []string{old, posts + " | because of speed"}, `part "because of speed"`},
		{"a part twice", []string{old, posts + " | nearest old: it is old | nearest old: it is old"}, "gives posts the part nearest twice"},
		{"a nearest one with no name", []string{old, posts + " | nearest : it is old"}, "posts names no nearest table"},
		{"a table that is not there", []string{"away text | nothing", old, posts}, "names away, which is no table"},
		{"a view of the schema", []string{"list view | the list | from posts", old, posts}, "names list, which is no table"},
		{"a partition", []string{old, "part text | a part", posts}, "names part, which is no table"},
		{"the wrong order", []string{posts, old}, "out of order"},
		{"a name twice", []string{old, old, posts}, "twice"},

		{"the same thing as another table", []string{"old text | The  posts", posts}, "old and posts hold the same thing"},
		{"the same thing as the table that takes its rows", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it | into posts", posts}, "old and posts hold the same thing"},
		{"the same thing under another concept", []string{"old judgement | the posts", posts}, "old and posts hold the same thing"},
		{"the same thing as the table that it replaces", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it", posts + " | replaces old"}, ""},
		{"it replaces a table that stays", []string{"old text | the posts", posts + " | replaces old"}, "posts replaces old, which has no end"},

		{"a view without its source", []string{old, "posts view | the posts"}, "posts is a view and names no table that it is made from"},
		{"a source without a view", []string{old, posts + " | from old"}, "posts is no view"},
		{"a view made from itself", []string{old, "posts view | the posts | from posts"}, "posts names itself"},
		{"a source that is not there", []string{old, "posts view | the posts | from gone"}, "posts names gone"},

		{"a temporary table without an end", []string{"old text | the posts of before | until , then ABC-1 deletes it", posts}, "old is temporary"},
		{"a temporary table without an issue", []string{"old text | the posts of before | until posts holds its rows", posts}, "old is temporary"},
		{"its rows move and it has no end", []string{"old text | the posts of before | into posts", posts}, "old names the tables that take its rows, and no end"},
		{"its rows move to a table that is not there", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into gone", posts}, "old names gone"},
		{"its rows move to a view", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into list", posts}, "old names list"},
		{"its rows move to itself", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into old", posts}, "old names itself"},
	} {
		checkStatementProblems(t, row.name, strings.Join(row.lines, "\n"), standing, relations, row.want)
	}

	relations["added"] = catalogRelation{Name: "added"}
	for _, row := range []struct{ name, line, want string }{
		{"a new table alone", "added text | the added posts", "added is a new table"},
		{"a new table with a nearest one", "added text | the added posts | nearest posts: a post there has an author", ""},
		{"a new table with a nearest one and no reason", "added text | the added posts | nearest posts", "added does not say why posts cannot hold"},
		{"a new table with a nearest one that is gone", "added text | the added posts | nearest gone: it was small", "added names gone"},
		{"a new table with a view as the nearest one", "added text | the added posts | nearest list: it has no author", "added names list"},
		{"a new table with a nearest one and a replaced one with no name", "added text | the added posts | nearest posts: a post there has an author | replaces", "added names no table that it replaces"},
		{"a new table that replaces one", "added text | the posts of before | replaces old", ""},
		{"a new table that replaces one that is gone", "added text | the added posts | replaces gone", "added names gone"},
		{"a new table that replaces a partition", "added text | the added posts | replaces part", "added names part"},
		{"a new table that holds the same thing as another one than it replaces", "added text | the posts | replaces old", "added and posts hold the same thing"},
		{"a new table with itself as the nearest one", "added text | the added posts | nearest added: it is new", "added names itself"},
		{"a new table that replaces itself", "added text | the added posts | replaces added", "added names itself"},
	} {
		checkStatementProblems(t, row.name, strings.Join([]string{row.line, old, posts}, "\n"), standing, relations, row.want)
	}

	delete(relations, "added")
	for _, row := range []struct {
		name         string
		added, lines []string
		want         string
	}{
		{"two new tables that replace the one between them", []string{"added", "recent"}, []string{"added text | the posts of before | replaces old", old, posts, "recent text | the posts of before | replaces old"}, "added and recent hold the same thing"},
		{"two new tables that replace the one before them", []string{"recent", "third"}, []string{old, posts, "recent text | the posts of before | replaces old", "third text | the posts of before | replaces old"}, "recent and third hold the same thing"},
		{"a new table that replaces the one that replaces the oldest", []string{"recent", "third"}, []string{old, posts, "recent text | the posts of before | until third holds its rows, then ABC-2 deletes it | replaces old", "third text | the posts of before | replaces recent"}, "old and third hold the same thing"},
	} {
		tables := maps.Clone(relations)
		for _, added := range row.added {
			tables[added] = catalogRelation{Name: added}
		}
		checkStatementProblems(t, row.name, strings.Join(row.lines, "\n"), standing, tables, row.want)
	}
}

func TestARefusedTableIsShownTheTablesNamedLikeIt(t *testing.T) {
	t.Parallel()
	var users []string
	for letter := 'a'; letter <= 'k'; letter++ {
		users = append(users, fmt.Sprintf("user_%c", letter))
	}
	for _, row := range []struct {
		name, added string
		tables      []string
		views       []string
		want        string
	}{
		{"the tables that share the most words, in the singular or the plural", "user_thread_mutes", []string{"comments", "threads", "user_agent_thread_dismissed", "user_document_reads", "user_threads"}, nil, "user_agent_thread_dismissed, user_threads"},
		{"a plural in -ies", "merge_window_repository", []string{"merge_window_checks", "merge_window_repositories"}, nil, "merge_window_repositories"},
		{"a new name in the plural", "merge_window_repositories", []string{"merge_window_checks", "merge_window_repository"}, nil, "merge_window_repository"},
		{"a plural in -es", "server_process_colours", []string{"server_clock_colours", "server_processes", "server_process_turns"}, nil, "server_clock_colours, server_process_turns, server_processes"},
		{"a plural of a word in -e", "pull_request_merge", []string{"pull_request_heads", "pull_request_merges"}, nil, "pull_request_merges"},
		{"a view shares more words", "user_thread_mutes", []string{"user_threads"}, []string{"user_thread_mutes_now"}, "user_threads"},
		{"no table shares a word", "user_thread_mutes", []string{"comments"}, nil, ""},
		{"more than ten tables share the most", "user_notes", users, nil, "user_a, user_b, user_c, user_d, user_e, user_f, user_g, user_h, user_i, user_j"},
	} {
		relations := map[string]catalogRelation{row.added: {Name: row.added}}
		lines := []string{row.added + " text | the added posts"}
		for _, table := range row.tables {
			relations[table] = catalogRelation{Name: table}
			lines = append(lines, table+" text | the rows of "+table)
		}
		for _, view := range row.views {
			relations[view] = catalogRelation{Name: view, View: true}
		}
		slices.Sort(lines)
		standing := strings.Join(row.tables, "\n")
		alone := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.HasPrefix(line, row.added+" ") })
		for refusal, stated := range map[string][]string{"has no line": alone, "is a new table": lines} {
			problems := statementProblems(strings.Join(stated, "\n"), standing, relations)
			if len(problems) != 1 || !strings.Contains(problems[0], row.added+" "+refusal) {
				t.Errorf("%s: %q, want one refusal with %q", row.name, problems, refusal)
				continue
			}
			if _, shown, _ := strings.Cut(problems[0], "Tables that share the most words of its name: "); shown != row.want {
				t.Errorf("%s: %q shows the tables %q, want %q", row.name, problems[0], shown, row.want)
			}
		}
	}
}

func checkStatementProblems(t *testing.T, name, stated, standing string, relations map[string]catalogRelation, want string) {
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

func standingTablesProblem(standing []byte) string {
	if fmt.Sprintf("%x", sha256.Sum256(standing)) == standingTablesSum {
		return ""
	}
	return standingTablesPath + " has changed, and it never does: take the change back. A new table says \"nearest\" or \"replaces\" in " + tableStatementsPath
}

func statementProblems(stated, standing string, relations map[string]catalogRelation) []string {
	var problems, names []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	stood := map[string]bool{}
	for _, name := range statedLines(standing) {
		stood[name] = true
	}
	holdsRows := func(name string) bool { return relations[name].holdsRows() }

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
				"what this one holds and which table is the nearest; the head of the file gives the form. Name the table in a list of "+
				"packages/dispatch/e2e/reset.ts too, unless the reset reaches it through a foreign key: the browser test that finds it "+
				"missing there is none of a pull request's fast checks%s", name, tableStatementsPath, tablesNamedLike(name, relations))
		}
	}

	byHolds := map[string][]string{}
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
		if named := statement.Nearest; named != "" && !holdsRows(named) {
			refuse("%s names %s as the nearest table, and the schema has no such table: name one that exists", name, named)
		}
		if named := statement.Replaces; named != "" && !holdsRows(named) {
			refuse("%s names %s as the table that it replaces, and the schema has no such table: "+
				"write \"nearest <table>: <why>\" in place of \"replaces\"", name, named)
		}
		if old, stands := statements[statement.Replaces]; stands && !old.Temporary && statement.Replaces != name {
			refuse("%s replaces %s, which has no end: give %[2]s the part \"until <end>, then <issue> deletes it\"", name, statement.Replaces)
		}
		if !stood[name] && statement.Replaces == "" && statement.Nearest == "" {
			refuse("%s is a new table: name the nearest one that exists and why that one cannot hold this, \"nearest <table>: <why>\", "+
				"or the one that it replaces, \"replaces <table>\"%s", name, tablesNamedLike(name, relations))
		}
		if statement.Holds == "" {
			continue
		}
		holds := strings.ToLower(strings.Join(strings.Fields(statement.Holds), " "))
		for _, other := range byHolds[holds] {
			if statement.Replaces != other && statements[other].Replaces != name {
				refuse("%s and %s hold the same thing, %q: keep one of them, or say in the one that takes the place of the other \"replaces <table>\"", other, name, statement.Holds)
			}
		}
		byHolds[holds] = append(byHolds[holds], name)
	}
	return problems
}

func tablesNamedLike(name string, relations map[string]catalogRelation) string {
	sameWord := func(one, other string) bool {
		if len(one) > len(other) {
			one, other = other, one
		}
		stem, endsInY := strings.CutSuffix(one, "y")
		return other == one || other == one+"s" || other == one+"es" || endsInY && other == stem+"ies"
	}
	words := strings.Split(name, "_")
	slices.Sort(words)
	words, most := slices.Compact(words), 1
	var nearest []string
	for _, other := range slices.Sorted(maps.Keys(relations)) {
		if other == name || !relations[other].holdsRows() {
			continue
		}
		shared := 0
		for _, word := range words {
			if slices.ContainsFunc(strings.Split(other, "_"), func(taken string) bool { return sameWord(word, taken) }) {
				shared++
			}
		}
		if shared > most {
			most, nearest = shared, nil
		}
		if shared == most {
			nearest = append(nearest, other)
		}
	}
	if len(nearest) == 0 {
		return ""
	}
	return ". Tables that share the most words of its name: " + strings.Join(nearest[:min(10, len(nearest))], ", ")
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
	statement.Table, statement.Concept, _ = strings.Cut(fields[0], " ")
	if !slices.Contains(concepts, statement.Concept) {
		refuse("table_statements.txt gives %s the concept %q: write one of %v", statement.Table, statement.Concept, concepts)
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
			if text == "" {
				refuse("%s names no table that it replaces: \"replaces <table>\", or take the part out", statement.Table)
			}
		case "nearest":
			nearest, why, _ := strings.Cut(text, ":")
			statement.Nearest = nearest
			if nearest == "" {
				refuse("%s names no nearest table: \"nearest <table>: <why>\", or take the part out", statement.Table)
			} else if strings.TrimSpace(why) == "" {
				refuse("%s does not say why %s cannot hold what it holds: \"nearest <table>: <why>\"", statement.Table, nearest)
			}
		default:
			refuse("table_statements.txt has for %s the part %q: a part begins with from, until, into, replaces or nearest", statement.Table, field)
		}
	}
	if isView := statement.Concept == "view"; isView && len(statement.From) == 0 {
		refuse("%s is a view and names no table that it is made from: add \"from <table>\"", statement.Table)
	} else if !isView && len(statement.From) != 0 {
		refuse("%s is no view, and only a view is made from other tables: take \"from\" out, or make its concept view", statement.Table)
	}
	if len(statement.Into) != 0 && !statement.Temporary {
		refuse("%s names the tables that take its rows, and no end: add \"until <end>, then <issue> deletes it\"", statement.Table)
	}
	return statement, problems
}
