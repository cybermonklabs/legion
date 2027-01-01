//go:build testhooks

package issuelists_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

type boardIssue struct {
	apitest.StoredIssueMeta
	title       string
	claimKind   *string
	claimID     *string
	lastSeq     int64
	openAsk     bool
	readThrough map[string]int64
}

func loadBoardIssues(t *testing.T, issues map[string]apitest.StoredIssueMeta, query func(string, ...any) [][]any) map[string]boardIssue {
	t.Helper()
	out := map[string]boardIssue{}
	for _, row := range query(`
		select i.key, i.title, i.claimed_by->>'kind', i.claimed_by->>'id', i.last_seq::bigint,
		       exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')
		from issues i`) {
		key := row[0].(string)
		b := boardIssue{StoredIssueMeta: issues[key], title: row[1].(string), lastSeq: row[4].(int64), openAsk: row[5].(bool), readThrough: map[string]int64{}}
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
// claim=takeable, claim=unclaimed and roots=, claim=unclaimed and unread= together to the access
// rule on both /api/v2 issue-list routes, in both sorts and beside ancestor=, over
// issuelistseed.AccessTree with the board's asks and read marks (issuelistseed.WriteBoard), one
// claiming session the listener lists and one issue a person claims: as PB's member and as the
// outsider PB is hidden from, every page joined is exactly the oracle's issues of the projects the
// reader may read, with the oracle's count as total, and the first page with continuation=true keeps
// the same keys in the same order. A row whose parent the reader may not read
// reads as a root, so roots=true answers PA's issues under PB's for the outsider and not for the
// member; the outsider's PB route answers 404 under each filter. The member's marks read every
// issue it marks, where the outsider's leave half of them unread, so unread=true answers each
// reader by its own marks alone.
func TestEachBoardFilterAnswersOnlyWhatItsReaderMayRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &apitest.FakeRoster{}
	handler, database := testserver.RouteStatusServer(t, roster)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if corpus, err = issuelistseed.WriteBoard(ctx, database.Pool, corpus); err != nil {
		t.Fatalf("write the board: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update user_issue_state m set last_read_seq = i.last_seq
		from issues i where i.key = m.issue_key and m.login = $1 and m.last_read_seq < i.last_seq`, corpus.Member); err != nil {
		t.Fatalf("read every issue %s marks: %v", corpus.Member, err)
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
	roster.Set(blocking)
	if _, err := database.Pool.Exec(ctx, `
		update issues set claimed_by = jsonb_build_object('kind', 'user', 'id', 'alice'), claimed_at = now()
		where key = (select key from issues where project_key = $1 and claimed_by is null order by key limit 1)`, corpus.PublicProject); err != nil {
		t.Fatalf("claim one of %s's issues as a person: %v", corpus.PublicProject, err)
	}
	stored := apitest.LoadStoredIssues(t, database)
	issues := loadBoardIssues(t, stored, query)
	defer profileBoardStatements(t, database)()

	type filter struct {
		name, query string
		keeps       func(b boardIssue, login string, sees func(apitest.StoredIssueMeta) bool) bool
	}
	filters := []filter{
		{"q", "q=CuRsOr", func(b boardIssue, _ string, _ func(apitest.StoredIssueMeta) bool) bool {
			return strings.Contains(strings.ToLower(b.title), "cursor") || strings.Contains(strings.ToLower(b.Key), "cursor")
		}},
		{"roots", "roots=true", func(b boardIssue, _ string, sees func(apitest.StoredIssueMeta) bool) bool {
			return b.Parent == nil || !sees(issues[*b.Parent].StoredIssueMeta)
		}},
		{"open_asks", "open_asks=true", func(b boardIssue, _ string, _ func(apitest.StoredIssueMeta) bool) bool {
			return b.ClosedAt == nil && b.openAsk
		}},
		{"unread", "unread=true", func(b boardIssue, login string, _ func(apitest.StoredIssueMeta) bool) bool {
			return b.lastSeq > b.readThrough[login]
		}},
		{"claim=unclaimed", "claim=unclaimed", func(b boardIssue, _ string, _ func(apitest.StoredIssueMeta) bool) bool {
			return b.claimKind == nil
		}},
		{"claim=takeable", "claim=takeable", func(b boardIssue, _ string, _ func(apitest.StoredIssueMeta) bool) bool {
			return b.claimKind == nil || *b.claimKind == "session" && *b.claimID != blocking
		}},
		{"roots, claim=unclaimed and unread", "roots=true&claim=unclaimed&unread=true", func(b boardIssue, login string, sees func(apitest.StoredIssueMeta) bool) bool {
			return (b.Parent == nil || !sees(issues[*b.Parent].StoredIssueMeta)) && b.claimKind == nil && b.lastSeq > b.readThrough[login]
		}},
	}
	counts := map[string]map[string]int{corpus.Member: {}, corpus.Outsider: {}}
	roots := map[string]map[string]bool{}
	var kept sync.Mutex
	t.Run("each reader", func(t *testing.T) {
		run, wait := apitest.SideBySide(t)
		defer wait()
		for _, login := range []string{corpus.Member, corpus.Outsider} {
			sees := readerSees(t, database, login)
			subtree := oracleReadableSubtree(stored, corpus.Root, sees)
			send := func(target string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
			}
			for _, f := range filters {
				run(login+" reads "+f.name, func(t *testing.T) {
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
							if sees(b.StoredIssueMeta) && read.in(b) && f.keeps(b, login, sees) {
								want[key] = true
							}
						}
						items, total := apitest.FetchAllV2IssuePages(t, send, read.target, 50)
						got := map[string]bool{}
						for _, item := range items {
							got[item.Key] = true
						}
						if total != len(want) || !maps.Equal(got, want) {
							t.Errorf("%s reads %s as %s: %d items (total %d), want the oracle's %d\nextra %v\nmissing %v", login, read.target, read.name,
								len(got), total, len(want), keysOnlyIn(got, want), keysOnlyIn(want, got))
						}
						if paged, continued := v2ItemKeys(items), continuedKeys(t, database, send, read.target+"&continuation=true&limit=50"); !slices.Equal(paged, continued) {
							t.Errorf("%s reads %s as %s with continuation=true: %d keys, want the %d of the same list paged by offset, in its order", login, read.target, read.name, len(continued), len(paged))
						}
						if read.name == "every project" {
							kept.Lock()
							counts[login][f.name] = len(want)
							if f.name == "roots" {
								roots[login] = got
							}
							kept.Unlock()
						}
					}
					hidden := send("/api/v2/projects/" + corpus.PrivateProject + "/issues?" + f.query)
					if member := login == corpus.Member; member != (hidden.Code == http.StatusOK) {
						t.Errorf("%s reads PB's route with %s: %d %s, want 200 for the member alone and 404 for the outsider", login, f.query, hidden.Code, hidden.Body.String())
					}
				})
			}
		}
	})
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

// TestACreatedIssueHoldsItsCreatedEvent: a create inserts the issue at last_seq 0 and appends
// issue.created in the create's own transaction, and the append sets last_seq to the event's seq, so
// a created issue commits at last_seq 1 or more, equal to its newest event's seq, and outside
// issues_never_appended, whose row the insert's trigger writes and the append's trigger deletes
// before the commit. unread=true leaves that table's keys out (issueBoardIndexArmsV2), so an issue a
// create left there would read as unread to no one. Every issue here is created through /api/v2: the
// create routes of both versions run CreateIssueFrom.
func TestACreatedIssueHoldsItsCreatedEvent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "BOARD")
	root := testserver.CreateProjectIssue(t, handler, "BOARD", "An issue with no parent", "")
	apitest.CreateAtCutIssue(t, handler, "BOARD", "A child of the first issue", map[string]any{"parent": root})
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{"project": "BOARD", "title": "Created through /api/v2"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("POST /api/v2/issues: status=%d body=%s", created.Code, created.Body.String())
	}
	rows, err := database.Pool.Query(t.Context(), `
		select i.key, i.last_seq, coalesce((select max(e.seq) from events e where e.issue_key = i.key), 0)
		from issues i where i.project_key = 'BOARD' order by i.key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var key string
		var lastSeq, newest int64
		if err := rows.Scan(&key, &lastSeq, &newest); err != nil {
			t.Fatal(err)
		}
		seen++
		if lastSeq < 1 || lastSeq != newest {
			t.Errorf("%s holds last_seq %d, its newest event's seq %d: want both at 1 or more and equal", key, lastSeq, newest)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen != 3 {
		t.Fatalf("BOARD holds %d issues, want the 3 the test created", seen)
	}
	var held []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(n.key order by n.key), '{}') from issues_never_appended n
		join issues i on i.key = n.key where i.project_key = 'BOARD'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if len(held) != 0 {
		t.Errorf("issues_never_appended holds %v after their creates committed, want none", held)
	}
}

// TestTheQFilterAnswersWhatTheICUFoldAnswers holds q= on both /api/v2 issue-list routes to main's
// text, strpos over lower(... collate "und-x-icu") of the key and of the title, which PostgreSQL
// answers here as the oracle. Titles outside ASCII take ICU's fold, where the dotted capital I folds
// to i and a combining dot, the Kelvin sign to k, the capital sharp s to ß and a final capital
// sigma to the final small sigma, against ASCII and non-ASCII queries alike; %, _ and \ match
// themselves.
func TestTheQFilterAnswersWhatTheICUFoldAnswers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "BOARD")
	for _, title := range []string{"İstanbul ships", "ΟΔΟΣ plans", "Plain ascii plan", "Straße und Ünïcode", `50% under_score back\slash`, "\u212A scale", "Éclair", "GROẞE"} {
		testserver.CreateProjectIssue(t, handler, "BOARD", title, "")
	}
	oracle := func(q string) map[string]bool {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select key from issues where project_key = 'BOARD'
			  and (strpos(lower(key collate "und-x-icu"), lower($1 collate "und-x-icu")) > 0
			    or strpos(lower(title collate "und-x-icu"), lower($1 collate "und-x-icu")) > 0)`, q)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		want := map[string]bool{}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				t.Fatal(err)
			}
			want[key] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return want
	}
	for q, matches := range map[string]int{"i\u0307stanbul": 1, "istanbul": 0, "οδος": 1, "οδοσ": 0, "k": 2, "ß": 2, "é": 1} {
		if got := len(oracle(q)); got != matches {
			t.Fatalf("PostgreSQL's ICU fold matches q=%q in %d titles, want %d: the corpus no longer tells ICU's fold from an ASCII one", q, got, matches)
		}
	}
	send := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	for _, q := range []string{"i\u0307stanbul", "istanbul", "i", "k", "K", "οδος", "οδοσ", "ΟΔΟΣ", "plain", "PLAIN", "a", "pl", "straße", "strasse", "ß", "ẞ", "é", "É", "ÜNÏ", "%", "_", `\`, "board-", "-2", "zq"} {
		want := oracle(q)
		for _, route := range []string{"/api/v2/issues?project=BOARD&", "/api/v2/projects/BOARD/issues?"} {
			target := route + "q=" + url.QueryEscape(q)
			items, total := apitest.FetchAllV2IssuePages(t, send, target, 2)
			got := map[string]bool{}
			for _, item := range items {
				got[item.Key] = true
			}
			if total != len(want) || !maps.Equal(got, want) {
				t.Errorf("%s: %d items (total %d), want the oracle's %d\nextra %v\nmissing %v", target, len(got), total, len(want), keysOnlyIn(got, want), keysOnlyIn(want, got))
			}
		}
	}
}

func profileBoardStatements(t *testing.T, database *store.Store) func() {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("create statement statistics extension: %v", err)
	}
	where := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if where == "" {
		t.Fatal("statement statistics output directory is missing")
	}
	var controlled int
	if err := database.Pool.QueryRow(ctx, `select 7492 as issue_board_profile_control from pg_sleep(0.05)`).Scan(&controlled); err != nil || controlled != 7492 {
		t.Fatalf("statement statistics control returned %d, error=%v", controlled, err)
	}
	var calls, plans int64
	var plan, exec float64
	if err := database.Pool.QueryRow(ctx, `
		select calls, plans, total_plan_time, total_exec_time
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
		  and toplevel and query like 'select % as issue_board_profile_control from pg_sleep(%)'
	`).Scan(&calls, &plans, &plan, &exec); err != nil || calls != 1 || plans != 1 || plan <= 0 || exec < 45 {
		t.Fatalf("statement statistics control: calls=%d plans=%d planning=%.3fms execution=%.3fms error=%v", calls, plans, plan, exec, err)
	}
	t.Logf("issue board profile control: calls=%d plans=%d planning=%.3fms execution=%.3fms", calls, plans, plan, exec)
	snapshotBoardStatements(t, database, filepath.Join(where, "issue-board-stats-before.json"))
	return func() {
		snapshotBoardStatements(t, database, filepath.Join(where, "issue-board-stats-after.json"))
	}
}

func snapshotBoardStatements(t *testing.T, database *store.Store, path string) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select json_build_object('dealloc', (select dealloc from pg_stat_statements_info),
		    'statements', json_agg(s order by s.queryid))
		from (
		    select queryid::text, sum(calls)::bigint as calls, sum(plans)::bigint as plans,
		           sum(total_plan_time)::float8 as plan_ms, sum(total_exec_time)::float8 as exec_ms,
		           sum(shared_blks_hit)::bigint as hits, sum(shared_blks_read)::bigint as reads,
		           min(query) as query
		    from pg_stat_statements
		    where dbid = (select oid from pg_database where datname = current_database()) and toplevel
		    group by queryid
		) s
	`).Scan(&raw); err != nil {
		t.Fatalf("capture statement statistics: %v", err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("write statement statistics: %v", err)
	}
}
