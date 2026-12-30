package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func readingAs(ctx context.Context, viewer store.Viewer) (context.Context, model.Actor) {
	return store.WithViewer(ctx, viewer), model.Actor{Kind: "user", ID: viewer.Person, Viewer: &model.Viewer{
		Person: viewer.Person, Open: viewer.Open, Restricted: !viewer.Open, AnyPrivate: true, Sees: viewer.Sees,
	}}
}

type askEditFixture struct {
	database *store.Store
	ids      []string
	hidden   []int64
	editedAt time.Time
}

func seedAskEdits(t *testing.T) askEditFixture {
	t.Helper()
	ctx := t.Context()
	fixture := askEditFixture{database: storetest.Open(t), editedAt: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)}
	tx, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "AEDIT")
	createReferenceProject(t, tx, "EHIDE")
	createReferenceIssue(t, tx, "AEDIT-1", "AEDIT")
	createReferenceIssue(t, tx, "EHIDE-1", "EHIDE")
	if _, err := tx.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'EHIDE'`); err != nil {
		t.Fatal(err)
	}
	for index := range 5 {
		id := fmt.Sprintf("00000000-0000-4000-8000-0000000000e%d", index+1)
		issue := "AEDIT-1"
		if index == 4 {
			issue = "EHIDE-1"
		}
		if _, err := tx.Exec(ctx, `insert into asks (id, issue_key, author, question, edited_at)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Which edit?', case when $3 then $4::timestamptz end)`,
			id, issue, index != 2, fixture.editedAt); err != nil {
			t.Fatal(err)
		}
		fixture.ids = append(fixture.ids, id)
	}
	for index, event := range []struct {
		ask, kind, editor string
		hidden            bool
	}{
		{fixture.ids[0], "ask.edited", "old-editor", false},
		{fixture.ids[0], "ask.edited", "latest-editor", false},
		{fixture.ids[1], "ask.edited", "other-editor", false},
		{fixture.ids[0], "ask.resolved", "resolver", false},
		{fixture.ids[0], "ask.edited", "hidden-editor", true},
		{fixture.ids[2], "ask.edited", "ignored-editor", false},
		{fixture.ids[3], "ask.edited", "hidden-only-editor", true},
		{fixture.ids[4], "ask.edited", "hidden-ask-editor", true},
	} {
		var id int64
		if err := tx.QueryRow(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('AEDIT-1', $1, $2, '{"kind":"user","id":"event-actor"}',
				jsonb_build_object('id', $3::text, 'edited_by', jsonb_build_object('kind', 'user', 'id', $4::text)),
				false, $5::timestamptz) returning id`, index+1, event.kind, event.ask, event.editor,
			fixture.editedAt.Add(-time.Duration(index)*time.Minute)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if event.hidden {
			fixture.hidden = append(fixture.hidden, id)
		}
	}
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update events set target_project_keys = '{EHIDE}' where id = any($1::bigint[])`, fixture.hidden); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func TestAskNodesKeepLatestReadableEditAcrossABatch(t *testing.T) {
	t.Parallel()
	fixture := seedAskEdits(t)
	request := storetest.Request(t, fixture.database)
	targets := make([]Target, 0, len(fixture.ids)+3)
	for _, id := range fixture.ids {
		targets = append(targets, Target{Kind: "ask", ID: id})
	}
	targets = append(targets, Target{Kind: "ask", ID: "not-a-uuid"},
		Target{Kind: "ask", ID: strings.ToUpper(fixture.ids[0])},
		Target{Kind: "ask", ID: "00000000-0000-4000-8000-0000000000e9"})
	for _, open := range []bool{false, true} {
		ctx, who := readingAs(t.Context(), store.Viewer{Person: "alice", Open: open, Sees: []string{"AEDIT"}})
		nodes, err := Nodes(ctx, request.Pool, who, targets)
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 4 {
			t.Fatalf("full member=%t: nodes=%v, want four visible asks", open, nodes)
		}
		for index, editor := range []string{"latest-editor", "other-editor", "alice", ""} {
			node, found := nodes[targets[index]]
			if !found {
				t.Fatalf("full member=%t: ask %s is absent", open, fixture.ids[index])
			}
			var want []model.Actor
			if editor != "" {
				want = []model.Actor{{Kind: "user", ID: editor}}
			}
			if !slices.Equal(node.ChangedBy, want) {
				t.Errorf("full member=%t: ask %s changed by %+v, want %+v", open, node.ID, node.ChangedBy, want)
			}
			at := &fixture.editedAt
			if index == 2 {
				at = node.MadeAt
			}
			if node.ChangedAt == nil || at == nil || !node.ChangedAt.Equal(*at) {
				t.Errorf("ask %s changed at %v, want %v", node.ID, node.ChangedAt, at)
			}
			if node.Parent == nil || node.Parent.Kind != "issue" || node.Parent.ID != "AEDIT-1" {
				t.Errorf("ask %s parent = %+v, want AEDIT-1", node.ID, node.Parent)
			}
		}
		rows, err := request.Pool.Query(ctx, `select id from public.dispatch_ask_event_keys($1::text[])`, fixture.ids)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			count++
			if slices.Contains(fixture.hidden, id) {
				t.Errorf("full member=%t: key helper exposed hidden event %d", open, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if count != 5 {
			t.Errorf("full member=%t: helper returned %d events, want five readable keys", open, count)
		}
		if empty, err := Nodes(ctx, request.Pool, who, nil); err != nil || len(empty) != 0 {
			t.Errorf("empty ask batch = %v, %v", empty, err)
		}
	}
	ownerTx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer ownerTx.Rollback(t.Context())
	if err := store.SetViewer(t.Context(), ownerTx, store.Viewer{Person: "nobody"}); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []store.Queryer{fixture.database.Pool, ownerTx} {
		nodes, err := Nodes(t.Context(), owner, model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}, targets)
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 5 || !slices.Equal(nodes[targets[0]].ChangedBy, []model.Actor{{Kind: "user", ID: "hidden-editor"}}) {
			t.Errorf("owner ask batch = %+v, want all asks and the latest hidden event's editor", nodes)
		}
	}
}

const editsAskByAsk = `select k.id::text, edit.edited_by from asks k
	left join lateral (
		select e.payload->'edited_by' as edited_by
		from (select e.id, e.type, e.payload from events e
			where k.edited_at is not null
				and e.id = any(array(select found.id from public.dispatch_ask_event_keys(array[k.id::text]) found))
			offset 0) e
		where e.type = 'ask.edited'
		order by e.id desc limit 1
	) edit on true
	where k.id = any($1::uuid[])`

func TestAskNodeEditLookupReadsEventKeysOnceForTheBatch(t *testing.T) {
	t.Parallel()
	fixture := seedAskEdits(t)
	ctx := t.Context()
	tx, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'AEDIT-1', 1000 + n, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false
		from generate_series(1, 2000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `analyze events`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Person: "alice", Open: true, Sees: []string{"AEDIT"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	recorded := &explaintest.RecordedTx{Tx: tx}
	targets := make([]Target, len(fixture.ids))
	for index, id := range fixture.ids {
		targets[index] = Target{Kind: "ask", ID: id}
	}
	_, who := readingAs(ctx, store.Viewer{Person: "alice", Open: true, Sees: []string{"AEDIT"}})
	nodes, err := Nodes(ctx, recorded, who, targets)
	if err != nil || len(nodes) != 4 {
		t.Fatalf("the read answers %d asks and the error %v, want four asks", len(nodes), err)
	}
	read := recorded.Holding(t, "edits as materialized")
	check := func(tb testing.TB, plan json.RawMessage) {
		tb.Helper()
		nodes := explaintest.Nodes(tb, plan)
		keys := -1
		for index, node := range nodes {
			if node.FunctionName != "dispatch_ask_event_keys" {
				continue
			}
			if keys >= 0 || node.Loops != 1 {
				tb.Errorf("event-key helper ran %g times or in more than one scan, want one call", node.Loops)
			}
			keys = index
		}
		if keys < 0 {
			tb.Errorf("event-key helper did not run for %d asks", len(fixture.ids))
			return
		}
		init := keys
		for init >= 0 && !strings.HasPrefix(nodes[init].SubplanName, "InitPlan ") {
			init = nodes[init].Parent
		}
		if init < 0 {
			tb.Error("the event-key batch is not an uncorrelated initplan")
		}
		reads := 0
		for _, node := range nodes {
			if node.Relation != "events" || node.Loops == 0 {
				continue
			}
			reads++
			if node.Loops != 1 {
				tb.Errorf("event read %s ran %g times, want one batch read", node, node.Loops)
			}
			if node.Type == "Seq Scan" || !strings.Contains(node.IndexCond+" "+node.RecheckCond, "id = ANY") {
				tb.Errorf("event read %s has Index Cond %q, want the returned event id", node, node.IndexCond)
			}
		}
		if reads == 0 {
			tb.Error("the event-key batch drove no request-role event read")
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, ctx, tx, read, mode, "json")
		check(t, plan)
		t.Logf("ask loader request plan under %s: %s", mode, plan)
		control := explaintest.ExplainBuffered(t, ctx, tx, explaintest.Statement{
			SQL: editsAskByAsk, Args: []any{fixture.ids},
		}, mode, "json")
		explaintest.RequireControlFails(t, "the edits read ask by ask under "+mode, "the control",
			"a single event-key batch from a per-ask events read", control, func(tb testing.TB) { check(tb, control) })
	}
}
