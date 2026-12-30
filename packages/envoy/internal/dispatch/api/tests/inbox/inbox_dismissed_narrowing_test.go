//go:build testhooks

package inbox_test

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	dismissedNarrowingReplies  = 960
	dismissedNarrowingAgents   = 40
	dismissedNarrowingTieFirst = 196
	dismissedNarrowingTieLast  = 205
	dismissedNarrowingFewer    = 250
	dismissedNarrowingQuery    = "?kind=reply,agent&state=dismissed"
)

func TestTheDismissedNarrowingAnswersAtMostOnePage(t *testing.T) {
	t.Parallel()
	shape := seedDismissedNarrowing(t)
	want := dismissedNarrowingOrder(t, shape)
	if len(want) != dismissedNarrowingReplies+dismissedNarrowingAgents {
		t.Fatalf("the seed dismissed %d threads, want %d", len(want), dismissedNarrowingReplies+dismissedNarrowingAgents)
	}

	for _, limit := range []string{"", "1", "200", "500"} {
		query := dismissedNarrowingQuery + "&limit=" + url.QueryEscape(limit)
		refused := apitest.DispatchRequest(t, shape.Handler, http.MethodGet, "/api/v1/me/replies"+query, nil, apitest.DismissedScaleLogin)
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_QUERY"`) ||
			!strings.Contains(refused.Body.String(), "limit") {
			t.Fatalf("%s: status=%d body=%s, want 400 INVALID_QUERY naming limit", query, refused.Code, refused.Body.String())
		}
	}

	query := dismissedNarrowingQuery
	for start := 0; start <= len(want); start += api.MyRepliesDismissedPageForTest {
		page := apitest.GetMyReplies(t, shape.Handler, apitest.DismissedScaleLogin, query)
		number := start/api.MyRepliesDismissedPageForTest + 1
		end := min(start+api.MyRepliesDismissedPageForTest, len(want))
		if page.Limit != api.MyRepliesDismissedPageForTest || page.Total != end-start || len(page.Rows) != end-start {
			t.Fatalf("page %d answers %d rows, total %d and limit %d; want %d rows and total with limit %d",
				number, len(page.Rows), page.Total, page.Limit, end-start, api.MyRepliesDismissedPageForTest)
		}
		got := make([]string, len(page.Rows))
		for i, row := range page.Rows {
			got[i] = row.Kind + ":" + row.ThreadID
		}
		if !slices.Equal(got, want[start:end]) {
			t.Fatalf("page %d answers %v, want %v in dismissal order (ties by id)", number, got, want[start:end])
		}
		if start == len(want) {
			if page.NextCursor != "" {
				t.Fatalf("empty page %d names another cursor: %q", number, page.NextCursor)
			}
		} else if page.NextCursor == "" {
			t.Fatalf("full page %d names no next cursor", number)
		}
		query = dismissedNarrowingQuery + "&cursor=" + url.QueryEscape(page.NextCursor)
	}

	all := explainDismissedNarrowing(t, shape, "the first page with 1,000 dismissed")
	putBackOldestReplies(t, shape, len(want)-dismissedNarrowingFewer)
	if fewer := dismissedNarrowingOrder(t, shape); len(fewer) != dismissedNarrowingFewer {
		t.Fatalf("after the put-back %d threads stand dismissed, want %d", len(fewer), dismissedNarrowingFewer)
	}
	few := explainDismissedNarrowing(t, shape, "the first page with 250 dismissed")
	t.Logf("the first page's statements read %.0f rows with %d dismissed and %.0f with %d", all, len(want), few, dismissedNarrowingFewer)
	if all > few {
		t.Fatalf("the first page's statements read %.0f rows with %d dismissed threads and %.0f with %d, want no more with the larger pile",
			all, len(want), few, dismissedNarrowingFewer)
	}
}

func seedDismissedNarrowing(t *testing.T) *apitest.DismissedScaleShape {
	t.Helper()
	shape := seedDismissedScale(t, "one page", dismissedNarrowingReplies, dismissedNarrowingAgents)
	database := shape.Database

	ctx := context.Background()
	var tied, agents int
	if err := database.Pool.QueryRow(ctx, `
		with ordered as (
			select kind, id, at, row_number() over (order by at desc, id desc) as n
			from (`+dismissedNarrowingMarks+`) marked
		), tie as (
			select at from ordered where n = $2
		), threads as (
			update user_threads u set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind <> 'agent' and u.login = $1 and u.thread_id = o.id
			returning 1
		), roots as (
			update user_agent_thread_dismissed d set dismissed_at = (select at from tie)
			from ordered o
			where o.n between $2 and $3 and o.kind = 'agent' and d.login = $1 and d.message_id = o.id
			returning 1
		)
		select (select count(*) from threads) + (select count(*) from roots), (select count(*) from roots)
	`, apitest.DismissedScaleLogin, dismissedNarrowingTieFirst, dismissedNarrowingTieLast).Scan(&tied, &agents); err != nil {
		t.Fatalf("tie the threads across the first page's edge: %v", err)
	}
	if tied != dismissedNarrowingTieLast-dismissedNarrowingTieFirst+1 || agents == 0 || agents == tied {
		t.Fatalf("tied %d threads, %d of them Agent roots, want %d of both kinds", tied, agents, dismissedNarrowingTieLast-dismissedNarrowingTieFirst+1)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("analyze the seed: %v", err)
	}
	return shape
}

const dismissedNarrowingMarks = `
	select dismissed_at as at, kind, thread_id as id from user_threads
	where login = $1 and dismissed_at is not null
	union all
	select dismissed_at, 'agent', message_id from user_agent_thread_dismissed where login = $1`

func dismissedNarrowingOrder(t *testing.T, shape *apitest.DismissedScaleShape) []string {
	t.Helper()
	return apitest.DismissedScaleStrings(t, shape, `
		select kind || ':' || id::text from (`+dismissedNarrowingMarks+`) marked
		order by at desc, id desc`, apitest.DismissedScaleLogin)
}

func putBackOldestReplies(t *testing.T, shape *apitest.DismissedScaleShape, count int) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.Database.Pool.Exec(ctx, `
		update user_threads set dismissed_at = null
		where login = $1 and thread_id in (
			select thread_id from user_threads
			where login = $1 and dismissed_at is not null
			order by dismissed_at, thread_id limit $2
		)`, apitest.DismissedScaleLogin, count)
	if err != nil {
		t.Fatalf("put back %d threads: %v", count, err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("put back %d threads, want %d", tag.RowsAffected(), count)
	}
	if err := testdb.ExecSetupMaintenance(ctx, shape.Database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("analyze after the put-back: %v", err)
	}
}

func explainDismissedNarrowing(t *testing.T, shape *apitest.DismissedScaleShape, name string) float64 {
	t.Helper()
	ctx := context.Background()
	runDismissedScaleFirstPage(context.WithValue(ctx, apitest.DismissedScaleTraced{}, true), t, shape)
	sent := shape.Trace.Take()
	connection, err := shape.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for %s: %v", name, err)
	}
	defer connection.Release()

	var rows float64
	for _, arm := range []struct {
		name  string
		forms []string
	}{
		{"Reply", []string{api.MyRepliesDismissedPageQueryForTest, refs.ReadPastHiddenParents(api.MyRepliesDismissedPageQueryForTest)}},
		{"Agent", []string{api.MyAgentDismissedRowsQueryForTest}},
	} {
		index := slices.IndexFunc(sent, func(statement apitest.DismissedScaleSent) bool { return slices.Contains(arm.forms, statement.Sql) })
		if index == -1 {
			t.Fatalf("%s did not send the %s page statement", name, arm.name)
		}
		statement := sent[index]
		if statement.Err != nil {
			t.Fatalf("%s's %s page statement failed: %v", name, arm.name, statement.Err)
		}
		for _, plan := range []struct {
			name    string
			generic bool
		}{
			{"custom", false},
			{"generic", true},
		} {
			label := name + " / " + arm.name + " / " + plan.name
			work, explained := countDismissedScale(t, connection.Conn(), label, statement.Sql, statement.Args, plan.generic)
			if int64(work.Answered) != statement.Rows {
				t.Fatalf("%s answers %.0f rows, want %d from the route's trace", label, work.Answered, statement.Rows)
			}
			nodes := explaintest.Nodes(t, explained)
			scanned := scanRowsOf(nodes)
			t.Logf("%s: %.0f rows visited by scan nodes", label, scanned)
			for _, node := range nodes {
				if strings.HasSuffix(node.Type, " Scan") && (node.RowsRemovedByFilter != 0 || node.RowsRemovedByIndexRecheck != 0) {
					t.Logf("%s: %s rejected %.0f by filter and %.0f by recheck per loop, in %.0f loops",
						label, node, node.RowsRemovedByFilter, node.RowsRemovedByIndexRecheck, node.Loops)
				}
			}
			if plan.generic {
				rows += scanned
			}
		}
	}
	return rows
}

func scanRowsOf(nodes []explaintest.Node) float64 {
	rows := 0.0
	for _, node := range nodes {
		if strings.HasSuffix(node.Type, " Scan") {
			rows += rowsVisitedByScan(node)
		}
	}
	return math.Round(rows)
}

func rowsVisitedByScan(node explaintest.Node) float64 {
	return (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
}
