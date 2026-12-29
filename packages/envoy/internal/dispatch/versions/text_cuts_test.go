package versions_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestVersionTextCutsPreserveBytesAndOrder(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedDocument(t, db, "CUT", "CUT-1", 1, "cuts")
	insertWholeVersion(t, db, id, 1, "aé界z\n", 1)
	insertWholeVersion(t, db, id, 2, "successor\n", 1)
	for _, delta := range []bool{false, true} {
		if delta {
			convertToDelta(t, db, id, 1, "successor\n", "aé界z\n")
		}
		q := &countingQuerier{Querier: db.Pool}
		got, err := versions.TextCuts(t.Context(), q, id, 1, []versions.Cut{{From: 3, Length: 3}, {From: 2, Length: 1}, {From: 0, Length: 1}, {From: 3, Length: 3}})
		want := [][]byte{[]byte("界"), {0xa9}, []byte("a"), []byte("界")}
		if err != nil || len(got) != len(want) || q.statements != 1 {
			t.Fatalf("delta=%t cuts=%q statements=%d error=%v", delta, got, q.statements, err)
		}
		for i := range want {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("delta=%t cut %d=%x want %x", delta, i, got[i], want[i])
			}
		}
		if got, err := versions.TextCuts(t.Context(), q, id, 1, nil); err != nil || len(got) != 0 || q.statements != 1 {
			t.Fatalf("empty cuts read storage: %q, %v, statements=%d", got, err, q.statements)
		}
	}
	for _, cut := range []versions.Cut{{From: -1, Length: 1}, {From: 0, Length: -1}, {From: 1 << 32, Length: 1}} {
		q := &countingQuerier{Querier: db.Pool}
		if _, err := versions.TextCuts(t.Context(), q, id, 1, []versions.Cut{cut}); !errors.Is(err, versions.ErrInvalidCut) || q.statements != 0 {
			t.Fatalf("invalid cut %+v: error=%v statements=%d", cut, err, q.statements)
		}
	}
}
