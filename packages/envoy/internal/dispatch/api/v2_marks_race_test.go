package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestV2BulkMarksOfTwoPeopleAtOnceBothLand(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, inboxStatementBound: pastTheRun})
	left := createInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	right := createInteractionIssue(t, handler, "RIGHT", "Marks on the right", "A spec").Key
	leftAsk := createAnswerListAsk(t, handler, left, "Which way, on the left?").ID
	rightAsk := createAnswerListAsk(t, handler, right, "Which way, on the right?").ID
	shared := createThreadComment(t, handler, left, map[string]any{"body": "Ready to ship?"}, "alice").ID
	createThreadComment(t, handler, left, map[string]any{"body": "Nearly.", "reply_to": shared}, "bob")
	aliceOnTheRight := createThreadComment(t, handler, right, map[string]any{"body": "Is the runbook current?"}, "alice").ID
	bobOnTheLeft := createThreadComment(t, handler, left, map[string]any{"body": "Who reviews this?"}, "bob").ID

	issue := func(key string) map[string]any { return map[string]any{"kind": "issue", "id": key, "pinned": true} }
	snooze := func(ask string) map[string]any {
		return map[string]any{"kind": "ask", "id": ask, "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	}
	read := func(thread string) map[string]any {
		return map[string]any{"kind": "thread", "id": thread, "read_through": time.Now().UTC().Format(time.RFC3339Nano)}
	}
	dismiss := func(t *testing.T, login, thread string) map[string]any {
		t.Helper()
		var version int64
		if err := database.Pool.QueryRow(context.Background(), `
			select version from user_threads where login = $1 and thread_id = $2
		`, login, thread).Scan(&version); err != nil {
			t.Fatalf("read %s's version of thread %s: %v", login, thread, err)
		}
		return map[string]any{"kind": "thread", "id": thread, "dismissed": true, "version": version}
	}
	projects := []store.Owner{store.ProjectOwner("LEFT"), store.ProjectOwner("RIGHT")}
	for _, row := range []struct {
		name       string
		held       []store.Owner
		alice, bob func(t *testing.T) []map[string]any
		updated    int
	}{
		{
			name: "issue marks in two projects in opposite orders",
			held: projects,
			alice: func(*testing.T) []map[string]any {
				return []map[string]any{issue(left), issue(right)}
			},
			bob: func(*testing.T) []map[string]any {
				return []map[string]any{issue(right), issue(left)}
			},
			updated: 2,
		},
		{
			name: "read marks of one thread both people are in",
			held: []store.Owner{store.IssueOwner(left)},
			alice: func(*testing.T) []map[string]any {
				return []map[string]any{read(shared)}
			},
			bob: func(*testing.T) []map[string]any {
				return []map[string]any{read(shared)}
			},
			updated: 1,
		},
		{
			name: "an issue mark and an ask snooze in the other's project",
			held: projects,
			alice: func(*testing.T) []map[string]any {
				return []map[string]any{issue(left), snooze(rightAsk)}
			},
			bob: func(*testing.T) []map[string]any {
				return []map[string]any{issue(right), snooze(leftAsk)}
			},
			updated: 2,
		},
		{
			name: "an issue mark and a thread dismissal in the other's project",
			held: projects,
			alice: func(t *testing.T) []map[string]any {
				return []map[string]any{issue(left), dismiss(t, "alice", aliceOnTheRight)}
			},
			bob: func(t *testing.T) []map[string]any {
				return []map[string]any{issue(right), dismiss(t, "bob", bobOnTheLeft)}
			},
			updated: 2,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := beginGateHold(t, database, "the owners both writes take")
			if err := store.LockOwners(context.Background(), hold.tx, row.held...); err != nil {
				t.Fatalf("hold %v: %v", row.held, err)
			}
			logins := []string{"alice", "bob"}
			answers := make([]<-chan *httptest.ResponseRecorder, 0, len(logins))
			for index, items := range []func(t *testing.T) []map[string]any{row.alice, row.bob} {
				answered := serveMarksWrite(t, handler, logins[index], items(t))
				if early := awaitMarksWrite(t, hold.tx, logins[index], answered); early != nil {
					t.Fatalf("%s's write answered %d %s before it queued behind the held owners", logins[index], early.Code, early.Body.String())
				}
				answers = append(answers, answered)
			}
			hold.release()
			for index, answered := range answers {
				response := awaitResponse(t, answered)
				if response.Code != http.StatusOK {
					t.Errorf("%s's write, sent beside the other's, answered %d %s, want 200", logins[index], response.Code, response.Body.String())
					continue
				}
				if updated := decodeBody[markUpdatesV2](t, response).Updated; updated != row.updated {
					t.Errorf("%s's write changed %d marks, want %d", logins[index], updated, row.updated)
				}
			}
		})
	}
}

func TestAV2ReadMarkOfAThreadWhoseRowLandsAfterItsWriteTookItsThreadsWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, inboxStatementBound: pastTheRun})
	left := createInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	right := createInteractionIssue(t, handler, "RIGHT", "A thread on the right", "A spec").Key
	thread := createThreadComment(t, handler, right, map[string]any{"body": "Who reviews this?"}, "bob").ID
	ctx := context.Background()

	project := beginGateHold(t, database, "the issue mark's project")
	if err := store.LockOwner(ctx, project.tx, store.ProjectOwner("LEFT")); err != nil {
		t.Fatalf("hold LEFT's owner lock: %v", err)
	}
	answered := serveMarksWrite(t, handler, "alice", []map[string]any{
		{"kind": "issue", "id": left, "pinned": true},
		{"kind": "thread", "id": thread, "read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	if early := awaitMarksWrite(t, project.tx, "alice", answered); early != nil {
		t.Fatalf("alice's write answered %d %s before it queued behind LEFT's owner lock", early.Code, early.Body.String())
	}
	createThreadComment(t, handler, right, map[string]any{"body": "I will.", "reply_to": thread}, "alice")
	owner := beginGateHold(t, database, "the thread's owner")
	if err := store.LockOwner(ctx, owner.tx, store.IssueOwner(right)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", right, err)
	}
	project.release()
	response := awaitMarksWrite(t, owner.tx, "alice", answered)
	if response == nil {
		err := store.LockOwner(ctx, owner.tx, store.ProjectOwner("LEFT"))
		owner.release()
		response = awaitResponse(t, answered)
		t.Fatalf("alice's write waited for the owner of a thread it never took, holding LEFT: the owner's writer then "+
			"asking for LEFT answered %v, and the write %d %s", err, response.Code, response.Body.String())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("alice's write answered %d %s, want 200", response.Code, response.Body.String())
	}
	if updated := decodeBody[markUpdatesV2](t, response).Updated; updated != 1 {
		t.Fatalf("alice's write changed %d marks, want 1: the issue mark, and no read mark on a thread it never took", updated)
	}
}

func TestAV2MessageDismissalOfAThreadBackInTheInboxAfterItsWriteTookItsRootsWritesNothing(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, inboxStatementBound: pastTheRun, envoyURL: listener.URL})
	left := createInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	thread := createThreadComment(t, handler, left, map[string]any{"body": "Ready to ship?"}, "alice").ID
	root, reply := agentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	if dismissed := dismissRows(t, handler, database, "alice", inboxDismissAgentPrefix+root.ID); dismissed != 1 {
		t.Fatalf("alice's dismissal of her Agent thread changed %d threads, want 1", dismissed)
	}
	ctx := context.Background()
	var version int64
	if err := database.Pool.QueryRow(ctx, `
		select version from user_threads where login = 'alice' and thread_id = $1
	`, thread).Scan(&version); err != nil {
		t.Fatalf("read alice's version of thread %s: %v", thread, err)
	}

	owner := beginGateHold(t, database, "the thread's owner")
	if err := store.LockOwner(ctx, owner.tx, store.IssueOwner(left)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", left, err)
	}
	answered := serveMarksWrite(t, handler, "alice", []map[string]any{
		{"kind": "thread", "id": thread, "dismissed": true, "version": version},
		{"kind": "message", "id": root.ID, "dismissed": true, "newest_reply": reply.ID, "unread_replies": []string{}},
	})
	if early := awaitMarksWrite(t, owner.tx, "alice", answered); early != nil {
		t.Fatalf("alice's write answered %d %s before it queued behind %s's owner lock", early.Code, early.Body.String(), left)
	}
	if replied := replyTo(t, handler, root.ID, "One more thing."); replied.Code != http.StatusCreated {
		t.Fatalf("s1's reply under %s answered %d %s, want 201", root.ID, replied.Code, replied.Body.String())
	}
	held := beginGateHold(t, database, "the Agent thread's root")
	if _, err := held.tx.Exec(ctx, `select 1 from messages where id = $1 for key share`, root.ID); err != nil {
		t.Fatalf("hold the root %s: %v", root.ID, err)
	}
	owner.release()
	response := awaitMarksWrite(t, held.tx, "alice", answered)
	if response == nil {
		_, err := held.tx.Exec(ctx, `
			select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update
		`, thread)
		held.release()
		response = awaitResponse(t, answered)
		t.Fatalf("alice's write waited for the root of an Agent thread it never took, holding her row of %s: the root's holder "+
			"then asking for that row answered %v, and the write %d %s", thread, err, response.Code, response.Body.String())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("alice's write answered %d %s, want 200", response.Code, response.Body.String())
	}
	if updated := decodeBody[markUpdatesV2](t, response).Updated; updated != 1 {
		t.Fatalf("alice's write changed %d marks, want 1: the thread's dismissal, and no dismissal of an Agent thread it never took", updated)
	}
}

func TestAV1SnoozeAndAV2AskMarkOfOnePersonAtOnceBothLand(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, inboxStatementBound: pastTheRun})
	issue := createInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	ask := createAnswerListAsk(t, handler, issue, "Which way?").ID
	until := func() string { return time.Now().Add(time.Hour).UTC().Format(time.RFC3339) }
	ctx := context.Background()

	hold := beginGateHold(t, database, "the ask's project")
	if err := store.LockOwner(ctx, hold.tx, store.ProjectOwner("LEFT")); err != nil {
		t.Fatalf("hold LEFT's owner lock: %v", err)
	}
	marked := serveMarksWrite(t, handler, "alice", []map[string]any{{"kind": "ask", "id": ask, "snoozed_until": until()}})
	if early := awaitMarksWrite(t, hold.tx, "alice", marked); early != nil {
		t.Fatalf("alice's mark answered %d %s before it queued behind LEFT's owner lock", early.Code, early.Body.String())
	}
	snoozed := serveRequest(t, handler, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze", map[string]any{"snoozed_until": until()}, "alice")
	type seen struct {
		early   *httptest.ResponseRecorder
		waiting int
	}
	queued := testwait.Until(t, "alice's snooze to queue behind LEFT's owner lock after her mark, or to answer (the backends queued there last read)", func() (seen, bool) {
		select {
		case early := <-snoozed:
			return seen{early: early}, true
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, hold.tx)
		if err != nil {
			t.Fatal(err)
		}
		return seen{waiting: waiting}, waiting >= 2
	})
	if queued.early != nil {
		t.Fatalf("alice's snooze answered %d %s before it queued behind LEFT's owner lock", queued.early.Code, queued.early.Body.String())
	}
	hold.release()
	for _, write := range []struct {
		name     string
		answered <-chan *httptest.ResponseRecorder
	}{{"mark under /api/v2", marked}, {"snooze under /api/v1", snoozed}} {
		if response := awaitResponse(t, write.answered); response.Code != http.StatusOK {
			t.Errorf("alice's %s, sent beside the other, answered %d %s, want 200", write.name, response.Code, response.Body.String())
		}
	}
}

func serveMarksWrite(t *testing.T, handler http.Handler, login string, items []map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return serveRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}, login)
}

func serveRequest(t *testing.T, handler http.Handler, method, target string, body any, login string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, login)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func awaitMarksWrite(t *testing.T, holder pgx.Tx, login string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	return testwait.UntilPolling(t, 5*time.Millisecond, login+"'s write of marks to queue behind the held lock, or to answer", func() (*httptest.ResponseRecorder, bool) {
		select {
		case early := <-answered:
			return early, true
		default:
		}
		var pid uint32
		err := holder.QueryRow(ctx, `
			select pid from pg_locks
			where granted and locktype = 'advisory' and objsubid = 2
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = ($1::bigint & 4294967295)::oid
			  and objid = (hashtext($2)::bigint & 4294967295)::oid
		`, int64(personMarksLockNamespace), login).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false
		}
		if err != nil {
			t.Fatalf("read the backend holding %s's marks lock: %v", login, err)
		}
		queued, err := storetest.QueuedBehind(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return nil, queued
	})
}

func TestUserIssueMarksOnlyReadAndWriteVisibleIssues(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	visible := rig.issue(t, brokerTestProject, "Visible issue mark", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden issue mark", nil)
	write := func(key string) *httptest.ResponseRecorder {
		return rig.serve(withPerson(brokerRequest(t, http.MethodPut,
			"/api/v1/me/issues/"+key+"/state", map[string]any{"pinned": true, "last_read_seq": 1}, "", ""), snapshotReader))
	}
	for _, key := range []string{visible, hidden} {
		requireTaken(t, "write the issue's own state", write(key), http.StatusOK)
	}
	read := func(path string) *httptest.ResponseRecorder {
		return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
	}
	for _, path := range []string{"/api/v1/me/state", "/api/v2/me/marks?kind=issue"} {
		control := read(path)
		requireTaken(t, "read both public issue marks", control, http.StatusOK)
		for _, key := range []string{visible, hidden} {
			if !strings.Contains(control.Body.String(), key) {
				t.Fatalf("public mark control lacks %s: %s", key, control.Body)
			}
		}
	}
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	for _, path := range []string{"/api/v1/me/state", "/api/v2/me/marks?kind=issue"} {
		response := read(path)
		requireTaken(t, "read the visible issue mark", response, http.StatusOK)
		if !strings.Contains(response.Body.String(), visible) || strings.Contains(response.Body.String(), hidden) {
			t.Errorf("visible marks at %s: %s, want %s without %s", path, response.Body, visible, hidden)
		}
	}
	requireTaken(t, "write the visible mark beside an unrelated private project", write(visible), http.StatusOK)
	for _, keyed := range []bool{false, true} {
		for _, route := range []struct{ method, path string }{
			{http.MethodPut, "/api/v1/me/issues/%s/state"},
			{http.MethodPatch, "/api/v2/me/marks/issue/%s"},
		} {
			for _, body := range []string{`{`, `{"last_read_seq":-1}`, `{"pinned":false}`} {
				send := func(key string) *httptest.ResponseRecorder {
					path := strings.Replace(route.path, "%s", key, 1)
					request := httptest.NewRequest(route.method, path, strings.NewReader(body))
					request.RemoteAddr = brokerTestAddress
					request.Header.Set("X-Dispatch-User", snapshotReader)
					request.Header.Set("Content-Type", "application/json")
					if keyed {
						request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
					}
					return rig.serve(request)
				}
				got, missing := send(hidden), send(missingIssue)
				if got.Code < 400 || got.Code >= 500 {
					t.Errorf("hidden mark write keyed=%t body=%s: %d %s, want a client refusal", keyed, body, got.Code, got.Body)
				}
				metadataMissingTwin(t, got, missing, hidden, missingIssue)
			}
		}
	}
	mark := read("/api/v2/me/marks/issue/" + hidden)
	missing := read("/api/v2/me/marks/issue/" + missingIssue)
	requireTaken(t, "hide one issue mark", mark, http.StatusNotFound)
	metadataMissingTwin(t, mark, missing, hidden, missingIssue)
	var pinned bool
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select pinned from user_issue_state where login = $1 and issue_key = $2`, snapshotReader, hidden).Scan(&pinned); err != nil || !pinned {
		t.Errorf("hidden mark was changed: pinned=%t error=%v, want its original pin", pinned, err)
	}
}

func TestThreadMarksResolveEveryVisibleRootUnderRowSecurity(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	type thread struct {
		name, id, reply string
	}
	roots := map[string][]thread{}
	for _, project := range []string{privateTestProject, brokerTestProject} {
		issue := rig.issue(t, project, "Thread marks on "+project, nil)
		document := createProjectDocument(t, rig.handler, project, "thread-marks.md", "# Thread marks\n")
		ask := createReferenceAPIAsk(t, rig.handler, issue, "Which thread is current?").ID
		comment := createThreadComment(t, rig.handler, issue, map[string]any{"body": "The issue's thread."}, brokerTestPerson).ID
		documentPath := "/api/v1/artifacts/" + document.ID + "/comments"
		created := dispatchRequest(t, rig.handler, http.MethodPost, documentPath, map[string]any{"body": "The document's thread."}, brokerTestPerson)
		requireTaken(t, "create the document's thread", created, http.StatusCreated)
		documentComment := decodeBody[struct{ ID string }](t, created).ID
		message := createIssueMessage(t, rig.handler, issue, map[string]any{"body": "The message's thread."}, brokerTestPerson).ID
		threads := []thread{{name: "ask", id: ask}, {name: "issue comment", id: comment},
			{name: "document comment", id: documentComment}, {name: "message", id: message}}
		for _, login := range []string{listedPerson, unlistedPerson} {
			threads[0].reply = createThreadComment(t, rig.handler, issue, map[string]any{"body": "An ask reply.", "ask_id": ask}, login).ID
			threads[1].reply = createThreadComment(t, rig.handler, issue, map[string]any{"body": "A comment reply.", "reply_to": comment}, login).ID
			replied := dispatchRequest(t, rig.handler, http.MethodPost, documentPath, map[string]any{"body": "A document reply.", "reply_to": documentComment}, login)
			requireTaken(t, "reply to the document's thread", replied, http.StatusCreated)
			threads[2].reply = decodeBody[struct{ ID string }](t, replied).ID
			threads[3].reply = createIssueMessage(t, rig.handler, issue, map[string]any{"body": "A message reply.", "in_reply_to": message}, login).ID
		}
		roots[project] = threads
	}
	path := func(id string) string { return "/api/v2/me/marks/thread/" + id }
	for _, root := range roots[privateTestProject] {
		control := dispatchRequest(t, rig.handler, http.MethodGet, path(root.id), nil, unlistedPerson)
		requireTaken(t, "read the future hidden "+root.name+" mark while its project is public", control, http.StatusOK)
		if mark := decodeBody[markV2](t, control); mark.ReadThrough == nil {
			t.Fatalf("the public %s has no stored thread mark: %s", root.name, control.Body)
		}
	}
	rig.makePrivate(t)
	for _, control := range []struct{ login, project string }{
		{brokerTestPerson, privateTestProject}, {listedPerson, privateTestProject}, {unlistedPerson, brokerTestProject},
	} {
		for _, root := range roots[control.project] {
			t.Run(control.login+"/"+root.name, func(t *testing.T) {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path(root.id), nil, control.login)
				requireTaken(t, "read the visible thread mark", response, http.StatusOK)
				mark := decodeBody[markV2](t, response)
				if mark.Kind != "thread" || mark.ID != root.id || mark.ReadThrough == nil {
					t.Fatalf("visible thread mark = %+v, want the stored thread mark on %s", mark, root.id)
				}
				for _, bulk := range []bool{false, true} {
					at := time.Now().UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
					target := path(root.id)
					body := map[string]any{"read_through": at}
					if bulk {
						target = "/api/v2/me/marks"
						body = map[string]any{"items": []map[string]any{{"kind": "thread", "id": root.id, "read_through": at}}}
					}
					written := dispatchRequest(t, rig.handler, http.MethodPatch, target, body, control.login)
					requireTaken(t, "write the visible thread mark", written, http.StatusOK)
					if bulk && decodeBody[markUpdatesV2](t, written).Updated != 1 {
						t.Fatalf("the bulk write changed no thread mark: %s", written.Body)
					}
					read := dispatchRequest(t, rig.handler, http.MethodGet, path(root.id), nil, control.login)
					requireTaken(t, "read the written thread mark", read, http.StatusOK)
					if mark := decodeBody[markV2](t, read); mark.ReadThrough == nil || *mark.ReadThrough != at {
						t.Errorf("thread mark after bulk=%t: %s, want read_through %s", bulk, read.Body, at)
					}
				}
				notRoot := dispatchRequest(t, rig.handler, http.MethodGet, path(root.reply), nil, control.login)
				requireTaken(t, "refuse a reply as a thread root", notRoot, http.StatusNotFound)
			})
		}
	}
	public := roots[brokerTestProject][0].id
	for _, root := range roots[privateTestProject] {
		var before time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select read_through from user_threads where login = $1 and thread_id = $2`,
			unlistedPerson, root.id).Scan(&before); err != nil {
			t.Fatal(err)
		}
		for _, input := range []struct{ method, body string }{
			{http.MethodGet, ""},
			{http.MethodPatch, `{"read_through":"not-a-time"}`},
			{http.MethodPatch, `{"read_through":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}`},
			{http.MethodPatch, `{`},
		} {
			send := func(id string) *httptest.ResponseRecorder {
				request := rawJSONRequest(input.method, path(id), input.body)
				request.Header.Set("X-Dispatch-User", unlistedPerson)
				request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
				return rig.serve(request)
			}
			hidden, missing := send(root.id), send(missingAsk)
			requireTaken(t, "hide the private "+root.name+" mark", hidden, http.StatusNotFound)
			metadataMissingTwin(t, hidden, missing, root.id, missingAsk)
		}
		for _, hiddenFirst := range []bool{false, true} {
			send := func(id string) *httptest.ResponseRecorder {
				items := []map[string]any{
					{"kind": "thread", "id": public, "read_through": time.Now().UTC().Format(time.RFC3339Nano)},
					{"kind": "thread", "id": id, "read_through": "not-a-time"},
				}
				if hiddenFirst {
					items[0], items[1] = items[1], items[0]
				}
				return dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}, unlistedPerson)
			}
			hidden, missing := send(root.id), send(missingAsk)
			requireTaken(t, "hide a private thread mark in either batch position", hidden, http.StatusNotFound)
			metadataMissingTwin(t, hidden, missing, root.id, missingAsk)
		}
		var after time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select read_through from user_threads where login = $1 and thread_id = $2`,
			unlistedPerson, root.id).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if !after.Equal(before) {
			t.Errorf("the hidden %s mark moved from %s to %s", root.name, before, after)
		}
	}
}

func TestHiddenAskAndThreadMarksRefuseBeforeBodyAndKeyClaim(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	issue := rig.issue(t, privateTestProject, "The private ask's marks", nil)
	ask := createReferenceAPIAsk(t, rig.handler, issue, "Which mark is current?").ID
	rig.makePrivate(t)
	for _, row := range []struct {
		method, pattern string
		status          int
	}{
		{http.MethodPatch, "/api/v1/asks/{id}", http.StatusNotFound},
		{http.MethodPut, "/api/v1/asks/{id}/agreement", http.StatusNotFound},
		{http.MethodPost, "/api/v1/asks/{id}/answer", http.StatusNotFound},
		{http.MethodPut, "/api/v1/asks/{id}/asked-of", http.StatusNotFound},
		{http.MethodPost, "/api/v1/asks/{id}/decline", http.StatusNotFound},
		{http.MethodPost, "/api/v1/asks/{id}/resolve", http.StatusNotFound},
		{http.MethodPost, "/api/v1/asks/{id}/rewrites", http.StatusNotFound},
		{http.MethodPost, "/api/v2/asks/{id}/rewrites", http.StatusNotFound},
		{http.MethodPost, "/api/v1/asks/{id}/instructed-rewrites", http.StatusNotFound},
		{http.MethodPost, "/api/v2/asks/{id}/instructed-rewrites", http.StatusNotFound},
		{http.MethodPatch, "/api/v2/asks/{id}", http.StatusNotFound},
		{http.MethodPut, "/api/v2/asks/{id}/state", http.StatusNotFound},
		{http.MethodPut, "/api/v2/asks/{id}/followers/marks-reader", http.StatusNotFound},
		{http.MethodDelete, "/api/v2/asks/{id}/followers/marks-reader", http.StatusNotFound},
		{http.MethodPut, "/api/v1/me/asks/{id}/snooze", http.StatusNotFound},
		{http.MethodDelete, "/api/v1/me/asks/{id}/snooze", http.StatusNoContent},
		{http.MethodPut, "/api/v1/me/threads/{id}/read", http.StatusNoContent},
		{http.MethodPatch, "/api/v2/me/marks/ask/{id}", http.StatusNotFound},
		{http.MethodPatch, "/api/v2/me/marks/thread/{id}", http.StatusNotFound},
	} {
		t.Run(row.method+" "+row.pattern, func(t *testing.T) {
			for _, body := range []string{"", "{", "{}"} {
				status, missingBody := row.status, "{}"
				if body == "{" && strings.Contains(row.pattern, "/followers/") {
					// The rule for the followers of an ask stands behind the decoder of a v2 body.
					status, missingBody = http.StatusBadRequest, body
				}
				for _, id := range []string{ask, missingAsk} {
					send := func(login, key string) *httptest.ResponseRecorder {
						request := rawJSONRequest(row.method, strings.ReplaceAll(row.pattern, "{id}", id), body)
						request.Header.Set("X-Dispatch-User", login)
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
						return rig.serve(request)
					}
					key := uuid.NewString()
					response := send(unlistedPerson, key)
					requireTaken(t, "refuse the hidden or missing ask", response, status)
					absent := rawJSONRequest(row.method, strings.ReplaceAll(row.pattern, "{id}", missingAsk), missingBody)
					absent.Header.Set("X-Dispatch-User", unlistedPerson)
					missing := rig.serve(absent)
					metadataMissingTwin(t, response, missing, ask, missingAsk)
					claimed := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, key)
					if claimed != 0 {
						t.Errorf("the refused request claimed its key: %s", key)
					}
				}
			}
			if row.status == http.StatusNotFound {
				request := rawJSONRequest(row.method, strings.ReplaceAll(row.pattern, "{id}", ask), "{")
				request.Header.Set("X-Dispatch-User", brokerTestPerson)
				control := rig.serve(request)
				requireTaken(t, "decode a visible ask's malformed body", control, http.StatusBadRequest)
			}
		})
	}
}

func TestAgentMarksKeepEqualOwnedStateForHiddenMissingAndVisibleSessions(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const full = "marks-full@example.com"
	const limited = "marks-limited@example.com"
	const cleared = "2026-01-01T10:00:00Z"
	const read = "2026-01-01T11:00:00Z"
	const pinned = "2026-01-01T12:00:00Z"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	cases := []struct {
		name                  string
		cleared, read, pinned bool
	}{
		{name: "clear", cleared: true},
		{name: "read", read: true},
		{name: "pin", pinned: true},
		{name: "all", cleared: true, read: true, pinned: true},
		{name: "unmarked"},
	}
	for _, row := range cases {
		for _, visibility := range []string{"hidden", "missing", "visible"} {
			session := "owned-" + visibility + "-" + row.name
			if visibility != "missing" {
				project := brokerTestProject
				if visibility == "hidden" {
					project = privateTestProject
				}
				seedExec(t, rig.database, "the mark's session identity", `
					insert into agent_sessions (id, project_key, placed_by_broker, person)
					values ($1, $2, true, 'alice')`, session, project)
				if row.name == "all" {
					seedExec(t, rig.database, "the session's canonical direct activity", `
						insert into messages (issue_key, author, body, target, created_at)
						values (null, jsonb_build_object('kind', 'user', 'id', 'alice', 'project', $2::text),
							'A directory activity control', 'session:' || $1::text, '2026-01-01T10:00:00Z')`,
						session, project)
				}
			}
			for _, login := range []string{full, limited} {
				if row.cleared {
					seedExec(t, rig.database, "the caller's fixed clear", `
						insert into user_agent_state (login, session_id, cleared_before)
						values ($1, $2, $3::timestamptz)`, login, session, cleared)
				}
				if row.read {
					seedExec(t, rig.database, "the caller's fixed read", `
						insert into user_agent_read (login, session_id, read_through)
						values ($1, $2, $3::timestamptz)`, login, session, read)
				}
				if row.pinned {
					seedExec(t, rig.database, "the caller's fixed pin", `
						insert into user_agent_pin (login, session_id, pinned_at)
						values ($1, $2, $3::timestamptz)`, login, session, pinned)
				}
			}
		}
	}
	seedExec(t, rig.database, "the session directory controls", `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"owned-hidden-all","title":"Hidden mark directory title"},
			{"session_id":"owned-visible-all","title":"Visible mark directory title"}]'::jsonb,
			now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`)
	rig.makePrivate(t)
	for _, login := range []string{full, limited} {
		t.Run(login, func(t *testing.T) {
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
				requireTaken(t, "read the caller's agent marks", answer, http.StatusOK)
				return answer
			}
			wantStates := map[string]any{}
			wantMarks := []any{}
			for _, visibility := range []string{"hidden", "missing", "visible"} {
				for _, row := range cases {
					if row.name == "unmarked" {
						continue
					}
					session := "owned-" + visibility + "-" + row.name
					state := map[string]any{"unread_replies": float64(0)}
					mark := map[string]any{"kind": "agent", "id": session, "pinned": row.pinned, "unread_replies": float64(0)}
					if row.cleared {
						state["cleared_before"], mark["cleared_before"] = cleared, cleared
					}
					if row.read {
						state["read_through"], mark["read_through"] = read, read
					}
					if row.pinned {
						state["pinned_at"], mark["pinned_at"] = pinned, pinned
					}
					wantStates[session] = state
					wantMarks = append(wantMarks, mark)
				}
			}
			slices.SortFunc(wantMarks, func(a, b any) int {
				return strings.Compare(a.(map[string]any)["id"].(string), b.(map[string]any)["id"].(string))
			})
			requireAgentStateJSON(t, get("/api/v1/me/agents/state"), wantStates)
			requireAgentStateJSON(t, get("/api/v2/me/marks?kind=agent&limit=100"), map[string]any{
				"items": wantMarks, "total": float64(12), "limit": float64(100), "offset": float64(0),
			})
			for _, row := range cases {
				t.Run(row.name, func(t *testing.T) {
					var singleControl, listControl map[string]any
					for _, visibility := range []string{"hidden", "missing", "visible"} {
						session := "owned-" + visibility + "-" + row.name
						single := decodeBody[map[string]any](t, get("/api/v2/me/marks/agent/"+session))
						if single["id"] != session {
							t.Fatalf("requested %s but read %#v", session, single)
						}
						single["id"] = "<session>"
						listed := decodeBody[map[string]any](t, get("/api/v2/me/marks?kind=agent&limit=100&id="+session))
						items, ok := listed["items"].([]any)
						if !ok {
							t.Fatalf("agent marks did not answer an items array: %#v", listed)
						}
						for _, item := range items {
							mark := item.(map[string]any)
							if mark["id"] != session {
								t.Fatalf("requested %s but read %#v", session, mark)
							}
							mark["id"] = "<session>"
						}
						if singleControl == nil {
							singleControl, listControl = single, listed
						} else if !reflect.DeepEqual(single, singleControl) || !reflect.DeepEqual(listed, listControl) {
							t.Errorf("%s on %s: single=%#v list=%#v; want single=%#v list=%#v",
								row.name, visibility, single, listed, singleControl, listControl)
						}
						wantSingle := map[string]any{"kind": "agent", "id": "<session>", "pinned": row.pinned, "unread_replies": float64(0)}
						if row.cleared {
							wantSingle["cleared_before"] = cleared
						}
						if row.read {
							wantSingle["read_through"] = read
						}
						if row.pinned {
							wantSingle["pinned_at"] = pinned
						}
						wantItems := []any{wantSingle}
						if row.name == "unmarked" {
							wantItems = []any{}
						}
						wantList := map[string]any{
							"items": wantItems, "total": float64(len(wantItems)), "limit": float64(100), "offset": float64(0),
						}
						if !reflect.DeepEqual(single, wantSingle) || !reflect.DeepEqual(listed, wantList) {
							t.Errorf("%s on %s: single=%#v list=%#v; want single=%#v list=%#v",
								row.name, visibility, single, listed, wantSingle, wantList)
						}
					}
				})
			}
			for _, path := range []string{
				knownSessionsPath("owned-hidden-all", "owned-visible-all"),
				"/api/v2/known-sessions?id=owned-hidden-all&id=owned-visible-all",
			} {
				answer := get(path)
				if strings.Contains(answer.Body.String(), "owned-hidden-all") ||
					strings.Contains(answer.Body.String(), "Hidden mark directory title") ||
					!strings.Contains(answer.Body.String(), "owned-visible-all") {
					t.Errorf("%s: %s; want only the visible directory control", path, answer.Body)
				}
			}
		})
	}
	for _, path := range []string{"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent&limit=100"} {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
		requireTaken(t, "read another caller's agent state", answer, http.StatusOK)
		want := map[string]any{}
		if strings.HasPrefix(path, "/api/v2/") {
			want = map[string]any{"items": []any{}, "total": float64(0), "limit": float64(100), "offset": float64(0)}
		}
		requireAgentStateJSON(t, answer, want)
	}
	for _, visibility := range []string{"hidden", "missing", "visible"} {
		session := "owned-" + visibility + "-all"
		answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/agent/"+session, nil, brokerTestPerson)
		requireTaken(t, "read another caller's default single mark", answer, http.StatusOK)
		requireAgentStateJSON(t, answer, map[string]any{
			"kind": "agent", "id": session, "pinned": false, "unread_replies": float64(0),
		})
	}
	if got := countRows(t, rig.database, `select count(*) from agent_sessions where id like 'owned-missing-%'`); got != 0 {
		t.Errorf("reading caller-owned marks created %d absent session identities", got)
	}
}

func TestAgentMarksFilterUnreadOnlySessionsWithoutReadingHiddenMessages(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const full = "unread-mark-full@example.com"
	const limited = "unread-mark-limited@example.com"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	seedExec(t, rig.database, "the unread-only session identities", `
		insert into agent_sessions (id, project_key, placed_by_broker, person) values
			('unread-private-words', $1, true, 'alice'),
			('unread-private-identity', $1, true, 'alice'),
			('unread-visible', $2, true, 'alice'),
			('unread-other-caller', $2, true, 'alice')`, privateTestProject, brokerTestProject)
	seedThread := func(login, session, project string) {
		t.Helper()
		seedExec(t, rig.database, "the caller's direct root and session reply", `
			with root as (
				insert into messages (issue_key, author, body, target, created_at)
				values (null, jsonb_build_object('kind', 'user', 'id', $1::text, 'project', $3::text),
					'A fixed direct question', 'session:' || $2::text, '2026-01-01T10:00:00Z')
				returning id, target
			)
			insert into messages (issue_key, author, body, target, in_reply_to, created_at)
			select null, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text),
				'A fixed direct answer', target, id, '2026-01-01T11:00:00Z' from root`,
			login, session, project)
	}
	for _, login := range []string{full, limited} {
		for _, row := range []struct{ session, project string }{
			{"unread-private-words", privateTestProject},
			{"unread-private-identity", brokerTestProject},
			{"unread-visible", brokerTestProject},
		} {
			seedThread(login, row.session, row.project)
		}
	}
	rig.makePrivate(t)
	for _, login := range []string{full, limited} {
		for _, row := range []struct {
			path string
			want any
		}{
			{"/api/v1/me/agents/state", map[string]any{
				"unread-private-identity": map[string]any{"unread_replies": float64(1)},
				"unread-visible":          map[string]any{"unread_replies": float64(1)},
			}},
			{"/api/v2/me/marks?kind=agent&limit=100", map[string]any{
				"items": []any{
					map[string]any{"kind": "agent", "id": "unread-private-identity", "pinned": false, "unread_replies": float64(1)},
					map[string]any{"kind": "agent", "id": "unread-visible", "pinned": false, "unread_replies": float64(1)},
				},
				"total": float64(2), "limit": float64(100), "offset": float64(0),
			}},
			{"/api/v2/me/marks/agent/unread-private-identity", map[string]any{
				"kind": "agent", "id": "unread-private-identity", "pinned": false, "unread_replies": float64(1),
			}},
		} {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, row.path, nil, login)
			requireTaken(t, "read the original three-session unread fixture", answer, http.StatusOK)
			requireAgentStateJSON(t, answer, row.want)
		}
	}
	for _, login := range []string{full, limited} {
		seedThread(login, "unread-absent", brokerTestProject)
	}
	seedThread(brokerTestPerson, "unread-other-caller", brokerTestProject)
	seedExec(t, rig.database, "another caller's fixed marks", `
		insert into user_agent_state (login, session_id, cleared_before)
		values ($1, 'unread-other-caller', '2026-01-01T09:00:00Z')`, brokerTestPerson)
	seedExec(t, rig.database, "another caller's fixed read", `
		insert into user_agent_read (login, session_id, read_through)
		values ($1, 'unread-other-caller', '2026-01-01T09:00:00Z')`, brokerTestPerson)
	seedExec(t, rig.database, "another caller's fixed pin", `
		insert into user_agent_pin (login, session_id, pinned_at)
		values ($1, 'unread-other-caller', '2026-01-01T12:00:00Z')`, brokerTestPerson)
	for _, row := range []struct {
		session, project string
		want             int64
	}{
		{"unread-private-words", privateTestProject, 4},
		{"unread-private-identity", brokerTestProject, 4},
		{"unread-visible", brokerTestProject, 4},
		{"unread-absent", brokerTestProject, 4},
		{"unread-other-caller", brokerTestProject, 2},
	} {
		got := countRows(t, rig.database, `
			select count(*) from messages
			where target = 'session:' || $1::text and issue_key is null
			  and project_key = $2 and author->>'project' = $2
			  and writer_decides and writer_project_known and writer_project = $2
			  and target_project_keys = '{}'::text[]
			  and ((in_reply_to is null and author->>'kind' = 'user'
			        and created_at = '2026-01-01T10:00:00Z'::timestamptz)
			    or (in_reply_to is not null and author->>'kind' = 'session' and author->>'id' = $1
			        and created_at = '2026-01-01T11:00:00Z'::timestamptz))`, row.session, row.project)
		if got != row.want {
			t.Fatalf("stored direct-message protection for %s = %d rows, want %d", row.session, got, row.want)
		}
	}
	// A message shows no session behind the id that it addresses, because a reader can write one to any id. So an id
	// with no stored session answers as a hidden session does, to each reader from whom something is hidden.
	requireKnown := func(t *testing.T, login string, known ...string) {
		t.Helper()
		sessions := make([]any, len(known))
		for index, session := range known {
			sessions[index] = map[string]any{"session_id": session, "title": nil}
		}
		for _, path := range []string{
			knownSessionsPath("unread-private-identity", "unread-absent", "unread-visible"),
			"/api/v2/known-sessions?limit=100&id=unread-private-identity&id=unread-absent&id=unread-visible",
		} {
			want := map[string]any{"sessions": sessions}
			if strings.HasPrefix(path, "/api/v2/") {
				want = map[string]any{
					"items": sessions, "total": float64(len(sessions)), "limit": float64(100), "offset": float64(0),
				}
			}
			answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, "read the known sessions as "+login, answer, http.StatusOK)
			requireAgentStateJSON(t, answer, want)
		}
	}
	for _, reader := range []struct {
		login string
		open  bool
	}{
		{full, true},
		{limited, false},
	} {
		t.Run(reader.login, func(t *testing.T) {
			viewer := store.Viewer{Person: reader.login, Open: reader.open, Sees: []string{brokerTestProject}}
			for _, row := range []struct {
				session string
				want    int
			}{
				{"unread-private-words", 0},
				{"unread-private-identity", 4},
				{"unread-visible", 4},
				{"unread-absent", 4},
				{"unread-other-caller", 2},
			} {
				got := metadataRowCount(t, rig.database, viewer,
					`select count(*) from messages where target = 'session:' || $1::text`, row.session)
				if got != row.want {
					t.Fatalf("request-role messages for %s = %d, want %d", row.session, got, row.want)
				}
			}
			if got := countRows(t, rig.database, `
				select (select count(*) from user_agent_state where login = $1)
					+ (select count(*) from user_agent_read where login = $1)
					+ (select count(*) from user_agent_pin where login = $1)
					+ (select count(*) from user_agent_reply_read where login = $1)`, reader.login); got != 0 {
				t.Fatalf("unread-only fixture has %d authored state rows", got)
			}
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
				requireTaken(t, "read unread-only agent state", answer, http.StatusOK)
				return answer
			}
			check := func(pins map[string]string, total float64) {
				t.Helper()
				wantStates := map[string]any{}
				wantMarks := []any{}
				singles := map[string]*httptest.ResponseRecorder{}
				lists := map[string]*httptest.ResponseRecorder{}
				for _, row := range []struct {
					session string
					unread  float64
					listed  bool
				}{
					{"unread-absent", 1, true},
					{"unread-other-caller", 0, false},
					{"unread-private-identity", 1, true},
					{"unread-private-words", 0, false},
					{"unread-visible", 1, true},
				} {
					at := pins[row.session]
					state := map[string]any{"unread_replies": row.unread}
					mark := map[string]any{"kind": "agent", "id": row.session, "pinned": at != "", "unread_replies": row.unread}
					if at != "" {
						state["pinned_at"], mark["pinned_at"] = at, at
					}
					items := []any{}
					if row.listed || at != "" {
						wantStates[row.session] = state
						wantMarks = append(wantMarks, mark)
						items = append(items, mark)
					}
					singles[row.session] = get("/api/v2/me/marks/agent/" + row.session)
					requireAgentStateJSON(t, singles[row.session], mark)
					lists[row.session] = get("/api/v2/me/marks?kind=agent&limit=100&id=" + row.session)
					requireAgentStateJSON(t, lists[row.session], map[string]any{
						"items": items, "total": float64(len(items)), "limit": float64(100), "offset": float64(0),
					})
				}
				requireAgentStateJSON(t, get("/api/v1/me/agents/state"), wantStates)
				requireAgentStateJSON(t, get("/api/v2/me/marks?kind=agent&limit=100"), map[string]any{
					"items": wantMarks, "total": total, "limit": float64(100), "offset": float64(0),
				})
				metadataMissingTwin(t, singles["unread-private-identity"], singles["unread-absent"],
					"unread-private-identity", "unread-absent")
				metadataMissingTwin(t, lists["unread-private-identity"], lists["unread-absent"],
					"unread-private-identity", "unread-absent")
			}
			check(nil, 3)
			var beforePin int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&beforePin); err != nil {
				t.Fatal(err)
			}
			written := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{
				"items": []map[string]any{
					{"kind": "agent", "id": "unread-private-identity", "pinned": true},
					{"kind": "agent", "id": "unread-absent", "pinned": true},
				},
			}, reader.login)
			requireTaken(t, "pin equal readable hidden and absent threads", written, http.StatusOK)
			rows, err := rig.database.Pool.Query(t.Context(), `select id from events
				where id > $1 and type = 'user_agent_state.updated' and payload->>'login' = $2
				and payload->>'session_id' = any($3::text[]) order by id`,
				beforePin, reader.login, []string{"unread-private-identity", "unread-absent"})
			if err != nil {
				t.Fatal(err)
			}
			eventIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				t.Fatal(err)
			}
			if len(eventIDs) != 2 {
				t.Fatalf("pin write committed events %v, want one update for each pinned session", eventIDs)
			}
			requireAgentStateJSON(t, written, map[string]any{
				"updated": float64(2),
				"write_recipients": map[string]any{
					"known": false, "items": []any{}, "event_ids": []any{float64(eventIDs[0]), float64(eventIDs[1])},
				},
			})
			at := decodeBody[userAgentState](t, get("/api/v2/me/marks/agent/unread-private-identity")).PinnedAt
			if at == nil {
				t.Fatal("pin write omitted pinned_at")
			}
			pins := map[string]string{"unread-private-identity": *at, "unread-absent": *at}
			check(pins, 3)
			written = dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/unread-private-words/state",
				map[string]any{"pinned": true}, reader.login)
			requireTaken(t, "pin without granting hidden messages", written, http.StatusOK)
			hiddenState := decodeBody[userAgentState](t, written)
			if hiddenState.PinnedAt == nil || hiddenState.UnreadReplies != 0 {
				t.Fatalf("hidden-message pin answered %#v, want pinned state with unread0", hiddenState)
			}
			pins["unread-private-words"] = *hiddenState.PinnedAt
			check(pins, 4)
			requireKnown(t, reader.login, "unread-visible")
		})
	}
	requireKnown(t, brokerTestPerson, "unread-private-identity", "unread-absent", "unread-visible")
	rig.makePublic(t)
	requireKnown(t, full, "unread-private-identity", "unread-absent", "unread-visible")
	if got := countRows(t, rig.database, `select count(*) from agent_sessions where id = 'unread-absent'`); got != 0 {
		t.Errorf("personal unread state created %d absent session identities", got)
	}
}

// TestAMarkUnderARunningKeyIsJudgedByTheFirstRequest: one person sends the key of a mark that still runs again. A changed
// request is told which one took the key, and one that waits to send its body, like the same request, to ask again.
func TestAMarkUnderARunningKeyIsJudgedByTheFirstRequest(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const first, second, key = "/api/v2/me/marks/agent/first-agent", "/api/v2/me/marks/agent/second-agent", "marks-at-once"
	send := func(target string, pinned, waits bool) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodPatch, target, map[string]any{"pinned": pinned}, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if waits {
			request.Header.Set("Expect", "100-continue")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `lock table user_agent_pin in share mode`); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send(first, true, false) }()
	pollUntil(t, 20*time.Second, "the first mark to wait for the table", func() bool {
		return countRows(t, database, `select count(*) from pg_locks where not granted and relation = 'user_agent_pin'::regclass
			and database = (select oid from pg_database where datname = current_database())`) == 1
	})
	for _, row := range []struct {
		name, target  string
		pinned, waits bool
		status        int
		code, names   string
	}{
		{"the same request", first, true, false, http.StatusConflict, contracts.IdempotencyKeyInFlight, key},
		{"a mark on another agent", second, true, false, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused, http.MethodPatch + " " + first},
		{"another mark on the same agent", first, false, false, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused, http.MethodPatch + " " + first},
		{"a mark on another agent that waits to send its body", second, true, true, http.StatusConflict, contracts.IdempotencyKeyInFlight, key},
	} {
		response := send(row.target, row.pinned, row.waits)
		code, text := refusalOf(t, response)
		if response.Code != row.status || code != row.code || !strings.Contains(text, row.names) {
			t.Errorf("%s while the first runs: %d %s, want %d %s that names %q", row.name, response.Code, response.Body, row.status, row.code, row.names)
		}
		if wait := response.Header().Get("Retry-After"); (wait == "1") != (row.status == http.StatusConflict) {
			t.Errorf("%s while the first runs: Retry-After %q with status %d, want 1 for a request to ask again", row.name, wait, response.Code)
		}
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "the first mark", awaitResponse(t, answered), http.StatusOK)
	if again := send(first, true, false); again.Code != http.StatusOK || !replayed(again) {
		t.Errorf("the first mark repeated: %d %s, want its stored answer", again.Code, again.Body)
	}
	if pinned := countRows(t, database, `select count(*) from user_agent_pin where login = 'alice'`); pinned != 1 {
		t.Errorf("alice has pinned %d agents, want only the first", pinned)
	}
}
