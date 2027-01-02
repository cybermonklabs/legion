//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAnIssueAtItsDocumentsHoldsUpNoOtherIssueOfItsProject(t *testing.T) {
	t.Parallel()
	closing, reopening := "a.issue_key = $1 and "+rows.RowOpenOf("a"), "a.issue_key = $1 and "+rows.RestorableOf("a")
	state := func(status string) func(*testing.T, *turnProcess, string) turnRequest {
		return func(_ *testing.T, _ *turnProcess, issue string) turnRequest {
			return turnState(issue, "the state route", map[string]any{"status": status})
		}
	}
	patch := func(fields map[string]any) func(*testing.T, *turnProcess, string) turnRequest {
		return func(_ *testing.T, _ *turnProcess, issue string) turnRequest {
			return turnPatch(issue, "the PATCH", fields)
		}
	}
	for _, test := range []struct {
		name   string
		closed bool
		write  func(t *testing.T, process *turnProcess, issue string) turnRequest
	}{
		{"a close by the state route", false, state("done")},
		{"a close by PATCH", false, patch(map[string]any{"status": "done"})},
		{"a reopen by the state route", true, state("todo")},
		{"a reopen by PATCH", true, patch(map[string]any{"status": "todo"})},
		{"a reopen by PATCH to the end of the board", true, patch(map[string]any{"status": "todo", "rank": map[string]any{}})},
		{"an undo that reopens the issue and gives its place on the board back", true, turnRankUndo},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			slow := turnIssue(t, process.handler, "TEST", "Slow", "").Key
			first, second := turnIssue(t, process.handler, "TEST", "First", "").Key, turnIssue(t, process.handler, "TEST", "Second", "").Key
			requireTurnsSucceed(t, process.send(t, turnAsk(slow, "its question")))
			at := closing
			if test.closed {
				requireTurnsSucceed(t, process.send(t, turnState(slow, "its close", map[string]any{"status": "done"})))
				at = reopening
			}
			held := process.sendHeldBefore(t, at, test.write(t, process, slow))
			when := "while " + test.name + " works on its documents"
			process.requireAnswered(t, process.send(t, turnState(first, "a close by the state route", map[string]any{"status": "done"})), when)
			process.requireAnswered(t, process.send(t, turnPatch(second, "a close by PATCH", map[string]any{"status": "done"})), when)
			process.requireAnswered(t, process.send(t, turnCreate("TEST", "A new issue", nil)), when)
			if held.answered() {
				t.Fatalf("%s did not wait at its documents: %s", test.name, held.answer())
			}
			held.holds.release()
			requireTurnsSucceed(t, held)
		})
	}
}

func turnRankUndo(t *testing.T, process *turnProcess, issue string) turnRequest {
	t.Helper()
	sequence, rank := int(apitest.CountRows(t, process.seen, `select last_seq from issues where key = $1`, issue)), "zz"
	request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo"}, "alice")
	undo := &core.GoingRouteMutation{Item: issue, Sequence: &sequence, Rank: &rank,
		Keep: func(context.Context, pgx.Tx, core.GoingKept) error { return nil }}
	return turnRequest{name: "the undo", request: request.WithContext(context.WithValue(request.Context(), core.GoingMutationKey{}, undo))}
}

func TestALinkThatCommitsBesideAWriteGetsItsProjectsOrderFromAnotherServer(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		write func(issue string) turnRequest
	}{
		{"a close by the state route", func(issue string) turnRequest {
			return turnState(issue, "the close", map[string]any{"status": "done"})
		}},
		{"a close by PATCH", func(issue string) turnRequest {
			return turnPatch(issue, "the close", map[string]any{"status": "done"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			for _, project := range []string{"TEST", "LINKED"} {
				turnProject(t, process.handler, project)
			}
			ranked := func(project, title, rank string) string {
				key := turnIssue(t, process.handler, project, title, "").Key
				apitest.SeedExec(t, process.seen, "the place of "+key, `update issues set status = 'todo', rank = $2 where key = $1`, key, rank)
				return key
			}
			waits, blocker := ranked("TEST", "Waits, and stands first", "a"), ranked("TEST", "Blocks it", "y")
			other, linked := ranked("LINKED", "Stands by its own rank", "m"), ranked("LINKED", "Blocks the blocker", "z")
			requireTurnsSucceed(t, process.send(t, turnPatch(waits, "the blocker", map[string]any{"blocked_by": []string{blocker}})))
			testserver.PublishRankOrders(t, process.seen)
			order := func(when string, want ...string) {
				t.Helper()
				testserver.PublishRankOrders(t, process.seen)
				published := apitest.RankOrderPublications(t, process.seen, "LINKED")
				if len(published) == 0 {
					t.Fatalf("%s, LINKED has no published order", when)
				}
				if newest := published[len(published)-1].Payload.RankOrder.Keys; !slices.Equal(newest, want) {
					t.Errorf("%s, the newest order of LINKED is %v, want %v", when, newest, want)
				}
			}

			held := process.sendHeldBefore(t, "insert into delivery_rank_order_writes", test.write(waits))
			process.requireAnswered(t, process.send(t, turnPatch(blocker, "the link", map[string]any{"blocked_by": []string{linked}})), "while "+test.name+" has read the orders that it moves")
			order("while the first issue is open", linked, other)
			held.holds.release()
			requireTurnsSucceed(t, held)
			order("once it has closed", other, linked)
			if left := apitest.CountRows(t, process.seen, `select count(*) from delivery_rank_order_writes`); left != 0 {
				t.Errorf("%d writes still wait for the publisher, want none", left)
			}
		})
	}
}
