//go:build testhooks

package issuestate_test

import (
	_ "embed"
	"maps"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//go:embed testdata/broker-append-main-20f7ea15.sql
var baseBrokerAppendSQL string

// TestTheIssuesLastEventIDIsTheNewestEventOfEachWriter holds issue_last_event to its contract
// after every writer of events: for every issue, its row's last_event_id equals max(id) of its
// events and its row's project_key is the issue's, or the issue has no row when it has no event.
func TestTheIssuesLastEventIDIsTheNewestEventOfEachWriter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})

	if resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "PA", "name": "Project A",
	}, "alice"); resp.Code != http.StatusCreated {
		t.Fatalf("create project PA: status=%d body=%s", resp.Code, resp.Body.String())
	}

	createIssue := func(title string, extra map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": "PA", "title": title, "force": true}
		maps.Copy(body, extra)
		resp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, resp.Code, resp.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, resp)
	}

	issueA := createIssue("Issue A", nil)
	issueB := createIssue("Issue B", nil)
	parent1 := createIssue("Parent 1", nil)
	parent2 := createIssue("Parent 2", nil)
	onlyOneEvent := createIssue("Single event issue", nil)

	const noEventKey = "PA-999"
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'PA', 999, 'Issue with no events', '{"kind":"user","id":"alice"}', 'z')
	`, noEventKey); err != nil {
		t.Fatalf("insert eventless issue: %v", err)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}

	appendViaBroker := func(t *testing.T, tx pgx.Tx, e model.Event) model.Event {
		t.Helper()
		if err := deps.Events.LockOwners(ctx, tx, e); err != nil {
			t.Fatalf("lock owners: %v", err)
		}
		appended, err := deps.Events.Append(ctx, tx, e)
		if err != nil {
			t.Fatalf("broker append: %v", err)
		}
		return appended
	}

	readLastEventIDs := func(t *testing.T) map[string]*int64 {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select i.key, l.last_event_id
			from issues i
			left join issue_last_event l on l.key = i.key
			order by i.key
		`)
		if err != nil {
			t.Fatalf("read issue_last_event: %v", err)
		}
		defer rows.Close()
		got := map[string]*int64{}
		for rows.Next() {
			var key string
			var id *int64
			if err := rows.Scan(&key, &id); err != nil {
				t.Fatalf("scan issue_last_event: %v", err)
			}
			got[key] = id
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate issue_last_event: %v", err)
		}
		return got
	}

	assertAllIssuesMatchEvents := func(t *testing.T) {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select i.key, l.last_event_id,
			       (select max(e.id) from events e where e.issue_key = i.key) as want_id,
			       l.key is null or l.project_key = i.project_key as project_holds
			from issues i
			left join issue_last_event l on l.key = i.key
			order by i.key
		`)
		if err != nil {
			t.Fatalf("compare issue_last_event with events: %v", err)
		}
		defer rows.Close()
		var checked int
		for rows.Next() {
			var key string
			var got, want *int64
			var projectHolds bool
			if err := rows.Scan(&key, &got, &want, &projectHolds); err != nil {
				t.Fatalf("scan comparison row: %v", err)
			}
			checked++
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("issue %s: last_event_id = %s, want %s", key, formatNullableInt64(got), formatNullableInt64(want))
			}
			if !projectHolds {
				t.Fatalf("issue %s: its row of issue_last_event names another project than the issue's", key)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate comparison rows: %v", err)
		}
		if checked == 0 {
			t.Fatal("checked 0 issues")
		}
	}

	assertEqualSnapshots := func(t *testing.T, what string, before, after map[string]*int64) {
		t.Helper()
		if len(before) != len(after) {
			t.Fatalf("%s: issue count changed from %d to %d", what, len(before), len(after))
		}
		for key, want := range before {
			got := after[key]
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("%s: issue %s moved from %s to %s", what, key, formatNullableInt64(want), formatNullableInt64(got))
			}
		}
	}

	rows := []struct {
		name string
		act  func(t *testing.T)
	}{
		{
			name: "broker append",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				key := issueA.Key
				appended := appendViaBroker(t, tx, model.Event{
					IssueKey: &key,
					Type:     "issue.updated",
					Actor:    alice,
					Payload:  model.IssueEventPayload{Issue: model.Issue{Title: "Broker append"}},
				})
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				got := readLastEventIDs(t)[issueA.Key]
				if got == nil || *got != appended.ID {
					t.Fatalf("after broker append, %s last_event_id = %s, want %d", issueA.Key, formatNullableInt64(got), appended.ID)
				}
			},
		},
		{
			name: "base build append statement",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				var id int64
				var seq int
				var createdAt time.Time
				var threadLogins []byte
				var closedAt *time.Time
				if err := tx.QueryRow(ctx, baseBrokerAppendSQL,
					issueA.Key, nil, nil,
					"issue.updated", `{"kind":"user","id":"alice"}`, `{"title":"Older pod"}`, false,
				).Scan(&id, &seq, &createdAt, &threadLogins, &closedAt); err != nil {
					t.Fatalf("run frozen base append: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				got := readLastEventIDs(t)[issueA.Key]
				if got == nil || *got != id {
					t.Fatalf("after base build append, %s last_event_id = %s, want %d", issueA.Key, formatNullableInt64(got), id)
				}
			},
		},
		{
			name: "bare insert",
			act: func(t *testing.T) {
				var id int64
				if err := database.Pool.QueryRow(ctx, `
					insert into events (issue_key, seq, type, actor, payload, notify)
					values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
					        'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
					returning id
				`, issueB.Key).Scan(&id); err != nil {
					t.Fatalf("bare insert: %v", err)
				}
				if _, err := database.Pool.Exec(ctx, `
					update issues set last_seq = (select max(seq) from events where issue_key = $1)
					where key = $1
				`, issueB.Key); err != nil {
					t.Fatalf("sync last_seq: %v", err)
				}
				got := readLastEventIDs(t)[issueB.Key]
				if got == nil || *got != id {
					t.Fatalf("after bare insert, %s last_event_id = %s, want %d", issueB.Key, formatNullableInt64(got), id)
				}
			},
		},
		{
			name: "COPY with explicit ids out of order",
			act: func(t *testing.T) {
				var headID int64
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&headID); err != nil {
					t.Fatalf("read max event id: %v", err)
				}
				var seqA, seqB int
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from events where issue_key = $1`, issueA.Key).Scan(&seqA); err != nil {
					t.Fatalf("read max seq A: %v", err)
				}
				if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from events where issue_key = $1`, issueB.Key).Scan(&seqB); err != nil {
					t.Fatalf("read max seq B: %v", err)
				}
				highA := headID + 200
				lowA := headID + 150
				lowB := headID + 110
				highB := headID + 250
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin copy tx: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				copyRows := [][]any{
					{highA, issueA.Key, seqA + 1, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
					{lowA, issueA.Key, seqA + 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
					{lowB, issueB.Key, seqB + 1, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
					{highB, issueB.Key, seqB + 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
				}
				if _, err := tx.CopyFrom(
					ctx,
					pgx.Identifier{"events"},
					[]string{"id", "issue_key", "seq", "type", "actor", "payload", "notify"},
					pgx.CopyFromRows(copyRows),
				); err != nil {
					t.Fatalf("copy events: %v", err)
				}
				if _, err := tx.Exec(ctx, `
					update issues set last_seq = greatest(last_seq, (select max(seq) from events where issue_key = issues.key))
					where key = any($1::text[])
				`, []string{issueA.Key, issueB.Key}); err != nil {
					t.Fatalf("sync last_seq after copy: %v", err)
				}
				if _, err := tx.Exec(ctx, `select setval('events_id_seq', (select max(id) from events))`); err != nil {
					t.Fatalf("advance events_id_seq: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit copy tx: %v", err)
				}
				ids := readLastEventIDs(t)
				if ids[issueA.Key] == nil || *ids[issueA.Key] != highA {
					t.Fatalf("after out-of-order COPY, %s last_event_id = %s, want %d", issueA.Key, formatNullableInt64(ids[issueA.Key]), highA)
				}
				if ids[issueB.Key] == nil || *ids[issueB.Key] != highB {
					t.Fatalf("after out-of-order COPY, %s last_event_id = %s, want %d", issueB.Key, formatNullableInt64(ids[issueB.Key]), highB)
				}
			},
		},
		{
			name: "several events of one issue in one transaction",
			act: func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				key := issueA.Key
				var last model.Event
				for i := range 3 {
					last = appendViaBroker(t, tx, model.Event{
						IssueKey: &key,
						Type:     "issue.updated",
						Actor:    alice,
						Payload:  model.IssueEventPayload{Issue: model.Issue{Number: i}},
					})
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				got := readLastEventIDs(t)[issueA.Key]
				if got == nil || *got != last.ID {
					t.Fatalf("after 3 events in one tx, %s last_event_id = %s, want %d", issueA.Key, formatNullableInt64(got), last.ID)
				}
			},
		},
		{
			name: "rolled-back append",
			act: func(t *testing.T) {
				before := readLastEventIDs(t)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				key := issueA.Key
				_ = appendViaBroker(t, tx, model.Event{
					IssueKey: &key,
					Type:     "issue.updated",
					Actor:    alice,
					Payload:  model.IssueEventPayload{Issue: model.Issue{Title: "Rolled back"}},
				})
				if err := tx.Rollback(ctx); err != nil {
					t.Fatalf("rollback: %v", err)
				}
				after := readLastEventIDs(t)
				assertEqualSnapshots(t, "rolled-back append", before, after)
			},
		},
		{
			name: "two owners appending at once",
			act: func(t *testing.T) {
				txA, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin txA: %v", err)
				}
				defer func() { _ = txA.Rollback(ctx) }()
				keyA := issueA.Key
				eventA := appendViaBroker(t, txA, model.Event{
					IssueKey: &keyA,
					Type:     "issue.updated",
					Actor:    alice,
					Payload:  model.IssueEventPayload{Issue: model.Issue{Title: "Owner A"}},
				})

				bDone := make(chan model.Event, 1)
				bErr := make(chan error, 1)
				go func() {
					txB, err := database.Pool.Begin(ctx)
					if err != nil {
						bErr <- err
						return
					}
					defer func() { _ = txB.Rollback(ctx) }()
					keyB := issueB.Key
					ev := model.Event{
						IssueKey: &keyB,
						Type:     "issue.updated",
						Actor:    alice,
						Payload:  model.IssueEventPayload{Issue: model.Issue{Title: "Owner B"}},
					}
					if err := deps.Events.LockOwners(ctx, txB, ev); err != nil {
						bErr <- err
						return
					}
					appended, err := deps.Events.Append(ctx, txB, ev)
					if err != nil {
						bErr <- err
						return
					}
					if err := txB.Commit(ctx); err != nil {
						bErr <- err
						return
					}
					bDone <- appended
				}()

				select {
				case err := <-bErr:
					t.Fatalf("concurrent owner B append: %v", err)
				case eventB := <-bDone:
					if eventB.ID <= eventA.ID {
						t.Fatalf("expected owner B event id (%d) > owner A event id (%d)", eventB.ID, eventA.ID)
					}
					if err := txA.Commit(ctx); err != nil {
						t.Fatalf("commit txA: %v", err)
					}
					ids := readLastEventIDs(t)
					if ids[issueA.Key] == nil || *ids[issueA.Key] != eventA.ID {
						t.Fatalf("owner A last_event_id = %s, want %d", formatNullableInt64(ids[issueA.Key]), eventA.ID)
					}
					if ids[issueB.Key] == nil || *ids[issueB.Key] != eventB.ID {
						t.Fatalf("owner B last_event_id = %s, want %d", formatNullableInt64(ids[issueB.Key]), eventB.ID)
					}
				case <-testwait.Context(t).Done():
					t.Fatal("timed out waiting for concurrent owner B append")
				}
			},
		},
		{
			name: "issue-owned document, comment, ask and message",
			act: func(t *testing.T) {
				prev := *readLastEventIDs(t)[issueA.Key]

				docResp := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issueA.Key+"/artifacts",
					map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("# Notes"), "alice")
				if docResp.Code != http.StatusCreated {
					t.Fatalf("upload document: status=%d body=%s", docResp.Code, docResp.Body.String())
				}
				afterDoc := readLastEventIDs(t)[issueA.Key]
				if afterDoc == nil || *afterDoc <= prev {
					t.Fatalf("after document upload, %s last_event_id = %s, want > %d", issueA.Key, formatNullableInt64(afterDoc), prev)
				}
				prev = *afterDoc

				commentResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/comments",
					map[string]string{"body": "A comment"}, "alice")
				if commentResp.Code != http.StatusCreated {
					t.Fatalf("create comment: status=%d body=%s", commentResp.Code, commentResp.Body.String())
				}
				afterComment := readLastEventIDs(t)[issueA.Key]
				if afterComment == nil || *afterComment <= prev {
					t.Fatalf("after comment, %s last_event_id = %s, want > %d", issueA.Key, formatNullableInt64(afterComment), prev)
				}
				prev = *afterComment

				askResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/asks",
					map[string]string{"question": "Proceed?"}, "alice")
				if askResp.Code != http.StatusCreated {
					t.Fatalf("open ask: status=%d body=%s", askResp.Code, askResp.Body.String())
				}
				afterAsk := readLastEventIDs(t)[issueA.Key]
				if afterAsk == nil || *afterAsk <= prev {
					t.Fatalf("after ask, %s last_event_id = %s, want > %d", issueA.Key, formatNullableInt64(afterAsk), prev)
				}
				prev = *afterAsk

				msgResp := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueA.Key+"/messages",
					map[string]string{"body": "A message"}, "alice")
				if msgResp.Code != http.StatusCreated {
					t.Fatalf("create message: status=%d body=%s", msgResp.Code, msgResp.Body.String())
				}
				afterMsg := readLastEventIDs(t)[issueA.Key]
				if afterMsg == nil || *afterMsg <= prev {
					t.Fatalf("after message, %s last_event_id = %s, want > %d", issueA.Key, formatNullableInt64(afterMsg), prev)
				}
			},
		},
		{
			name: "issue state put with its reason",
			act: func(t *testing.T) {
				issue := createIssue("State and reason", nil)
				created := readLastEventIDs(t)[issue.Key]
				if created == nil {
					t.Fatalf("%s has no last event after its creation", issue.Key)
				}
				stated := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
					map[string]any{"state": "done", "reason": "The work is complete."}, "alice")
				requireIssueStateAnswer(t, stated, issue.Key, "done")
				testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "PUT /api/v2/issues/{key}/state"), stated)
				var types []string
				var newest int64
				if err := database.Pool.QueryRow(ctx, `
					select array_agg(type order by id), max(id) from events where issue_key = $1 and id > $2
				`, issue.Key, *created).Scan(&types, &newest); err != nil {
					t.Fatalf("read the events of the state put: %v", err)
				}
				if len(types) < 2 {
					t.Fatalf("the state put with a reason appended %v, want an event of its reason and one of its close", types)
				}
				if got := readLastEventIDs(t)[issue.Key]; got == nil || *got != newest {
					t.Fatalf("after the state put appended %v, %s last_event_id = %s, want %d", types, issue.Key, formatNullableInt64(got), newest)
				}
			},
		},
		{
			name: "child.added and child.removed on parent",
			act: func(t *testing.T) {
				beforeP1 := *readLastEventIDs(t)[parent1.Key]
				beforeP2 := *readLastEventIDs(t)[parent2.Key]

				child := createIssue("Child", nil)
				attach := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
					map[string]any{"parent": parent1.Key}, "alice")
				if attach.Code != http.StatusOK {
					t.Fatalf("attach parent: status=%d body=%s", attach.Code, attach.Body.String())
				}
				afterAddP1 := readLastEventIDs(t)[parent1.Key]
				if afterAddP1 == nil || *afterAddP1 <= beforeP1 {
					t.Fatalf("after child.added, %s last_event_id = %s, want > %d", parent1.Key, formatNullableInt64(afterAddP1), beforeP1)
				}

				reparent := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
					map[string]any{"parent": parent2.Key}, "alice")
				if reparent.Code != http.StatusOK {
					t.Fatalf("reparent child: status=%d body=%s", reparent.Code, reparent.Body.String())
				}
				afterReparent := readLastEventIDs(t)
				if afterReparent[parent1.Key] == nil || *afterReparent[parent1.Key] <= *afterAddP1 {
					t.Fatalf("after child.removed on reparent, %s last_event_id = %s, want > %d", parent1.Key, formatNullableInt64(afterReparent[parent1.Key]), *afterAddP1)
				}
				if afterReparent[parent2.Key] == nil || *afterReparent[parent2.Key] <= beforeP2 {
					t.Fatalf("after child.added on reparent, %s last_event_id = %s, want > %d", parent2.Key, formatNullableInt64(afterReparent[parent2.Key]), beforeP2)
				}

				clearParent := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
					map[string]any{"parent": nil}, "alice")
				if clearParent.Code != http.StatusOK {
					t.Fatalf("clear parent: status=%d body=%s", clearParent.Code, clearParent.Body.String())
				}
				afterClearP2 := readLastEventIDs(t)[parent2.Key]
				if afterClearP2 == nil || *afterClearP2 <= *afterReparent[parent2.Key] {
					t.Fatalf("after child.removed on clear, %s last_event_id = %s, want > %d", parent2.Key, formatNullableInt64(afterClearP2), *afterReparent[parent2.Key])
				}
			},
		},
		{
			name: "ownerless and project-owned events move no issue",
			act: func(t *testing.T) {
				before := readLastEventIDs(t)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				projectKey := "PA"
				_ = appendViaBroker(t, tx, model.Event{
					ProjectKey: &projectKey,
					Type:       "project.updated",
					Actor:      alice,
					Payload:    model.ProjectUpdatedEventPayload{Project: model.Project{Key: projectKey, Name: "Project A"}},
				})
				_ = appendViaBroker(t, tx, model.Event{
					Type:    "priority.updated",
					Actor:   alice,
					Payload: model.PriorityEventPayload{ID: "p-ownerless", Change: model.PriorityChanged},
				})
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit: %v", err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into events (project_key, seq, type, actor, payload, notify)
					values ('PA', (select coalesce(max(seq), 0) + 1 from events where project_key = 'PA'),
					        'project.updated', '{"kind":"user","id":"alice"}', '{}', false),
					       (null, 0, 'priority.updated', '{"kind":"user","id":"alice"}', '{"id":"p-bare","change":"changed"}', false)
				`); err != nil {
					t.Fatalf("bare insert ownerless/project events: %v", err)
				}
				after := readLastEventIDs(t)
				assertEqualSnapshots(t, "ownerless and project-owned events", before, after)
			},
		},
		{
			name: "delete of newest event moves value to prior event or null",
			act: func(t *testing.T) {
				var priorID int64
				if err := database.Pool.QueryRow(ctx, `
					select id from events where issue_key = $1 order by id desc offset 1 limit 1
				`, issueA.Key).Scan(&priorID); err != nil {
					t.Fatalf("find prior event of %s: %v", issueA.Key, err)
				}
				if _, err := database.Pool.Exec(ctx, `
					delete from events where id = (select max(id) from events where issue_key = $1)
				`, issueA.Key); err != nil {
					t.Fatalf("delete newest event of %s: %v", issueA.Key, err)
				}
				gotA := readLastEventIDs(t)[issueA.Key]
				if gotA == nil || *gotA != priorID {
					t.Fatalf("after deleting newest event of %s, last_event_id = %s, want %d", issueA.Key, formatNullableInt64(gotA), priorID)
				}

				if _, err := database.Pool.Exec(ctx, `
					delete from events where issue_key = $1
				`, onlyOneEvent.Key); err != nil {
					t.Fatalf("delete only event of %s: %v", onlyOneEvent.Key, err)
				}
				gotOnly := readLastEventIDs(t)[onlyOneEvent.Key]
				if gotOnly != nil {
					t.Fatalf("after deleting only event of %s, last_event_id = %s, want null", onlyOneEvent.Key, formatNullableInt64(gotOnly))
				}
			},
		},
		{
			name: "truncate events restart identity cascade",
			act: func(t *testing.T) {
				if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
					t.Fatalf("truncate events: %v", err)
				}
				for key, id := range readLastEventIDs(t) {
					if id != nil {
						t.Fatalf("after truncate, issue %s last_event_id = %d, want null", key, *id)
					}
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			row.act(t)
			assertAllIssuesMatchEvents(t)
		})
	}
}

func formatNullableInt64(v *int64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatInt(*v, 10)
}
