//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func doubleCounts(baseline refs.CountStatement) refs.CountStatement {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		return `select to_id, (n * 2)::int from (` +
			baseline(statement, toKind, excludeKinds, one) + `) doubled(to_id, n)`
	}
}

func issueBacklinkCount(t *testing.T, body string) *int {
	t.Helper()
	var answer struct {
		Count *int `json:"referenced_by_count"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode issue count: %v: %s", err, body)
	}
	return answer.Count
}

func requireDoubledIssueCount(t *testing.T, label, baseline, control string) {
	t.Helper()
	before, after := issueBacklinkCount(t, baseline), issueBacklinkCount(t, control)
	if before == nil || *before <= 0 || after == nil || *after != 2*(*before) {
		t.Errorf("%s: control did not double a positive issue backlink count\nbaseline: %s\ncontrol: %s", label, baseline, control)
	}
}

type issueRead struct {
	as, login     string
	shared, trees bool
	target, cut   string
	rewrite       refs.CountStatement
}

func readIssue(t *testing.T, handler http.Handler, r issueRead) string {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, r.target, nil, r.login)
	if r.shared {
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	if r.trees {
		request.Header.Set(texttrees.Header, "1")
	}
	if r.rewrite != nil {
		request = request.WithContext(refs.WithCountStatement(request.Context(), r.rewrite))
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", r.target, r.as, r.trees, response.Code, response.Body.String())
	}
	if answeredCut := response.Header().Get(contracts.DispatchAsOfHeader); answeredCut != r.cut {
		t.Fatalf("GET %s as %s (trees %v): answered at cut %q, want %q", r.target, r.as, r.trees, answeredCut, r.cut)
	}
	return response.Body.String()
}

// If this test fails because it is brittle, delete it.
func TestIssueReadAnswerUnchangedInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()

	apitest.CreateReferenceAPIProject(t, handler, "SEED")
	create := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = "SEED"
		return apitest.CreateIssue(t, handler, fields, "alice").Key
	}
	issue := create(map[string]any{"title": "Counted by every arm of its backlinks"})
	create(map[string]any{"title": "Child of the counted issue", "parent": issue})
	blocked := create(map[string]any{"title": "Waits on the counted issue"})
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{
		"blocked_by": []string{issue},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block an issue on the counted one: status=%d body=%s", patched.Code, patched.Body.String())
	}
	issues := apitest.LinkSeedIssues{
		Project: "SEED", Issue: issue,
		Host:      create(map[string]any{"title": "Holds what cites the counted issue"}),
		CitedAsk:  apitest.CreateIssueAsk(t, handler, issue, "Is this ask cited?"),
		CitingAsk: apitest.CreateIssueAsk(t, handler, issue, "Does this ask cite the issue?"),
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	seed := apitest.WriteLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)

	atMain := refstest.Main16d6d3e2Statement(t)
	twice := doubleCounts(atMain)
	read := func(reader model.Actor, target string, trees bool, wantCut string, rewrite refs.CountStatement) string {
		t.Helper()
		return readIssue(t, handler, issueRead{
			as: reader.ID, login: reader.ID, target: target, trees: trees, cut: wantCut, rewrite: rewrite,
		})
	}

	plain := "/api/v1/issues/" + issue
	noCount := plain + "?referenced_by_count=none"
	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, form := range []struct {
			name   string
			target string
			trees  bool
			past   bool
		}{
			{name: "a plain read", target: plain},
			{name: "a plain read with trees", target: plain, trees: true},
			{name: "a read at a past time", target: plain, past: true},
			{name: "a read at a past time with trees", target: plain, trees: true, past: true},
			{name: "a read at a past time with no count", target: noCount, past: true},
			{name: "a read at a past time with no count and trees", target: noCount, trees: true, past: true},
		} {
			target, wantCut := form.target, ""
			if form.past {
				target, wantCut = testserver.WithAsOf(t, form.target, cut), cut.String()
			}
			oracle := read(reader, target, form.trees, wantCut, atMain)
			if got := read(reader, target, form.trees, wantCut, nil); got != oracle {
				t.Errorf("%s as %s answered\n%s\nwhere the frozen statement answered\n%s", form.name, reader.ID, got, oracle)
			}
			control := read(reader, target, form.trees, wantCut, twice)
			if !form.past {
				requireDoubledIssueCount(t, fmt.Sprintf("%s as %s", form.name, reader.ID), oracle, control)
			} else if control != oracle {
				t.Errorf("%s as %s answered otherwise with counts doubled:\n%s\nwant the same answer as the frozen statement:\n%s",
					form.name, reader.ID, control, oracle)
			}
		}
	}
}

// TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewers checks both live count modes against the frozen statement.
func TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t *testing.T) {
	t.Parallel()
	issueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t, false, false, true)
}

func TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewersAtACut(t *testing.T) {
	t.Parallel()
	issueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t, true, false)
}

func TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewersAtACutWithoutCount(t *testing.T) {
	t.Parallel()
	issueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t, true, true)
}

func issueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t *testing.T, past bool, suppressCounts ...bool) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "PARITY")
	apitest.SeedPeople(t, database, "carol")
	create := func(title string) string {
		t.Helper()
		return apitest.CreateIssue(t, handler, map[string]any{"project": "PARITY", "title": title}, "alice").Key
	}
	type viewer struct {
		name, login string
		shared      bool
	}
	viewers := []viewer{
		{name: "shared token", shared: true},
		{name: "person", login: "bob"},
		{name: "author", login: "alice"},
		{name: "unrelated person", login: "carol"},
	}
	read := func(who viewer, target string, trees bool, wantCut string, rewrite refs.CountStatement) string {
		t.Helper()
		return readIssue(t, handler, issueRead{
			as: who.name, login: who.login, shared: who.shared, target: target, trees: trees, cut: wantCut, rewrite: rewrite,
		})
	}
	type issueFixture struct {
		key    string
		seeded bool
	}
	var issues []issueFixture
	for _, name := range []string{"first", "second"} {
		key := create("Count parity for " + name + " issue")
		host := create("Sources for " + name + " issue")
		seedIssues := apitest.LinkSeedIssues{
			Project: "PARITY", Issue: key, Host: host,
			CitedAsk:  apitest.CreateIssueAsk(t, handler, key, "Cited ask for "+name+" issue?"),
			CitingAsk: apitest.CreateIssueAsk(t, handler, key, "Citing ask for "+name+" issue?"),
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s seed: %v", name, err)
		}
		apitest.WriteLinkSeed(t, tx, seedIssues)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s seed: %v", name, err)
		}

		var before map[string]int
		if !past {
			before = make(map[string]int, len(viewers))
			for _, who := range viewers {
				n := issueBacklinkCount(t, read(who, "/api/v1/issues/"+key, false, "", nil))
				if n == nil {
					t.Fatalf("%s issue's default count is null for %s", name, who.name)
				}
				before[who.name] = *n
			}
			if before["author"] != before["person"]+2 {
				t.Errorf("%s issue's count is %d for its author and %d for another person, want 2 more for the author: a private block and a private comment link to the issue",
					name, before["author"], before["person"])
			}
		}
		var comment string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ($1, $2::jsonb, 'visibility count fixture') returning id::text
		`, host, apitest.LinkSeedAuthor).Scan(&comment); err != nil {
			t.Fatalf("create %s visibility comment: %v", name, err)
		}
		for position, block := range []struct{ id, visibility string }{
			{"project", "project"}, {"private", "author"}, {"absent", ""},
		} {
			node := "comment/" + comment + "#" + block.id
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
				values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'excerpt', now(), 1, now())
			`, comment, block.id, node, position); err != nil {
				t.Fatalf("create %s block of %s issue: %v", block.id, name, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				values ($1::uuid, $2, $3, 'issue', $4, 'mentions')
			`, comment, block.id, node, key); err != nil {
				t.Fatalf("link %s block of %s issue: %v", block.id, name, err)
			}
			if block.visibility != "" {
				if _, err := database.Pool.Exec(ctx, `
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('comment_block', $1, 'paragraph', $2, 'live', now(), $3::jsonb, 0)
				`, node, block.visibility, apitest.LinkSeedAuthor); err != nil {
					t.Fatalf("create %s block's node: %v", block.id, err)
				}
			}
		}
		if !past {
			for _, who := range viewers {
				n := issueBacklinkCount(t, read(who, "/api/v1/issues/"+key, false, "", nil))
				added := 2
				if who.login == "alice" {
					added = 3
				}
				if n == nil || *n != before[who.name]+added {
					t.Errorf("%s issue as %s: count after three links = %v, before = %d; want increase %d",
						name, who.name, n, before[who.name], added)
				}
			}
		}
		issues = append(issues, issueFixture{key: key, seeded: true})
	}
	issues = append(issues, issueFixture{key: create("An issue without incoming links")})
	var cut asof.Cut
	if past {
		var now time.Time
		if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's time: %v", err)
		}
		cut = asof.CutAt(now)
	}
	before := refstest.Main1c54deaeStatement(t)
	twice := doubleCounts(before)
	readCounted := func(who viewer, target string, trees bool, wantCut string) (answer string, counts, issueCounts int64) {
		var all, ofIssue atomic.Int64
		answer = read(who, target, trees, wantCut, func(statement, toKind string, excludeKinds []string, one bool) string {
			all.Add(1)
			if toKind == "issue" {
				ofIssue.Add(1)
			}
			return before(statement, toKind, excludeKinds, one)
		})
		return answer, all.Load(), ofIssue.Load()
	}
	for _, issue := range issues {
		for _, who := range viewers {
			for _, noCount := range suppressCounts {
				for _, trees := range []bool{false, true} {
					target := "/api/v1/issues/" + issue.key
					if noCount {
						target += "?referenced_by_count=none"
					}
					if past {
						pastTarget := testserver.WithAsOf(t, target, cut)
						atCut, pastCounts, _ := readCounted(who, pastTarget, trees, cut.String())
						repeated, repeatCounts, _ := readCounted(who, pastTarget, trees, cut.String())
						if pastCounts != 0 || repeatCounts != 0 {
							t.Errorf("GET %s as %s (trees %v): two reads at a past time queued %d and %d counts, want none of any kind",
								pastTarget, who.name, trees, pastCounts, repeatCounts)
						}
						if atCut != repeated {
							t.Errorf("GET %s as %s (trees %v): the second read at the same cut changed the answer\nfirst: %s\nsecond: %s",
								pastTarget, who.name, trees, atCut, repeated)
						}
						if issueBacklinkCount(t, atCut) != nil {
							t.Errorf("GET %s as %s (trees %v): a read at a past time answered with an issue backlink count: %s", pastTarget, who.name, trees, atCut)
						}
						continue
					}
					oracle, liveCounts, liveIssueCounts := readCounted(who, target, trees, "")
					wantIssueCounts := int64(1)
					if noCount {
						wantIssueCounts = 0
					}
					if liveIssueCounts != wantIssueCounts {
						t.Errorf("GET %s as %s (trees %v): the live read queued %d issue backlink counts among %d counts, want %d of the issue",
							target, who.name, trees, liveIssueCounts, liveCounts, wantIssueCounts)
					}
					got := read(who, target, trees, "", nil)
					if got != oracle {
						t.Errorf("GET %s as %s (trees %v): current answer\n%s\npre-change answer\n%s", target, who.name, trees, got, oracle)
					}
					if noCount && issueBacklinkCount(t, got) != nil {
						t.Errorf("GET %s as %s (trees %v): no-count answer has an issue backlink count: %s", target, who.name, trees, got)
					}
					if !issue.seeded {
						continue
					}
					control := read(who, target, trees, "", twice)
					switch {
					case !noCount:
						requireDoubledIssueCount(t, fmt.Sprintf("GET %s as %s (trees %v)", target, who.name, trees), oracle, control)
					case control == oracle:
						t.Errorf("GET %s as %s (trees %v): doubled counts did not change the answer: %s", target, who.name, trees, control)
					}
				}
			}
		}
	}
}
