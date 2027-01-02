//go:build testhooks

package rest_test

import (
	"cmp"
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
	"fmt"
	"net/http"
	"testing"

=======
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
=======
	"github.com/sjawhar/envoy/internal/testcleanup"
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnPatch(issue, name string, fields map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPatch, target: "/api/v1/issues/" + issue, body: fields}
}

func turnsOnFields(t *testing.T, process *turnProcess) turnScene {
	busy := turnIssue(t, process.handler, "TEST", "Busy", "").Key
	return turnScene{
		holds: turnPatch(busy, "the title that holds the issue", map[string]any{"title": "Held"}),
		wait: turnRequests(turnWriters, func(i int) turnRequest {
			title := fmt.Sprintf("Title %d", i)
			return turnPatch(busy, title, map[string]any{"title": title})
		}),
	}
}

func turnsOnBlockers(t *testing.T, process *turnProcess) turnScene {
	blocker := turnIssue(t, process.handler, "TEST", "Blocker", "").Key
	waitFor := func(name string) turnRequest {
		return turnPatch(turnIssue(t, process.handler, "TEST", name, "").Key, name, map[string]any{"blocked_by": []string{blocker}})
	}
	return turnScene{
		holds: waitFor("the blocker that holds the project's dependencies"),
		wait:  turnRequests(turnWriters, func(i int) turnRequest { return waitFor(fmt.Sprintf("blocker %d", i)) }),
	}
}

func TestWritersOfTwoIssuesFinishWhicheverIssueIsFreedFirst(t *testing.T) {
	t.Parallel()
	for freed := range 2 {
		t.Run(fmt.Sprintf("issue %d first", freed+1), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			processes := []*turnProcess{
				newTurnProcess(t, database, "turn-one", turnPoolSize), newTurnProcess(t, database, "turn-two", turnPoolSize),
			}
			var issues [2]string
			var holds [2]*lockstep.Hold
			for index, project := range []string{"AA", "BB"} {
				turnProject(t, processes[0].handler, project)
				issues[index] = turnIssue(t, processes[0].handler, project, "Card of "+project, "").Key
			}
			for index, issue := range issues {
				holds[index] = apitest.HoldIssueElsewhere(t, database, issue)
			}
			var waiting []*turnCall
			for _, process := range processes {
				sent := process.sendAll(t, turnRequests(turnWriters, func(i int) turnRequest {
					moved, neighbour := issues[i%2], issues[1-i%2]
					return turnPatch(moved, fmt.Sprintf("%s's move %d, of %s after %s", process.application, i, moved, neighbour), apitest.CrossRankPlace(neighbour, ""))
				}))
				count := process.awaitPlaces(t, "each move of "+process.application+" to wait somewhere", sent...)
				if count.AtLock > 1 || count.ForConnection != 0 || count.AtLock+count.InMemory != len(sent) {
					t.Errorf("of %d moves of %s, %s; want at most one at a lock, and the others in memory",
						len(sent), process.application, count)
				}
				waiting = append(waiting, sent...)
			}
			holds[freed].Release()
			holds[1-freed].Release()
			requireTurnsSucceed(t, waiting...)
		})
	}
}

func TestAStatusWriteThatWaitedLocksTheParentItsIssueGotMeanwhile(t *testing.T) {
	t.Parallel()
	status := map[string]any{"status": "in_progress"}
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
	for _, test := range []struct {
		name  string
		write func(issue, name string, status map[string]any) turnRequest
	}{{"field", turnPatch}, {"status change", turnStatusChange}, {"state", turnState}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			before, after := turnIssue(t, process.handler, "TEST", "Parent before", "").Key, turnIssue(t, process.handler, "TEST", "Parent after", "").Key
			child := turnIssue(t, process.handler, "TEST", "Child", "").Key
			requireTurnsSucceed(t, process.send(t, turnPatch(child, "the first parent", map[string]any{"parent": before})))

			moves := process.sendHeld(t, turnPatch(child, "the move to another parent", map[string]any{"parent": after}))
			hold := &commitHold{reached: make(chan struct{}), let: make(chan struct{})}
			process.holds = append(process.holds, hold)
			changes := process.start(t, &turnCall{turnRequest: test.write(child, "the status write", status), holds: hold})
			if place := process.awaitPlaces(t, "the status write to wait for the move", changes); place.InMemory != 1 {
				t.Errorf("while its issue moves to another parent, the status write is not in memory: %s", place)
			}
			moves.holds.release()
			testwait.Receive(t, "the status write to come to its commit", hold.reached)
			comments := process.send(t, turnComment(after, "a comment on the new parent"))
			if place := process.awaitPlaces(t, "the comment to answer or to wait", comments); place.InMemory != 1 {
				t.Errorf("a comment on %s does not wait for the status write of its child %s: %s", after, child, place)
			}
			hold.release()
			requireTurnsSucceed(t, moves, changes, comments)
			for parent, want := range map[string]int{before: 0, after: 1} {
				var told int
				if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from events where issue_key = $1 and type = $2`,
					parent, contracts.DispatchChildStatus).Scan(&told); err != nil {
					t.Fatalf("read the events of %s: %v", parent, err)
				}
				if told != want {
					t.Errorf("%s has %d events of its child's status, want %d", parent, told, want)
				}
			}
		})
	}
=======
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	before, after := turnIssue(t, process.handler, "TEST", "Parent before", "").Key, turnIssue(t, process.handler, "TEST", "Parent after", "").Key
	child := turnIssue(t, process.handler, "TEST", "Child", "").Key
	requireTurnsSucceed(t, process.send(t, turnPatch(child, "the first parent", map[string]any{"parent": before})))

	moves := process.sendHeld(t, turnPatch(child, "the move to another parent", map[string]any{"parent": after}))
	hold := &commitHold{reached: make(chan struct{}), let: make(chan struct{})}
	process.holds = append(process.holds, hold)
	changes := process.start(t, &turnCall{turnRequest: turnPatch(child, "the status write", status), holds: hold})
	if place := process.awaitPlaces(t, "the status write to wait for the move", changes); place.InMemory != 1 {
		t.Errorf("while its issue moves to another parent, the status write is not in memory: %s", place)
	}
	moves.holds.release()
	testwait.Receive(t, "the status write to come to its commit", hold.reached)
	comments := process.send(t, turnComment(after, "a comment on the new parent"))
	if place := process.awaitPlaces(t, "the comment to answer or to wait", comments); place.InMemory != 1 {
		t.Errorf("a comment on %s does not wait for the status write of its child %s: %s", after, child, place)
	}
	hold.release()
	requireTurnsSucceed(t, moves, changes, comments)
	for parent, want := range map[string]int{before: 0, after: 1} {
		var told int
		if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from events where issue_key = $1 and type = $2`,
			parent, contracts.DispatchChildStatus).Scan(&told); err != nil {
			t.Fatalf("read the events of %s: %v", parent, err)
		}
		if told != want {
			t.Errorf("%s has %d events of its child's status, want %d", parent, told, want)
		}
	}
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
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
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
	return apitest.ReadIssue(t, s.process.handler, key, "alice")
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
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s := waitedIssue{process: newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)}
			turnProject(t, s.process.handler, "TEST")
			s.issue, s.other = turnIssue(t, s.process.handler, "TEST", "The issue", "").Key, turnIssue(t, s.process.handler, "TEST", "The other", "").Key
			write := test.write(t, s)
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
			release := storetest.HoldInTurn(t, s.process.store, test.behind(s))
=======
			release := s.process.holdOwner(t, test.behind(s))
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
			call := s.process.send(t, write)
			if place := s.process.awaitPlaces(t, "the write to answer or to wait", call); place.InMemory != 1 {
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
<<<<<<< 61c6a7d51cdbfd49bcff0a13d241a4f82b327cae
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
			release := storetest.HoldInTurn(t, process.store, store.IssueOwner(child))
			write := process.send(t, test.write(child, "the status write", map[string]any{"status": "in_progress"}))
			for _, parent := range parents[1:] {
				if place := process.awaitPlaces(t, "the status write to answer or to wait", write); place.InMemory != 1 {
					t.Fatalf("the status write is not in memory before the child's move under %s: %s", parent, place)
				}
				next := storetest.HoldInTurn(t, process.store, store.IssueOwner(parent))
				moveUnder(parent)
				process.observer.forgetWait(write)
				release()
				release = next
			}
			if place := process.awaitPlaces(t, "the status write to wait for the last parent", write); place.InMemory != 1 {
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
=======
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
	write := process.send(t, turnPatch(child, "the status write", map[string]any{"status": "in_progress"}))
	for _, parent := range parents[1:] {
		if place := process.awaitPlaces(t, "the status write to answer or to wait", write); place.InMemory != 1 {
			t.Fatalf("the status write is not in memory before the child's move under %s: %s", parent, place)
		}
		next := process.holdOwner(t, store.IssueOwner(parent))
		moveUnder(parent)
		process.observer.forgetWait(write)
		release()
		release = next
	}
	if place := process.awaitPlaces(t, "the status write to wait for the last parent", write); place.InMemory != 1 {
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
>>>>>>> 9f814f820cc30fe27817c9fcb79bb6be42e9d7c8
	}
}
