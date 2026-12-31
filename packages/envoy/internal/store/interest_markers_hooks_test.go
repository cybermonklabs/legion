//go:build testhooks

package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	natsgo "github.com/nats-io/nats.go"
)

func passAfterScan(collector *interestMarkerCollector, js natsgo.JetStreamContext, afterScan func(*interestPass)) (uint64, error) {
	collector.hooks.afterScan = afterScan
	return collector.pass(js)
}

func TestWritesBetweenTheScanAndThePurgeSurvive(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	seedMarkers(t, kv, 8)
	revisions := seedLive(t, kv, 3)
	registry := openRegistry(t, conn)

	var added uint64
	purged, err := passAfterScan(collectorOf(registry), js, func(pass *interestPass) {
		revision, err := kv.Put("ses_arrived", []byte(liveRow("ses_arrived")))
		if err != nil {
			t.Fatalf("put ses_arrived between the scan and the purge: %v", err)
		}
		added = revision
		if err := kv.Delete("ses_live_000"); err != nil {
			t.Fatalf("delete ses_live_000 between the scan and the purge: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if purged != 8 {
		t.Fatalf("the pass purged %d messages, want the 8 markers it scanned", purged)
	}
	if added <= revisions["ses_live_002"] {
		t.Fatalf("the write during the pass got revision %d, at or below the floor's own %d", added, revisions["ses_live_002"])
	}
	ops := bucketOps(t, kv)
	if ops["ses_arrived"] != natsgo.KeyValuePut {
		t.Fatalf("the key written during the pass is %v afterwards, want a PUT: %v", ops["ses_arrived"], ops)
	}
	if ops["ses_live_000"] != natsgo.KeyValueDelete {
		t.Fatalf("the delete during the pass is %v afterwards, want its marker: %v", ops["ses_live_000"], ops)
	}
	for _, key := range []string{"ses_live_001", "ses_live_002"} {
		if ops[key] != natsgo.KeyValuePut {
			t.Fatalf("live key %s is %v after the pass, want a PUT: %v", key, ops[key], ops)
		}
	}
	for key := range ops {
		if strings.HasPrefix(key, "ses_gone_") {
			t.Fatalf("the pass left marker %s behind: %v", key, ops)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassWhoseScanReadAReplacedStreamPurgesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	seedMarkers(t, kv, 12)
	seedLive(t, kv, 3)
	records, logger := ownJSONLogs(t)
	registry := openRegistry(t, conn, WithLogger(logger))

	purged, err := passAfterScan(collectorOf(registry), js, func(pass *interestPass) {
		if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
			t.Fatalf("delete the interest bucket: %v", err)
		}
		recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
		seedLive(t, recreated, 2)
	})
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if purged != 0 {
		t.Fatalf("the pass purged %d messages from a replaced stream, want 0", purged)
	}
	state := bucketState(t, js, bus.InterestBucket)
	if state.NumSubjects != 2 || state.Msgs != 2 {
		t.Fatalf("the recreated bucket holds %d subjects and %d messages, want its 2 live keys", state.NumSubjects, state.Msgs)
	}
	refusal := jsonRecord(t, records(), "interest marker collection refused")
	if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "replaced") {
		t.Fatalf("a replaced stream logged %v; want a WARN saying the stream was replaced", refusal)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFloorAboveTheStreamsLastSequencePurgesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	seedMarkers(t, kv, 6)
	seedLive(t, kv, 3)
	records, logger := ownJSONLogs(t)
	registry := openRegistry(t, conn, WithLogger(logger))
	before := bucketState(t, js, bus.InterestBucket)

	purged, err := passAfterScan(collectorOf(registry), js, func(pass *interestPass) {
		pass.floor = before.LastSeq + 1
	})
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if purged != 0 {
		t.Fatalf("a floor above the last sequence purged %d messages, want 0", purged)
	}
	if state := bucketState(t, js, bus.InterestBucket); state.Msgs != before.Msgs || state.NumSubjects != before.NumSubjects {
		t.Fatalf("a floor above the last sequence changed the bucket: %d messages and %d subjects, want %d and %d",
			state.Msgs, state.NumSubjects, before.Msgs, before.NumSubjects)
	}
	refusal := jsonRecord(t, records(), "interest marker collection refused")
	if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "last sequence") {
		t.Fatalf("a floor above the last sequence logged %v; want a WARN naming it", refusal)
	}
}

// If this test fails because it is brittle, delete it.
func TestASequenceSpaceThatMovedBackwardsPurgesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	seedMarkers(t, kv, 6)
	seedLive(t, kv, 3)
	records, logger := ownJSONLogs(t)
	registry := openRegistry(t, conn, WithLogger(logger))
	before := bucketState(t, js, bus.InterestBucket)

	purged, err := passAfterScan(collectorOf(registry), js, func(pass *interestPass) {
		pass.read1.LastSeq += 5
	})
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if purged != 0 {
		t.Fatalf("a sequence space that moved backwards purged %d messages, want 0", purged)
	}
	if state := bucketState(t, js, bus.InterestBucket); state.Msgs != before.Msgs {
		t.Fatalf("a refused pass changed the bucket: %d messages, want %d", state.Msgs, before.Msgs)
	}
	refusal := jsonRecord(t, records(), "interest marker collection refused")
	if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "backward") {
		t.Fatalf("a sequence space that moved backwards logged %v; want a WARN saying so", refusal)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassWhoseStreamWasReplacedFromTheSameFirstSequencePurgesNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, kv := rawInterestBucket(t, conn)
	if err := kv.Delete("ses_never_put"); err != nil {
		t.Fatalf("delete a key that was never put: %v", err)
	}
	seedLive(t, kv, 2)
	records, logger := ownJSONLogs(t)
	registry := openRegistry(t, conn, WithLogger(logger))
	if original := bucketState(t, js, bus.InterestBucket); original.FirstSeq != 1 || original.LastSeq != 3 {
		t.Fatalf("the original stream runs %d-%d, want 1-3", original.FirstSeq, original.LastSeq)
	}

	var replacement map[string]uint64
	purged, err := passAfterScan(collectorOf(registry), js, func(pass *interestPass) {
		if pass.floor != 2 {
			t.Fatalf("the scan's floor is %d, want 2", pass.floor)
		}
		if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
			t.Fatalf("delete the interest bucket: %v", err)
		}
		replacement = seedLive(t, testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage}), 3)
	})
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if purged != 0 {
		t.Fatalf("the pass purged %d messages from the replacement stream, want 0", purged)
	}
	state := bucketState(t, js, bus.InterestBucket)
	if state.FirstSeq != 1 || state.LastSeq != 3 || state.Msgs != 3 {
		t.Fatalf("the replacement stream runs %d-%d with %d messages after the pass, want its 3 live keys at 1-3",
			state.FirstSeq, state.LastSeq, state.Msgs)
	}
	for key, revision := range replacement {
		entry, err := kv.Get(key)
		if err != nil {
			t.Fatalf("the replacement's live key %s is gone after the pass: %v", key, err)
		}
		if entry.Revision() != revision {
			t.Fatalf("the replacement's live key %s is at revision %d, want %d", key, entry.Revision(), revision)
		}
	}
	refusal := jsonRecord(t, records(), "interest marker collection refused")
	if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "replaced") {
		t.Fatalf("a replaced stream logged %v; want a WARN saying the stream was replaced", refusal)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassThatCannotReadTheStreamSaysWhichReadFailed(t *testing.T) {
	t.Parallel()
	t.Run("the first read", func(t *testing.T) {
		t.Parallel()
		conn, cleanup := connectNATS(t)
		defer cleanup()
		js, kv := rawInterestBucket(t, conn)
		seedMarkers(t, kv, 3)
		seedLive(t, kv, 2)
		records, logger := ownJSONLogs(t)
		registry := openRegistry(t, conn, WithLogger(logger))
		if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
			t.Fatalf("delete the interest bucket: %v", err)
		}
		if purged, _ := collectorOf(registry).pass(js); purged != 0 {
			t.Fatalf("a pass over a deleted bucket purged %d messages", purged)
		}
		refusal := jsonRecord(t, records(), "interest marker collection refused")
		if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "first read") || refusal["error"] == nil {
			t.Fatalf("a pass over a deleted bucket logged %v; want one WARN naming the first read and its error", refusal)
		}
	})
	t.Run("the second read", func(t *testing.T) {
		t.Parallel()
		conn, cleanup := connectNATS(t)
		defer cleanup()
		js, kv := rawInterestBucket(t, conn)
		seedMarkers(t, kv, 3)
		seedLive(t, kv, 2)
		records, logger := ownJSONLogs(t)
		registry := openRegistry(t, conn, WithLogger(logger))
		purged, _ := passAfterScan(collectorOf(registry), js, func(*interestPass) {
			if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
				t.Fatalf("delete the interest bucket: %v", err)
			}
		})
		if purged != 0 {
			t.Fatalf("a pass whose bucket went away purged %d messages", purged)
		}
		refusal := jsonRecord(t, records(), "interest marker collection refused")
		if refusal["level"] != "WARN" || !strings.Contains(fmt.Sprint(refusal["reason"]), "second read") || refusal["error"] == nil {
			t.Fatalf("a pass whose bucket went away before its second read logged %v; want one WARN naming the second read and its error", refusal)
		}
		if refusal["read1_last_seq"] == nil {
			t.Fatalf("the refusal lost the first read it did take: %v", refusal)
		}
	})
	t.Run("the read after the purge", func(t *testing.T) {
		t.Parallel()
		conn, cleanup := connectNATS(t)
		defer cleanup()
		js, kv := rawInterestBucket(t, conn)
		seedMarkers(t, kv, 3)
		seedLive(t, kv, 2)
		records, logger := ownJSONLogs(t)
		registry := openRegistry(t, conn, WithLogger(logger))
		gone := purgeThenDelete{JetStreamContext: js, bucket: bus.InterestBucket}
		if _, err := collectorOf(registry).pass(gone); err == nil {
			t.Fatal("a pass whose purged stream could not be read returned no error")
		}
		collected := jsonRecord(t, records(), "interest markers collected")
		if collected["level"] != "WARN" || !strings.Contains(fmt.Sprint(collected["error"]), "purged stream") {
			t.Fatalf("a purge whose count could not be read logged %v; want the purge at WARN with the read's error", collected)
		}
		if _, ok := collected["purged"]; ok {
			t.Fatalf("a purge whose count could not be read reported one: %v", collected)
		}
		if collected["floor"] == nil || collected["read2_last_seq"] == nil {
			t.Fatalf("the purge's line lost the values it was decided on: %v", collected)
		}
	})
}

type purgeThenDelete struct {
	natsgo.JetStreamContext

	bucket string
}

func (j purgeThenDelete) PurgeStream(name string, opts ...natsgo.JSOpt) error {
	if err := j.JetStreamContext.PurgeStream(name, opts...); err != nil {
		return err
	}
	return j.DeleteKeyValue(j.bucket)
}
