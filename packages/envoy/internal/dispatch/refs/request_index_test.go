package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const builtBlockKey = `t.from_id = $7 || '#' || block.id`

type wholeKeyReads struct {
	store.Queryer
	t *testing.T
}

func (q wholeKeyReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.t.Helper()
	if strings.Count(sql, builtBlockKey) != 1 {
		q.t.Fatalf("the read builds the key %q %d times, want once: %s", builtBlockKey, strings.Count(sql, builtBlockKey), sql)
	}
	return q.Queryer.Query(ctx, strings.Replace(sql, builtBlockKey, `t.from_id = block.id`, 1), args...)
}

func TestTheIndexCheckNamesTheKeyThatTheHeldParentReadBuilds(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	ctx, sent := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Open: true}))
	read := func(q store.Queryer, id string) {
		t.Helper()
		if _, err := heldBlockParentDifferences(ctx, q, "TEST-1/spec", []string{id}, []*string{nil}, nil); err != nil {
			t.Fatalf("read the parents that the block %s holds: %v", id, err)
		}
	}
	read(request.Pool, "b1")
	read(wholeKeyReads{Queryer: request.Pool, t: t}, "TEST-1/spec#b1")

	faults := sent.LostIndexes(t)

	if !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && fault.Table == "graph_tuples" && slices.Contains(fault.Without, "from_id")
	}) {
		t.Errorf("the check answered %v, want graph_tuples searched without from_id", faults)
	}
	for _, fault := range faults {
		if !strings.Contains(fault.SQL, builtBlockKey) {
			t.Errorf("the check answered %s, want no fault of the read with the whole key", fault)
		}
		if !strings.Contains(fault.Place, "refs.heldBlockParentDifferences (held_document_blocks.go:") {
			t.Errorf("the place is %q, want the function that sent the statement", fault.Place)
		}
	}
}
