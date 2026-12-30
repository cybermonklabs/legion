//go:build testhooks

package rest_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnPatch(issue, name string, fields map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPatch, target: "/api/v1/issues/" + issue, body: fields}
}

func turnStatusChange(issue, name string, change map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/status-change", body: change}
}

func turnState(issue, name string, status map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPut, target: apitest.IssueStatePath(issue), body: map[string]any{"state": status["status"]}}
}

func (p *turnProcess) holdOwner(t *testing.T, owner store.Owner) (release func()) {
	t.Helper()
	held, err := p.store.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, owner)
	})
	if err != nil {
		t.Fatalf("hold %s %s: %v", owner.Kind, owner.Key, err)
	}
	release = sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	return release
}

type waitedIssue struct {
	process      *turnProcess
	issue, other string
}

func (s waitedIssue) exec(t *testing.T, what, statement string) {
	t.Helper()
	apitest.SeedExec(t, s.process.seen, what, statement, s.issue, s.other)
}

func (s waitedIssue) read(t *testing.T, key string) model.Issue {
	t.Helper()
	return apitest.ReadTestIssue(t, s.process.handler, key)
}

func (s waitedIssue) sendElsewhere(t *testing.T, write turnRequest) {
	t.Helper()
	requireTurnsSucceed(t, newTurnProcess(t, s.process.seen, "turn-two", turnPoolSize).send(t, write))
}

func waitedPatch(fields map[string]any) func(*testing.T, waitedIssue) turnRequest {
	return func(_ *testing.T, s waitedIssue) turnRequest { return turnPatch(s.issue, "the write", fields) }
}

func TestAnIssueWriteThatWaitedIsJudgedByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	const link = "https://github.com/acme/widgets/pull/200"
	theIssue := func(s waitedIssue) store.Owner { return store.IssueOwner(s.issue) }
	theProject := func(waitedIssue) store.Owner { return store.ProjectOwner("TEST") }
	for _, test := range []struct {
		name    string
		behind  func(waitedIssue) store.Owner
		write   func(*testing.T, waitedIssue) turnRequest
		change  func(*testing.T, waitedIssue)
		refused string
		status  int
		wrote   func(*testing.T, waitedIssue, *turnCall)
	}{
		{
			name: "a status write reopens the issue that closed", behind: theIssue, write: waitedPatch(map[string]any{"status": "in_progress"}),
			change: func(t *testing.T, s waitedIssue) {
				s.exec(t, "close the issue", `update issues set status = 'done', closed_at = now() where key = $1 and key <> $2`)
			},
			wrote: func(t *testing.T, s waitedIssue, _ *turnCall) {
				if issue := s.read(t, s.issue); issue.Status != "in_progress" || issue.ClosedAt != nil {
					t.Errorf("the issue is %s, closed at %v, want it open and in_progress", issue.Status, issue.ClosedAt)
				}
			},
		},
		{
			name: "a parent that did not exist at the first read is refused", behind: theIssue, refused: "PARENT_INPUT", status: http.StatusBadRequest,
			write: func(t *testing.T, s waitedIssue) turnRequest {
				return turnPatch(s.issue, "the write", map[string]any{"parent": apitest.NextIssueKey(t, s.process.seen, "TEST")})
			},
			change: func(t *testing.T, s waitedIssue) { turnIssue(t, s.process.handler, "TEST", "The parent", "") },
		},
		{
			name: "a close tells the issue that came to wait for it", behind: theIssue,
			write: func(t *testing.T, s waitedIssue) turnRequest {
				apitest.SettleIssue(t, s.process.documents, s.issue)
				return turnPatch(s.issue, "the write", map[string]any{"status": "done"})
			},
			change: func(t *testing.T, s waitedIssue) {
				s.exec(t, "let the other issue wait for this one", `insert into issue_links (issue_key, kind, target_key) values ($2, 'blocked_by', $1)`)
			},
			wrote: func(t *testing.T, s waitedIssue, _ *turnCall) {
				var told int
				if err := s.process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from events where issue_key = $1 and type = $2`,
					s.other, model.IssueEligibilityChangedEventType).Scan(&told); err != nil || told != 1 {
					t.Errorf("the issue that waits was told %d times that it may go on, %v: want once", told, err)
				}
			},
		},
		{
			name: "a blocker that waits for the issue itself is refused", behind: theIssue, refused: "DEPENDENCY_CYCLE",
			write: func(_ *testing.T, s waitedIssue) turnRequest {
				return turnPatch(s.issue, "the write", map[string]any{"blocked_by": []string{s.other}})
			},
			change: func(t *testing.T, s waitedIssue) {
				s.exec(t, "let the other issue wait for this one", `insert into issue_links (issue_key, kind, target_key) values ($2, 'blocked_by', $1)`)
			},
		},
		{
			name: "a link that another issue took is refused", behind: theIssue, refused: "EXTERNAL_LINK_TAKEN",
			write: waitedPatch(map[string]any{"external_links": []map[string]string{{"url": link}}}),
			change: func(t *testing.T, s waitedIssue) {
				s.sendElsewhere(t, turnPatch(s.other, "the other issue's link", map[string]any{"external_links": []map[string]string{{"url": link}}}))
			},
		},
		{
			name: "a write that names an older state of the issue is refused", behind: theProject, refused: "ISSUE_CHANGED",
			write: func(t *testing.T, s waitedIssue) turnRequest {
				return turnPatch(s.issue, "the write", map[string]any{"status": "in_progress", "expected_sequence": s.read(t, s.issue).LastSeq})
			},
			change: func(t *testing.T, s waitedIssue) {
				s.sendElsewhere(t, turnComment(s.issue, "a comment during the wait"))
			},
		},
		{
			name: "a new child goes to whom its parent has then", behind: theProject,
			write: func(_ *testing.T, s waitedIssue) turnRequest {
				asPerson := s.process.handler
				s.process.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r.Header.Del("X-Dispatch-User")
					r.Header.Set("Authorization", "Bearer agent-token")
					asPerson.ServeHTTP(w, r)
				})
				return turnRequest{
					name: "the create", method: http.MethodPost, target: "/api/v1/issues",
					body: map[string]any{"project": "TEST", "title": "The child", "parent": s.other, "force": true, "actor": apitest.SessionActor()},
				}
			},
			change: func(t *testing.T, s waitedIssue) {
				s.exec(t, "give the parent to bob", `update issues set assignee = 'bob' where key = $2 and key <> $1`)
			},
			wrote: func(t *testing.T, _ waitedIssue, call *turnCall) {
				apitest.ExpectAssignee(t, apitest.DecodeBody[model.Issue](t, call.response).Assignee, "bob")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s := waitedIssue{process: newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)}
			turnProject(t, s.process.handler, "TEST")
			s.issue, s.other = turnIssue(t, s.process.handler, "TEST", "The issue", "").Key, turnIssue(t, s.process.handler, "TEST", "The other", "").Key
			write := test.write(t, s)
			release := s.process.holdOwner(t, test.behind(s))
			call := s.process.send(t, write)
			if place := s.process.awaitPlaces(t, "the write to answer or to wait", call); place.InMemory < 0 {
				t.Fatalf("the write is not in memory while its owner is busy: %s", place)
			}
			test.change(t, s)
			release()
			if test.refused == "" {
				requireTurnsSucceed(t, call)
				if !t.Failed() {
					test.wrote(t, s, call)
				}
				return
			}
			testwait.Receive(t, "the write to answer", call.done)
			status := cmp.Or(test.status, http.StatusConflict)
			if code := apitest.RefusalCode(call.response.Body.Bytes()); call.response.Code != status || code != test.refused {
				t.Errorf("the write answered %s, want %d %s", call.answer(), status, test.refused)
			}
		})
	}
}

func TestAStatusWriteFollowsAnIssueThatMovesAtEachWait(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(issue, name string, status map[string]any) turnRequest
	}{{"field", turnPatch}, {"status change", turnStatusChange}, {"state", turnState}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			parents := make([]string, 4)
			for index := range parents {
				parents[index] = turnIssue(t, process.handler, "TEST", fmt.Sprintf("Parent %d", index), "").Key
			}
			child := turnIssue(t, process.handler, "TEST", "Child", "").Key
			moveUnder := func(parent string) {
				apitest.SeedExec(t, process.seen, "move the child", `update issues set parent_key = $1 where key = $2`, parent, child)
			}
			moveUnder(parents[0])
			release := process.holdOwner(t, store.IssueOwner(child))
			write := process.send(t, test.write(child, "the status write", map[string]any{"status": "in_progress"}))
			for _, parent := range parents[1:] {
				if place := process.awaitPlaces(t, "the status write to answer or to wait", write); place.InMemory < 0 {
					t.Fatalf("the status write is not in memory before the child's move under %s: %s", parent, place)
				}
				moveUnder(parent)
				next := process.holdOwner(t, store.IssueOwner(parent))
				release()
				release = next
			}
			if place := process.awaitPlaces(t, "the status write to wait for the last parent", write); place.InMemory < 0 {
				t.Errorf("the status write does not wait for %s, under which the child is now: %s", parents[3], place)
			}
			release()
			requireTurnsSucceed(t, write)
			for index, parent := range parents {
				var told int
				if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from events where issue_key = $1 and type = $2`,
					parent, contracts.DispatchChildStatus).Scan(&told); err != nil || told != index/3 {
					t.Errorf("parent %d has %d events of its child's status, %v: want %d", index, told, err, index/3)
				}
			}
		})
	}
}
