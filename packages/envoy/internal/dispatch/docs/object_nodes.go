package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/poolguard"
)

// ObjectNodesLease names the lease one object pass runs under.
// The pass reads four tables and every document node to their end, so it must not hold BlockIndexLease, under which large documents wait for their index.
const ObjectNodesLease = "object-nodes"

const (
	objectPassBatches  = 4
	orphanedNodesSwept = 20
	objectPassInterval = 10 * time.Minute
)

// ObjectNodesTick is what one tick of the object pass did (ReconcileObjectNodes).
type ObjectNodesTick struct {
	ObjectNodes     int
	OrphansGone     int
	StaleLensesGone int
	// More says that the pass stopped at its bound with rows left.
	More bool
}

// RunObjectNodes gives the rows that another build wrote with no node their nodes, and states gone the nodes of the documents that one removed, until ctx ends.
// The passes run one at a time over all processes, and ten minutes apart while nothing owes one sooner.
// A nonzero interval, which only a test harness sets, is the wait after every tick.
func (s *Service) RunObjectNodes(ctx context.Context, leases duty.Leases, interval time.Duration) {
	runReconcileAfterEachPass(ctx, s.logger, leases, ObjectNodesLease, BlockIndexReconcileInterval, interval, duty.BetweenTicks{}, s.objectNodesTick)
}

func (s *Service) objectNodesTick(ctx context.Context) time.Duration {
	tick, err := s.ReconcileObjectNodes(ctx)
	if err != nil && ctx.Err() == nil {
		s.log().Error("dispatch: the object pass could not write the nodes of the rows another build wrote", "error", err)
	}
	if tick.ObjectNodes > 0 || tick.OrphansGone > 0 || tick.StaleLensesGone > 0 {
		s.log().Info("dispatch: object pass", "object_nodes", tick.ObjectNodes, "orphans_gone", tick.OrphansGone,
			"stale_lenses_gone", tick.StaleLensesGone)
	}
	if tick.More {
		return blockIndexStep
	}
	return BlockIndexReconcileInterval
}

type objectPassDebt struct {
	owed     bool
	build    bool
	recorded *time.Time
}

// ReconcileObjectNodes runs the object pass where this build owes it: while a process of another build serves, once a tick of the block index recorded the debt (object_nodes_owed_at), and ten minutes after the build's last pass ended.
// A debt recorded while the pass runs stays for the next one, because the pass may have read past its rows.
func (s *Service) ReconcileObjectNodes(ctx context.Context) (ObjectNodesTick, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	var tick ObjectNodesTick
	debt, err := s.readObjectPassDebt(ctx)
	if err != nil || !debt.owed {
		return tick, err
	}
	if err := s.writeObjectNodesAnotherBuildWrote(ctx, &tick); err != nil || tick.More || !debt.build {
		return tick, err
	}
	if _, err := s.store.Pool.Exec(ctx, `
		update block_index_event_cursors
		set object_nodes_finished_at = $2, object_nodes_owed_at = nullif(object_nodes_owed_at, $3::timestamptz)
		where build_commit = $1
	`, s.buildCommit, s.now(), debt.recorded); err != nil {
		return tick, fmt.Errorf("record the end of this build's object pass: %w", err)
	}
	return tick, nil
}

func (s *Service) readObjectPassDebt(ctx context.Context) (objectPassDebt, error) {
	live, err := processes.Live(ctx, s.store.Pool)
	if err != nil {
		return objectPassDebt{}, err
	}
	debt := objectPassDebt{owed: slices.ContainsFunc(live, func(process processes.Process) bool {
		return process.Commit != s.buildCommit
	})}
	var finished *time.Time
	switch err := s.store.Pool.QueryRow(ctx, `
		select object_nodes_owed_at, object_nodes_finished_at from block_index_event_cursors where build_commit = $1
	`, s.buildCommit).Scan(&debt.recorded, &finished); {
	case errors.Is(err, pgx.ErrNoRows):
		return debt, nil
	case err != nil:
		return objectPassDebt{}, fmt.Errorf("read this build's debt of the object pass: %w", err)
	}
	debt.build = true
	debt.owed = debt.owed || debt.recorded != nil || finished == nil || s.now().Sub(*finished) >= objectPassInterval
	return debt, nil
}

func (s *Service) writeObjectNodesAnotherBuildWrote(ctx context.Context, tick *ObjectNodesTick) error {
	pass, passErr := graphcensus.WriteOwedObjectNodes(ctx, s.store, objectPassBatches)
	tick.ObjectNodes = int(pass.Rows)
	if pass.Moved != nil {
		s.log().Error("dispatch: the object pass left rows whose node the store holds in another project", "error", pass.Moved)
	}
	failed := []error{passErr}
	orphaned, err := graphcensus.OrphanedDocumentNodes(ctx, s.store.Pool, orphanedNodesSwept+1)
	failed = append(failed, err)
	tick.More = pass.More || len(orphaned) > orphanedNodesSwept
	for _, ref := range orphaned[:min(len(orphaned), orphanedNodesSwept)] {
		switch err := graphcensus.StateOrphanedGone(ctx, s.store, ref); {
		case errors.Is(err, graphcensus.ErrNotOrphaned):
			s.log().Info("dispatch: the object pass left a document node it read as orphaned", "node", ref, "reason", err)
		case err != nil:
			failed = append(failed, fmt.Errorf("state the orphaned node of %s gone: %w", ref, err))
		default:
			tick.OrphansGone++
		}
	}
	if tick.StaleLensesGone, err = graphcensus.StateStaleLensesGone(ctx, s.store); err != nil {
		failed = append(failed, fmt.Errorf("state the stale lenses gone: %w", err))
	}
	return errors.Join(failed...)
}
