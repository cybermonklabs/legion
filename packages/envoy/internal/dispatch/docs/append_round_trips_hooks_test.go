//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/xidwindowtest"
)

// If this test fails because it is brittle, delete it.
func TestARoomsAppendBatchHoldsItsXidForItsWritesPipelineAlone(t *testing.T) {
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

func appendXidWindowFailure(trips []roundTrip) string {
	labels := roundTripLabels(trips)
	writing, committing := -1, -1
	for index, trip := range trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			if xidwindowtest.XidAssigningSQL(sql) && writing < 0 {
				writing = index
			}
			if oneLineSQL(sql) == "commit" {
				committing = index
			}
		}
	}
	if writing < 0 || committing < 0 {
		return fmt.Sprintf("the append sent no write and no commit, so nothing here says where its xid window is:\n\t%s",
			strings.Join(labels, "\n\t"))
	}
	if writing != committing {
		return fmt.Sprintf("the append's first write is round trip %d (%s) and its commit round trip %d (%s), so it holds a transaction id across %d round trip(s) of its own:\n\t%s",
			writing+1, labels[writing], committing+1, labels[committing], committing-writing, strings.Join(labels, "\n\t"))
	}
	if label := labels[writing]; label != "the append's writes (one batch)" {
		return fmt.Sprintf("the append's window is round trip %d, %q, want the writes pipeline:\n\t%s",
			writing+1, label, strings.Join(labels, "\n\t"))
	}
	return ""
}
