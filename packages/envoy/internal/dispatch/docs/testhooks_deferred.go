package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The deferred-write faults let a test leave one step of the typed-node pass out of a document's
// next write above the deferral bound on this process (indexDeferredVersion): that write takes the
// fault armed for the document, so it reaches one write and no other. The stray-serves fault
// (FaultStrayServes) has the process's next block-index pass of the document state one relation
// the version does not hold (indexOwedDocument), which that pass takes. A service built without
// Deps.TestHooks arms neither, and every write and every pass runs whole.

var (
	// ErrDeferredWriteFault refuses a fault no write or pass answers to.
	ErrDeferredWriteFault = errors.New("unknown deferred-write fault")
	// ErrDeferredWriteFaultArmed refuses a fault for a document whose next write or pass that the
	// fault reaches holds one already.
	ErrDeferredWriteFaultArmed = errors.New("a fault is already armed for the document's next write or pass that it reaches")
)

// DeferredWriteFault names the step of the typed-node pass a test leaves out of a document's next
// write above the deferral bound, or the relation a test has the document's next block-index pass
// state beside its own (FaultStrayServes).
type DeferredWriteFault string

const (
	// FaultDropAuthoredPass leaves out the requirements, checks and plan tasks altogether: the
	// write states its decisions and readings alone (refs.PlanDecisionNodes with no
	// refs.AuthoredVersion).
	FaultDropAuthoredPass DeferredWriteFault = "drop-authored-pass"
	// FaultOmitAncestors leaves out the blocks their placement climbs through
	// (refs.AuthoredOmissions.Ancestors).
	FaultOmitAncestors DeferredWriteFault = "omit-ancestors"
	// FaultKeepRemoved leaves out all the write states of the typed blocks the version removed
	// (refs.AuthoredOmissions.Removal).
	FaultKeepRemoved DeferredWriteFault = "keep-removed"
	// FaultKeepGonePointers leaves out the retraction of the pointer tuples at each block the
	// version removed (refs.AuthoredOmissions.GonePointers).
	FaultKeepGonePointers DeferredWriteFault = "keep-gone-pointers"
	// FaultStrayServes has the process's next block-index pass of the document (indexOwedDocument)
	// state, beside what it indexes, one relation the version does not hold, a serves from the
	// version's first paragraph to its first requirement, with the block_refs row that projects it
	// (strayServesForTest). The census, which holds each row to the tuple it projects, finds
	// nothing wrong with such a pair, so only a comparison with an earlier build's reconciliation
	// of the same version finds it.
	FaultStrayServes      DeferredWriteFault = "reconcile-stray-serves"
	FaultOmitNodeType     DeferredWriteFault = "omit-node-type"
	FaultOmitRank         DeferredWriteFault = "omit-rank"
	FaultOmitAncestorRank DeferredWriteFault = "omit-ancestor-rank"
	FaultWrongRank        DeferredWriteFault = "wrong-rank"
)

// DeferredWriteFaults is every fault ArmDeferredWriteFault arms, which the refusal of another
// names.
var DeferredWriteFaults = []DeferredWriteFault{
	FaultDropAuthoredPass, FaultOmitAncestors, FaultKeepRemoved, FaultKeepGonePointers, FaultStrayServes,
	FaultOmitNodeType, FaultOmitRank, FaultOmitAncestorRank, FaultWrongRank,
}

// ArmDeferredWriteFault makes the next write of artifactID on this process that leaves its blocks
// to the block-index reconciliation take fault, or, for FaultStrayServes, the process's next
// block-index pass of artifactID. Each write and each pass takes one fault at a time.
func (s *Service) ArmDeferredWriteFault(artifactID string, fault DeferredWriteFault) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if !slices.Contains(DeferredWriteFaults, fault) {
		return ErrDeferredWriteFault
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if fault == FaultStrayServes {
		if h.strayServes[artifactID] {
			return ErrDeferredWriteFaultArmed
		}
		h.strayServes[artifactID] = true
		return nil
	}
	if _, armed := h.faults[artifactID]; armed {
		return ErrDeferredWriteFaultArmed
	}
	h.faults[artifactID] = fault
	return nil
}

// takeFault takes the fault armed for artifactID's next write above the deferral bound, logging it
// to logger, the taking service's. A document no such fault is armed for and a service built
// without Deps.TestHooks answer "" and false.
func (h *testHooks) takeFault(logger *slog.Logger, artifactID string) (DeferredWriteFault, bool) {
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	fault, armed := h.faults[artifactID]
	delete(h.faults, artifactID)
	h.mu.Unlock()
	if armed {
		logTo(logger).Info("dispatch: test hook took a deferred-write fault", "room", artifactID, "fault", string(fault))
	}
	return fault, armed
}

// takeStrayServes takes FaultStrayServes where it is armed for artifactID's next block-index pass,
// logging it to logger, the taking service's, and reports whether it was. A service built without
// Deps.TestHooks answers false.
func (h *testHooks) takeStrayServes(logger *slog.Logger, artifactID string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	armed := h.strayServes[artifactID]
	delete(h.strayServes, artifactID)
	h.mu.Unlock()
	if armed {
		logTo(logger).Info("dispatch: test hook took a deferred-write fault", "room", artifactID, "fault", string(FaultStrayServes))
	}
	return armed
}

// takeDeferredWriteFault takes the fault armed for artifactID's write above the deferral bound
// (takeFault): the steps of the authored pass it leaves out, and whether it drops the pass
// altogether. A document no such fault is armed for and a service built without Deps.TestHooks
// answer the zero omissions and false.
func (h *testHooks) takeDeferredWriteFault(logger *slog.Logger, artifactID string) (refs.AuthoredOmissions, bool) {
	fault, armed := h.takeFault(logger, artifactID)
	if !armed {
		return refs.AuthoredOmissions{}, false
	}
	return refs.AuthoredOmissions{
		Ancestors:    fault == FaultOmitAncestors,
		Removal:      fault == FaultKeepRemoved,
		GonePointers: fault == FaultKeepGonePointers,
		NodeType:     fault == FaultOmitNodeType,
		Rank:         fault == FaultOmitRank,
		AncestorRank: fault == FaultOmitAncestorRank,
		WrongRank:    fault == FaultWrongRank,
	}, fault == FaultDropAuthoredPass
}

// strayServesForTest is what a block-index pass of version of artifactID, written at versionAt,
// states beside its own facts where FaultStrayServes is armed for the document (takeStrayServes,
// logged to logger): a serves from the first paragraph of blocks, the version's rendered blocks in
// document order, to their first requirement, asserted, dated at the version's time and signed by
// the version's writer, as the pass's own assertedLink states a pair's tuple; and the step that
// writes the block_refs row of that pair, naming the paragraph's node, which the pass queues after
// its own node write and before the stamp of the version's event (stampVersionEvent), so the row
// takes that event's source_seq as the tuple takes it as its legacy_source_seq. Where no fault is
// armed, or the version holds no paragraph or no requirement, it states nothing and the step
// writes nothing. Every read is tx's, in the pass's read phase.
func (h *testHooks) strayServesForTest(ctx context.Context, tx pgx.Tx, logger *slog.Logger, artifactID string, version int, versionAt time.Time, blocks []model.ArtifactBlock) ([]graphstore.UncausedTuple, func(*store.WriteBatch), error) {
	none := func(*store.WriteBatch) {}
	if !h.takeStrayServes(logger, artifactID) {
		return nil, none, nil
	}
	var paragraph, requirement string
	for _, block := range blocks {
		if paragraph == "" && block.Type == "paragraph" {
			paragraph = block.ID
		}
		if requirement == "" && block.Type == "requirement" {
			requirement = block.ID
		}
	}
	if paragraph == "" || requirement == "" {
		return nil, none, nil
	}
	record, err := indexedVersionOf(ctx, tx, artifactID, version)
	if err != nil {
		return nil, none, err
	}
	from, to := refs.BlockAddress(record.RefKey, paragraph), refs.BlockAddress(record.RefKey, requirement)
	stray := graphstore.UncausedTuple{Tuple: graphstore.Tuple{
		FromKind: refs.BlockNodeKind, FromID: from, Kind: "serves",
		ToKind: refs.BlockNodeKind, ToID: to, At: versionAt, Who: record.Writer, Asserted: true,
	}, LegacyFromCause: true}
	row := func(b *store.WriteBatch) {
		b.Queue(fmt.Sprintf("record the test hook's stray serves of version %d of %s", version, artifactID), `
			insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, to_types, created_version, created_at)
			values ($1::uuid, $2, $3, $4, $3, $4, $5, 'serves', array['requirement'], $6, $7)
		`, artifactID, paragraph, from, refs.BlockNodeKind, to, version, versionAt)
	}
	return []graphstore.UncausedTuple{stray}, row, nil
}
