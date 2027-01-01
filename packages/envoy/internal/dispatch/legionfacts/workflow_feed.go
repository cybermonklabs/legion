package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// WorkflowSignals is the workflow feed of one process (Deps.Workflow): the issues whose plans or
// runs a write signalled since the last pass took them, and whether the next pass owes the compare
// of every stored row's plan_tuples and run_tuples with the counts of its plans' and its runs'
// tuples now. A plan is an input of a row, since the computation orders an issue's phases by its
// plans (metrics' Issue.phaseLine), and so is a run of a step of a role the issue's plan defines,
// which starts that step and can send the issue back (metrics' Issue.Runs). Neither write
// (workflowstore.PutPlan, workflowstore.PutStep) appends an event, so none of the three cursor
// feeds names it. Each write signals the number of a tuple it appended at its commit, a plan's on
// workflowstore.PlansChannel and a run's on workflowstore.RunsChannel; the process's listener hub
// hands the payload to signalled, which adds it to the set and wakes the loop; and the next pass
// takes the set (take), reads the issues it stands for (workflowstore.IssuesOfSignals) and computes
// each as it computes an event's issue, with the issues above and below it (rowsToCompute).
//
// Postgres sends a notification only to a connection that listens, so a write that commits while
// the hub has no connection reaches nobody. A new WorkflowSignals therefore owes the compare,
// which is the consumer's start, and so does each connection of the hub's listener (connected,
// pglisten.Hub.OnConnected): the pass then reads, for each project it computes narrowly, the
// stored rows whose plan_tuples or run_tuples differs from the count now (workflowMoved), and
// computes each. A plan's or a run's tuples are never deleted or rewritten and every write that
// moves one appends one (workflowstore.PlanTuplesOf, workflowstore.RunTuplesOf), so each count
// tells a row that read every plan and run write of its issue from one that missed a write,
// whichever order two writes committed in, where a cursor over the tuples' sequence would pass a
// tuple whose writer commits later.
//
// signalled and connected run on the hub's goroutine, which must not wait, and take the mutex
// alone. A nil WorkflowSignals is no workflow feed: it holds no signal, owes no compare and never
// wakes the loop, which is how a rig that calls a pass itself runs it.
type WorkflowSignals struct {
	mu      sync.Mutex
	signals map[string]bool
	compare bool
	wake    chan struct{}
}

// ListenForWorkflow registers the workflow feed on hub, the process's listener hub, and answers
// the WorkflowSignals that Deps.Workflow takes: hub calls signalled with the payload of each plan
// write on workflowstore.PlansChannel and of each run write on workflowstore.RunsChannel, and
// connected after each LISTEN that succeeds. hub must not be running yet (pglisten.Hub takes no
// registration once Run starts).
func ListenForWorkflow(hub *pglisten.Hub) *WorkflowSignals {
	feed := &WorkflowSignals{signals: map[string]bool{}, compare: true, wake: make(chan struct{}, 1)}
	hub.Handle(workflowstore.PlansChannel, feed.signalled)
	hub.Handle(workflowstore.RunsChannel, feed.signalled)
	hub.OnConnected(feed.connected)
	return feed
}

// signalled adds the payload a plan or run write signalled to the set the next pass takes, and
// wakes the loop.
func (w *WorkflowSignals) signalled(payload string) {
	w.mu.Lock()
	w.signals[payload] = true
	w.mu.Unlock()
	w.signal()
}

// connected owes the next pass the compare, since a plan or run write that committed while the
// hub had no connection signalled nobody, and wakes the loop.
func (w *WorkflowSignals) connected() {
	w.mu.Lock()
	w.compare = true
	w.mu.Unlock()
	w.signal()
}

// signal wakes the loop without waiting: a wake already buffered says the same.
func (w *WorkflowSignals) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// wakes is the loop's wake of the feed, nil for no feed.
func (w *WorkflowSignals) wakes() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.wake
}

// workflowWork is what one page took of the workflow feed: what the writes of plans and runs
// signalled, and whether the page compares every stored row's plan_tuples and run_tuples with
// their counts now.
type workflowWork struct {
	signals []string
	compare bool
}

// take answers what the feed holds and empties it, so what a write signals while the page runs
// waits for the next pass. The page that carries the work no cursor feed names takes it (readPage).
func (w *WorkflowSignals) take() workflowWork {
	if w == nil {
		return workflowWork{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	work := workflowWork{signals: slices.Sorted(maps.Keys(w.signals)), compare: w.compare}
	clear(w.signals)
	w.compare = false
	return work
}

// pending is whether the feed holds a signal or owes the compare, which the next pass that takes it
// computes: a pass that would take something is never idle (idlePass). What a write signals after
// this answer wakes the loop again (signal), and the pass that wake earns takes it.
func (w *WorkflowSignals) pending() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.signals) > 0 || w.compare
}

// restore gives the feed back what a page took and wrote nothing for, a page that failed or met a
// reset of the logs, so the next pass computes those issues and makes that compare.
func (w *WorkflowSignals) restore(work workflowWork) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, payload := range work.signals {
		w.signals[payload] = true
	}
	w.compare = w.compare || work.compare
}

// workflowIssues is the issues the workflow feed names to a page, by project, as the touches a
// feed's row makes: each issue the page's signals stand for, with its project, and, where the
// page owes the compare, each stored row of every project it computes narrowly whose plan_tuples
// or run_tuples differs from its count now (workflowMoved). A project the page reads whole
// computes every row already, both counts included, so it is not compared. A signal that stands
// for no issue names nothing.
func workflowIssues(ctx context.Context, q store.Queryer, work workflowWork, projects map[string]projectStanding) ([]touch, error) {
	touches := []touch{}
	issues, err := workflowstore.IssuesOfSignals(ctx, q, work.signals)
	if err != nil {
		return nil, err
	}
	if len(issues) > 0 {
		rows, err := q.Query(ctx, `select project_key, key from issues where key = any($1)`, issues)
		if err != nil {
			return nil, fmt.Errorf("read the projects of the issues whose plans or runs moved: %w", err)
		}
		var touched touch
		if _, err := pgx.ForEachRow(rows, []any{&touched.project, &touched.issue}, func() error {
			touches = append(touches, touched)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the projects of the issues whose plans or runs moved: %w", err)
		}
	}
	if !work.compare {
		return touches, nil
	}
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		if projects[project].whole {
			continue
		}
		keys, err := workflowMoved(ctx, q, project)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			touches = append(touches, touch{project: project, issue: key})
		}
	}
	return touches, nil
}

// workflowMoved is the issue of every stored row of project whose plan_tuples differs from the
// count of the tuples of its plans now, or whose run_tuples differs from the count of the tuples
// of its runs now, in one statement (workflowMovedQuery): the rows a plan or run write left behind
// whose signal the workflow feed never heard. It reads the project's rows by the primary key and
// the tuples of each row's plans and runs through the indexes of workflowstore.PlanTuplesOf and
// workflowstore.RunTuplesOf, and a pass makes it at the consumer's start and after each connection
// of its listener alone.
func workflowMoved(ctx context.Context, q store.Queryer, project string) ([]string, error) {
	rows, err := q.Query(ctx, workflowMovedQuery, project)
	if err != nil {
		return nil, fmt.Errorf("compare the plans and runs of %s's stored rows: %w", project, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("compare the plans and runs of %s's stored rows: %w", project, err)
	}
	return keys, nil
}

var workflowMovedQuery = `
	select fact.issue_key from issue_facts fact
	where fact.project_key = $1
		and (fact.plan_tuples <> ` + workflowstore.PlanTuplesOf("fact.issue_key") + `
			or fact.run_tuples <> ` + workflowstore.RunTuplesOf("fact.issue_key") + `)`
