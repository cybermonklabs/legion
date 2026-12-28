package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestRankRevisionReaderPreservesHistoricalShadowAndPresentProtection(t *testing.T) {
	t.Parallel()
	database := store.RankRevisionDatabaseForTest(t)
	past, err := store.Open(t.Context(), database.Pool.Config().ConnString(), store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, past.Pool.Close)
	request, err := store.OpenRequestPoolForTest(t.Context(), past.Pool)
	if err != nil {
		t.Fatal(err)
	}
	write := func(what, sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	write("seed rank revision history", `insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
		('PUB-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"rank_revision":7}', false, '2026-12-25 10:00:00+00'),
		('PUB-1', 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{"rank_revision":11}', false, '2026-12-25 12:00:00+00'),
		('PUB-2', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false, '2026-12-25 10:00:00+00'),
		('PRIV-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"rank_revision":83}', false, '2026-12-25 10:00:00+00')`)
	cut := asof.CutAt(time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC))
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	query := "select " + store.IssueRankRevisionOf("$1")
	for _, test := range []struct {
		key  string
		want int64
	}{
		{"PUB-1", 7}, {"PUB-2", 0}, {"PRIV-1", 0}, {"GONE-1", 0}, {"NONE-1", 0},
	} {
		var got int64
		if err := request.QueryRow(asof.WithCut(viewer, cut), query, test.key).Scan(&got); err != nil || got != test.want {
			t.Fatalf("historical %s revision=%d, want %d: %v", test.key, got, test.want, err)
		}
	}
	var current, historical, project int64
	if err := request.QueryRow(viewer, query, "PUB-1").Scan(&current); err != nil || current != 41 {
		t.Fatalf("removed-cut control revision=%d: %v, want 41", current, err)
	}
	if err := past.Pool.QueryRow(asof.WithCut(t.Context(), cut), query, "PUB-1").Scan(&historical); err != nil || historical != 7 || historical == current {
		t.Fatalf("owner historical revision=%d current=%d: %v", historical, current, err)
	}
	if err := request.QueryRow(asof.WithCut(viewer, cut), "select "+store.ProjectRankRevisionOf("'PUB'")).Scan(&project); err != nil || project != 43 {
		t.Fatalf("project revision at cut=%d: %v, want its unchanged current contract 43", project, err)
	}
	bound, err := asof.Bind(query, cut)
	if err != nil {
		t.Fatal(err)
	}
	unbound := strings.ReplaceAll(bound, cut.Literal()+" is not null", "null::timestamptz is not null")
	if unbound == bound {
		t.Fatal("removed-cut-binding control did not remove the scalar cut")
	}
	if err := request.QueryRow(viewer, unbound, "PUB-1").Scan(&current); err != nil || current != 41 {
		t.Fatalf("removed scalar cut binding revision=%d: %v, want present revision 41", current, err)
	}
	write("restrict the historical events to a hidden project", `update events set copied_project_keys = array['PRIV'] where issue_key = 'PUB-1'`)
	var protected int64
	if err := request.QueryRow(asof.WithCut(viewer, cut), query, "PUB-1").Scan(&protected); err != nil || protected != 0 {
		t.Fatalf("historical event of a hidden project revision=%d: %v", protected, err)
	}
	write("take the hidden project off the historical events", `update events set copied_project_keys = '{}'::text[] where issue_key = 'PUB-1'`)
	beforeCreation := asof.CutAt(cut.Time().Add(-2 * time.Hour))
	var absent int64
	if err := request.QueryRow(asof.WithCut(viewer, beforeCreation), query, "PUB-1").Scan(&absent); err != nil || absent != 0 {
		t.Fatalf("before creation revision=%d: %v", absent, err)
	}
	keylesstest.DropConstraints(t, database.Pool)
	write("turn the key-prefix guard off, since the issue moves project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
	write("move historical subject out of the viewer", `update issues set project_key = 'PRIV', number = 99 where key = 'PUB-1'`)
	if err := request.QueryRow(asof.WithCut(viewer, cut), query, "PUB-1").Scan(&absent); err != nil || absent != 0 {
		t.Fatalf("past cut restored revoked subject revision=%d: %v", absent, err)
	}
}
