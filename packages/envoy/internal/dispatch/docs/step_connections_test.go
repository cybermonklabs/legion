package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stepConnections = 2

func stepProcess(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 5 * stepConnections })
}

func requireFewConnectionsAtEachIssue(t *testing.T, database, process *store.Store, what string, issues []string, run func() error) {
	t.Helper()
	holds := make([]*lockstep.Hold, len(issues))
	for index, issue := range issues {
		holds[index] = lockstep.HoldOwner(t, storetest.SecondProcess(t, database),
			&lockstep.Hold{Name: "the lock of " + issue + " in another process", Step: lockstep.StepOwner}, store.IssueOwner(issue))
	}
	ended := make(chan error, 1)
	go func() { ended <- run() }()
	for len(holds) > 0 {
		at := testwait.Until(t, what+" to wait for one of "+lockstep.HoldNames(holds), func() (int, bool) {
			select {
			case err := <-ended:
				t.Fatalf("%s ended (%v) and never waited for %s", what, err, lockstep.HoldNames(holds))
			default:
			}
			at := slices.IndexFunc(holds, func(hold *lockstep.Hold) bool {
				waiting, err := storetest.LockWaiters(testwait.ReadingContext(t), hold.Tx)
				if err != nil {
					t.Fatal(err)
				}
				return waiting > 0
			})
			return at, at >= 0
		})
		if kept := process.Pool.Stat().AcquiredConns(); kept > stepConnections {
			t.Errorf("%s keeps %d connections while it waits for %s, want at most %d", what, kept, holds[at].Name, stepConnections)
		}
		holds[at].Release()
		holds = slices.Delete(holds, at, at+1)
	}
	if err := testwait.Receive(t, what+" to end once each issue is free", ended); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func TestTheBlockIndexKeepsAtMostTwoConnectionsWhileItWaitsForTheIssuesOfAPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := stepProcess(t, database)
	service := blockIndexServiceOn(t, process)
	_, asked := seedUnmarkedAsk(t, database, "ASKED")
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	issues := []string{"CORE-1", "CORE-2", asked}
	comments := make([]string, len(issues))
	for index, issue := range issues {
		comments[index], _ = commentOnAsThePreviousRelease(t, database, issue, model.Actor{Kind: "user", ID: "Bob"}, "", "A remark that names no node.")
	}
	if _, err := service.blockIndexHorizon().Await(testwait.Context(t)); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}

	requireFewConnectionsAtEachIssue(t, database, process, "the block index's tick", issues, func() error {
		_, err := service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{}, liveAheadDocuments{})
		return err
	})

	for index, comment := range comments {
		if !commentNamesItsNode(t, database, comment) {
			t.Errorf("the comment of %s names no node after the tick", issues[index])
		}
	}
}

func TestTheDecisionStepKeepsAtMostTwoConnectionsWhileItWaitsForIssues(t *testing.T) {
	t.Parallel()
	const question = "# Spec\n\n:::ask{#q-kept urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	first := newRestoreIssue(t, question)
	restored := []*restoreIssue{first, first.another(2, question)}
	var issues []string
	for _, issue := range restored {
		issue.answer(issue.spec, "q-kept", "The base release.")
		issue.replace(issue.spec, "# Spec\n\nThe corpus.\n")
		issues = append(issues, issue.key)
	}
	database := first.database
	answered := map[string]int64{}
	for index := range 3 {
		ask, issue := seedCatchUpAsk(t, database, fmt.Sprintf("CATCH%c", 'A'+index))
		answered[ask] = answerAsThePreviousBuild(t, database, issue, ask, "Ship")
		issues = append(issues, issue)
	}
	unmarked := make([]string, 2)
	for index := range unmarked {
		ask, issue := seedUnmarkedAsk(t, database, fmt.Sprintf("OWED%c", 'A'+index))
		unmarked[index], issues = ask, append(issues, issue)
	}
	process := stepProcess(t, database)
	documents := newTestServiceOn(t, process)
	documents.settle = time.Hour
	step := NewDecisionStep(process, catchUpCommit, nil)
	step.UseDocuments(documents)

	requireFewConnectionsAtEachIssue(t, database, process, "the decision step's tick", issues, func() error {
		return step.Tick(context.Background())
	})

	for _, ask := range unmarked {
		if !askMarked(t, database, ask) {
			t.Errorf("ask %s names no node after the tick's first phase", ask)
		}
	}
	for ask, event := range answered {
		if state, cause := newestAnswerState(t, database, ask); state != asks.StateAnswered || cause != event {
			t.Errorf("ask %s holds answer_state %q under event %d after the tick's second phase, want answered under %d", ask, state, cause, event)
		}
	}
	for _, issue := range restored {
		if spec := issue.latest(issue.spec); !strings.Contains(spec, "#q-kept urgency=") {
			t.Errorf("the tick's third phase restored no ask on %s:\n%s", issue.key, spec)
		}
	}
}
