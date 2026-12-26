package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
				for _, id := range []string{ask, missingAsk} {
					send := func(login, key string) *httptest.ResponseRecorder {
						request := rawJSONRequest(row.method, strings.ReplaceAll(row.pattern, "{id}", id), body)
						request.Header.Set("X-Dispatch-User", login)
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
						return rig.serve(request)
					}
					key := uuid.NewString()
					response := send(unlistedPerson, key)
					requireTaken(t, "refuse the hidden or missing ask before decoding", response, row.status)
					missing := dispatchRequest(t, rig.handler, row.method, strings.ReplaceAll(row.pattern, "{id}", missingAsk), map[string]any{}, unlistedPerson)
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
