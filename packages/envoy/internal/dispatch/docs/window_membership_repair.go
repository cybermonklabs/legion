package docs

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// kept for one release: window-membership-repair
const (
	windowMembershipTickBudget    = blockIndexStep / 4
	windowMembershipSeedBatchMost = 5000
)

// WindowMembershipRepair is what one caller of ReconcileWindowMembership keeps between its steps.
//
// kept for one release: window-membership-repair
type WindowMembershipRepair struct {
	barrier refs.WindowMembershipBarrier
	size    int
	seeded  bool
	done    bool
	next    int
	after   [4]string
}

// kept for one release: window-membership-repair
const (
	refusedLiveText     lastingRefusal = "the live text is not the latest version, and no settlement makes a version of it"
	refusedRetiredIndex lastingRefusal = "the retired document has blocks, but no row says of which version"
)

// ReconcileWindowMembership runs the block-index worker's bounded inherited-membership pass.
// It runs after ordinary indexing and windows, so repair cannot hold back newly written text.
// Each step first asks for a page of owners, also once all are listed: that call opens a repair that a
// release before this one ended, and a closed repair refuses what the step decides.
// It answers true where the next step should follow at once: owners are still to be listed, or this
// step settled one or stored why it never can be.
//
// kept for one release: window-membership-repair
func (s *Service) ReconcileWindowMembership(ctx context.Context, state *WindowMembershipRepair) (bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	if state.done {
		return false, nil
	}
	started := time.Now()
	drained, err := refs.DrainWindowMembershipWriters(ctx, s.store.Pool, &state.barrier, s.log())
	if err != nil || !drained {
		return false, err
	}
	if state.size == 0 {
		state.size = 1
	}
	for first := true; first || !state.seeded && time.Since(started) < windowMembershipTickBudget/2; first = false {
		batch, err := refs.SeedWindowMembershipBatch(ctx, s.store.Pool, state.size)
		if err != nil {
			state.size = 1
			return false, err
		}
		state.seeded, state.done = batch.Seeded, batch.Done
		if state.done {
			return false, nil
		}
		state.size = store.NextTimedBatch(state.size, windowMembershipSeedBatchMost, batch.Held,
			store.BM25CountsFillBatchTarget, batch.NewKind)
	}
	if !state.seeded {
		return true, nil
	}
	progress := false
	for range refs.WindowMembershipRepairKinds {
		if time.Since(started) >= windowMembershipTickBudget {
			return progress, nil
		}
		at := state.next
		state.next = (at + 1) % len(refs.WindowMembershipRepairKinds)
		kind := refs.WindowMembershipRepairKinds[at]
		ids, err := refs.WindowMembershipOwners(ctx, s.store.Pool, kind, state.after[at], blockIndexItemBatch)
		if err != nil {
			return false, err
		}
		for _, id := range ids {
			settled, err := s.repairWindowOwner(ctx, kind, id)
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			var refusal lastingRefusal
			switch {
			case errors.As(err, &refusal):
				settled = true
				s.log().Warn("dispatch: window membership repair keeps the block IDs an owner's windows have", "kind", kind, "id", id, "reason", refusal.Error(), "error", LoggedError(err))
			case err != nil:
				s.log().Warn("dispatch: window membership repair left an owner owed", "kind", kind, "id", id, "error", LoggedError(err))
			case !settled:
				s.log().Info("dispatch: window membership repair waits for an owner's index, settlement or open room", "kind", kind, "id", id)
			}
			progress = progress || settled
			state.after[at] = id
			if time.Since(started) >= windowMembershipTickBudget {
				return progress, nil
			}
		}
		if len(ids) < blockIndexItemBatch {
			state.after[at] = ""
		}
	}
	state.done, err = refs.CompleteWindowMembership(ctx, s.store.Pool)
	if err != nil {
		return false, err
	}
	return !state.done && progress, nil
}

// kept for one release: window-membership-repair
func (s *Service) repairWindowOwner(ctx context.Context, kind, id string) (bool, error) {
	if kind == "document" {
		return s.repairDocumentWindowMembership(ctx, id)
	}
	schema := pmdoc.ServedSchema()
	tx, err := s.beginWindows(ctx, refs.WindowMembershipSettings, func(ctx context.Context, tx pgx.Tx) error {
		if kind == string(refs.ItemMessage) {
			return nil
		}
		_, _, err := refs.LockItemOwner(ctx, tx, refs.ItemKind(kind), id)
		return err
	})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	settled, err := refs.RepairItemWindowMembership(ctx, tx, refs.ItemKind(kind), id)
	if err != nil {
		return false, err
	}
	if s.overtaken(id, schema) {
		return false, nil
	}
	return settled, tx.Commit(ctx)
}

// kept for one release: window-membership-repair
func (s *Service) repairDocumentWindowMembership(ctx context.Context, id string) (bool, error) {
	source, err := s.lockWindowSource(ctx, id, refs.WindowMembershipSettings, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = source.tx.Rollback(ctx) }()
	settle := func() (bool, error) {
		if err := refs.SettleWindowMembership(ctx, source.tx, "document", id); err != nil {
			return false, err
		}
		if s.overtaken(id, source.schema) {
			return false, nil
		}
		return true, source.tx.Commit(ctx)
	}
	if source.windowless {
		return settle()
	}
	if source.replaced {
		return false, nil
	}
	refuse := func(cause error) (bool, error) {
		var reason lastingRefusal
		errors.As(cause, &reason)
		if err := refs.RefuseWindowMembership(ctx, source.tx, "document", id, reason.Error()); err != nil {
			return false, err
		}
		if s.overtaken(id, source.schema) {
			return false, nil
		}
		if err := source.tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, cause
	}
	stray, unnamed := source.readable && source.judged == liveIsStray, source.judged == liveIsUnnamed
	cause := source.text.err
	if cause != nil && !errors.As(cause, new(lastingRefusal)) {
		return false, cause
	}
	if !source.owner.Retired && !source.current() {
		if !source.readable {
			return refuse(errors.Join(refusedLoad, source.readErr))
		}
		if err := oweDocumentIndex(ctx, source.tx, id, s.markingRule); err != nil {
			return false, err
		}
		if stray {
			return refuse(refusedLiveText)
		}
		return false, source.tx.Commit(ctx)
	}
	switch {
	case !source.known && len(source.rows) == 0:
		return settle()
	case !source.known:
		return refuse(refusedRetiredIndex)
	case source.readable && source.settling && (unnamed || cause != nil && !source.owner.Retired), cause != nil && source.judged == liveIsHeldByRoom:
		return false, nil
	case cause != nil:
		return refuse(cause)
	}
	if stands, err := s.writeSourceWindows(ctx, &source, id, refs.WindowMembershipSettings); err != nil || !stands {
		return false, err
	}
	return settle()
}
