package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

type boardIssue struct {
	storedIssueMeta
	title       string
	claimKind   *string
	claimID     *string
	lastSeq     int64
	openAsk     bool
	readThrough map[string]int64
}

func loadBoardIssues(t *testing.T, issues map[string]storedIssueMeta, query func(string, ...any) [][]any) map[string]boardIssue {
	t.Helper()
	out := map[string]boardIssue{}
	for _, row := range query(`
		select i.key, i.title, i.claimed_by->>'kind', i.claimed_by->>'id', i.last_seq::bigint,
		       exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')
		from issues i`) {
		key := row[0].(string)
		b := boardIssue{storedIssueMeta: issues[key], title: row[1].(string), lastSeq: row[4].(int64), openAsk: row[5].(bool), readThrough: map[string]int64{}}
		if kind, ok := row[2].(string); ok {
			b.claimKind = &kind
		}
		if id, ok := row[3].(string); ok {
			b.claimID = &id
		}
		out[key] = b
	}
	for _, row := range query(`select login, issue_key, last_read_seq::bigint from user_issue_state`) {
		b := out[row[1].(string)]
		b.readThrough[row[0].(string)] = row[2].(int64)
		out[row[1].(string)] = b
	}
	return out
}

// TestEachBoardFilterAnswersOnlyWhatItsReaderMayRead holds q=, roots=, open_asks=, unread=,
// claim=takeable and claim=unclaimed to the access rule on both /api/v2 issue-list routes, in both
// sorts and beside ancestor=, over issuelistseed.AccessTree with the board's asks and read marks
// (issuelistseed.WriteBoard) and one claiming session the listener lists: as PB's member and as the
// outsider PB is hidden from, every page joined is exactly the oracle's issues of the projects the
// reader may read, with the oracle's count as total. A row whose parent the reader may not read
// reads as a root, so roots=true answers PA's issues under PB's for the outsider and not for the
// member; the outsider's PB route answers 404 under each filter.
func TestEachBoardFilterAnswersOnlyWhatItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	handler, database := routeStatusServer(t, roster)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if corpus, err = issuelistseed.WriteBoard(ctx, database.Pool, corpus); err != nil {
		t.Fatalf("write the board: %v", err)
	}
	query := func(text string, args ...any) [][]any {
		t.Helper()
		rows, err := database.Pool.Query(ctx, text, args...)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		defer rows.Close()
		var out [][]any
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	var blocking string
	for _, row := range query(`select claimed_by->>'id' from issues where claimed_by->>'kind' = 'session' order by key limit 1`) {
		blocking = row[0].(string)
	}
	if blocking == "" {
		t.Fatal("AccessTree holds no issue a session claims, which claim=takeable's oracle needs")
	}
	roster.set(blocking)
	stored := loadStoredIssues(t, database)
	issues := loadBoardIssues(t, stored, query)

	type filter struct {
		name, query string
		keeps       func(b boardIssue, login string, sees func(storedIssueMeta) bool) bool
	}
	filters := []filter{
		{"q", "q=CuRsOr", func(b boardIssue, _ string, _ func(storedIssueMeta) bool) bool {
			return strings.Contains(strings.ToLower(b.title), "cursor") || strings.Contains(strings.ToLower(b.Key), "cursor")
		}},
		{"roots", "roots=true", func(b boardIssue, _ string, sees func(storedIssueMeta) bool) bool {
			return b.Parent == nil || !sees(issues[*b.Parent].storedIssueMeta)
		}},
		{"open_asks", "open_asks=true", func(b boardIssue, _ string, _ func(storedIssueMeta) bool) bool {
			return b.ClosedAt == nil && b.openAsk
		}},
		{"unread", "unread=true", func(b boardIssue, login string, _ func(storedIssueMeta) bool) bool {
			return b.lastSeq > b.readThrough[login]
		}},
		{"claim=unclaimed", "claim=unclaimed", func(b boardIssue, _ string, _ func(storedIssueMeta) bool) bool {
			return b.claimKind == nil
		}},
		{"claim=takeable", "claim=takeable", func(b boardIssue, _ string, _ func(storedIssueMeta) bool) bool {
			return b.claimKind == nil || *b.claimKind == "session" && *b.claimID != blocking
		}},
	}
	counts := map[string]map[string]int{}
	roots := map[string]map[string]bool{}
	for _, login := range []string{corpus.Member, corpus.Outsider} {
		sees := readerSees(t, database, corpus, login)
		subtree := oracleReadableSubtree(stored, corpus.Root, sees)
		send := func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		}
		counts[login] = map[string]int{}
		for _, f := range filters {
			for _, read := range []struct {
				name, target string
				in           func(b boardIssue) bool
			}{
				{"every project", "/api/v2/issues?" + f.query, func(boardIssue) bool { return true }},
				{"every project by rank", "/api/v2/issues?sort=rank&" + f.query, func(boardIssue) bool { return true }},
				{"PA's route", "/api/v2/projects/" + corpus.PublicProject + "/issues?" + f.query, func(b boardIssue) bool { return b.Project == corpus.PublicProject }},
				{"PA's route by reversed status", "/api/v2/projects/" + corpus.PublicProject + "/issues?sort=-status&" + f.query, func(b boardIssue) bool { return b.Project == corpus.PublicProject }},
				{"below the root", "/api/v2/issues?ancestor=" + corpus.Root + "&" + f.query, func(b boardIssue) bool { return subtree[b.Key] }},
			} {
				want := map[string]bool{}
				for key, b := range issues {
					if sees(b.storedIssueMeta) && read.in(b) && f.keeps(b, login, sees) {
						want[key] = true
					}
				}
				items, total := fetchAllV2IssuePages(t, send, read.target, 50)
				got := map[string]bool{}
				for _, item := range items {
					got[item.Key] = true
				}
				if total != len(want) || !maps.Equal(got, want) {
					t.Errorf("%s reads %s as %s: %d items (total %d), want the oracle's %d\nextra %v\nmissing %v", login, read.target, read.name,
						len(got), total, len(want), keysOnlyIn(got, want), keysOnlyIn(want, got))
				}
				if read.name == "every project" {
					counts[login][f.name] = len(want)
					if f.name == "roots" {
						roots[login] = got
					}
				}
			}
			hidden := send("/api/v2/projects/" + corpus.PrivateProject + "/issues?" + f.query)
			if member := login == corpus.Member; member != (hidden.Code == http.StatusOK) {
				t.Errorf("%s reads PB's route with %s: %d %s, want 200 for the member alone and 404 for the outsider", login, f.query, hidden.Code, hidden.Body.String())
			}
		}
	}
	for _, f := range filters {
		t.Logf("%s: the member reads %d, the outsider %d", f.name, counts[corpus.Member][f.name], counts[corpus.Outsider][f.name])
		if counts[corpus.Outsider][f.name] == 0 {
			t.Errorf("%s keeps none of the outsider's issues, so the read proves nothing of its filter", f.name)
		}
	}
	if parent := issues[corpus.VisibleChild].Parent; parent == nil || issues[*parent].Project != corpus.PrivateProject {
		t.Fatalf("AccessTree's visible child %s hangs under %v, want an issue of %s", corpus.VisibleChild, parent, corpus.PrivateProject)
	}
	if !roots[corpus.Outsider][corpus.VisibleChild] || roots[corpus.Member][corpus.VisibleChild] {
		t.Errorf("roots=true answers %s, whose parent is PB's, to the outsider %t and to the member %t; want the outsider alone",
			corpus.VisibleChild, roots[corpus.Outsider][corpus.VisibleChild], roots[corpus.Member][corpus.VisibleChild])
	}
}

func keysOnlyIn(a, b map[string]bool) []string {
	var out []string
	for key := range a {
		if !b[key] {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	if len(out) > 10 {
		out = append(out[:10], "...")
	}
	return out
}
