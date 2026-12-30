//go:build testhooks

package search_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue/embedqueuetest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireIndexed(t *testing.T, what string, found bool) {
	t.Helper()
	if !found {
		t.Fatalf("%s was missing once its write and the block-index tick had returned, which index it", what)
	}
}

func TestASearchReturnsEveryIndexedKindWithinSixtySeconds(t *testing.T) {
	t.Parallel()
	handler, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})

	corpus := seedSearchCorpus(t, handler)
	testserver.WindowOwedOwners(t, deps)

	for _, item := range []struct{ query, kind, id string }{
		{"astrolabe", "document", corpus.primaryArtifactID},
		{"sextant", "comment", corpus.commentID},
		{"quadrant", "ask", corpus.askID},
		{"compass", "comment", corpus.messageID},
		{"instruments", "issue", corpus.issueKey},
	} {
		requireIndexed(t, "the "+item.kind+" searched for by its own word "+item.query,
			apitest.SearchResultOf(apitest.SearchResponse(t, handler, "q="+item.query), item.kind, item.id) != nil)
	}
}

func TestTheBackfillLeavesEveryIndexedKindComplete(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	seedCoverageCorpus(t, handler, database)
	testserver.WindowOwedOwners(t, deps)

	ctx := context.Background()
	embedqueuetest.ApplySearchUpkeep(t, database)
	if _, err := database.Pool.Exec(ctx, "delete from embedding_queue where kind = 'issue'"); err != nil {
		t.Fatalf("delete the issue's queue row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "delete from embeddings where kind = 'issue'"); err != nil {
		t.Fatalf("delete the issue's old shape: %v", err)
	}
	held, release := embedqueuetest.HeldSearchQueue(t, embedqueue.Deps{Store: database, Embedder: embedder})
	if err := embedqueue.Cover(ctx, held); err != nil {
		t.Fatalf("the coverage pass: %v", err)
	}
	release()
	apitest.ProcessAllPending(t, database, embedder)

	report := apitest.SearchCoverageResponse(t, handler)
	items := requireEveryKindCovered(t, report)
	for kind, counts := range coverageKinds(report) {
		if counts.Current != counts.Items || counts.Lacking != 0 || counts.Failed != 0 || counts.OldestLackingSeconds != nil {
			t.Errorf("%s = %+v, want every item current with nothing lacking, nothing failed and no oldest age", kind, counts)
		}
	}
	if report.Total.Current != items || report.Total.Lacking != 0 || report.Total.Failed != 0 || report.Total.OldestLackingSeconds != nil {
		t.Errorf("total = %+v, want current %d with nothing lacking, nothing failed and no oldest age", report.Total, items)
	}
}

var notIndexedKindTables = []struct{ kind, count string }{
	{"component", "select count(*) from components"},
	{"session", "select coalesce((select jsonb_array_length(sessions) from route_roster), 0)"},
	{"document_version", "select count(*) from artifact_versions"},
	{"result", "select count(*) from check_results"},
	{"handoff", "select count(*) from handoffs"},
}

func notIndexedTableCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(notIndexedKindTables))
	for _, kind := range notIndexedKindTables {
		var count int64
		if err := database.Pool.QueryRow(context.Background(), kind.count).Scan(&count); err != nil {
			t.Fatalf("count the %s rows: %v", kind.kind, err)
		}
		counts[kind.kind] = count
	}
	return counts
}

func requireNotIndexedNamesEveryKind(t *testing.T, report model.SearchCoverage) map[string]int64 {
	t.Helper()
	if len(report.NotIndexed) != len(notIndexedKindTables) {
		t.Fatalf("not_indexed = %+v, want one row for each of the %d kinds the route does not cover",
			report.NotIndexed, len(notIndexedKindTables))
	}
	counts := make(map[string]int64, len(report.NotIndexed))
	for position, row := range report.NotIndexed {
		if want := notIndexedKindTables[position].kind; row.Kind != want {
			t.Fatalf("not_indexed[%d] names %q, want %q: %+v", position, row.Kind, want, report.NotIndexed)
		}
		counts[row.Kind] = row.Items
	}
	return counts
}

func requireNotIndexedCountsItsTables(t *testing.T, database *store.Store, report model.SearchCoverage) map[string]int64 {
	t.Helper()
	reported := requireNotIndexedNamesEveryKind(t, report)
	for kind, count := range notIndexedTableCounts(t, database) {
		if reported[kind] != count {
			t.Errorf("not_indexed %s = %d, want the %d its table holds", kind, reported[kind], count)
		}
	}
	return reported
}

func seedNotIndexedKinds(t *testing.T, database *store.Store, corpus searchCorpus, project string) {
	t.Helper()
	ctx := context.Background()
	for _, write := range []struct {
		what, sql string
		args      []any
	}{
		{"the architecture source and snapshot a component belongs to",
			`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			 values ($1, 1, 'ship/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
			[]any{project}},
		{"the architecture snapshot a component belongs to",
			`insert into architecture_snapshots (id, project_key, commit, files) values (900, $1, 'c1', '{}')`,
			[]any{project}},
		{"a component",
			`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			 values ($1, 'navigation', 'Navigation', 'The instruments the ship steers by.', 900, 1)`,
			[]any{project}},
		{"the roster's two sessions",
			`insert into route_roster (answered, sessions, sent_at, expires_at)
			 values (true, '[{"session_id":"s-navigator"},{"session_id":"s-helm"}]'::jsonb, now(), now() + interval '5 seconds')
			 on conflict (id) do update
			 set answered = excluded.answered, sessions = excluded.sessions,
			     sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
			nil},
		{"a result",
			`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			                            check_version, check_sha256, role, commit_sha, verdict, actor)
			 values ($1, $1, $2::uuid, 'k1', 1, 'a-check-sha', 'tester', repeat('a', 40), 'pass',
			         '{"kind":"user","id":"alice"}'::jsonb)`,
			[]any{corpus.issueKey, corpus.primaryArtifactID}},
		{"a handoff",
			`insert into handoffs (issue_key, phase, version, body, author)
			 values ($1, 'implement', 1, '{}', '{"kind":"user","id":"alice"}'::jsonb)`,
			[]any{corpus.issueKey}},
	} {
		if _, err := database.Pool.Exec(ctx, write.sql, write.args...); err != nil {
			t.Fatalf("write %s: %v", write.what, err)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchCoverageNamesEveryKindItDoesNotIndex(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	documentClock := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder, DocumentClock: documentClock})
	corpus := seedCoverageCorpus(t, handler, database)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, embedder)

	before := apitest.SearchCoverageResponse(t, handler)
	for kind, counts := range coverageKinds(before) {
		if counts.Items < 1 || counts.Current != counts.Items || counts.Lacking != 0 || counts.Failed != 0 {
			t.Fatalf("%s = %+v, want a complete kind to tell an uncovered one from", kind, counts)
		}
	}
	empty := requireNotIndexedCountsItsTables(t, database, before)
	for _, kind := range []string{"component", "session", "result", "handoff"} {
		if empty[kind] != 0 {
			t.Errorf("not_indexed %s = %d before anything of it is written, want 0 named rather than omitted", kind, empty[kind])
		}
	}
	if empty["document_version"] < 1 {
		t.Errorf("not_indexed document_version = %d, want the versions the corpus's documents hold", empty["document_version"])
	}

	seedNotIndexedKinds(t, database, corpus, "SRCH")
	apitest.SettleArmed(t, "the settlement the issue's creation armed to run", documentClock)

	after := apitest.SearchCoverageResponse(t, handler)
	counts := requireNotIndexedCountsItsTables(t, database, after)
	for kind, want := range map[string]int64{
		"component": 1, "session": 2, "result": 1, "handoff": 1,
		"document_version": empty["document_version"],
	} {
		if counts[kind] != want {
			t.Errorf("not_indexed %s = %d, want %d", kind, counts[kind], want)
		}
	}

	if after.Total != before.Total {
		t.Errorf("total = %+v, want the %+v it was: an uncovered kind is in no total", after.Total, before.Total)
	}
	if after.Kinds != before.Kinds {
		t.Errorf("kinds = %+v, want the %+v they were", after.Kinds, before.Kinds)
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchCoverageNamesNoKindTwice(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})

	report := apitest.SearchCoverageResponse(t, handler)
	covered := coverageKinds(report)
	seen := map[string]bool{}
	for _, row := range report.NotIndexed {
		if _, both := covered[row.Kind]; both {
			t.Errorf("%q is both a covered kind and a kind the route says it does not index", row.Kind)
		}
		if seen[row.Kind] {
			t.Errorf("not_indexed names %q twice: %+v", row.Kind, report.NotIndexed)
		}
		seen[row.Kind] = true
	}
	if len(seen) != len(notIndexedKindTables) {
		t.Errorf("not_indexed named %d kinds, want the %d the route does not cover", len(seen), len(notIndexedKindTables))
	}
}
