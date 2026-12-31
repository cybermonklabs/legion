//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

func TestACompactionThatReadBeforeARefusalDropsItsWrite(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	ageUpdatesThrough(t, db, room, everyVersion, time.Hour)
	duringCompactionFold(p, room, func() {
		if _, _, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
			t.Fatal(err)
		}
	})
	compactUnderTail(t, p, room)
	rows := storedRows(t, db, room)
	if len(rows) != 3 {
		t.Fatalf("stale compaction wrote %d rows, want original 3", len(rows))
	}
	for _, row := range rows {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
}
