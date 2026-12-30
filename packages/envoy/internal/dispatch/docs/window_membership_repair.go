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
)

const (
	windowMembershipTickBudget    = blockIndexStep / 4
	windowMembershipSeedBatchMost = 5000
)

// WindowMembershipRepair is what one caller of ReconcileWindowMembership keeps between its steps.
type WindowMembershipRepair struct {
	barrier refs.WindowMembershipBarrier
	size    int
	seeded  bool
	done    bool
	next    int
	after   [4]string
}

const (
	refusedRendering    = "a new rendering of the latest version differs from its stored text"
	refusedLiveText     = "the live text is not the latest version, and no settlement is pending"
	refusedLoad         = "the live document cannot be read, and its index holds blocks"
	refusedParse        = "the stored text of the latest version does not parse"
	refusedRetiredIndex = "the retired document has blocks and no indexed version"
)

var membershipTransaction = pgx.TxOptions{BeginQuery: `begin isolation level read committed; set local lock_timeout = '100ms'`}

type lastingRefusal string

func (r lastingRefusal) Error() string { return string(r) }

// ReconcileWindowMembership runs the block-index worker's bounded inherited-membership pass.
// It runs after ordinary indexing and windows, so repair cannot hold back newly written text.
// It answers true where the next step should follow at once: owners are still to be listed, or this
// step settled one or stored why it never can be.
func (s *Service) ReconcileWindowMembership(ctx context.Context, state *WindowMembershipRepair) (bool, error) {
	if state.done {
		return false, nil
	}
	started := time.Now()
	drained, err := refs.DrainWindowMembershipWriters(ctx, s.store.Pool, &state.barrier)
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
				if err := refs.RefuseWindowMembership(ctx, s.store.Pool, kind, id, refusal.Error()); err != nil {
					return false, err
				}
				settled = true
				s.log().Warn("dispatch: window membership repair keeps the block IDs an owner's windows have", "kind", kind, "id", id, "reason", refusal.Error())
			case err != nil:
				s.log().Warn("dispatch: window membership repair left an owner owed", "kind", kind, "id", id, "error", LoggedError(err))
			case !settled:
				s.log().Info("dispatch: window membership repair waits for an owner's block index", "kind", kind, "id", id)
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

func (s *Service) repairWindowOwner(ctx context.Context, kind, id string) (bool, error) {
	if kind == "document" {
		return s.repairDocumentWindowMembership(ctx, id)
	}
	tx, err := s.store.Pool.BeginTx(ctx, membershipTransaction)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	settled, err := refs.RepairItemWindowMembership(ctx, tx, refs.ItemKind(kind), id)
	if err != nil {
		return false, err
	}
	return settled, tx.Commit(ctx)
}

func (s *Service) repairDocumentWindowMembership(ctx context.Context, id string) (bool, error) {
	source, err := s.lockWindowSource(ctx, id, membershipTransaction)
	if err != nil {
		return false, err
	}
	tx := source.tx
	defer tx.Rollback(ctx)
	settle := func() (bool, error) {
		if err := refs.SettleWindowMembership(ctx, tx, "document", id); err != nil {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	if source.windowless {
		return settle()
	}
	if err := pmdoc.AdmitDeclared(source.declared, source.stored); err != nil {
		return false, newerContent(err)
	}
	if source.replaced {
		return false, nil
	}
	var indexed *int
	var known, settling bool
	if err := tx.QueryRow(ctx, `select b.version, b.artifact_id is not null,
		exists (select from doc_settlements_pending p where p.artifact_id = a.id)
		from artifacts a left join document_block_versions b on b.artifact_id = a.id
		where a.id = $1::uuid`, id).Scan(&indexed, &known, &settling); err != nil {
		return false, err
	}
	differs := source.readable && source.live != source.stored
	otherRendering := differs && holdsRendering(source.stored, source.renderer, source.declared, source.live)
	stranded := differs && !otherRendering && !settling
	if stranded {
		if replaced, err := documentReplaced(ctx, tx, id, source.read); err != nil || replaced {
			return false, err
		}
	}
	current := indexed != nil && *indexed == source.number
	if !source.owner.Retired && !current {
		if err := oweDocumentIndex(ctx, tx, id, s.markingRule); err != nil {
			return false, err
		}
		if err := tx.Commit(ctx); err != nil || !stranded {
			return false, err
		}
		return false, lastingRefusal(refusedLiveText)
	}
	rows, err := indexedBlocks(ctx, tx, id)
	if err != nil {
		return false, err
	}
	markdown, blocks := source.live, source.liveBlocks
	switch {
	case !known && len(rows) == 0:
		return settle()
	case !known:
		return false, lastingRefusal(refusedRetiredIndex)
	case !source.readable && current && len(rows) == 0:
		markdown, blocks = source.stored, nil
	case source.readErr != nil && len(rows) > 0:
		return false, lastingRefusal(refusedLoad)
	case source.readErr != nil:
		return false, source.readErr
	case source.live != source.stored && !otherRendering:
		markdown, blocks, err = closedVersionBlocks(source.stored, source.live, source.liveBlocks, rows)
		if err = documentSchemaError(err); errors.Is(err, ErrDocNewerContent) {
			return false, err
		}
		if err != nil {
			return false, lastingRefusal(refusedParse)
		}
	}
	if current || !source.readable {
		switch {
		case !otherRendering && strings.TrimSpace(markdown) != strings.TrimSpace(source.stored) &&
			!holdsRendering(source.stored, source.renderer, source.declared, markdown):
			return false, lastingRefusal(refusedRendering)
		case indexHolds(rows, markdown, blocks, otherRendering):
		case stranded:
			return false, lastingRefusal(refusedLiveText)
		case !current:
			return false, lastingRefusal(refusedRetiredIndex)
		default:
			return false, fmt.Errorf("document %s window membership could not be reconstructed at version %d", id, source.number)
		}
	}
	if err := refs.WriteDocumentWindows(ctx, tx, id, markdown, blocks); err != nil {
		return false, err
	}
	return settle()
}

func indexHolds(rows []indexedBlock, markdown string, blocks []pmdoc.BlockOffset, otherRendering bool) bool {
	held := make(map[string]indexedBlock, len(rows))
	for _, row := range rows {
		held[row.id] = row
	}
	seen := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		if seen[block.ID] || block.ID == "" || !text.Storable(block.ID) || len(block.ID) > text.MaxBlockIDBytes {
			continue
		}
		seen[block.ID] = true
		row, found := held[block.ID]
		if !found || row.typ != block.Type || !otherRendering && row.sum != refs.BlockTextSum(markdown[block.From:block.To]) {
			return false
		}
	}
	return len(seen) == len(rows)
}
