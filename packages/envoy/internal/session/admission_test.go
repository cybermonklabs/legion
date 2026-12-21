package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// recordWriters maps each method of SessionRegistry that writes a session's record to the case of
// TestEveryRecordWriterStampsWrittenAtAndOnlyARegistrationChangesTheToken that writes through it.
var recordWriters = map[string]string{
	"Put":                   "registration",
	"PutWithin":             "registration",
	"PutAt":                 "unchanged registration",
	"PutClearingGap":        "role claim",
	"ClaimCredentialWithin": "claim credential",
	"RenewWithin":           "edge renewal",
	"SetRepositoryGap":      "gap set",
	"ClearRepositoryGap":    "gap clear",
	"RewriteUnchanged":      "unchanged rewrite",
}

// recordNonWriters are the other methods of SessionRegistry: each reads, deletes a record, or
// moves or ends the cache's watcher, and writes no record's value.
var recordNonWriters = []string{
	"CacheReady", "CacheSize", "CachedRegistration", "CachedWithRevision", "CopyRegistrations", "Delete", "DeleteIf",
	"Disconnected", "EndWatch", "EntryState", "Get", "LastSeen", "List", "ListByIDs", "LiveCount",
	"Lookup", "NeedsRead", "Observe", "OnChange", "OnDelete", "OnLapse", "Ping", "PruneLapsed",
	"ReapSessions", "Refresh", "RefreshFromLeader", "Rewatch", "Servable",
	"SetStoredByWriterSeamForTest", "SetTTL", "StartSessionReaper", "StopWatch", "StopWithin", "StoredByWriter",
	"TTL", "WaitForCacheReady", "WaitForCompleteRead", "WatchErr", "Windows",
}

// A method added to the registry must say whether it writes a record, and a writer must have its
// case in the stamp test below, so no later writer can skip written_at unseen.
func TestEveryRegistryMethodIsInTheRecordWriterInventory(t *testing.T) {
	t.Parallel()
	registry := reflect.TypeFor[*SessionRegistry]()
	for i := range registry.NumMethod() {
		name := registry.Method(i).Name
		if _, writes := recordWriters[name]; !writes && !slices.Contains(recordNonWriters, name) {
			t.Errorf("SessionRegistry.%s is in neither recordWriters nor recordNonWriters", name)
		}
	}
}

// Every writer of a session's record: the registration's PutWithin, the unchanged heartbeat's
// PutAt, the role claim's refresh, the edge's renewal, the gap mark's set and clear, and the
// rewrite of an entry unchanged. Each that moves updated_at stamps written_at equal to it, which
// the absence census reads as a record this build wrote last; none but the registration changes
// the admission token (PutAt writes the token its caller gives it); and each keeps a newer build's
// keys.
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
	covered := map[string]bool{"registration": true}
	for _, row := range []struct {
		name   string
		renews bool
		write  func() error
	}{
		{"role claim", true, func() error {
			_, _, _, err := reg.PutClearingGap(t.Context(), key, "listener", true)
			return err
		}},
		{"claim credential", false, func() error {
			return reg.ClaimCredentialWithin(t.Context(), key, ClaimRegistration{UpdatedAt: 9}, []string{"PRIV"}, true)
		}},
		{"edge renewal", true, func() error {
			return reg.RenewWithin(t.Context(), key, func(SessionEntry) bool { return true }, nil)
		}},
		{"gap set", false, func() error { return reg.SetRepositoryGap(t.Context(), key, "owed", nil) }},
		{"gap clear", false, func() error {
			if err := reg.SetRepositoryGap(t.Context(), key, "owed", nil); err != nil {
				return err
			}
			return reg.ClearRepositoryGap(t.Context(), key, "owed", nil)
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
		covered[row.name] = true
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
			if string(fields["newer_field"]) != `{"keep":true}` {
				t.Fatal("the write lost a newer build's key")
			}
		})
	}
	for method, written := range recordWriters {
		if !covered[written] {
			t.Errorf("SessionRegistry.%s writes a record through case %q, which this test does not run", method, written)
		}
	}
	if _, _, _, err := reg.PutClearingGap(t.Context(), "claim-without-admission", "listener", true); err != nil {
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
		`"projects":["PRIV","PUB"],"repository_gap":"mark","newer_field":{"keep":true}}`))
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
	for _, writer := range []string{"merge", "rewrite"} {
		for _, renew := range []bool{false, true} {
			t.Run(writer+map[bool]string{false: "/gap only", true: "/new time"}[renew], func(t *testing.T) {
				prior := SessionEntry{SessionID: key, MachineID: "gke", UpdatedAt: 9, WrittenAt: 5, Projects: []string{}}
				raw, err := encodeSessionEntry(prior)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := kv.PutWithin(t.Context(), key, raw); err != nil {
					t.Fatal(err)
				}
				change := func(entry *SessionEntry) bool {
					entry.RepositoryGap = "gap"
					entry.WrittenAt = 0
					if renew {
						entry.UpdatedAt = 99
					}
					return true
				}
				if writer == "rewrite" {
					err = reg.rewriteStoredEntry(t.Context(), key, "exercise the shared write boundary", nil, change, nil)
				} else {
					_, _, err = reg.write(t.Context(), key, func(entry SessionEntry, _ bool, _ int64) SessionEntry {
						change(&entry)
						return entry
					}, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				stored, _, found, err := readEntryFromLeader(t.Context(), kv, key)
				want := int64(5)
				if renew {
					want = 99
				}
				if err != nil || !found || stored.WrittenAt != want {
					t.Fatalf("shared %s writer renewed %v: written_at %d, want %d (found %v, error %v)",
						writer, renew, stored.WrittenAt, want, found, err)
				}
			})
		}
	}
}
