package markers_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice/markers"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const markerKey = "adm.7.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestCollectionUsesOnlyItsOwnAcknowledgedMonotonicAge(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	first := r.store.checkpoint(t)
	if first.Frontier != 1 || r.store.info.LastSequence != 2 {
		t.Fatalf("first checkpoint = %+v, tail %d", first, r.store.info.LastSequence)
	}
	r.clock.Advance(60 * time.Second)
	r.pass(false)
	if r.store.info.LastSequence != 3 || r.store.checkpoint(t) != first {
		t.Fatal("a pass did not CAS rewrite its identical checkpoint")
	}
	r.clock.Advance(39 * time.Second)
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists || r.count != 0 {
		t.Fatal("a marker younger than 100 seconds was collected or counted")
	}
	r.clock.Advance(time.Second)
	r.pass(true)
	if _, exists := r.store.entries[markerKey]; exists || r.count != 1 {
		t.Fatalf("the aged marker remains or completion was not counted: %d", r.count)
	}
	if got := r.store.checkpoint(t).Frontier; got != 2 {
		t.Fatalf("frontier = %d, want the first acknowledged bound 2", got)
	}
}

func TestCheckpointUncertaintyAddsNoAgeAndKeepsEarlierEvidence(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint("landed=", landed), func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.put(markerKey, nil, true)
			r.store.failApply = func() (bool, error) { return landed, rolelease.ErrAnswerLost }
			if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, rolelease.ErrAnswerLost) {
				t.Fatalf("uncertain checkpoint = %t, %v", complete, err)
			}
			r.clock.Advance(120 * time.Second)
			r.pass(false)
			if _, exists := r.store.entries[markerKey]; !exists {
				t.Fatal("an unacknowledged checkpoint authorized purge")
			}
			r.clock.Advance(120 * time.Second)
			r.pass(true)
			r.clock.Advance(60 * time.Second)
			r.store.failApply = func() (bool, error) { return false, rolelease.ErrStoreFull }
			if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, rolelease.ErrStoreFull) {
				t.Fatalf("refused checkpoint = %t, %v", complete, err)
			}
			r.clock.Advance(60 * time.Second)
			r.pass(true)
			if r.count != 2 {
				t.Fatalf("completion count = %d, want 2", r.count)
			}
		})
	}
}

func TestPurgePreservesALaterWriteAndCommitsEachAcknowledgedPrefix(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	second := "seq.7.reviewer.PROJ.42"
	r.store.put(second, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforePurge = func(key string, sequence uint64) error {
		if key == markerKey {
			r.store.put(key, []byte("later live value"), false)
			return nil
		}
		if got := r.store.checkpoint(t).Frontier; got != 2 {
			t.Fatalf("first purge acknowledgment was not checkpointed before the next purge: %d", got)
		}
		return rolelease.ErrStoreFull
	}
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, rolelease.ErrStoreFull) {
		t.Fatalf("partial purge = %t, %v", complete, err)
	}
	if got := r.store.entries[markerKey]; got.Deleted || string(got.Value) != "later live value" {
		t.Fatalf("bounded purge lost the later write: %+v", got)
	}
	r.store.beforePurge = nil
	r.clock.Advance(60 * time.Second)
	r.pass(true)
	if _, exists := r.store.entries[second]; exists {
		t.Fatal("the next pass did not finish the unpurged suffix")
	}
	if r.store.scans[len(r.store.scans)-1][0] != 2 {
		t.Fatalf("the next pass restarted before its acknowledged prefix: %v", r.store.scans)
	}
}

func TestMalformedOrUnreadableCheckpointCannotBeRewrittenOrPurged(t *testing.T) {
	for _, failure := range []string{"malformed", "deleted", "refused", "unconfirmed-absence"} {
		t.Run(failure, func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.put(markerKey, nil, true)
			switch failure {
			case "malformed":
				r.store.put("markers.7", []byte(`{"frontier":1}`), false)
			case "deleted":
				r.store.put("markers.7", nil, true)
			case "refused":
				r.store.readError = errors.New("leader read refused")
			case "unconfirmed-absence":
				r.store.unconfirmed = true
			}
			before := r.store.info.LastSequence
			for range 3 {
				if complete, err := r.collector.Pass(t.Context()); complete || err == nil {
					t.Fatalf("invalid checkpoint = %t, %v", complete, err)
				}
				r.clock.Advance(120 * time.Second)
			}
			if r.store.info.LastSequence != before || len(r.store.scans) != 0 || r.count != 0 {
				t.Fatal("invalid checkpoint authorized a write, scan or successful count")
			}
		})
	}
}

func TestUnusableCheckpointStartsAtFirstSequence(t *testing.T) {
	for _, mismatch := range []string{"generation", "identity", "created", "tail", "generation-high-frontier"} {
		t.Run(mismatch, func(t *testing.T) {
			r := newRig(t, rolelease.SuccessionBucket)
			r.store.put("link.ses-new.ses-old", nil, true)
			checkpoint := rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.SuccessionBucket, Generation: 7, StreamID: r.store.info.StreamID, StreamCreated: r.store.info.Created, Frontier: 1}
			switch mismatch {
			case "generation":
				checkpoint.Generation = 6
			case "identity":
				checkpoint.StreamID = strings.Repeat("b", 32)
			case "created":
				checkpoint.StreamCreated = checkpoint.StreamCreated.Add(-time.Hour)
			case "tail":
				checkpoint.Frontier = 1000
			case "generation-high-frontier":
				r.store.put("link.ses-a.ses-b", []byte("live"), false)
				r.store.put("link.ses-c.ses-d", []byte("live"), false)
				checkpoint.Generation = 6
				checkpoint.Frontier = 3
			}
			value, err := rolelease.EncodeMarkerCollectionCheckpoint("markers", checkpoint)
			must(t, err)
			r.store.put("markers", value, false)
			r.pass(false)
			if got := r.store.checkpoint(t); got.Generation != 7 || got.StreamID != r.store.info.StreamID || !got.StreamCreated.Equal(r.store.info.Created) || got.Frontier != 1 {
				t.Fatalf("pass-start checkpoint did not reset unusable state: %+v", got)
			}
			bound := r.store.info.LastSequence
			r.clock.Advance(120 * time.Second)
			r.pass(true)
			if got := r.store.scans[0][0]; got != 1 {
				t.Fatalf("scan starts at %d, want stream first sequence 1", got)
			}
			if got := r.store.checkpoint(t); got.Generation != 7 || got.StreamID != r.store.info.StreamID || got.Frontier != bound {
				t.Fatalf("completed checkpoint = %+v", got)
			}
		})
	}
}

func TestEmptyAndFullyPurgedStreamBoundsStartCollection(t *testing.T) {
	for _, row := range []struct {
		name  string
		first uint64
		last  uint64
	}{{name: "empty", first: 1, last: 0}, {name: "purged", first: 8, last: 7}} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.info.FirstSequence = row.first
			r.store.info.LastSequence = row.last
			r.pass(false)
			if got := r.store.checkpoint(t).Frontier; got != row.first {
				t.Fatalf("checkpoint frontier = %d, want first sequence %d", got, row.first)
			}
			r.clock.Advance(120 * time.Second)
			r.pass(true)
			if r.count != 1 {
				t.Fatalf("empty-range completions = %d, want 1", r.count)
			}
		})
	}
}

func TestInvalidStreamBoundsCannotWriteScanOrCount(t *testing.T) {
	for _, row := range []struct {
		name  string
		first uint64
		last  uint64
	}{{name: "zero-first", first: 0, last: 0}, {name: "gap", first: 9, last: 7}, {name: "overflow-tail", first: 1, last: rolelease.MaxCounter + 1}} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.info.FirstSequence = row.first
			r.store.info.LastSequence = row.last
			complete, err := r.collector.Pass(t.Context())
			if complete || err == nil {
				t.Fatalf("invalid stream bounds = %t, %v", complete, err)
			}
			if r.store.info.LastSequence != row.last || len(r.store.scans) != 0 || len(r.store.purges) != 0 || r.count != 0 {
				t.Fatal("invalid stream bounds authorized a write, scan, purge or count")
			}
		})
	}
}

func TestInvalidLeaderIdentityCannotWriteScanOrCount(t *testing.T) {
	for _, identity := range []string{"", "NOT-A-STREAM-ID", strings.Repeat("A", 32)} {
		t.Run(identity, func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.info.StreamID = identity
			complete, err := r.collector.Pass(t.Context())
			if complete || err == nil {
				t.Fatalf("invalid identity = %t, %v", complete, err)
			}
			if r.store.info.LastSequence != 0 || len(r.store.scans) != 0 || len(r.store.purges) != 0 || r.count != 0 {
				t.Fatal("invalid stream identity authorized a write, scan, purge or count")
			}
		})
	}
}

func TestGenerationReplacementRequiresNewAcknowledgments(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.cancel()
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	replacement, err := markers.New(attempt, rolelease.LeaseBucket, 8, r.store, r.clock, func(string) { r.count++ })
	must(t, err)
	if complete, err := replacement.Pass(t.Context()); complete || err != nil {
		t.Fatalf("new generation's first pass = %t, %v", complete, err)
	}
	if len(r.store.scans) != 0 || len(r.store.purges) != 0 || r.count != 0 {
		t.Fatal("a new generation borrowed its predecessor's age evidence")
	}
	checkpoint, err := rolelease.DecodeMarkerCollectionCheckpoint("markers.8", r.store.entries["markers.8"].Value)
	must(t, err)
	if checkpoint.Generation != 8 || checkpoint.Frontier != 1 {
		t.Fatalf("new generation's checkpoint = %+v", checkpoint)
	}
	r.clock.Advance(120 * time.Second)
	if complete, err := replacement.Pass(t.Context()); !complete || err != nil {
		t.Fatalf("new generation's aged pass = %t, %v", complete, err)
	}
	if _, exists := r.store.entries[markerKey]; exists {
		t.Fatal("new generation did not collect the retained generation's marker after aging its own bound")
	}
}

func TestCancelledAttemptCannotReuseEvidenceEvenWithIdenticalHistory(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.cancel()
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled collector = %t, %v", complete, err)
	}
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	next, err := markers.New(attempt, rolelease.LeaseBucket, 7, r.store, r.clock, func(string) { r.count++ })
	must(t, err)
	r.collector = next
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists || r.count != 0 {
		t.Fatal("a replacement attempt borrowed age evidence from its predecessor")
	}
	r.clock.Advance(120 * time.Second)
	r.pass(true)
}

func TestObservedHistoryChangeEndsCollector(t *testing.T) {
	for _, change := range []string{"identity", "created", "tail"} {
		t.Run(change, func(t *testing.T) {
			r := newRig(t, rolelease.LeaseBucket)
			r.store.put(markerKey, nil, true)
			r.pass(false)
			r.clock.Advance(120 * time.Second)
			switch change {
			case "identity":
				r.store.info.StreamID = strings.Repeat("b", 32)
			case "created":
				r.store.info.Created = r.store.info.Created.Add(time.Hour)
			case "tail":
				r.store.info.LastSequence = 1
			}
			if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, markers.ErrHistoryChanged) {
				t.Fatalf("changed history = %t, %v", complete, err)
			}
			if len(r.store.scans) != 0 || r.count != 0 {
				t.Fatal("changed history borrowed age evidence")
			}
		})
	}
}

func TestOnlyCanonicalDeletableMarkerKindsArePurged(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	protected := []string{"stamp", "probe", "complete.7", "fwd.7", "ctl.7.reviewer", "hold.barrier", "markers.6", "unknown.7", "adm.7.bad", "link.ses-new.ses-old"}
	for _, key := range protected {
		r.store.put(key, nil, true)
	}
	r.store.put("lease.7.reviewer", []byte("Active lease"), false)
	deletable := []string{markerKey, "seq.7.reviewer.PROJ.42", "lease.7.aborted", "ctl.7.reviewer.0123456789abcdef0123456789abcdef"}
	wantPurges := make([]purgeCall, 0, len(deletable))
	for _, key := range deletable {
		r.store.put(key, nil, true)
		wantPurges = append(wantPurges, purgeCall{key: key, sequence: r.store.info.LastSequence})
	}
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.pass(true)
	if !slices.Equal(r.store.purges, wantPurges) {
		t.Fatalf("purges = %+v, want %+v", r.store.purges, wantPurges)
	}
	for _, key := range append(protected, "lease.7.reviewer") {
		if _, exists := r.store.entries[key]; !exists {
			t.Errorf("protected key %s was purged", key)
		}
	}
	for _, key := range deletable {
		if _, exists := r.store.entries[key]; exists {
			t.Errorf("deletable marker %s remains", key)
		}
	}
}

func TestOnlyCanonicalDeletableMarkerKindsArePurgedInSuccessionBucket(t *testing.T) {
	r := newRig(t, rolelease.SuccessionBucket)
	protected := []string{"checkpoint", "stamp", markerKey, "unknown.key", "link.bad"}
	for _, key := range protected {
		r.store.put(key, nil, true)
	}
	r.store.put("link.ses-live.ses-prev", []byte("live link"), false)
	r.store.put("link.ses-new.ses-old", nil, true)
	wantPurges := []purgeCall{{key: "link.ses-new.ses-old", sequence: r.store.info.LastSequence}}
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.pass(true)
	if !slices.Equal(r.store.purges, wantPurges) {
		t.Fatalf("succession purges = %+v, want %+v", r.store.purges, wantPurges)
	}
	for _, key := range append(protected, "link.ses-live.ses-prev") {
		if _, exists := r.store.entries[key]; !exists {
			t.Errorf("protected succession key %s was purged", key)
		}
	}
	if _, exists := r.store.entries["link.ses-new.ses-old"]; exists {
		t.Fatal("ended succession link marker remains")
	}
}

func TestPassDeadlineKeepsPrefixWithoutCounting(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.store.put("seq.7.reviewer.PROJ.42", nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforeVisit = func(index int) {
		if index == 1 {
			r.clock.Advance(30 * time.Second)
		}
	}
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline pass = %t, %v", complete, err)
	}
	if r.count != 0 || r.store.checkpoint(t).Frontier != 2 {
		t.Fatal("a partial pass counted or lost its committed prefix")
	}
	r.store.beforeVisit = nil
	r.clock.Advance(30 * time.Second)
	r.pass(true)
}

func TestTooOldEvidenceDoesNotCount(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(221 * time.Second)
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists {
		t.Fatal("a bound older than 220 seconds authorized collection")
	}
	r.clock.Advance(120 * time.Second)
	r.pass(true)
}

func TestUsableCheckpointSeedsFrontier(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	second := "seq.7.reviewer.PROJ.42"
	r.store.put(second, nil, true)
	value, err := rolelease.EncodeMarkerCollectionCheckpoint("markers.7", rolelease.MarkerCollectionCheckpoint{
		Bucket: rolelease.LeaseBucket, Generation: 7, StreamID: r.store.info.StreamID, StreamCreated: r.store.info.Created, Frontier: 2,
	})
	must(t, err)
	r.store.put("markers.7", value, false)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.pass(true)
	if r.store.scans[0][0] != 2 {
		t.Fatalf("scan began at %d, want seeded frontier 2", r.store.scans[0][0])
	}
	if _, exists := r.store.entries[markerKey]; !exists {
		t.Fatal("marker below usable checkpoint frontier was scanned")
	}
	if _, exists := r.store.entries[second]; exists {
		t.Fatal("marker at or above seeded frontier remains")
	}
}

func TestPassStartConditionConflictDoesNotRecordAge(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.store.failApply = func() (bool, error) { return false, rolelease.ErrConditionFailed }
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, rolelease.ErrConditionFailed) {
		t.Fatalf("conflicting pass-start CAS = %t, %v", complete, err)
	}
	r.clock.Advance(120 * time.Second)
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists || r.count != 0 {
		t.Fatal("a failed pass-start CAS aged a purge bound")
	}
}

func TestCommitFailureAfterPurgeRefusesCompletionCount(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforePurge = func(string, uint64) error {
		r.store.failApply = func() (bool, error) { return false, rolelease.ErrAnswerLost }
		return nil
	}
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, rolelease.ErrAnswerLost) {
		t.Fatalf("lost commit = %t, %v", complete, err)
	}
	if r.count != 0 {
		t.Fatal("a pass with an unacknowledged checkpoint commit counted")
	}
}

func TestCheckpointConflictIsReadAgainBeforeCommittingProgress(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforePurge = func(string, uint64) error {
		r.store.failApply = func() (bool, error) {
			checkpoint := r.store.checkpoint(t)
			checkpoint.Frontier = 3
			value, err := rolelease.EncodeMarkerCollectionCheckpoint("markers.7", checkpoint)
			must(t, err)
			r.store.put("markers.7", value, false)
			return false, rolelease.ErrConditionFailed
		}
		return nil
	}
	r.pass(true)
	if got := r.store.checkpoint(t).Frontier; got != 3 {
		t.Fatalf("checkpoint conflict lowered the concurrent frontier to %d", got)
	}
}

func TestNewestEligibleAcknowledgmentBoundsThePass(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(60 * time.Second)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.pass(true)
	if got := r.store.scans[0][1]; got != 3 {
		t.Fatalf("purge bound = %d, want newest aged acknowledgment 3", got)
	}
}

func TestCancellationDuringPurgeCannotCommitOrCount(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforePurge = func(string, uint64) error {
		r.cancel()
		return nil
	}
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled purge pass = %t, %v", complete, err)
	}
	if r.store.checkpoint(t).Frontier != 1 || r.count != 0 {
		t.Fatal("an ended attempt committed or counted collection progress")
	}
}

func TestBoundAgeIsMeasuredFromAcknowledgmentNotRequestStart(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.store.failApply = func() (bool, error) {
		r.clock.Advance(9 * time.Second)
		return true, nil
	}
	r.pass(false)
	r.clock.Advance(91 * time.Second)
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists {
		t.Fatal("request-start time aged the acknowledgment nine seconds early")
	}
	r.clock.Advance(9 * time.Second)
	r.pass(true)
}

func TestAcknowledgmentAtPassDeadlineCannotCount(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.failApply = func() (bool, error) {
		r.clock.Advance(30 * time.Second)
		return true, nil
	}
	if complete, err := r.collector.Pass(t.Context()); complete || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline acknowledgment = %t, %v", complete, err)
	}
	if r.count != 0 || len(r.store.scans) != 0 {
		t.Fatal("an acknowledgment at the pass limit authorized collection")
	}
}

func TestFixedAgeStorageBoundsMemoryAndPreservesNewestValidBound(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	for range 50 {
		r.pass(false)
	}
	atZero := r.store.info.LastSequence
	for range 33 {
		r.clock.Advance(3 * time.Second)
		r.pass(false)
	}
	r.clock.Advance(1 * time.Second)
	r.pass(true)
	if len(r.store.scans) != 1 || r.store.scans[0][1] != atZero {
		t.Fatalf("bound at 100s = %v, want newest same-timestamp acknowledgment %d", r.store.scans, atZero)
	}
	r.clock.Advance(130 * time.Second)
	r.pass(true)
	if r.count != 2 || r.store.scans[1][1] <= atZero {
		t.Fatalf("rapid-pass thinning lost subsequent qualifying bound: scans=%v count=%d", r.store.scans, r.count)
	}
}

func TestStoredStreamTimesDoNotAgeEvidence(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.info.Created = time.Date(2016, 1, 1, 0, 0, 0, 0, time.UTC)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(99 * time.Second)
	r.pass(false)
	if _, exists := r.store.entries[markerKey]; !exists || r.count != 0 {
		t.Fatal("stored stream creation time aged marker evidence")
	}
	r.clock.Advance(time.Second)
	r.pass(true)
	if _, exists := r.store.entries[markerKey]; exists || r.count != 1 {
		t.Fatal("aged marker was not collected once monotonic age reached 100s")
	}
}

func TestHistoryChangeEndsRunAndDiscardsEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt, cancel := context.WithCancel(t.Context())
		defer cancel()
		store := newMemoryStore(rolelease.LeaseBucket)
		store.put(markerKey, nil, true)
		counted := 0
		collector, err := markers.New(attempt, rolelease.LeaseBucket, 7, store, clock.Real(), func(string) { counted++ })
		must(t, err)
		done := make(chan error, 1)
		go func() { done <- collector.Run(attempt) }()
		synctest.Wait()
		store.info.StreamID = strings.Repeat("b", 32)
		time.Sleep(60 * time.Second)
		synctest.Wait()
		if err := <-done; !errors.Is(err, markers.ErrHistoryChanged) {
			t.Fatalf("Run after history change = %v, want ErrHistoryChanged", err)
		}
		if complete, err := collector.Pass(t.Context()); complete || !errors.Is(err, markers.ErrHistoryChanged) {
			t.Fatalf("Pass after history change = %t, %v", complete, err)
		}
		if counted != 0 || len(store.scans) != 0 {
			t.Fatal("ended collector scanned or counted after history change")
		}
	})
}

func TestNewChecksInvalidArguments(t *testing.T) {
	validStore := newMemoryStore(rolelease.LeaseBucket)
	if c, err := markers.New(nil, rolelease.LeaseBucket, 7, validStore, clock.Real(), nil); c != nil || err == nil {
		t.Fatal("nil attempt accepted")
	}
	if c, err := markers.New(t.Context(), rolelease.LeaseBucket, 7, nil, clock.Real(), nil); c != nil || err == nil {
		t.Fatal("nil store accepted")
	}
	if c, err := markers.New(t.Context(), rolelease.LeaseBucket, 7, validStore, nil, nil); c != nil || err == nil {
		t.Fatal("nil clock accepted")
	}
	if c, err := markers.New(t.Context(), rolelease.LeaseBucket, rolelease.MaxCounter+1, validStore, clock.Real(), nil); c != nil || err == nil {
		t.Fatal("overflowing generation accepted")
	}
}

func TestConcurrentCheckpointProgressCannotBeLowered(t *testing.T) {
	r := newRig(t, rolelease.LeaseBucket)
	r.store.put(markerKey, nil, true)
	r.pass(false)
	r.clock.Advance(120 * time.Second)
	r.store.beforePurge = func(string, uint64) error {
		checkpoint := r.store.checkpoint(t)
		checkpoint.Frontier = r.store.info.LastSequence
		value, err := rolelease.EncodeMarkerCollectionCheckpoint("markers.7", checkpoint)
		must(t, err)
		r.store.put("markers.7", value, false)
		return nil
	}
	r.pass(true)
	if got := r.store.checkpoint(t).Frontier; got != 3 {
		t.Fatalf("concurrent frontier was lowered to %d", got)
	}
}

func TestRunSchedulesPassesAndCountsOnlyCompletePasses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		attempt, cancel := context.WithCancel(t.Context())
		store := newMemoryStore(rolelease.LeaseBucket)
		store.put(markerKey, nil, true)
		var completed []time.Time
		collector, err := markers.New(attempt, rolelease.LeaseBucket, 7, store, clock.Real(), func(string) { completed = append(completed, time.Now()) })
		must(t, err)
		done := make(chan error, 1)
		go func() { done <- collector.Run(attempt) }()
		synctest.Wait()
		if len(completed) != 0 || store.info.LastSequence != 2 {
			t.Fatal("readiness counted, or the first pass was not immediate")
		}
		time.Sleep(120 * time.Second)
		synctest.Wait()
		if len(completed) != 1 {
			t.Fatalf("completed passes after 120 seconds = %d", len(completed))
		}
		store.failApply = func() (bool, error) { return false, rolelease.ErrAnswerLost }
		time.Sleep(60 * time.Second)
		synctest.Wait()
		if len(completed) != 1 {
			t.Fatal("an uncertain checkpoint pass counted")
		}
		time.Sleep(60 * time.Second)
		synctest.Wait()
		if len(completed) != 2 || completed[1].Sub(completed[0]) != 120*time.Second {
			t.Fatalf("failed-write lifecycle completions = %v", completed)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Run cancellation = %v", err)
		}
	})
}

func TestNewRejectsAnUnknownBucketOrZeroGeneration(t *testing.T) {
	for _, row := range []struct {
		bucket     string
		generation uint64
	}{{"", 7}, {"envoy_other", 7}, {rolelease.LeaseBucket, 0}} {
		if collector, err := markers.New(t.Context(), row.bucket, row.generation, newMemoryStore(row.bucket), clock.Real(), nil); collector != nil || err == nil {
			t.Fatalf("New(%q,%d) = %v, %v", row.bucket, row.generation, collector, err)
		}
	}
}

type rig struct {
	t         *testing.T
	store     *memoryStore
	clock     *clocktest.Fake
	collector *markers.Collector
	cancel    context.CancelFunc
	count     int
}

func newRig(t *testing.T, bucket string) *rig {
	t.Helper()
	r := &rig{t: t, store: newMemoryStore(bucket), clock: clocktest.New(time.Now())}
	attempt, cancel := context.WithCancel(t.Context())
	r.cancel = cancel
	t.Cleanup(cancel)
	var err error
	r.collector, err = markers.New(attempt, bucket, 7, r.store, r.clock, func(got string) {
		if got != bucket {
			t.Fatalf("counted bucket %q, want %q", got, bucket)
		}
		r.count++
	})
	must(t, err)
	return r
}

func (r *rig) pass(want bool) {
	r.t.Helper()
	complete, err := r.collector.Pass(r.t.Context())
	if err != nil || complete != want {
		r.t.Fatalf("Pass = %t, %v; want %t, nil", complete, err, want)
	}
}

type purgeCall struct {
	key      string
	sequence uint64
}

type memoryStore struct {
	bucket      string
	info        jsstore.BucketInfo
	entries     map[string]rolelease.Entry
	scans       [][2]uint64
	purges      []purgeCall
	failApply   func() (bool, error)
	beforePurge func(string, uint64) error
	beforeVisit func(int)
	readError   error
	unconfirmed bool
}

func newMemoryStore(bucket string) *memoryStore {
	return &memoryStore{bucket: bucket, info: jsstore.BucketInfo{StreamID: strings.Repeat("a", 32), Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), FirstSequence: 1}, entries: make(map[string]rolelease.Entry)}
}

func (s *memoryStore) put(key string, value []byte, deleted bool) {
	s.info.LastSequence++
	s.entries[key] = rolelease.Entry{Key: key, Value: slices.Clone(value), Revision: s.info.LastSequence, Deleted: deleted}
}

func (s *memoryStore) Info(ctx context.Context) (jsstore.BucketInfo, error) { return s.info, ctx.Err() }

func (s *memoryStore) GetFromLeader(ctx context.Context, key string) (rolelease.Entry, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Entry{}, err
	}
	if s.readError != nil {
		return rolelease.Entry{}, s.readError
	}
	entry, found := s.entries[key]
	if !found {
		return rolelease.Entry{}, rolelease.ErrNotFound
	}
	return entry, nil
}

func (s *memoryStore) Absent(ctx context.Context, key string) (bool, error) {
	_, found := s.entries[key]
	return !found && !s.unconfirmed, ctx.Err()
}

func (s *memoryStore) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Applied{}, err
	}
	if batch.Bucket != s.bucket || batch.Class != "" || !slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteMarkerCheckpoint}) || len(batch.Ops) != 1 {
		return rolelease.Applied{}, fmt.Errorf("invalid checkpoint batch: %+v", batch)
	}
	op := batch.Ops[0]
	prior, found := s.entries[op.Key]
	if op.Op == rolelease.OpCreate && found && !prior.Deleted || op.Op == rolelease.OpUpdate && (!found || prior.Revision != op.Revision) {
		return rolelease.Applied{}, rolelease.ErrConditionFailed
	}
	if op.Op != rolelease.OpCreate && op.Op != rolelease.OpUpdate {
		return rolelease.Applied{}, errors.New("checkpoint is not a CAS")
	}
	var fail error
	if s.failApply != nil {
		failure := s.failApply
		s.failApply = nil
		var landed bool
		landed, fail = failure()
		if !landed {
			return rolelease.Applied{}, fail
		}
	}
	s.put(op.Key, op.Value, false)
	if fail != nil {
		return rolelease.Applied{}, fail
	}
	return rolelease.Applied{Revisions: []uint64{s.info.LastSequence}}, nil
}

func (s *memoryStore) Scan(ctx context.Context, frontier, bound uint64, visit func(jsstore.ScanEntry) error) (uint64, error) {
	s.scans = append(s.scans, [2]uint64{frontier, bound})
	entries := make([]rolelease.Entry, 0, len(s.entries))
	for _, entry := range s.entries {
		if entry.Revision >= frontier && entry.Revision < bound {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b rolelease.Entry) int {
		if a.Revision < b.Revision {
			return -1
		}
		if a.Revision > b.Revision {
			return 1
		}
		return 0
	})
	next := frontier
	for index, entry := range entries {
		if s.beforeVisit != nil {
			s.beforeVisit(index)
		}
		if err := ctx.Err(); err != nil {
			return next, err
		}
		var headers native.Headers
		if entry.Deleted {
			headers = native.Headers{{Name: "KV-Operation", Value: "DEL"}}
		}
		if err := visit(jsstore.ScanEntry{Key: entry.Key, Sequence: entry.Revision, Deleted: entry.Deleted, Headers: headers}); err != nil {
			return next, err
		}
		next = entry.Revision + 1
	}
	return bound, nil
}

func (s *memoryStore) PurgeMarker(ctx context.Context, key string, sequence uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.beforePurge != nil {
		if err := s.beforePurge(key, sequence); err != nil {
			return err
		}
	}
	s.purges = append(s.purges, purgeCall{key: key, sequence: sequence})
	if current, found := s.entries[key]; found && current.Revision <= sequence {
		delete(s.entries, key)
	}
	return nil
}

func (s *memoryStore) checkpoint(t *testing.T) rolelease.MarkerCollectionCheckpoint {
	t.Helper()
	key := "markers.7"
	if s.bucket == rolelease.SuccessionBucket {
		key = "markers"
	}
	checkpoint, err := rolelease.DecodeMarkerCollectionCheckpoint(key, s.entries[key].Value)
	must(t, err)
	return checkpoint
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
