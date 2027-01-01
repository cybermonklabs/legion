package statements

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

var words = Words{
	Thing:    "table",
	Says:     "what it holds",
	Same:     "hold the same thing",
	Missing:  "has no line in list.txt",
	Until:    `"until <end>, then <issue> deletes it"`,
	Replaces: `"replaces <table>"`,
	Nearest:  `"nearest <table>: <why>"`,
}

func refusals(lines, standing, exist []string) []string {
	stated, problems := Read("list.txt", strings.Join(lines, "\n"))
	set := Set{Words: words, Stated: stated, Standing: standing, Exist: exist, Sources: []string{"list"}, Concepts: Concepts}
	return append(problems, set.Refusals()...)
}

func checkRefusals(t *testing.T, name string, got []string, want string) {
	t.Helper()
	if want == "" {
		if len(got) != 0 {
			t.Errorf("%s: %q, want no refusal", name, got)
		}
		return
	}
	if len(got) != 1 || !strings.Contains(got[0], want) {
		t.Errorf("%s: %q, want one refusal with %q", name, got, want)
	}
}

func TestAStatementIsRefused(t *testing.T) {
	t.Parallel()
	standing := []string{"gone", "old", "posts"}
	const old, posts = "old text | the posts of before | until posts holds its rows, then ABC-1 deletes it | into posts", "posts text | the posts"
	for _, row := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"every table has its statement", []string{"# a comment", old, posts}, ""},
		{"no statement", []string{posts}, "old has no line in list.txt"},
		{"no words of what it holds", []string{old, "posts text |"}, "posts does not say what it holds"},
		{"an unknown concept", []string{old, "posts thing | the posts"}, `posts has the concept "thing"`},
		{"no concept", []string{old, "posts | the posts"}, `posts has the concept ""`},
		{"an unknown part", []string{old, posts + " | because of speed"}, `part "because of speed"`},
		{"a part twice", []string{old, posts + " | nearest old: it is old | nearest old: it is old"}, "gives posts the part nearest twice"},
		{"a nearest one with no name", []string{old, posts + " | nearest : it is old"}, "posts names no nearest table"},
		{"a name that is no table", []string{"away text | nothing", old, posts}, "away has a statement, and it is no table"},
		{"the wrong order", []string{posts, old}, "out of order"},
		{"a name twice", []string{old, old, posts}, "old has two statements"},

		{"the same thing as another table", []string{"old text | The  posts", posts}, "old and posts hold the same thing"},
		{"the same thing under another concept", []string{"old judgement | the posts", posts}, "old and posts hold the same thing"},
		{"the same thing as the table that takes its rows", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it | into posts", posts}, "old and posts hold the same thing"},
		{"the same thing as the table that it replaces", []string{"old text | the posts | until posts holds its rows, then ABC-1 deletes it", posts + " | replaces old"}, ""},
		{"it replaces a table that stays", []string{"old text | the posts", posts + " | replaces old"}, "posts replaces old, which has no end"},

		{"a view without its source", []string{old, "posts view | the posts"}, "posts is a view and names no table that it is made from"},
		{"a view of a source that has no statement", []string{old, "posts view | the posts | from list, old"}, ""},
		{"a source without a view", []string{old, posts + " | from old"}, "posts is no view"},
		{"a view made from itself", []string{old, "posts view | the posts | from posts"}, "posts names itself"},
		{"a source that is not there", []string{old, "posts view | the posts | from gone"}, "posts names gone"},

		{"a temporary table without an end", []string{"old text | the posts of before | until , then ABC-1 deletes it", posts}, "old is temporary"},
		{"a temporary table without an issue", []string{"old text | the posts of before | until posts holds its rows", posts}, "old is temporary"},
		{"a temporary table with a word for an issue", []string{"old text | the posts of before | until posts holds its rows, then somebody deletes it", posts}, "old is temporary"},
		{"a table of before with a nearest one that has neither a name nor a reason", []string{old + " | nearest :", posts}, "old names no nearest one"},
		{"a table of before with a nearest one that has no name", []string{old + " | nearest", posts}, "old names no nearest one"},
		{"its rows move and it has no end", []string{"old text | the posts of before | into posts", posts}, "old names what takes its rows, and no end"},
		{"its rows move to a table that is not there", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into gone", posts}, "old names gone"},
		{"its rows move to a view", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into list", posts}, "old names list"},
		{"its rows move to itself", []string{"old text | the posts of before | until it is empty, then ABC-1 deletes it | into old", posts}, "old names itself"},
	} {
		checkRefusals(t, row.name, refusals(row.lines, standing, []string{"old", "posts"}), row.want)
	}

	for _, row := range []struct{ name, line, want string }{
		{"a new table alone", "added text | the added posts", "added is a new table"},
		{"a new table with a nearest one", "added text | the added posts | nearest posts: a post there has an author", ""},
		{"a new table with a nearest one and no reason", "added text | the added posts | nearest posts", "added does not say why posts cannot do it"},
		{"a new table with a nearest one that is gone", "added text | the added posts | nearest gone: it was small", "added names gone as the nearest table"},
		{"a new table with a view as the nearest one", "added text | the added posts | nearest list: it has no author", "added names list as the nearest table"},
		{"a new table with a nearest one and a replaced one with no name", "added text | the added posts | nearest posts: a post there has an author | replaces", "added names nothing that it replaces"},
		{"a new table that replaces one", "added text | the posts of before | replaces old", ""},
		{"a new table that replaces one that is gone", "added text | the added posts | replaces gone", "added names gone as the table that it replaces"},
		{"a new table that replaces a view", "added text | the added posts | replaces list", "added names list as the table that it replaces"},
		{"a new table that holds the same thing as another one than it replaces", "added text | the posts | replaces old", "added and posts hold the same thing"},
		{"a new table with itself as the nearest one", "added text | the added posts | nearest added: it is new", "added names itself"},
		{"a new table that replaces itself", "added text | the added posts | replaces added", "added names itself"},
	} {
		checkRefusals(t, row.name, refusals([]string{row.line, old, posts}, standing, []string{"added", "old", "posts"}), row.want)
	}

	for _, row := range []struct {
		name         string
		added, lines []string
		want         string
	}{
		{"two new tables that replace the one between them", []string{"added", "recent"}, []string{"added text | the posts of before | replaces old", old, posts, "recent text | the posts of before | replaces old"}, "added and recent hold the same thing"},
		{"two new tables that replace the one before them", []string{"recent", "third"}, []string{old, posts, "recent text | the posts of before | replaces old", "third text | the posts of before | replaces old"}, "recent and third hold the same thing"},
		{"a new table that replaces the one that replaces the oldest", []string{"recent", "third"}, []string{old, posts, "recent text | the posts of before | until third holds its rows, then ABC-2 deletes it | replaces old", "third text | the posts of before | replaces recent"}, "old and third hold the same thing"},
	} {
		checkRefusals(t, row.name, refusals(row.lines, standing, append([]string{"old", "posts"}, row.added...)), row.want)
	}

	set := Set{Words: words, Stated: []Statement{{Name: "posts", Says: "the posts"}}, Standing: standing, Exist: []string{"posts"}}
	checkRefusals(t, "names without concepts", set.Refusals(), "")
}

func TestARefusedNameIsShownTheNamesLikeIt(t *testing.T) {
	t.Parallel()
	var users []string
	for letter := 'a'; letter <= 'k'; letter++ {
		users = append(users, fmt.Sprintf("user_%c", letter))
	}
	for _, row := range []struct {
		name, added string
		tables      []string
		want        string
	}{
		{"the tables that share the most words, in the singular or the plural", "user_thread_mutes", []string{"comments", "threads", "user_agent_thread_dismissed", "user_document_reads", "user_threads"}, "user_agent_thread_dismissed, user_threads"},
		{"a plural in -ies", "merge_window_repository", []string{"merge_window_checks", "merge_window_repositories"}, "merge_window_repositories"},
		{"a new name in the plural", "merge_window_repositories", []string{"merge_window_checks", "merge_window_repository"}, "merge_window_repository"},
		{"a plural in -es", "server_process_colours", []string{"server_clock_colours", "server_processes", "server_process_turns"}, "server_clock_colours, server_process_turns, server_processes"},
		{"a plural of a word in -e", "pull_request_merge", []string{"pull_request_heads", "pull_request_merges"}, "pull_request_merges"},
		{"a view shares a word", "list_posts", []string{"comments", "old_posts"}, "old_posts"},
		{"no table shares a word", "user_thread_mutes", []string{"comments"}, ""},
		{"more than ten tables share the most", "user_notes", append([]string{"comments"}, users...), "user_a, user_b, user_c, user_d, user_e, user_f, user_g, user_h, user_i, user_j"},
		{"a word that every table has is shared by none", "user_pin", users, ""},
		{"the sort of a name is none of its words", "link/asks", []string{"link/mentions", "node/ask"}, "node/ask"},
	} {
		lines := []string{row.added + " text | the added posts"}
		for _, table := range row.tables {
			lines = append(lines, table+" text | the rows of "+table)
		}
		slices.Sort(lines)
		alone := slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return strings.HasPrefix(line, row.added+" ") })
		for refusal, stated := range map[string][]string{"has no line": alone, "is a new table": lines} {
			problems := refusals(stated, row.tables, append(slices.Clone(row.tables), row.added))
			checkRefusals(t, row.name, problems, row.added+" "+refusal)
			if _, shown, _ := strings.Cut(strings.Join(problems, ""), " that share the most words of its name: "); shown != row.want {
				t.Errorf("%s: %q shows the tables %q, want %q", row.name, problems, shown, row.want)
			}
		}
	}
}

func TestTheFileOfTheStandingNamesNeverChanges(t *testing.T) {
	t.Parallel()
	const sum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if problem := StandingRefusal("standing.txt", sum, []byte("abc"), words); problem != "" {
		t.Errorf("the file as it stood: %q, want no refusal", problem)
	}
	if problem := StandingRefusal("standing.txt", sum, []byte("abc\nposts\n"), words); !strings.Contains(problem, "standing.txt has changed, and it never does") {
		t.Errorf("the file with one more name: %q, want a refusal", problem)
	}
}
