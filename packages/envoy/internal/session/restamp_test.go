package session

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A restamp writes only the standing writer's timestamp. A stale receipt cannot reland a
// request's old fields, and a write lost to deletion must answer missing, not its lost stamp.
func TestARestampWritesOnlyTheStandingRegistration(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"stamp only", "equal millisecond", "lost CAS", "lost CAS then delete", "missing", "delete marker", "refused record", "server record"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			base := time.Now().Truncate(time.Millisecond)
			r := openBindingRegistry(t, client, WithSessionClock(func() time.Time { return base }))
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			const sessionID = "ses_restamp_standing"
			raw := r.watcher.KV().Legacy()
			if scenario == "missing" {
				stamp, found, err := r.RestampWithin(ctx, sessionID)
				if err != nil || found || stamp != 0 {
					t.Fatalf("restamp missing = (%d, %t, %v), want (0, false, nil)", stamp, found, err)
				}
				if _, _, found, err := readEntryFromLeader(ctx, r.watcher.KV(), sessionID); err != nil || found {
					t.Fatalf("read after missing restamp: found=%t err=%v", found, err)
				}
				return
			}
			entry := SessionEntry{MachineID: "edge-a", Title: "standing", Dir: "/standing", Projects: []string{"PRIV"},
				Delivery: DeliveryConsumer, Epoch: "current", ConsumerStart: 9, ClientInstanceID: "holder",
				RepositoryGap: "unanswered-frame", SelfSubscribed: true, unknown: map[string]json.RawMessage{"future_key": json.RawMessage(`{"kept":[1,true]}`)}}
			if _, err := r.PutWithin(ctx, sessionID, entry); err != nil {
				t.Fatal(err)
			}
			// PutWithin carries unknown fields only from the stored record, so seed the newer
			// writer's complete record directly before exercising the rewrite.
			entry.SessionID, entry.UpdatedAt = sessionID, base.Add(-time.Second).UnixMilli()
			if scenario == "equal millisecond" {
				entry.UpdatedAt = base.UnixMilli()
			}
			body, err := encodeSessionEntry(entry)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Put(sessionID, body); err != nil {
				t.Fatal(err)
			}
			absent := scenario == "delete marker" || scenario == "refused record" || scenario == "server record"
			switch scenario {
			case "delete marker":
				if err := r.Delete(ctx, sessionID); err != nil {
					t.Fatal(err)
				}
			case "refused record":
				if _, err := raw.Put(sessionID, []byte(`{"session_id":"someone_else","machine_id":"edge-a","projects":["PRIV"]}`)); err != nil {
					t.Fatal(err)
				}
			case "server record":
				testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, body)
			}
			before := storedValue(t, client.Conn, sessionID)
			var g *gate
			seam := &raceOnFirstWrite{KeyValue: raw}
			if scenario == "lost CAS" || scenario == "lost CAS then delete" {
				g = newGate(t)
				seam.before = func() { g.pass(func() {}) }
			}
			writes := &joinedSessionWrites{KeyValue: seam}
			useKV(t, r, writes)
			done := make(chan struct{})
			var stamp int64
			var found bool
			var restampErr error
			registerJoinedSessionWriteCleanup(t, "the standing registration restamp", g, cancel, writes, done)
			go func() {
				defer close(done)
				stamp, found, restampErr = r.RestampWithin(ctx, sessionID)
			}()
			if g != nil {
				testwait.Receive(t, "the restamp's first conditional write", g.reached)
				if scenario == "lost CAS then delete" {
					if err := raw.Delete(sessionID); err != nil {
						t.Fatal(err)
					}
					absent = true
					before = storedValue(t, client.Conn, sessionID)
				} else {
					entry.Title, entry.Epoch, entry.RepositoryGap = "newer standing title", "newer-epoch", "newer-mark"
					entry.unknown["future_key"] = json.RawMessage(`{"newer":true}`)
					body, err = encodeSessionEntry(entry)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := raw.Put(sessionID, body); err != nil {
						t.Fatal(err)
					}
					before = storedValue(t, client.Conn, sessionID)
				}
				g.open()
			}
			testwait.Receive(t, "the restamp's answer", done)
			if restampErr != nil || found == absent || (!found && stamp != 0) {
				t.Fatalf("restamp = (%d, %t, %v), want found=%t and only a landed stamp", stamp, found, restampErr, !absent)
			}
			after := storedValue(t, client.Conn, sessionID)
			if absent {
				if string(after) != string(before) {
					t.Fatalf("a missing registration was rewritten: before=%s after=%s", before, after)
				}
				wantWrites := 0
				if g != nil {
					wantWrites = 1
				}
				if seam.count() != wantWrites {
					t.Fatalf("missing restamp sent %d writes, want %d", seam.count(), wantWrites)
				}
				return
			}
			standing, own, err := r.StoredByWriter(ctx, sessionID)
			if err != nil || !own || stamp <= 0 || stamp != standing.UpdatedAt || stamp != base.UnixMilli() {
				t.Fatalf("restamp answered %d; standing=%+v own=%t err=%v", stamp, standing, own, err)
			}
			var oldFields, newFields map[string]json.RawMessage
			if err := json.Unmarshal(before, &oldFields); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(after, &newFields); err != nil {
				t.Fatal(err)
			}
			delete(oldFields, "updated_at")
			delete(newFields, "updated_at")
			if !reflect.DeepEqual(oldFields, newFields) {
				t.Fatalf("restamp changed standing fields: before=%s after=%s", before, after)
			}
			wantWrites := 1
			if g != nil {
				wantWrites = 2
			}
			if seam.count() != wantWrites {
				t.Fatalf("restamp sent %d writes, want %d (including equal-millisecond writes)", seam.count(), wantWrites)
			}
		})
	}
}
