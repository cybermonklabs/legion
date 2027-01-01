//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestV2BulkMarksOfTwoPeopleAtOnceBothLand(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, InboxStatementBound: apitest.PastTheRun})
	left := apitest.CreateInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	right := apitest.CreateInteractionIssue(t, handler, "RIGHT", "Marks on the right", "A spec").Key
	leftAsk := apitest.CreateAnswerListAsk(t, handler, left, "Which way, on the left?").ID
	rightAsk := apitest.CreateAnswerListAsk(t, handler, right, "Which way, on the right?").ID
	shared := apitest.CreateThreadComment(t, handler, left, map[string]any{"body": "Ready to ship?"}, "alice").ID
	apitest.CreateThreadComment(t, handler, left, map[string]any{"body": "Nearly.", "reply_to": shared}, "bob")
	aliceOnTheRight := apitest.CreateThreadComment(t, handler, right, map[string]any{"body": "Is the runbook current?"}, "alice").ID
	bobOnTheLeft := apitest.CreateThreadComment(t, handler, left, map[string]any{"body": "Who reviews this?"}, "bob").ID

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
	answer := func(issue string) string {
		ask := apitest.CreateAnswerListAsk(t, handler, issue, "Which day?")
		apitest.AnswerPartAsk(t, handler, ask, "alice", nil, "Friday.")
		return strconv.FormatInt(apitest.AnswerEventIDsOf(t, database, ask.ID)[0], 10)
	}
	leftAnswer, rightAnswer := answer(left), answer(right)
	agree := func(event string) map[string]any {
		return map[string]any{"kind": "answer", "id": event, "agreed": true}
	}
	disagree := func(event string) map[string]any {
		return map[string]any{"kind": "answer", "id": event, "agreed": false}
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
		{
			name: "agreements with the same answers on two issues in opposite orders, among issue marks",
			held: []store.Owner{store.IssueOwner(left), store.IssueOwner(right)},
			alice: func(*testing.T) []map[string]any {
				return []map[string]any{agree(leftAnswer), issue(right), agree(rightAnswer), issue(left)}
			},
			bob: func(*testing.T) []map[string]any {
				return []map[string]any{issue(left), agree(rightAnswer), issue(right), agree(leftAnswer)}
			},
			updated: 4,
		},
		{
			name: "agreements withdrawn and read marks on two issues in opposite orders",
			held: []store.Owner{store.IssueOwner(left), store.IssueOwner(right)},
			alice: func(*testing.T) []map[string]any {
				return []map[string]any{disagree(leftAnswer), read(aliceOnTheRight), disagree(rightAnswer)}
			},
			bob: func(*testing.T) []map[string]any {
				return []map[string]any{disagree(rightAnswer), read(bobOnTheLeft), disagree(leftAnswer)}
			},
			updated: 3,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := apitest.BeginGateHold(t, database, "the owners both writes take")
			if err := store.LockOwners(context.Background(), hold.Tx, row.held...); err != nil {
				t.Fatalf("hold %v: %v", row.held, err)
			}
			logins := []string{"alice", "bob"}
			answers := make([]<-chan *httptest.ResponseRecorder, 0, len(logins))
			for index, items := range []func(t *testing.T) []map[string]any{row.alice, row.bob} {
				answered := serveMarksWrite(t, handler, logins[index], items(t))
				if early := awaitMarksWrite(t, hold.Tx, logins[index], answered); early != nil {
					t.Fatalf("%s's write answered %d %s before it queued behind the held owners", logins[index], early.Code, early.Body.String())
				}
				answers = append(answers, answered)
			}
			hold.Release()
			for index, answered := range answers {
				response := apitest.AwaitResponse(t, answered)
				if response.Code != http.StatusOK {
					t.Errorf("%s's write, sent beside the other's, answered %d %s, want 200", logins[index], response.Code, response.Body.String())
					continue
				}
				if updated := apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated; updated != row.updated {
					t.Errorf("%s's write changed %d marks, want %d", logins[index], updated, row.updated)
				}
			}
		})
	}
}

// TestAnAgreementBehindAChangeOfItsAnswerIsRefusedWithItsWholeList holds the owner of a question, once of an issue and once of
// a project's document. Alice's change of her answer waits for that owner, and behind it a list of bob's that agrees with the
// answer and pins an issue. The change is written first, so the list is refused and writes neither mark. The same list on the
// answer that the question then holds writes both.
func TestAnAgreementBehindAChangeOfItsAnswerIsRefusedWithItsWholeList(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, InboxStatementBound: apitest.PastTheRun})
	left := apitest.CreateInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	right := apitest.CreateInteractionIssue(t, handler, "RIGHT", "Marks on the right", "A spec").Key
	document := testserver.CreateProjectDocument(t, handler, "LEFT", "The runbook", "# Runbook\n\nStep one.\n").ID
	for _, place := range []struct {
		name, questions, pinned string
		owner                   store.Owner
	}{
		{"a question of an issue", "/api/v1/issues/" + left + "/asks", right, store.IssueOwner(left)},
		{"a question of a project's document", "/api/v1/artifacts/" + document + "/asks", left, store.ArtifactOwner(document)},
	} {
		t.Run(place.name, func(t *testing.T) {
			opened := apitest.DispatchRequest(t, handler, http.MethodPost, place.questions, map[string]any{"question": "Which day?"}, "alice")
			apitest.RequireTaken(t, "open "+place.name, opened, http.StatusCreated)
			ask := apitest.AnswerPartAsk(t, handler, apitest.DecodeBody[model.Ask](t, opened), "alice", nil, "Friday.")
			list := func(event int64) []map[string]any {
				return []map[string]any{{"kind": "answer", "id": strconv.FormatInt(event, 10), "agreed": true}, {"kind": "issue", "id": place.pinned, "pinned": true}}
			}
			requireStored := func(when string, want int64) {
				t.Helper()
				if stored := apitest.CountRows(t, database, `select (select count(*) from answer_agreements where login = 'bob' and ask_id = $1::uuid)
					+ (select count(*) from user_issue_state where login = 'bob' and issue_key = $2 and pinned)`, ask.ID, place.pinned); stored != want {
					t.Errorf("%s bob has %d of the two marks, want %d", when, stored, want)
				}
			}

			hold := apitest.BeginGateHold(t, database, "the question's owner")
			if err := store.LockOwner(t.Context(), hold.Tx, place.owner); err != nil {
				t.Fatalf("hold the question's owner: %v", err)
			}
			changed := apitest.ServeRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{"state": "answered", "text": "Monday.",
				"expected_edited_at": ask.EditedAt, "expected_answer_at": ask.Answer.At.UTC().Format(time.RFC3339Nano)}, "alice")
			apitest.AwaitWaitersBehind(t, hold.Tx, 1, "the change of the answer to wait for the question's owner", "the question's owner", func() {
				select {
				case early := <-changed:
					t.Fatalf("the change of the answer was answered %d %s before the question's owner was free", early.Code, early.Body.String())
				default:
				}
			})
			answered := serveMarksWrite(t, handler, "bob", list(apitest.AnswerEventIDsOf(t, database, ask.ID)[0]))
			if early := awaitMarksWrite(t, hold.Tx, "bob", answered); early != nil {
				t.Fatalf("bob's list was answered %d %s before the question's owner was free", early.Code, early.Body.String())
			}
			hold.Release()
			apitest.RequireTaken(t, "the change of the answer", apitest.AwaitResponse(t, changed), http.StatusOK)
			events := apitest.AnswerEventIDsOf(t, database, ask.ID)
			apitest.ExpectRefusal(t, "the list behind the change", apitest.AwaitResponse(t, answered), http.StatusConflict, "ANSWER_NOT_CURRENT", strconv.FormatInt(events[0], 10))
			requireStored("after the refused list", 0)

			taken := apitest.PatchMarksV2(t, handler, "bob", map[string]any{"items": list(events[1])})
			apitest.RequireTaken(t, "the list on the answer that the question holds", taken, http.StatusOK)
			if updated := apitest.MarksUpdatedV2(t, taken); updated != 2 {
				t.Errorf("the list on the answer that the question holds changed %d marks, want 2", updated)
			}
			requireStored("after the list on the answer that the question holds", 2)
		})
	}
}

func TestAV2ReadMarkOfAThreadWhoseRowLandsAfterItsWriteTookItsThreadsWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, InboxStatementBound: apitest.PastTheRun})
	left := apitest.CreateInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	right := apitest.CreateInteractionIssue(t, handler, "RIGHT", "A thread on the right", "A spec").Key
	thread := apitest.CreateThreadComment(t, handler, right, map[string]any{"body": "Who reviews this?"}, "bob").ID
	ctx := context.Background()

	project := apitest.BeginGateHold(t, database, "the issue mark's project")
	if err := store.LockOwner(ctx, project.Tx, store.ProjectOwner("LEFT")); err != nil {
		t.Fatalf("hold LEFT's owner lock: %v", err)
	}
	answered := serveMarksWrite(t, handler, "alice", []map[string]any{
		{"kind": "issue", "id": left, "pinned": true},
		{"kind": "thread", "id": thread, "read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	if early := awaitMarksWrite(t, project.Tx, "alice", answered); early != nil {
		t.Fatalf("alice's write answered %d %s before it queued behind LEFT's owner lock", early.Code, early.Body.String())
	}
	apitest.CreateThreadComment(t, handler, right, map[string]any{"body": "I will.", "reply_to": thread}, "alice")
	owner := apitest.BeginGateHold(t, database, "the thread's owner")
	if err := store.LockOwner(ctx, owner.Tx, store.IssueOwner(right)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", right, err)
	}
	project.Release()
	response := awaitMarksWrite(t, owner.Tx, "alice", answered)
	if response == nil {
		err := store.LockOwner(ctx, owner.Tx, store.ProjectOwner("LEFT"))
		owner.Release()
		response = apitest.AwaitResponse(t, answered)
		t.Fatalf("alice's write waited for the owner of a thread it never took, holding LEFT: the owner's writer then "+
			"asking for LEFT answered %v, and the write %d %s", err, response.Code, response.Body.String())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("alice's write answered %d %s, want 200", response.Code, response.Body.String())
	}
	if updated := apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated; updated != 1 {
		t.Fatalf("alice's write changed %d marks, want 1: the issue mark, and no read mark on a thread it never took", updated)
	}
}

func TestAV2MessageDismissalOfAThreadBackInTheInboxAfterItsWriteTookItsRootsWritesNothing(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, InboxStatementBound: apitest.PastTheRun, EnvoyURL: listener.URL})
	left := apitest.CreateInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	thread := apitest.CreateThreadComment(t, handler, left, map[string]any{"body": "Ready to ship?"}, "alice").ID
	root, reply := apitest.AgentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	if dismissed := testserver.DismissRows(t, handler, database, "alice", inbox.InboxDismissAgentPrefixForTest+root.ID); dismissed != 1 {
		t.Fatalf("alice's dismissal of her Agent thread changed %d threads, want 1", dismissed)
	}
	ctx := context.Background()
	var version int64
	if err := database.Pool.QueryRow(ctx, `
		select version from user_threads where login = 'alice' and thread_id = $1
	`, thread).Scan(&version); err != nil {
		t.Fatalf("read alice's version of thread %s: %v", thread, err)
	}

	owner := apitest.BeginGateHold(t, database, "the thread's owner")
	if err := store.LockOwner(ctx, owner.Tx, store.IssueOwner(left)); err != nil {
		t.Fatalf("hold %s's owner lock: %v", left, err)
	}
	answered := serveMarksWrite(t, handler, "alice", []map[string]any{
		{"kind": "thread", "id": thread, "dismissed": true, "version": version},
		{"kind": "message", "id": root.ID, "dismissed": true, "newest_reply": reply.ID, "unread_replies": []string{}},
	})
	if early := awaitMarksWrite(t, owner.Tx, "alice", answered); early != nil {
		t.Fatalf("alice's write answered %d %s before it queued behind %s's owner lock", early.Code, early.Body.String(), left)
	}
	if replied := apitest.ReplyTo(t, handler, root.ID, "One more thing."); replied.Code != http.StatusCreated {
		t.Fatalf("s1's reply under %s answered %d %s, want 201", root.ID, replied.Code, replied.Body.String())
	}
	held := apitest.BeginGateHold(t, database, "the Agent thread's root")
	if _, err := held.Tx.Exec(ctx, `select 1 from messages where id = $1 for key share`, root.ID); err != nil {
		t.Fatalf("hold the root %s: %v", root.ID, err)
	}
	owner.Release()
	response := awaitMarksWrite(t, held.Tx, "alice", answered)
	if response == nil {
		_, err := held.Tx.Exec(ctx, `
			select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update
		`, thread)
		held.Release()
		response = apitest.AwaitResponse(t, answered)
		t.Fatalf("alice's write waited for the root of an Agent thread it never took, holding her row of %s: the root's holder "+
			"then asking for that row answered %v, and the write %d %s", thread, err, response.Code, response.Body.String())
	}
	if response.Code != http.StatusOK {
		t.Fatalf("alice's write answered %d %s, want 200", response.Code, response.Body.String())
	}
	if updated := apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated; updated != 1 {
		t.Fatalf("alice's write changed %d marks, want 1: the thread's dismissal, and no dismissal of an Agent thread it never took", updated)
	}
}

func serveMarksWrite(t *testing.T, handler http.Handler, login string, items []map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return apitest.ServeRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}, login)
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
		`, int64(core.PersonMarksLockNamespaceForTest), login).Scan(&pid)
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
