//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func seedDismissedScale(t *testing.T, name string, replies, agents int) *apitest.DismissedScaleShape {
	t.Helper()
	started := time.Now()
	trace := &apitest.DismissedScaleTrace{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: trace})
	issue := apitest.CreateInteractionIssue(t, handler, "SCALE", "A pile of dismissed threads", "A spec")
	apitest.CreateTestProject(t, handler, countsPrivateProject)
	tag, err := database.Pool.Exec(t.Context(), `update projects set owner = 'bob', visibility = 'private' where key = $1`, countsPrivateProject)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed a private project the reader cannot see: %d rows, error %v", tag.RowsAffected(), err)
	}
	apitest.SeedExec(t, database, "the session's project", `insert into session_projects (session_id, project_key) values ($1, 'SCALE') on conflict do nothing`, apitest.DismissedScaleSession)
	apitest.SeedExec(t, database, "the session's person", `insert into session_owners (session_id, login) values ($1, 'carol') on conflict do nothing`, apitest.DismissedScaleSession)
	apitest.SeedExec(t, database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	shape := &apitest.DismissedScaleShape{
		Name: name, Handler: handler, Database: database, Trace: trace, Issue: issue.Key,
		DismissedReplies: replies, DismissedAgents: agents,
	}

	if replies > 0 {
		apitest.DismissedScaleCommentPairs(t, shape, apitest.DismissedScalePileLabel, replies, apitest.DismissedScalePileAge)
		apitest.MarkDismissedScaleThreads(t, shape, replies)
	}
	if agents > 0 {
		apitest.DismissedScaleMessagePairs(t, shape, dismissedScaleAgentPileLabel, agents, dismissedScaleAgentAge)
		markDismissedScaleAgentThreads(t, shape, agents)
	}

	apitest.DismissedScaleCommentPairs(t, shape, dismissedScaleInboxLabel, dismissedScaleInboxReplies, dismissedScaleInboxAge)
	readDismissedScaleThreads(t, shape, dismissedScaleInboxLabel, dismissedScaleReadReplies)
	apitest.DismissedScaleMessagePairs(t, shape, dismissedScaleAgentInboxLabel, dismissedScaleInboxAgents, dismissedScaleInboxAge)
	readDismissedScaleAgentThreads(t, shape, dismissedScaleAgentInboxLabel, dismissedScaleReadAgents)
	apitest.DismissedScaleCommentPairs(t, shape, dismissedScaleMarkLabel, dismissedScaleMarkAll, dismissedScaleMarkAge)

	if err := testdb.ExecSetupMaintenance(context.Background(), database.Pool, "vacuum analyze"); err != nil {
		t.Fatalf("analyze %s: %v", name, err)
	}

	assertDismissedScaleSeed(t, shape)
	t.Logf("seeded %s in %s: %d dismissed Reply threads, %d dismissed Agent threads, %d in the Inbox (%d unread)",
		name, time.Since(started).Round(time.Millisecond), replies, agents,
		dismissedScaleInboxRows(), dismissedScaleUnreadRows())
	return shape
}

func markDismissedScaleAgentThreads(t *testing.T, shape *apitest.DismissedScaleShape, count int) {
	t.Helper()
	ctx := context.Background()
	tag, err := shape.Database.Pool.Exec(ctx, `
		insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
		select $1, ordered.id, 'comment', $2, ordered.created_at,
		       now() - (($3::int * ordered.n) || ' minutes')::interval
		from (
			select root.id, root.created_at, row_number() over (order by root.created_at desc, root.id desc) as n
			from comments root
			where root.reply_to is null and root.direct_session_id = $2
			  and root.body like $4
		) ordered
	`, apitest.DismissedScaleLogin, apitest.DismissedScaleSession, dismissedScaleAgentStep, dismissedScaleAgentPileLabel+" ask %")
	if err != nil {
		t.Fatalf("dismiss the agent pile: %v", err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("dismissed %d agent threads, want %d", tag.RowsAffected(), count)
	}
	readDismissedScaleAgentThreads(t, shape, dismissedScaleAgentPileLabel, count)
}

func readDismissedScaleThreads(t *testing.T, shape *apitest.DismissedScaleShape, label string, count int) {
	t.Helper()
	tag, err := shape.Database.Pool.Exec(context.Background(), `
		update user_threads set read_through = replied_at
		where login = $1 and thread_id in (
			select c.id from comments c
			where c.issue_key = $2 and c.body like $3
			order by c.created_at
			limit $4::int
		)
	`, apitest.DismissedScaleLogin, shape.Issue, label+" root %", count)
	if err != nil {
		t.Fatalf("read %d %s threads: %v", count, label, err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("read %d %s threads, want %d", tag.RowsAffected(), label, count)
	}
}

func readDismissedScaleAgentThreads(t *testing.T, shape *apitest.DismissedScaleShape, label string, count int) {
	t.Helper()
	tag, err := shape.Database.Pool.Exec(context.Background(), `
		insert into user_threads (login, thread_id, kind, agent_session_id, read_through)
		select $1, root.id, 'comment', $2, reply.created_at
		from comments reply
		join comments root on root.id = reply.reply_to
		where root.direct_session_id = $2 and root.body like $3
		order by root.created_at
		limit $4::int
		on conflict (login, thread_id) do update set read_through = excluded.read_through
	`, apitest.DismissedScaleLogin, apitest.DismissedScaleSession, label+" ask %", count)
	if err != nil {
		t.Fatalf("read %d %s agent threads: %v", count, label, err)
	}
	if tag.RowsAffected() != int64(count) {
		t.Fatalf("read %d %s agent threads, want %d", tag.RowsAffected(), label, count)
	}
}

func assertDismissedScaleSeed(t *testing.T, shape *apitest.DismissedScaleShape) {
	t.Helper()
	for _, counted := range []struct {
		what      string
		statement string
		want      int64
	}{
		{"dismissed Reply threads", `select count(*) from user_threads where login = $1 and agent_session_id is null and dismissed_at is not null`,
			int64(shape.DismissedReplies)},
		{"dismissed Agent threads", `select count(*) from user_threads where login = $1 and agent_session_id is not null and dismissed_at is not null`,
			int64(shape.DismissedAgents)},
		{"undismissed Reply threads", `select count(*) from user_threads where login = $1 and replied_at is not null and dismissed_at is null`,
			int64(dismissedScaleInboxReplies + dismissedScaleMarkAll)},
		{"unread Reply threads", `select count(*) from user_threads where login = $1 and unread`,
			int64(dismissedScaleInboxReplies - dismissedScaleReadReplies + dismissedScaleMarkAll)},
	} {
		var got int64
		if err := shape.Database.Pool.QueryRow(context.Background(), counted.statement, apitest.DismissedScaleLogin).Scan(&got); err != nil {
			t.Fatalf("count %s on %s: %v", counted.what, shape.Name, err)
		}
		if got != counted.want {
			t.Fatalf("%s on %s: %d rows, want %d", counted.what, shape.Name, got, counted.want)
		}
	}
	const inboxPages, unreadQuery = "?kind=reply,agent&state=inbox&limit=200&offset=%d", "?kind=reply,agent&state=unread&limit=1"
	inboxThreads := map[string]bool{}
	for offset := 0; offset < dismissedScaleInboxRows(); offset += 200 {
		query := fmt.Sprintf(inboxPages, offset)
		page := apitest.GetMyThreadsV2(t, shape.Handler, apitest.DismissedScaleLogin, query)
		if total := apitest.ThreadsTotalV2(t, page); total != dismissedScaleInboxRows() {
			t.Fatalf("%s on %s answered total=%d, want %d", query, shape.Name, total, dismissedScaleInboxRows())
		}
		for _, row := range page.Items {
			inboxThreads[row.ThreadID] = true
		}
	}
	if len(inboxThreads) != dismissedScaleInboxRows() {
		t.Fatalf("the pages of state=inbox on %s hold %d threads, want %d", shape.Name, len(inboxThreads), dismissedScaleInboxRows())
	}
	unread := apitest.GetMyThreadsV2(t, shape.Handler, apitest.DismissedScaleLogin, unreadQuery)
	if total := apitest.ThreadsTotalV2(t, unread); total != dismissedScaleUnreadRows() {
		t.Fatalf("%s on %s answered total=%d, want %d", unreadQuery, shape.Name, total, dismissedScaleUnreadRows())
	}
	dismissed := apitest.GetMyThreadsV2(t, shape.Handler, apitest.DismissedScaleLogin, dismissedNarrowingPage)
	if want := min(shape.DismissedReplies+shape.DismissedAgents, dismissedNarrowingLimit); len(dismissed.Items) != want {
		t.Fatalf("%s on %s answered %d rows, want %d", dismissedNarrowingPage, shape.Name, len(dismissed.Items), want)
	}
}
