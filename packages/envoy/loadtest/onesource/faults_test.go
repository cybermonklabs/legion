package onesource_test

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheComparisonNamesTheColumnsThatLeftTheGraphAndNoValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var log bytes.Buffer
	faults, err := onesource.Faults(ctx, onesource.NewLog(&log, time.Now), config, 100)
	if err != nil || faults != 0 {
		t.Fatalf("an empty database has %d faults, %v", faults, err)
	}
	mustExec(t, conn, `insert into projects (key, name, default_assignee) values ('ONE', 'one', 'a-planted-word')`)
	mustExec(t, conn, `set session_replication_role = replica`)
	mustExec(t, conn, `insert into issues (key, project_key, number, title, rank, created_by) values ('ONE-1', 'ONE', 1, 'a-planted-word', 'a', '{"kind": "user", "id": "a-planted-word"}')`)
	mustExec(t, conn, `insert into comments (issue_key, author, body) values ('ONE-1', '{"kind": "user", "id": "a-planted-word"}', 'a-planted-word')`)
	log.Reset()
	faults, err = onesource.Faults(ctx, onesource.NewLog(&log, time.Now), config, 100)
	if err != nil || faults == 0 {
		t.Fatalf("a comment without its node gives %d faults, %v", faults, err)
	}
	if !strings.Contains(log.String(), "has no node") || strings.Contains(log.String(), "a-planted-word") {
		t.Errorf("the log does not name the missing node, or holds a value: %s", log.String())
	}
	if rows, err := onesource.StillGoing(ctx, conn); err != nil || rows != 0 {
		t.Errorf("%d short answers, %v", rows, err)
	}
}

func TestTheNextBuildWaitsForWhatAnOlderOneLeavesToItsWorker(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `drop table if exists public.moved_posts_copy; drop table if exists public.index_build_declarations cascade; update search_upkeep_state set activated_at = now()`)
	for _, c := range []struct {
		name, sql string
		want      []string
	}{
		{"a build that knows neither", `select`, nil},
		{"it copies the old messages", `create table public.moved_posts_copy (step int, done boolean not null)`, []string{"the copying of the old messages"}},
		{"it declares an index that stands", `create table public.index_build_declarations (schema text, table_name text, index_name text); create index going_runs_own on public.going_runs (id); insert into public.index_build_declarations values ('public', 'going_runs', 'going_runs_own')`, []string{"the copying of the old messages"}},
		{"it owes one more", `insert into public.index_build_declarations values ('public', 'going_runs', 'going_runs_owed')`, []string{"the copying of the old messages", "the building of indexes"}},
		{"it copies nothing, and owes the index", `drop table public.moved_posts_copy`, []string{"the building of indexes"}},
		{"it owes the old events too", `create table public.event_delivery_rollout (one boolean, seeded boolean); insert into public.event_delivery_rollout values (true, false)`, []string{"the copying of the delivery of the old events", "the building of indexes"}},
		{"it has copied them", `update public.event_delivery_rollout set seeded = true`, []string{"the building of indexes"}},
		{"it has not begun its upkeep of the search", `update search_upkeep_state set activated_at = null`, []string{"the servers' upkeep of the search", "the building of indexes"}},
	} {
		mustExec(t, conn, c.sql)
		if got, err := onesource.Owed(context.Background(), conn); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestACopyThatIsNotAtItsEndIsNotMeasured(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `alter schema public rename to aside; create schema public; create table comments (id int, node_kind text, node_address text)`)
	for _, c := range []struct {
		name, change string
		trial, good  bool
	}{
		{"a copy from before the move", `insert into comments values (1, null, null)`, false, true},
		{"a comment names no node", `create table moved_posts_copy (step int, done boolean not null); insert into moved_posts_copy values (1, true)`, false, false},
		{"a trial on such a copy", `select 1`, true, true},
		{"each comment names one", `update comments set node_kind = 'comment', node_address = '1'`, false, true},
		{"an old message is no comment yet", `update moved_posts_copy set done = false`, false, false},
		{"nobody knows", `delete from moved_posts_copy`, false, false},
	} {
		mustExec(t, conn, c.change)
		if err := (onesource.Expected{Follows: !c.trial}).AtItsEnd(t.Context(), onesource.NewLog(io.Discard, time.Now), conn); (err == nil) != c.good {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestTheOldMessagesAreWaitedForUntilEachHasItsNode(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	const nodes = `create table graph_nodes (kind text, id text); create table comments (id uuid, node_kind text, node_address text);`
	mustExec(t, conn, `alter schema public rename to aside; create schema public;`+nodes)
	settle := func(within time.Duration) (string, error) {
		var log bytes.Buffer
		err := onesource.Settle(t.Context(), onesource.NewLog(&log, time.Now), conn, within, time.Millisecond)
		return log.String(), err
	}
	if said, err := settle(0); err != nil || !strings.Contains(said, "copies no old messages") {
		t.Errorf("a build without the table: %v, %s", err, said)
	}
	mustExec(t, conn, `create table moved_posts_copy (step int, done boolean not null)`)
	for _, c := range []struct {
		name, change string
		good         bool
	}{
		{"no step has begun", `select 1`, false},
		{"one step of two is done", `insert into moved_posts_copy values (1, true), (2, false)`, false},
		{"both are done", `update moved_posts_copy set done = true`, true},
		{"a comment has no node", `insert into comments values ('` + keptComment + `', 'comment', '` + keptComment + `'); insert into graph_nodes values ('ask', '` + keptComment + `')`, false},
		{"it has one", `update graph_nodes set kind = 'comment'`, true},
		{"it has one and does not name it", `update comments set node_kind = null, node_address = null`, false},
	} {
		mustExec(t, conn, c.change)
		if said, err := settle(5 * time.Millisecond); (err == nil) != c.good || !strings.Contains(said, "comments_without_a_node") {
			t.Errorf("%s: %v, %s; want an end without an error: %v", c.name, err, said, c.good)
		}
	}
}
