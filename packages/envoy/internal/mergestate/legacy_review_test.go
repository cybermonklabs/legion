package mergestate

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The pull request of these tests: an earlier release kept its record as CyberMonkLabs/Legion#6058
// (the legacy record), and this release keeps it as cybermonklabs/legion#6058 (the canonical
// record, Canonical).
var (
	legacyMixed = PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"}
	legacyLower = PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
)

// standingRecord stores p's record with conflict h1 confirmed and told to s1, which observes it,
// subscribed until three scan intervals after now.
func standingRecord(t *testing.T, b *memBucket, p PullRequest, now time.Time) {
	t.Helper()
	standing := Event{Head: "h1", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(b, p, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Standing = 1, "main", &standing
		r.Told = []string{"h1"}
		r.recordDelivery("h1", "s1")
		r.Observed = []string{"s1"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAnOlderListenersEventOnALegacyRecordOwesTheCanonicalRecordOneRead: during the roll an older
// listener can take the only head push, close or base push of CyberMonkLabs/Legion#6058 and owe the
// legacy record a read, while the canonical record still stands at conflict h1. The first scan of
// this listener that finds the legacy record's owed count risen since its previous scan owes the
// canonical record one read, and the next scan owes none more. The older listener's scan renewing
// the legacy record's interest owes nothing, and this listener writes the legacy record never.
func TestAnOlderListenersEventOnALegacyRecordOwesTheCanonicalRecordOneRead(t *testing.T) {
	rows := []struct {
		name  string
		older func(r *Record, now time.Time)
		owes  bool
	}{
		{"head push", func(r *Record, now time.Time) {
			r.Owe("main")
			r.InterestUntil = ms(now.Add(3 * ScanInterval))
			r.ClosedAt, r.Merged = 0, false
		}, true},
		{"close", func(r *Record, now time.Time) {
			r.Owe("main")
			r.ClosedAt = ms(now)
			r.InterestUntil = ms(now.Add(3 * ScanInterval))
		}, true},
		{"base push", func(r *Record, _ time.Time) { r.Owe("") }, true},
		{"interest renewal", func(r *Record, now time.Time) { r.InterestUntil = ms(now.Add(3 * ScanInterval)) }, false},
		{"no write", nil, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			listener, bucket, _ := newTestListener(nil)
			listener.Subscribers = foldedSubscribers{subject: legacyMixed, sessions: []string{"s1"}}
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			standingRecord(t, bucket, legacyLower, now)
			standingRecord(t, bucket, legacyMixed, now)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			before, _ := readRecord(t, bucket, legacyLower)
			if before.Owed {
				t.Fatalf("UNKNOWN: after the first scan the canonical record owes a read (%+v); want it standing at h1, owing none", before)
			}
			now = now.Add(ScanInterval)
			if row.older != nil {
				if _, _, err := update(bucket, legacyMixed, false, func(r *Record) error {
					row.older(r, now)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			written := bucket.values[Key(legacyMixed)].revision
			for range 2 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				now = now.Add(ScanInterval)
			}
			after, _ := readRecord(t, bucket, legacyLower)
			want := before.OwedSeq
			if row.owes {
				want++
			}
			if after.Owed != row.owes || after.OwedSeq != want || bucket.values[Key(legacyMixed)].revision != written {
				t.Fatalf("after the older listener's %s on %s/%s#%s and two scans, the canonical record owes a read %t at owed count %d (was %d) and the legacy record is at revision %d (the older write left %d); want owing %t at count %d, and the legacy record unwritten",
					row.name, legacyMixed.Owner, legacyMixed.Repo, legacyMixed.Number, after.Owed, after.OwedSeq, before.OwedSeq,
					bucket.values[Key(legacyMixed)].revision, written, row.owes, want)
			}
		})
	}
}

// TestALegacyRecordCreatesNoRecordAfterTheMerge: after the upgrade, CyberMonkLabs/Legion#6058
// merged, and its canonical record was retired and deleted. The legacy record survives, open, its
// interest lapsed, and session s1 stays subscribed to the topic, which resolved. A restarted
// listener's start and four scans and passes create no record of the pull request and owe no read
// because of the legacy record, and leave that record as it was. (The first scan owes the
// subscribed topic its resolution again, as main does; no reader runs here.)
func TestALegacyRecordCreatesNoRecordAfterTheMerge(t *testing.T) {
	listener, bucket, stream := newTestListener(nil)
	listener.Subscribers = foldedSubscribers{subject: legacyMixed, sessions: []string{"s1"}}
	now := time.Unix(10_000, 0)
	listener.Now = func() time.Time { return now }
	if _, _, err := update(bucket, legacyMixed, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Told = 1, "main", []string{"h1"}
		r.Observed = []string{"s1"}
		r.InterestUntil = ms(now.Add(-time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	topic := legacyMixed
	topic.TopicOnly = true
	if _, _, err := update(bucket, topic, true, func(r *Record) error {
		r.OwedSeq, r.Resolved = 1, true
		r.Observed = []string{"s1"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	written := bucket.values[Key(legacyMixed)].revision
	if err := listener.RefreshSubscribed(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if err := listener.PublishPending(context.Background()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(ScanInterval)
	}
	created, found := readRecord(t, bucket, legacyLower)
	if found || bucket.values[Key(legacyMixed)].revision != written || len(stream.stored) != 0 {
		t.Fatalf("after a restart's start and four scans, the record of %s/%s#%s is %+v (found %t), the legacy record is at revision %d (was %d) and the stream holds %d copies; want no record created from the legacy record, the legacy record unwritten and no copy",
			legacyLower.Owner, legacyLower.Repo, legacyLower.Number, created, found, bucket.values[Key(legacyMixed)].revision, written, len(stream.stored))
	}
}

// TestARenameIntoAnAbsentCanonicalRecordCarriesItsQueuedCopy: SJawhar/Legion was renamed to
// CyberMonkLabs/Legion. The former name's record holds a copy for s1 that a failed publication left
// queued; the current name has only the legacy record CyberMonkLabs/Legion#6058; and s1 changed its
// topics before the next pass. The pass moves the former record into the canonical record, which
// it creates owing a read, publishes the queued copy once under its original key, and leaves the
// legacy record as it was.
func TestARenameIntoAnAbsentCanonicalRecordCarriesItsQueuedCopy(t *testing.T) {
	former := PullRequest{Owner: "SJawhar", Repo: "Legion", Number: "6058"}
	listener, bucket, stream := newTestListener(nil)
	listener.Subscribers = renamedSubscribers{foldedSubscribers{subject: legacyMixed}, [2]string{"SJawhar", "Legion"}}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	queued := Event{Head: "h1", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, former, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Told = 1, "main", []string{"h1"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		r.queue(queued, "s1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	standingRecord(t, bucket, legacyMixed, now)
	written := bucket.values[Key(legacyMixed)].revision
	if err := listener.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	moved, _ := readRecord(t, bucket, former)
	canonical, created := readRecord(t, bucket, legacyLower)
	var keys []string
	for _, env := range stream.stored {
		if env.Topic == contracts.LegacyAgentSubject("s1") {
			keys = append(keys, env.DedupeKey)
		}
	}
	original := Copy(former, queued, "s1").DedupeKey
	if moved.MovedTo == nil || *moved.MovedTo != legacyLower || !created || !canonical.Owed || len(keys) != 1 || keys[0] != original ||
		bucket.values[Key(legacyMixed)].revision != written {
		t.Fatalf("after the pass the record under %s/%s moved to %v; the canonical record was created %t, owing a read %t; s1 got copies %v; the legacy record is at revision %d (was %d); want the move into a created %s/%s#%s owing a read, one copy under %s, and the legacy record unwritten",
			former.Owner, former.Repo, moved.MovedTo, created, canonical.Owed, keys, bucket.values[Key(legacyMixed)].revision, written,
			legacyLower.Owner, legacyLower.Repo, legacyLower.Number, original)
	}
}

// TestTheListenerWritesNoLegacyRecord: a legacy record is read-only history. The listener's passes
// and scan publish no copy of a conflict an earlier Dispatch confirmed on the legacy record of
// CyberMonkLabs/Legion#6058, nor of one it left queued, and prune no legacy record, also a merged
// one.
func TestTheListenerWritesNoLegacyRecord(t *testing.T) {
	merged := PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6059"}
	listener, bucket, stream := newTestListener(nil)
	listener.Subscribers = foldedSubscribers{subject: legacyMixed, sessions: []string{"s1"}}
	now := time.Unix(100_000, 0)
	listener.Now = func() time.Time { return now }
	confirmed := Event{Head: "h2", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, legacyMixed, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Told = 1, "main", []string{"h1", "h2"}
		r.Standing, r.Pending = &confirmed, &confirmed
		r.queue(Event{Head: "h1", Base: "main", ConfirmedAt: ms(now.Add(-time.Hour))}, "s2")
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(bucket, merged, true, func(r *Record) error {
		r.OwedSeq, r.Closed, r.Merged, r.ClosedAt = 1, true, true, ms(now.Add(-time.Hour))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	revisions := map[string]uint64{Key(legacyMixed): bucket.values[Key(legacyMixed)].revision, Key(merged): bucket.values[Key(merged)].revision}
	for _, pass := range []func() error{
		func() error { return listener.PublishPending(context.Background()) },
		listener.Scan,
		func() error { return listener.PublishPending(context.Background()) },
	} {
		if err := pass(); err != nil {
			t.Fatal(err)
		}
	}
	for key, revision := range revisions {
		if v, ok := bucket.values[key]; !ok || v.revision != revision {
			t.Fatalf("after two passes and a scan the legacy record %s is at revision %d (present %t), was %d; want it unwritten and kept", key, v.revision, ok, revision)
		}
	}
	if len(stream.stored) != 0 {
		t.Fatalf("after two passes and a scan the stream holds %d copies from legacy records; want none", len(stream.stored))
	}
}

// TestAReadOfALegacyRecordIsLogged: Dispatch still reads a legacy record that is due, so a roll in
// either order loses no read, and logs each such read with the process's running count of them, so
// the log shows the reads stop after the roll. A read of a canonical record logs no such line.
func TestAReadOfALegacyRecordIsLogged(t *testing.T) {
	b := newMemBucket()
	now := time.Unix(100, 0)
	canonical := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6057"}
	for _, p := range []PullRequest{legacyMixed, canonical} {
		if _, _, err := update(b, p, true, func(r *Record) error {
			r.Owe("main")
			r.InterestUntil = ms(now.Add(time.Minute))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	gh := &conflictGitHub{}
	reader := &Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: gh, Now: func() time.Time { return now },
		Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	reader.Pass(context.Background())
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "merge state read a record kept under an earlier letter case" {
			lines = append(lines, entry)
		}
	}
	if !gh.read[legacyMixed] || len(lines) != 1 || lines[0]["key"] != Key(legacyMixed) || lines[0]["legacy_reads"] != float64(1) {
		t.Fatalf("a pass read the legacy record %t and logged %v; want the read, and one line naming %s with legacy_reads 1", gh.read[legacyMixed], lines, Key(legacyMixed))
	}
}
