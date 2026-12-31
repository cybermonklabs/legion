//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

// A batch's commit goes by itself, since the batch takes its room's state between its writes and
// its commit (appendRoomTx). So the batch holds its transaction id over two round trips and the
// wait for the room's state between them, and the event log's safe horizon waits for all three.
//
// If this test fails because it is brittle, delete it.
func TestARoomsAppendBatchHoldsItsXidForItsWritesAndItsCommitAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, recorder := tracedRoomService(t)
	versioned := service.persistence.(*PgVersioned)
	for range 2 {
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
			[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}}); err != nil {
			t.Fatalf("seed the document's history: %v", err)
		}
	}
	head, err := versioned.head(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	if head < 2 {
		t.Fatalf("the document stands at version %d, want at least 2", head)
	}
	ceiling := int64(head) - 1
	if _, err := service.store.Pool.Exec(ctx, `
		insert into doc_checkpoints (artifact_id, ceiling) values ($1, $2)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("leave a half-done prune's checkpoint: %v", err)
	}

	recorder.reset()
	stored, err := versioned.AppendUpdatesWithCredit(ctx, artifactID,
		[]BrowserUpdate{{Update: paragraphUpdate(), ContentChanged: true}})
	if err != nil {
		t.Fatalf("append the room's update: %v", err)
	}
	if stored != persistence.Version(ceiling+1) {
		t.Fatalf("the append stored version %d, want %d: the prune's rest did not run with its writes",
			stored, ceiling+1)
	}
	var checkpoints int
	if err := service.store.Pool.QueryRow(ctx,
		`select count(*) from doc_checkpoints where artifact_id = $1`, artifactID).Scan(&checkpoints); err != nil {
		t.Fatalf("count the document's checkpoints: %v", err)
	}
	if checkpoints != 0 {
		t.Fatalf("the append left the prune's checkpoint standing")
	}

	if failure := appendXidWindowFailure(recorder.recorded()); failure != "" {
		t.Fatal(failure)
	}
}

func appendXidWindowFailure(recorded []roundTrip) string {
	writes := slices.IndexFunc(recorded, func(trip roundTrip) bool {
		return !trip.prepare && slices.ContainsFunc(trip.sql, xidwindowtest.XidAssigningSQL)
	})
	if writes < 0 {
		return fmt.Sprintf("the append sent no write, so nothing here says where its xid window is:\n\t%s",
			strings.Join(roundTripLabels(recorded), "\n\t"))
	}
	var window []roundTrip
	committed := false
	for _, trip := range recorded[writes:] {
		if trip.conn != recorded[writes].conn {
			continue
		}
		window = append(window, trip)
		if committed = !trip.prepare && slices.ContainsFunc(trip.sql, isCommit); committed {
			break
		}
	}
	labels := roundTripLabels(window)
	if !committed {
		return fmt.Sprintf("the append sent no commit after its writes, so nothing here says where its xid window ends:\n\t%s",
			strings.Join(labels, "\n\t"))
	}
	if want := []string{"the append's writes (one batch)", "commit"}; !slices.Equal(labels, want) {
		return fmt.Sprintf("the append holds a transaction id across %d round trips:\n\t%s\nwant its writes and then its commit alone, sent as no batch, since pgx prepares a batch's new statement in a round trip of its own:\n\t%s",
			len(labels), strings.Join(labels, "\n\t"), strings.Join(want, "\n\t"))
	}
	return ""
}
