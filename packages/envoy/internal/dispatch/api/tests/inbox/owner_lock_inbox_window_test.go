//go:build testhooks

package inbox_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type inboxWindow struct {
	handler              http.Handler
	database             *store.Store
	deps                 core.Deps
	left, right          string
	rightIssue, rightAsk string
	agent, reply         string
	through              string
	after                int64
}

func newInboxWindow(t *testing.T, away bool) inboxWindow {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: apitest.ItemRowSessionListener(t, "btw").URL, InboxStatementBound: apitest.PastTheRun,
	})
	window := inboxWindow{handler: handler, database: database, deps: deps}
	leftIssue := apitest.CreateInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	window.rightIssue = apitest.CreateInteractionIssue(t, handler, "RIGHT", "Marks on the right", "A spec").Key
	window.left = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+leftIssue+"/comments", "Ready on the left?")
	window.right = apitest.SeedUnreadThread(t, handler, "/api/v1/issues/"+window.rightIssue+"/comments", "Ready on the right?")
	window.rightAsk = apitest.CreateAnswerListAsk(t, handler, window.rightIssue, "Which way?").ID
	root, reply := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	window.agent, window.reply = root.ID, reply.ID
	if away {
		testserver.DismissRows(t, handler, database, "alice", window.rows()...)
	}
	testserver.AwaitSettledDocuments(t, database)
	window.through = testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	window.after = apitest.LastEventID(t, database)
	return window
}

func (w inboxWindow) rows() []string {
	return []string{
		inbox.InboxDismissReplyPrefixForTest + w.left, inbox.InboxDismissReplyPrefixForTest + w.right,
		inbox.InboxDismissAgentPrefixForTest + w.agent,
	}
}

func (w inboxWindow) read() map[string]any { return map[string]any{"read_through": w.through} }

func markItem(kind, id string, mark map[string]any) map[string]any {
	mark["kind"], mark["id"] = kind, id
	return mark
}

type inboxWrite struct {
	name      string
	away      bool
	dismisses bool
	leftOnly  bool
	agent     bool
	perThread bool
	beside    bool
	send      func(t *testing.T, w inboxWindow) (method, target string, body map[string]any)
}

func (w inboxWindow) dismiss(t *testing.T, thread string) map[string]any {
	t.Helper()
	return map[string]any{"dismissed": true, "version": apitest.ThreadRowWrites(t, w.database, "alice", thread).Version}
}

func patchItems(items ...map[string]any) (string, string, map[string]any) {
	return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}
}

var inboxWrites = []inboxWrite{
	{name: "mark all read", agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/read", w.read()
	}},
	{name: "a dismissal of named rows", dismisses: true, agent: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", testserver.DismissBody(t, w.database, "alice", w.rows())
	}},
	{name: "a restore of named rows", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": w.rows(), "restore": true}
	}},
	{name: "a dismissal through a time", dismisses: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": w.through}
	}},
	{name: "a restore through a time", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": w.through, "restore": true}
	}},
	{name: "one thread's read mark", leftOnly: true, perThread: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, w.read()
	}},
	{name: "one thread's dismissal", leftOnly: true, dismisses: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, w.dismiss(t, w.left)
	}},
	{name: "one thread's restore", away: true, leftOnly: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, map[string]any{"dismissed": false}
	}},
	{name: "items that read", perThread: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.read()), markItem("thread", w.right, w.read()))
	}},
	{name: "items that dismiss", dismisses: true, agent: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("thread", w.right, w.dismiss(t, w.right)),
			markItem("message", w.agent, map[string]any{"dismissed": true, "newest_reply": w.reply, "unread_replies": []string{w.reply}}))
	}},
	{name: "items that restore", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, map[string]any{"dismissed": false}), markItem("thread", w.right, map[string]any{"dismissed": false}),
			markItem("message", w.agent, map[string]any{"dismissed": false}))
	}},
	{name: "an item that dismisses beside an issue mark", dismisses: true, leftOnly: true, beside: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("issue", w.rightIssue, map[string]any{"pinned": true}))
	}},
	{name: "an item that dismisses beside an ask snooze", dismisses: true, leftOnly: true, beside: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("ask", w.rightAsk, map[string]any{
			"snoozed_until": testserver.DatabaseNow(t, w.database.Pool).Add(time.Hour).UTC().Format(time.RFC3339),
		}))
	}},
}

func markOverOneConnection(
	t *testing.T, deps core.Deps, method, target string, body map[string]any,
	wrote func(t *testing.T, answer *httptest.ResponseRecorder),
) apitest.LockedItemWrite {
	t.Helper()
	config, trace := deps.Store.Pool.Config(), &apitest.StatementTrace{}
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, trace)
	served, handler, pid := testserver.OneConnectionServerOn(t, deps, config)
	(*api.ServerInboxStatementBoundForTest(served)) = apitest.PastTheRun
	var answer *httptest.ResponseRecorder
	return apitest.LockedItemWrite{
		Database: deps.Store,
		Pid:      pid,
		Writes:   "the caller's marks",
		Call: func() string {
			answer = apitest.DispatchRequest(t, handler, method, target, body, "alice")
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		Wrote: func(t *testing.T) { wrote(t, answer) },
		Tried: func(t *testing.T) { apitest.AwaitInboxRowAttempt(t, trace, marks.LockThreadsForTest) },
	}
}

func (w inboxWindow) lockedWrite(t *testing.T, write inboxWrite, project string, moved ...string) apitest.LockedItemWrite {
	t.Helper()
	method, target, body := write.send(t, w)
	locked := markOverOneConnection(t, w.deps, method, target, body, func(t *testing.T, answer *httptest.ResponseRecorder) {
		w.requireMoved(t, write, answer, moved...)
	})
	locked.Owner = store.ProjectOwner(project)
	return locked
}

func (w inboxWindow) requireMoved(t *testing.T, write inboxWrite, answer *httptest.ResponseRecorder, moved ...string) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200", write.name, answer.Code, answer.Body.String())
	}
	want := []string{}
	for _, thread := range moved {
		state := threadStates(t, w.database, "alice", []string{thread})[thread]
		if (state.dismissedAt != nil) != write.dismisses || state.unread {
			t.Errorf("%s left thread %s in the state %+v", write.name, thread, state)
		}
		project, named := map[string]string{w.left: "LEFT", w.right: "RIGHT"}[thread], ""
		if write.perThread {
			named = thread
		}
		want = append(want, "user_thread_state.updated "+project+" "+named)
	}
	changed := len(moved)
	if write.agent {
		changed++
		want = append(want, "user_agent_state.updated s1 ")
		if at := apitest.AgentThreadDismissal(t, w.database, "alice", w.agent); (at != nil) != write.dismisses {
			t.Errorf("%s left the Agent thread dismissed at %v", write.name, at)
		}
		if read := apitest.CountRows(t, w.database, `select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1`, w.reply); read != 1 {
			t.Errorf("%s left the Agent reply with %d read marks, want 1", write.name, read)
		}
	}
	if write.beside {
		changed++
		want = append(want, "user_state.updated RIGHT ")
	}
	if single := write.leftOnly && !write.beside; !single {
		counts := apitest.DecodeBody[struct{ Marked, Dismissed, Updated int }](t, answer)
		if got := counts.Marked + counts.Dismissed + counts.Updated; got != changed {
			t.Errorf("%s answered that it changed %d marks, want %d", write.name, got, changed)
		}
	}
	rows, err := w.database.Pool.Query(context.Background(), `
		select type || ' ' || coalesce(project_key, payload->>'session_id') || ' ' || coalesce(payload->>'thread_id', '')
		from events where id > $1 and type like 'user\_%'
	`, w.after)
	if err != nil {
		t.Fatalf("read the marks' events: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks' events: %v", err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s appended the events %q, want %q", write.name, got, want)
	}
}

func (w inboxWindow) moves(write inboxWrite) []string {
	if write.leftOnly {
		return []string{w.left}
	}
	return []string{w.left, w.right}
}

func TestEveryInboxMarkWaitsForEachProjectOfItsEventsHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, write := range inboxWrites {
		projects := []string{"LEFT", "RIGHT"}
		if write.leftOnly && !write.beside {
			projects = projects[:1]
		}
		for _, project := range projects {
			t.Run(write.name+" held on "+project, func(t *testing.T) {
				t.Parallel()
				window := newInboxWindow(t, write.away)
				apitest.HoldWriterBehindOwnerLock(t, write.name, window.lockedWrite(t, write, project, window.moves(write)...))
			})
		}
	}
}

func TestAnInboxMarkLeavesARowThatReachesAnotherProjectWhileItWaits(t *testing.T) {
	t.Parallel()
	const show, hide = `update user_threads set login = 'alice' where login = 'away' and thread_id = $1`,
		`update user_threads set login = 'away' where login = 'alice' and thread_id = $1`
	for _, write := range inboxWrites {
		if write.beside {
			continue
		}
		for _, change := range []string{"inserted", "moved"} {
			if write.leftOnly && change == "inserted" {
				continue
			}
			t.Run(write.name+" beside a row "+change, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				window := newInboxWindow(t, write.away)
				late, moved := window.right, []string{window.left}
				if change == "moved" {
					late, moved = window.left, nil
				}
				marks := window.lockedWrite(t, write, "LEFT", moved...)
				apitest.SeedExec(t, window.database, "RIGHT's thread away from alice", hide, window.right)
				left := apitest.BeginGateHold(t, window.database, "LEFT's owner")
				if err := store.LockOwner(ctx, left.Tx, marks.Owner); err != nil {
					t.Fatalf("hold LEFT's owner lock: %v", err)
				}
				answered := make(chan string, 1)
				go func() { answered <- marks.Call() }()
				if answer, early := storetest.WaitForQueuedBehind(t, left.Tx, marks.Pid, answered); early {
					t.Fatalf("%s answered %s before it waited for LEFT", write.name, answer)
				}
				if apitest.HoldsTransactionID(t, left.Tx, marks.Pid()) {
					t.Fatalf("%s waits for LEFT with a transaction id already open", write.name)
				}
				if change == "moved" {
					apitest.SeedExec(t, window.database, "LEFT's thread in RIGHT",
						`update user_threads set project_key = 'RIGHT', issue_key = $2 where login = 'alice' and thread_id = $1`, late, window.rightIssue)
				} else {
					apitest.SeedExec(t, window.database, "RIGHT's thread back with alice", show, late)
				}
				before := threadStates(t, window.database, "alice", []string{late})
				right := apitest.HoldGateRow(t, window.database, "the row in RIGHT",
					`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, late)
				if err := store.LockOwner(ctx, right.Tx, store.ProjectOwner("RIGHT")); err != nil {
					t.Fatalf("hold RIGHT's owner lock: %v", err)
				}
				left.Release()
				if _, ended := storetest.WaitForQueuedBehind(t, right.Tx, marks.Pid, answered); !ended {
					t.Fatalf("%s waits for a row or a project that it did not find before it took its locks", write.name)
				}
				right.Release()
				if after := threadStates(t, window.database, "alice", []string{late}); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed the row that reached RIGHT: %+v, want %+v", write.name, after, before)
				}
				marks.Wrote(t)
			})
		}
	}
}

func TestAThreadsReadWaitsForItsIssueAndItsProjectHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"the issue", "the project"} {
		t.Run("held on "+held, func(t *testing.T) {
			t.Parallel()
			window := newInboxWindow(t, false)
			var issue string
			if err := window.database.Pool.QueryRow(t.Context(), `select issue_key from user_threads where login = 'alice' and thread_id = $1`,
				window.left).Scan(&issue); err != nil {
				t.Fatalf("read the thread's issue: %v", err)
			}
			read := markOverOneConnection(t, window.deps, http.MethodPut, "/api/v1/me/threads/"+window.left+"/read", window.read(),
				func(t *testing.T, answer *httptest.ResponseRecorder) {
					if answer.Code != http.StatusNoContent {
						t.Fatalf("the read answered %d %s, want 204", answer.Code, answer.Body.String())
					}
					if state := threadStates(t, window.database, "alice", []string{window.left})[window.left]; state.unread {
						t.Errorf("the thread is still unread: %+v", state)
					}
					apitest.RequireOnlyEvent(t, window.database, window.after, "user_thread_state.updated", store.ProjectOwner("LEFT"),
						map[string]any{"thread_id": window.left})
				})
			read.Owner = store.IssueOwner(issue)
			if held == "the project" {
				read.Owner = store.ProjectOwner("LEFT")
			}
			apitest.HoldWriterBehindOwnerLock(t, "the thread's read", read)
		})
	}
}

func TestAnInboxPressThatMeetsTheEarlierLockOrderIsStoredOnce(t *testing.T) {
	t.Parallel()
	for _, write := range inboxWrites[:3] {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			window := newInboxWindow(t, write.away)
			apitest.CrossEarlierLockOrder(t, window.lockedWrite(t, write, "LEFT", window.moves(write)...),
				`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, window.left)
		})
	}
}

func TestAnAskMarkWaitsForItsProjectAndWhatItStandsOnHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	onIssue := func(_ *testing.T, fixture testserver.ItemRowFixture) (string, store.Owner) {
		return "/api/v1/issues/" + fixture.IssueKey + "/asks", store.IssueOwner(fixture.IssueKey)
	}
	onDocument := func(t *testing.T, fixture testserver.ItemRowFixture) (string, store.Owner) {
		document := testserver.CreateProjectDocument(t, fixture.Handler, "LOCK", "Snooze notes", "# Snooze notes\n").ID
		return "/api/v1/artifacts/" + document + "/asks", store.ArtifactOwner(document)
	}
	for _, row := range []struct {
		name    string
		place   func(*testing.T, testserver.ItemRowFixture) (asks string, stands store.Owner)
		snoozed bool
	}{
		{"a snooze of an issue's ask", onIssue, false},
		{"a snooze of a project document's ask", onDocument, false},
		{"an end of the snooze of an issue's ask", onIssue, true},
		{"an end of the snooze of a project document's ask", onDocument, true},
	} {
		for _, held := range []string{"its project", "what it stands on"} {
			t.Run(row.name+" held on "+held, func(t *testing.T) {
				t.Parallel()
				fixture := testserver.NewItemRowFixture(t, testserver.TestServerOptions{}, "Ask snooze", "A spec.\n")
				asks, stands := row.place(t, fixture)
				askID := apitest.CreateSnoozeAsk(t, fixture.Handler, asks, "When should this be considered?")
				target := "/api/v2/me/marks/ask/" + askID
				body, rows := map[string]any{
					"snoozed_until": testserver.DatabaseNow(t, fixture.Database.Pool).Add(3 * time.Hour).UTC().Format(time.RFC3339),
				}, int64(1)
				if row.snoozed {
					if seeded := apitest.DispatchRequest(t, fixture.Handler, http.MethodPatch, target, body, "alice"); seeded.Code != http.StatusOK {
						t.Fatalf("snooze the ask: status=%d body=%s", seeded.Code, seeded.Body.String())
					}
					body, rows = map[string]any{"snoozed_until": nil}, 0
				}
				testserver.AwaitSettledDocuments(t, fixture.Database)
				after := apitest.LastEventID(t, fixture.Database)
				write := markOverOneConnection(t, fixture.Deps, http.MethodPatch, target, body, func(t *testing.T, answer *httptest.ResponseRecorder) {
					if answer.Code != http.StatusOK {
						t.Fatalf("%s answered %d %s once the lock was released, want 200", row.name, answer.Code, answer.Body.String())
					}
					if left := apitest.CountRows(t, fixture.Database, `select count(*) from user_threads where login = 'alice' and thread_id = $1 and snoozed_until is not null`, askID); left != rows {
						t.Fatalf("alice holds %d snoozes of the ask, want %d", left, rows)
					}
					apitest.RequireOnlyEvent(t, fixture.Database, after, "user_state.updated", store.ProjectOwner("LOCK"),
						map[string]any{"login": "alice", "changed": []string{"snoozed"}})
				})
				write.Owner = store.ProjectOwner("LOCK")
				if held == "what it stands on" {
					write.Owner = stands
					write.Meanwhile = func(t *testing.T, holder pgx.Tx) {
						if taken, err := store.TryLockOwners(t.Context(), holder, store.ProjectOwner("LOCK")); err != nil || len(taken) != 1 {
							t.Fatalf("%s waits for %s and holds the lock of its project: took %v, %v", row.name, stands.LockKey(), taken, err)
						}
					}
				}
				apitest.HoldWriterBehindOwnerLock(t, row.name, write)
			})
		}
	}
}
