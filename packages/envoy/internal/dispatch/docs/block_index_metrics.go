package docs

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	blockIndexLeftCounter = "envoy_dispatch_block_index_left_total"
	blockIndexOwedSeconds = "envoy_dispatch_block_index_owed_seconds"
)

// Why a write left the index of its version to the pass.
const (
	leftLarge       = "large_document"
	leftMuchChanged = "many_changes"
	leftMuchMoved   = "many_moves"
	leftOwed        = "already_owed"
	leftUnrendered  = "unrendered"
)

const (
	leftByEdit       = "edit"
	leftByUpload     = "upload"
	leftBySettlement = "settlement"
)

func (part indexPart) write(settles bool) string {
	switch {
	case part != indexUnlessLarge:
		return leftByEdit
	case settles:
		return leftBySettlement
	default:
		return leftByUpload
	}
}

type leftIndex struct{ write, reason string }

type leftIndexSeries struct {
	leftIndex
	actor string
}

// countAtCommit counts the index as left once the transaction that ctx writes in has committed.
func (left leftIndex) countAtCommit(ctx context.Context, writer model.Actor) {
	if ledger := ledgerFrom(ctx); ledger != nil {
		ledger.leftIndexes = append(ledger.leftIndexes, leftIndexSeries{left, cmp.Or(writer.Kind, "none")})
	}
}

func (l *Ledger) countLeftIndexes() {
	for _, left := range l.leftIndexes {
		l.service.blockIndexMetered.left.Inc(left.labels()...)
	}
	l.leftIndexes = nil
}

func (s leftIndexSeries) labels() [][2]string {
	return [][2]string{{"write", s.write}, {"reason", s.reason}, {"actor", s.actor}}
}

type blockIndexMetrics struct {
	left *metrics.Counter
	owed *metrics.HistogramSeries
}

func (m *blockIndexMetrics) register(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	m.left = registry.NewCounter(blockIndexLeftCounter,
		"Document versions whose write left their block index to the background pass, by the write, its reason and the kind of actor that wrote")
	for write, reasons := range map[string][]string{
		leftByEdit:       {leftMuchChanged, leftMuchMoved, leftOwed, leftUnrendered},
		leftByUpload:     {leftLarge, leftMuchChanged, leftUnrendered},
		leftBySettlement: {leftLarge, leftMuchChanged, leftUnrendered},
	} {
		for _, reason := range reasons {
			for _, actor := range []string{"user", "session", "system"} {
				m.left.Declare(leftIndexSeries{leftIndex{write, reason}, actor}.labels()...)
			}
		}
	}
	m.owed = registry.NewHistogram(blockIndexOwedSeconds,
		"Seconds that a document owed its block index, from the first version that no pass had indexed to the commit that completed it",
		metrics.LimitBuckets).Series()
}

func (m *blockIndexMetrics) observeOwed(since time.Time) {
	if m.owed != nil {
		m.owed.Observe(time.Since(since).Seconds())
	}
}
