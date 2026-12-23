package legionfacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/pglisten"
)

type WorkflowSignals struct {
	mu      sync.Mutex
	keys    map[string]bool
	compare bool
	wake    chan struct{}
}

func ListenForWorkflow(hub *pglisten.Hub) *WorkflowSignals {
	feed := &WorkflowSignals{keys: map[string]bool{}, compare: true, wake: make(chan struct{}, 1)}
	hub.Handle(workflowstore.PlansChannel, feed.signalled)
	hub.Handle(workflowstore.RunsChannel, feed.signalled)
	hub.OnConnected(feed.connected)
	return feed
}

func (w *WorkflowSignals) signalled(key string) {
	w.mu.Lock()
	w.keys[key] = true
	w.mu.Unlock()
	w.signal()
}

func (w *WorkflowSignals) connected() {
	w.mu.Lock()
	w.compare = true
	w.mu.Unlock()
	w.signal()
}

func (w *WorkflowSignals) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *WorkflowSignals) wakes() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.wake
}

type workflowWork struct {
	keys    []string
	compare bool
}

func (w *WorkflowSignals) take() workflowWork {
	if w == nil {
		return workflowWork{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	work := workflowWork{keys: slices.Sorted(maps.Keys(w.keys)), compare: w.compare}
	clear(w.keys)
	w.compare = false
	return work
}

func (w *WorkflowSignals) pending() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.keys) > 0 || w.compare
}

func (w *WorkflowSignals) restore(work workflowWork) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, key := range work.keys {
		w.keys[key] = true
	}
	w.compare = w.compare || work.compare
}

func workflowIssues(ctx context.Context, q store.Queryer, work workflowWork, projects map[string]projectStanding) ([]touch, error) {
	touches := []touch{}
	if len(work.keys) > 0 {
		rows, err := q.Query(ctx, `select project_key, key from issues where key = any($1)`, work.keys)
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
