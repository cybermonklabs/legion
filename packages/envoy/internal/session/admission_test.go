package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// Writes that do not admit a new registration must preserve the admission token
// and unknown fields. A write that does not move updated_at must not hide an
// older build's write by replacing written_at.
func TestEveryRecordWriterStampsWrittenAtAndOnlyARegistrationChangesTheToken(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.StopWatch)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const key = "admission-preserved"
	const admitted = "0123456789abcdef0123456789abcdef"
	stored := func() (SessionEntry, map[string]json.RawMessage) {
		t.Helper()
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeEntry(key, entry.Value())
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		return decoded, fields
	}
	if err := reg.Put(key, SessionEntry{MachineID: "listener", AdmissionToken: admitted}); err != nil {
		t.Fatal(err)
	}
	if entry, _ := stored(); entry.WrittenAt == 0 || entry.WrittenAt != entry.UpdatedAt || entry.AdmissionToken != admitted {
		t.Fatalf("the registration's write stored %+v", entry)
	}
	// The writers below each meet a record an older build wrote last: it kept the written_at a
	// stamping build left and moved updated_at alone. A writer that sets updated_at stamps
	// written_at beside it; one that keeps updated_at keeps written_at, so it never hides the
	// older build's write.
	olderBuild := func(t *testing.T) {
		t.Helper()
		if _, err := kv.Put(key, []byte(`{"session_id":"admission-preserved","machine_id":"listener","projects":[],"updated_at":9,"written_at":5,"admission_token":"`+admitted+`","newer_field":{"keep":true}}`)); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name   string
		renews bool
		write  func() error
	}{
		{"role claim", true, func() error {
			_, _, _, err := reg.PutClaimRefresh(t.Context(), key, "listener", true, nil, nil)
			return err
		}},
		{"claim credential", false, func() error {
			return reg.ClaimCredentialWithin(t.Context(), key, ClaimRegistration{AdmissionToken: admitted, UpdatedAt: 9}, []string{"PRIV"}, true)
		}},
		{"shared renewal", true, func() error {
			return reg.RenewWithin(t.Context(), key, func(SessionEntry) bool { return true }, nil)
		}},
		{"unchanged registration", true, func() error {
			read, err := kv.Get(key)
			if err != nil {
				return err
			}
			entry, err := DecodeEntry(key, read.Value())
			if err != nil {
				return err
			}
			_, _, lost, err := reg.PutAt(t.Context(), key, entry, read.Revision(), nil)
			if err == nil && lost {
				return errors.New("the unchanged registration lost its write at the revision it read")
			}
			return err
		}},
		{"unchanged rewrite", false, func() error {
			_, outcome, err := reg.RewriteUnchanged(t.Context(), key, nil)
			if err == nil && outcome != RewriteLanded {
				return fmt.Errorf("the unchanged rewrite ended with outcome %d, want RewriteLanded", outcome)
			}
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			olderBuild(t)
			if err := row.write(); err != nil {
				t.Fatal(err)
			}
			entry, fields := stored()
			if entry.AdmissionToken != admitted {
				t.Fatal("a write that admits nothing changed the admission token")
			}
			switch {
			case row.renews && (entry.UpdatedAt == 9 || entry.WrittenAt != entry.UpdatedAt):
				t.Fatalf("a renewing write stored updated_at %d beside written_at %d", entry.UpdatedAt, entry.WrittenAt)
			case !row.renews && (entry.UpdatedAt != 9 || entry.WrittenAt != 5):
				t.Fatalf("a write that keeps updated_at stored updated_at %d beside written_at %d, hiding the older build's write", entry.UpdatedAt, entry.WrittenAt)
			}
			var extra map[string]bool
			if err := json.Unmarshal(fields["newer_field"], &extra); err != nil || len(extra) != 1 || !extra["keep"] {
				t.Fatalf("the write changed the unknown field to %s (%v), want keep=true", fields["newer_field"], err)
			}
		})
	}
	if _, _, _, err := reg.PutClaimRefresh(t.Context(), "claim-without-admission", "listener", true, nil, nil); err != nil {
		t.Fatal(err)
	}
	bare, err := reg.Get("claim-without-admission")
	if err != nil {
		t.Fatal(err)
	}
	if bare.AdmissionToken != "" {
		t.Fatal("a role claim over no record minted an admission token")
	}
}

func TestARecordFromBeforeTheTokenDecodesWithNone(t *testing.T) {
	t.Parallel()
	entry, err := DecodeEntry("old", []byte(`{"machine_id":"listener","updated_at":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if entry.AdmissionToken != "" || entry.WrittenAt != 0 {
		t.Fatalf("a record from an earlier build decoded as %+v", entry)
	}
}

// Storage's registry row adds these fields' maximum encoded growth to the measured old records.
func TestTheCensusFieldsAtTheirLargestGrowAnEncodedRegistrationByEightySixBytes(t *testing.T) {
	t.Parallel()
	const token = "ffffffffffffffffffffffffffffffff"
	full, err := DecodeEntry("ses_census_full", []byte(`{"session_id":"ses_census_full","port":0,"machine_id":"envoy-hub",`+
		`"dir":"/work/legion","title":"a long-running session","capabilities":["send","subscribe"],"updated_at":1797168645255,`+
		`"self_subscribed":true,"host":"pod-1","delivery":"consumer",`+
		`"epoch":"e2","consumer_start":7,"plugin":"@sjawhar/pi-envoy","plugin_version":"1.2.3","client_instance_id":"instance",`+
		`"projects":["PRIV","PUB"],"newer_field":{"keep":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, entry := range map[string]SessionEntry{
		"a bare registration": {SessionID: "ses_census_bare", MachineID: "gke", UpdatedAt: 1797168645255, Projects: []string{}},
		"a full registration": full,
	} {
		t.Run(name, func(t *testing.T) {
			encode := func() []byte {
				t.Helper()
				value, err := encodeSessionEntry(entry)
				if err != nil {
					t.Fatal(err)
				}
				return value
			}
			without := encode()
			entry.AdmissionToken = token
			withToken := encode()
			entry.WrittenAt = math.MaxInt64
			with := encode()
			tokenGrowth, stampGrowth := len(withToken)-len(without), len(with)-len(withToken)
			if tokenGrowth != 53 || stampGrowth != 33 || len(with)-len(without) != 86 {
				t.Fatalf("encoded growth: admission_token %d bytes, written_at %d bytes, total %d; want 53, 33, 86",
					tokenGrowth, stampGrowth, len(with)-len(without))
			}
			t.Logf("admission_token %d bytes, written_at %d bytes, total %d bytes (%d -> %d)",
				tokenGrowth, stampGrowth, len(with)-len(without), len(without), len(with))
			decoded, err := DecodeEntry(entry.SessionID, with)
			if err != nil {
				t.Fatal(err)
			}
			if decoded.AdmissionToken != token || decoded.WrittenAt != math.MaxInt64 || decoded.UpdatedAt != entry.UpdatedAt {
				t.Fatalf("the registration read back as %+v", decoded)
			}
		})
	}
}

func TestTheSharedRecordWriteBoundaryStampsOnlyAChangedUpdatedAt(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reg.StopWatch)
	kv := reg.watcher.KV()
	const key = "ses_write_boundary"
	for _, row := range []struct {
		name      string
		updatedAt int64
		writtenAt int64
		checkedAt int64
		title     string
		write     func() error
	}{
		{"change the title", 9, 5, 1_000, "changed", func() error {
			_, _, err := reg.write(t.Context(), key, func(entry SessionEntry, _ bool, _ int64) SessionEntry {
				entry.Title = "changed"
				entry.WrittenAt = 0
				return entry
			}, nil)
			return err
		}},
		{"change the heartbeat", 99, 99, 1_000, "", func() error {
			_, _, err := reg.write(t.Context(), key, func(entry SessionEntry, _ bool, _ int64) SessionEntry {
				entry.UpdatedAt, entry.WrittenAt = 99, 0
				return entry
			}, nil)
			return err
		}},
		{"recheck the edge token", 9, 5, 2_000, "", func() error {
			return reg.RecheckEdgeWithin(t.Context(), key, NewEdgeBinding("tok-write-boundary", "ada", 2_000), []string{"NEWER"}, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			prior := SessionEntry{
				SessionID: key, MachineID: "gke", UpdatedAt: 9, WrittenAt: 5, Projects: []string{"BASE"},
				Edge: NewEdgeBinding("tok-write-boundary", "ada", 1_000), Delivery: DeliveryConsumer,
			}
			raw, err := encodeSessionEntry(prior)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.PutWithin(t.Context(), key, raw); err != nil {
				t.Fatal(err)
			}
			if _, err := reg.RefreshFromLeader(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			if err := row.write(); err != nil {
				t.Fatal(err)
			}
			stored, _, found, err := readEntryFromLeader(t.Context(), kv, key)
			if err != nil || !found || stored.UpdatedAt != row.updatedAt || stored.WrittenAt != row.writtenAt ||
				stored.Edge.CheckedAt() != row.checkedAt || stored.Title != row.title {
				t.Fatalf("stored %+v (found %t, error %v); want updated_at %d, written_at %d, edge check %d, title %q",
					stored, found, err, row.updatedAt, row.writtenAt, row.checkedAt, row.title)
			}
		})
	}
}
