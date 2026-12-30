package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	windowMembershipTickBudget    = blockIndexStep / 4
	windowMembershipSeedBatchMost = 5000
)

type windowMembershipRepair struct {
	barrier store.WindowMembershipBarrier
	size    int
	seeded  bool
	done    bool
	next    int
	after   [4]string
}

// ReconcileWindowMembership runs the block-index worker's bounded inherited-membership pass.
// It runs after ordinary indexing and windows, so repair cannot hold back newly written text.
func (s *Service) ReconcileWindowMembership(ctx context.Context) (bool, error) {
	state := &s.windowMembership
	if state.done {
		return false, nil
	}
	started := time.Now()
	drained, err := store.DrainWindowMembershipWriters(ctx, s.store.Pool, &state.barrier)
	if err != nil || !drained {
		return false, err
	}
	if state.size == 0 {
		state.size = 1
	}
	for !state.seeded && time.Since(started) < windowMembershipTickBudget/2 {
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
	progress, full := false, !state.seeded
	for range refs.WindowMembershipRepairKinds {
		if time.Since(started) >= windowMembershipTickBudget {
			return true, nil
		}
		at := state.next
		state.next = (at + 1) % len(refs.WindowMembershipRepairKinds)
		kind := refs.WindowMembershipRepairKinds[at]
		limit := blockIndexItemBatch
		if kind == "document" {
			limit = blockIndexDocumentBatch
		}
		ids, err := refs.WindowMembershipOwners(ctx, s.store.Pool, kind, state.after[at], limit)
		if err != nil {
			return false, err
		}
		for _, id := range ids {
			settled, err := s.repairWindowOwner(ctx, kind, id)
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if err != nil {
				s.log().Warn("dispatch: window membership repair left an owner owed", "kind", kind, "id", id, "error", LoggedError(err))
			}
			progress = progress || settled
			state.after[at] = id
			if time.Since(started) >= windowMembershipTickBudget {
				return true, nil
			}
		}
		full = full || len(ids) == limit
		if len(ids) < limit {
			state.after[at] = ""
		}
	}
	if state.seeded {
		done, err := refs.CompleteWindowMembership(ctx, s.store.Pool)
		if err != nil {
			return false, err
		}
		state.done = done
	}
	return !state.done && (full || progress), nil
}

func (s *Service) repairWindowOwner(ctx context.Context, kind, id string) (bool, error) {
	if kind == "document" {
		return s.repairDocumentWindowMembership(ctx, id)
	}
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return false, err
	}
	settled, err := refs.RepairItemWindowMembership(ctx, tx, refs.ItemKind(kind), id)
	if err != nil {
		return false, err
	}
	return settled, tx.Commit(ctx)
}

func (s *Service) repairDocumentWindowMembership(ctx context.Context, id string) (bool, error) {
	switch retired, err := documentRetired(ctx, s.store.Pool, id); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return false, err
	case retired:
		if settled, err := s.settleRetiredUnindexedWindowMembership(ctx, id); err != nil || settled {
			return settled, err
		}
	}
	read, live, liveBlocks, hasState, readErr := s.stampedText(ctx, id)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	unreadable := errors.Is(readErr, ErrDocumentUnloadable) || errors.Is(readErr, ErrDocOutsideSchema)
	if readErr != nil && !unreadable {
		return false, readErr
	}
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return false, err
	}
	owner, _, err := lockArtifactOwner(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := refs.SettleWindowMembership(ctx, tx, "document", id); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	settle := func() (bool, error) {
		if err := refs.SettleWindowMembership(ctx, tx, "document", id); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	if owner.Retired {
		unindexed, err := refs.SettleUnindexedDocumentWindows(ctx, tx, id)
		if err != nil {
			return false, err
		}
		if unindexed {
			return settle()
		}
	}
	var stored string
	var number, declared int
	if err := tx.QueryRow(ctx, `select `+versions.TextOf("v")+`, v.number,
		coalesce(`+versions.SchemaVersionOf("v")+`, 0) from artifact_versions v
		where v.artifact_id = $1::uuid and `+versions.IsDocument("v")+`
		order by v.number desc limit 1`, id).Scan(&stored, &number, &declared); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return settle()
		}
		return false, err
	}
	if err := pmdoc.AdmitDeclared(declared, stored); err != nil {
		return false, newerContent(err)
	}
	var indexed *int
	err = tx.QueryRow(ctx, `select version from document_block_versions where artifact_id = $1::uuid`, id).Scan(&indexed)
	if errors.Is(err, pgx.ErrNoRows) {
		if owner.Retired {
			rows, err := indexedBlocks(ctx, tx, id)
			if err != nil {
				return false, err
			}
			if len(rows) == 0 {
				return settle()
			}
			return false, fmt.Errorf("retired document %s has blocks but no indexed version state", id)
		}
		if err := oweDocumentIndex(ctx, tx, id, s.markingRule); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	if !owner.Retired && (indexed == nil || *indexed != number) {
		if err := oweDocumentIndex(ctx, tx, id, s.markingRule); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	rows, err := indexedBlocks(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if unreadable || !hasState {
		if replaced, err := documentReplaced(ctx, tx, id, read); err != nil || replaced {
			return false, err
		}
	}
	markdown, blocks := live, liveBlocks
	if (unreadable || !hasState) && indexed != nil && *indexed == number && len(rows) == 0 {
		markdown, blocks = stored, nil
	} else {
		if readErr != nil {
			return false, readErr
		}
		if live != stored {
			markdown, blocks, err = closedVersionBlocks(stored, live, liveBlocks, rows)
		}
		if err != nil {
			return false, documentSchemaError(err)
		}
		if !owner.Retired || !hasState || indexed != nil && *indexed == number {
			byID := make(map[string]indexedBlock, len(rows))
			for _, row := range rows {
				byID[row.id] = row
			}
			seen := make(map[string]bool, len(blocks))
			matched := 0
			for _, block := range blocks {
				if seen[block.ID] || block.ID == "" || !text.Storable(block.ID) || len(block.ID) > text.MaxBlockIDBytes {
					continue
				}
				seen[block.ID] = true
				if row, held := byID[block.ID]; held && row.typ == block.Type &&
					row.sum == refs.BlockTextSum(markdown[block.From:block.To]) {
					matched++
				}
			}
			if matched != len(rows) || len(seen) != len(rows) || strings.TrimSpace(markdown) != strings.TrimSpace(stored) {
				return false, fmt.Errorf("document %s window membership could not be reconstructed at version %d", id, number)
			}
		}
	}
	if err := refs.WriteDocumentWindows(ctx, tx, id, markdown, blocks); err != nil {
		return false, err
	}
	return settle()
}

func (s *Service) settleRetiredUnindexedWindowMembership(ctx context.Context, id string) (bool, error) {
	tx, err := s.store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local lock_timeout = '100ms'`); err != nil {
		return false, err
	}
	owner, _, err := lockArtifactOwner(ctx, tx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if !owner.Retired {
			return false, nil
		}
		unindexed, err := refs.SettleUnindexedDocumentWindows(ctx, tx, id)
		if err != nil || !unindexed {
			return false, err
		}
	}
	if err := refs.SettleWindowMembership(ctx, tx, "document", id); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
