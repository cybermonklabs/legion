package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
)

// restoreStreamUnder restores the notification stream from a snapshot of it taken now, under the
// stream identity streamID (bus.StreamIDMetadataKey), as `envoy-infra store restore` restores a
// lost stream: deleted, then made again from the snapshot with its messages at their sequences,
// the restore request carrying the identity, with no update after it. The rig's client keeps the
// stream once an hour (keeperHeld), so nothing makes the stream again between the delete and the
// restore. It returns once the client reads the restored identity.
func restoreStreamUnder(t *testing.T, rig *roleRig, streamID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	snap, err := testnats.SnapshotStream(ctx, rig.client.Conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if snap, err = snap.WithMetadata(bus.StreamIDMetadataKey, streamID); err != nil {
		t.Fatal(err)
	}
	if err := rig.client.JS().DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete the notification stream: %v", err)
	}
	if err := testnats.RestoreStream(ctx, rig.client.Conn, bus.Stream, snap); err != nil {
		t.Fatalf("restore the notification stream: %v", err)
	}
	if got, err := rig.client.StreamID(ctx); err != nil || got != streamID {
		t.Fatalf("the restored stream's identity is %q (%v), want %q", got, err, streamID)
	}
}

// An expiry notice stored after a restore is recorded under the restored stream's identity: a
// pass took the identity before the restore, well inside keptExpiryReadEvery, and the restore
// (`envoy-infra store restore`) stamps a new one, so the pass that finds the notice takes the
// identity again before it records it, and the cursor counts in the restored stream. The notice is
// recorded once and its event kept again. The control is the same restore under the identity the
// stream had, where the cursor names that identity. It fails when the pass records under the
// identity it took before the restore: the cursor then names a stream that is gone, and the next
// take of the identity sets it back.
func TestARoleNoticeAfterARestoreCarriesTheNewStreamID(t *testing.T) {
	for _, tc := range []struct {
		name     string
		restored func(before string) string
	}{
		{"restored under a new stream id", func(string) string { return "a-restored-stream" }},
		{"control: restored under its own stream id", func(before string) string { return before }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const role = "expiry-after-restore"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.deps())
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
			}
			// The pass takes the stream's identity and finds no notice.
			outbox.passKeptExpiries(ctx, unfenced{})
			before, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			streamID := tc.restored(before)
			restoreStreamUnder(t, rig, streamID)

			expire(t, rig.client, role, lane[0])
			for range 3 {
				if full, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
					t.Fatal("the expiry pass after the restore failed")
				} else if !full {
					break
				}
			}

			var cursor int64
			var cursorStream string
			if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil {
				t.Fatalf("read the cursor: %v", err)
			}
			if cursorStream != streamID {
				t.Fatalf("the expiry cursor counts in stream %q, want the restored stream's %q (the identity before the restore was %q)", cursorStream, streamID, before)
			}
			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != lane[0].Sequence {
				t.Fatalf("event %d's expiries are %+v, want attempt 1's, of the copy at %d, once", event.ID, rows, lane[0].Sequence)
			}
		})
	}
}
