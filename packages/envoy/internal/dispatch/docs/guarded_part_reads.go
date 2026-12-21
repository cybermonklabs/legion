package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
)

// A guarded part that may hold a block is stored only once a read of the creation hold allows it
// (storeParked), and its markers keep what that read saw: the read_rows, read_declared and read_at
// columns of doc_guarded_ranges (migration 20261221193300). The part lands whatever the hold is
// when its predecessor arrives: its first widened content counts as made when it arrived, and the
// landing line carries that read (Service.storeIntroduction). A part whose markers carry no read -
// one the release before stored, one that holds no such block, or one that lands before its own
// markers were written - is judged by the hold as any frame is.
//
// Each room keeps its stored markers' reads in memory (partReads): filled at its load from the
// markers it read (readGuardedCuts), by each catch-up from the markers of the rows it applies
// (guardedCatchUpStatement) and by each part this process stores, so the check that lands a part
// reads no row under the document's lock.

// partMarker is one stored marker: a clock range of a guarded part, and the read of the creation
// hold that judged the part, nil for none.
type partMarker struct {
	client crdt.ClientID
	clock  uint64
	length uint64
	read   *creationhold.Hold
}

func (m partMarker) holds(id crdt.ID) bool {
	return m.client == id.Client && m.clock <= id.Clock && id.Clock < m.clock+m.length
}

func (m partMarker) overlaps(span guardedRange) bool {
	return m.client == span.client && m.clock < span.clock+span.length && span.clock < m.clock+m.length
}

// partReads is a room's record of its stored guarded parts: each marker with its read, and the
// parts' own bytes, against which a frame that carries a part's items again is compared
// (storedPartItems). Its zero value is ready to use.
type partReads struct {
	mu      sync.Mutex
	markers []partMarker
	parts   [][]byte
}

// add records markers and the bytes of the part they mark, nil where the caller holds none.
func (r *partReads) add(markers []partMarker, part []byte) {
	if len(markers) == 0 && len(part) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.markers = append(r.markers, markers...)
	if len(part) > 0 {
		r.parts = append(r.parts, part)
	}
}

// readOf is the read of the marker that holds id, and whether a marker that carries a read does.
func (r *partReads) readOf(id crdt.ID) (*creationhold.Hold, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, marker := range r.markers {
		if marker.holds(id) && marker.read != nil {
			return marker.read, true
		}
	}
	return nil, false
}

// overlapping is each marker that carries a read and overlaps one of spans, and the stored parts.
func (r *partReads) overlapping(spans []guardedRange) ([]partMarker, [][]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var markers []partMarker
	for _, marker := range r.markers {
		if marker.read != nil && slices.ContainsFunc(spans, marker.overlaps) {
			markers = append(markers, marker)
		}
	}
	if len(markers) == 0 {
		return nil, nil
	}
	return markers, slices.Clone(r.parts)
}

// storedDaemonRow and storedDeclaration are a read's rows and declared as a marker's columns hold
// them, which the landing line writes as it is given them (creationhold.WriteLanding).
type storedDaemonRow struct {
	Project  string `json:"project"`
	Contract *int   `json:"contract"`
	Lapsed   bool   `json:"lapsed"`
}

type storedDeclaration struct {
	Project  string `json:"project"`
	Contract *int   `json:"contract"`
}

// partReadColumns is hold as a marker's read_rows, read_declared and read_at, all nil for a nil
// hold.
func partReadColumns(hold *creationhold.Hold) (rows, declared []byte, at *time.Time) {
	if hold == nil {
		return nil, nil, nil
	}
	stored := make([]storedDaemonRow, 0, len(hold.Rows))
	for _, row := range hold.Rows {
		stored = append(stored, storedDaemonRow{Project: row.Project, Contract: row.Contract, Lapsed: row.Lapsed})
	}
	declarations := make([]storedDeclaration, 0, len(hold.Declared))
	for _, d := range hold.Declared {
		declarations = append(declarations, storedDeclaration{Project: d.Project, Contract: d.Contract})
	}
	// Both are slices of plain structs, which always marshal.
	rows, _ = json.Marshal(stored)
	declared, _ = json.Marshal(declarations)
	readAt := hold.At
	return rows, declared, &readAt
}

// partReadOf is the read a marker's columns hold, nil where read_at is null.
func partReadOf(rows, declared []byte, at *time.Time) (*creationhold.Hold, error) {
	if at == nil {
		return nil, nil
	}
	var stored []storedDaemonRow
	var declarations []storedDeclaration
	if err := json.Unmarshal(rows, &stored); err != nil {
		return nil, fmt.Errorf("read a guarded marker's read_rows: %w", err)
	}
	if err := json.Unmarshal(declared, &declarations); err != nil {
		return nil, fmt.Errorf("read a guarded marker's read_declared: %w", err)
	}
	hold := &creationhold.Hold{At: *at}
	for _, row := range stored {
		hold.Rows = append(hold.Rows, creationhold.DaemonRow{Project: row.Project, Contract: row.Contract, Lapsed: row.Lapsed})
	}
	for _, d := range declarations {
		hold.Declared = append(hold.Declared, creationhold.Declaration{Project: d.Project, Contract: d.Contract})
	}
	return hold, nil
}

// markerReadsJSON is one marker as guardedCatchUpStatement's reads column gives it.
type markerReadsJSON struct {
	Client   int64           `json:"client"`
	Clock    int64           `json:"clock"`
	Length   int64           `json:"length"`
	Rows     json.RawMessage `json:"rows"`
	Declared json.RawMessage `json:"declared"`
	At       *time.Time      `json:"at"`
}

// partMarkersOf is the markers a reads column holds, nil for none.
func partMarkersOf(column []byte) ([]partMarker, error) {
	if len(column) == 0 || string(column) == "null" {
		return nil, nil
	}
	var stored []markerReadsJSON
	if err := json.Unmarshal(column, &stored); err != nil {
		return nil, fmt.Errorf("read a stored row's guarded markers' reads: %w", err)
	}
	markers := make([]partMarker, 0, len(stored))
	for _, marker := range stored {
		read, err := partReadOf(marker.Rows, marker.Declared, marker.At)
		if err != nil {
			return nil, err
		}
		markers = append(markers, partMarker{client: crdt.ClientID(uint64(marker.Client)), clock: uint64(marker.Clock), length: uint64(marker.Length), read: read})
	}
	return markers, nil
}

// partReadKey carries, on an append's context, the read of the creation hold that judged the
// guarded part it stores (withPartRead), which AppendGuardedUpdate writes on its markers.
type partReadKey struct{}

func withPartRead(ctx context.Context, hold *creationhold.Hold) context.Context {
	if hold == nil {
		return ctx
	}
	return context.WithValue(ctx, partReadKey{}, hold)
}

func partReadFrom(ctx context.Context) *creationhold.Hold {
	hold, _ := ctx.Value(partReadKey{}).(*creationhold.Hold)
	return hold
}

// partMarkersFor is the markers a part's ranges are stored as, each with read.
func partMarkersFor(ranges []guardedRange, read *creationhold.Hold) []partMarker {
	markers := make([]partMarker, 0, len(ranges))
	for _, span := range ranges {
		markers = append(markers, partMarker{client: span.client, clock: span.clock, length: span.length, read: read})
	}
	return markers
}
