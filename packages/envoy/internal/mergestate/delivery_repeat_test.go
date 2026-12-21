package mergestate

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// GitHub sends a redelivery under the delivery's own GUID (X-GitHub-Delivery), and the webhook
// listener tells the merge state of it as it told it of the first: a person's redelivery of one
// GitHub logged OK, or the redelivery sweep's, which lists failed attempts alone and so asks again
// for a delivery a person redelivered first. A repeated delivery owes no second read: the record
// keeps the GUIDs of the deliveries that owed it one (Record.Triggers), and Dispatch's reader reads
// GitHub's `mergeable` once per trigger. Here a pull request's synchronize is told twice under one
// GUID, then once under another: the record owes two reads (OwedSeq 2), not three.
func TestARepeatedPullRequestDeliveryOwesNoSecondRead(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	body := pullRequestBody("synchronize", "open", "main")
	for i, delivery := range []string{"guid-sync-1", "guid-sync-1", "guid-sync-2"} {
		if err := l.Observe(context.Background(), delivery, "pull_request", body); err != nil {
			t.Fatalf("delivery %d (%s): %v", i+1, delivery, err)
		}
	}
	r, kept := readRecord(t, b, testPR)
	if !kept || r.OwedSeq != 2 {
		t.Fatalf("record kept %t owes %d reads after three deliveries under two GUIDs, want 2", kept, r.OwedSeq)
	}
}

// A repeated push to the base owes no second read of any pull request on it, and a repeat that
// arrives after a read closed the record does not open it again: the GUIDs survive the read's
// reset of a closed record (Record.Apply). Here a push to main is told twice under one GUID, the
// reader finds the pull request merged and closes the record, and the pull request's closing
// delivery, told again, leaves it closed.
func TestARepeatedBaseOrClosingDeliveryOwesNoSecondRead(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	if _, _, err := update(b, testPR, true, func(r *Record) error {
		r.Base = "main"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	push := map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": testPR.Repo, "owner": map[string]any{"login": testPR.Owner}}}
	for range 2 {
		if err := l.Observe(context.Background(), "guid-push", "push", push); err != nil {
			t.Fatal(err)
		}
	}
	if r, _ := readRecord(t, b, testPR); r.OwedSeq != 1 {
		t.Fatalf("a push told twice under one GUID owes %d reads, want 1", r.OwedSeq)
	}

	closing := pullRequestBody("closed", "closed", "main")
	if err := l.Observe(context.Background(), "guid-close", "pull_request", closing); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	if _, _, err := update(b, testPR, false, func(r *Record) error {
		claim := r.Take(now)
		r.Apply(Answer{PullRequest: testPR, State: "MERGED", Base: "main", Seq: claim.Seq}, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := readRecord(t, b, testPR)
	if !before.Closed {
		t.Fatalf("the read of a merged pull request left the record open: %+v", before)
	}
	if err := l.Observe(context.Background(), "guid-close", "pull_request", closing); err != nil {
		t.Fatal(err)
	}
	after, _ := readRecord(t, b, testPR)
	if !after.Closed || after.OwedSeq != before.OwedSeq {
		t.Fatalf("the closing delivery told again left the record closed %t owing %d reads, want closed owing %d", after.Closed, after.OwedSeq, before.OwedSeq)
	}
}

// A record keeps the GUIDs of its last triggerMemory deliveries: past that, it forgets the oldest,
// whose repeat owes one read again, while a repeat of a later one owes none.
func TestARecordKeepsTheGUIDsOfItsLastTriggers(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	body := pullRequestBody("synchronize", "open", "main")
	observe := func(delivery string) Record {
		t.Helper()
		if err := l.Observe(context.Background(), delivery, "pull_request", body); err != nil {
			t.Fatalf("delivery %s: %v", delivery, err)
		}
		r, _ := readRecord(t, b, testPR)
		return r
	}
	var r Record
	for i := range triggerMemory + 1 {
		r = observe(fmt.Sprintf("guid-%03d", i))
	}
	if len(r.Triggers) != triggerMemory || r.Triggers[0] != "guid-001" {
		t.Fatalf("the record holds %d GUIDs from %v, want the last %d from guid-001", len(r.Triggers), r.Triggers[:min(1, len(r.Triggers))], triggerMemory)
	}
	if again := observe("guid-001"); again.OwedSeq != r.OwedSeq {
		t.Fatalf("a repeat of a kept GUID owes %d reads, want %d", again.OwedSeq, r.OwedSeq)
	}
	if again := observe("guid-000"); again.OwedSeq != r.OwedSeq+1 {
		t.Fatalf("a repeat of the forgotten GUID owes %d reads, want one more than %d", again.OwedSeq, r.OwedSeq)
	}
}

// A merged pull request's record is retired at the scan after its merge, and a repeat of one of its
// deliveries after that, with a session still subscribed, owes no read: the record that held the
// repeat's GUID is gone, and a merged pull request takes no push, reopen or second close, so the
// listener drops a delivery of a retired one as the scan drops it (Listener.retired). Here the
// record of a synchronize and of the merging close is retired, and both are told again.
func TestARepeatAfterTheMergedRecordRetiredOwesNoRead(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return time.Unix(100, 0) }
	seedRetirementRecord(t, l, b)
	closing := pullRequestBody("closed", "closed", "main")
	closing["pull_request"].(map[string]any)["merged"] = true
	deliveries := []struct {
		guid string
		body map[string]any
	}{{"guid-sync", pullRequestBody("synchronize", "open", "main")}, {"guid-merge", closing}}
	for _, d := range deliveries {
		if err := l.Observe(context.Background(), d.guid, "pull_request", d.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, kept := readRecord(t, b, testPR); kept {
		t.Fatal("the scan after the merge kept the merged pull request's record")
	}
	for _, d := range deliveries {
		if err := l.Observe(context.Background(), d.guid, "pull_request", d.body); err != nil {
			t.Fatal(err)
		}
		if r, kept := readRecord(t, b, testPR); kept {
			t.Fatalf("the repeat of %s made the retired pull request a record owing %d reads", d.guid, r.OwedSeq)
		}
	}
}

// githubGUID is the n-th delivery GUID of GitHub's form, a 36-byte UUID.
func githubGUID(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n) }

func basePushBody() map[string]any {
	return map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": testPR.Repo, "owner": map[string]any{"login": testPR.Owner}}}
}

// GitHub redelivers a delivery for three days after it delivered it
// (https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks),
// and a pull request takes more than 64 triggers in that time: each push to its base is one, and
// legion's main took 709 pushes in the 72 hours to 2026-12-21T17:25Z (`git log --first-parent`).
// Here a pull request on main takes 709 base pushes, six minutes apart, and then GitHub's
// redelivery of the first, 72 hours after it: the redelivery owes no read.
func TestARedeliveryWithinGitHubsThreeDaysOwesNoReadPastSixtyFourTriggers(t *testing.T) {
	const pushes = 709
	start := time.Date(2026, 12, 18, 17, 25, 0, 0, time.UTC)
	now := start
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	if _, _, err := update(b, testPR, true, func(r *Record) error {
		r.Base = "main"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := range pushes {
		now = start.Add(time.Duration(i) * 6 * time.Minute)
		if err := l.Observe(context.Background(), githubGUID(i), "push", basePushBody()); err != nil {
			t.Fatalf("push %d: %v", i, err)
		}
	}
	before, _ := readRecord(t, b, testPR)
	if before.OwedSeq != pushes {
		t.Fatalf("UNKNOWN: %d distinct pushes owe %d reads, want %d: the pushes did not reach the record", pushes, before.OwedSeq, pushes)
	}
	now = start.Add(72 * time.Hour)
	if err := l.Observe(context.Background(), githubGUID(0), "push", basePushBody()); err != nil {
		t.Fatal(err)
	}
	if after, _ := readRecord(t, b, testPR); after.OwedSeq != before.OwedSeq {
		t.Fatalf("GitHub's redelivery of the first of %d pushes, 72 hours after it, owes %d more reads, want none", pushes, after.OwedSeq-before.OwedSeq)
	}
}

// The scan compacts a closed record ClosedRetention (60 days) after the close it saw first
// (Listener.pruneOne). A redelivery of that close comes within three days of it, so it meets the
// record before the compaction. A record keeps the ClosedAt of an earlier close, though, when the
// listener never took the reopen after it (a delivery that comes while the merge-state store opens
// owes nothing) and no read found the pull request open; a later close then meets a compaction
// within its own three days. Here the later close comes 59 days after the first, a session that
// subscribes after it has the reader find the pull request closed, the scan compacts the record at
// 60 days, and GitHub redelivers the later close a day after it: the redelivery owes no read. The
// compaction keeps no GUID GitHub can no longer redeliver.
func TestARedeliveredCloseOwesNoReadAfterTheScanCompactedItsRecord(t *testing.T) {
	closing := pullRequestBody("closed", "closed", "main")
	readClosed := func(t *testing.T, b *memBucket, now time.Time) {
		t.Helper()
		if _, _, err := update(b, testPR, false, func(r *Record) error {
			if !r.Due(now) {
				return fmt.Errorf("UNKNOWN: the record is not due for the reader's read: %+v", *r)
			}
			claim := r.Take(now)
			r.Apply(Answer{PullRequest: testPR, State: "CLOSED", Base: "main", Seq: claim.Seq}, now)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the close that set ClosedAt meets no compaction within three days, and the compaction forgets it", func(t *testing.T) {
		t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		now := t0
		l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
		l.Now = func() time.Time { return now }
		// The session's first scan gives the pull request its record, so the later scan owes no read.
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		if err := l.Observe(context.Background(), "guid-close", "pull_request", closing); err != nil {
			t.Fatal(err)
		}
		readClosed(t, b, now)
		now = t0.Add(72 * time.Hour)
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		before, _ := readRecord(t, b, testPR)
		if !before.Closed || before.ClosedAt != ms(t0) {
			t.Fatalf("the scan 72 hours after the close compacted the record or left it open: %+v", before)
		}
		if err := l.Observe(context.Background(), "guid-close", "pull_request", closing); err != nil {
			t.Fatal(err)
		}
		if after, _ := readRecord(t, b, testPR); after.OwedSeq != before.OwedSeq || !after.Closed {
			t.Fatalf("the redelivered close owes %d more reads and left the record closed %t, want none and closed", after.OwedSeq-before.OwedSeq, after.Closed)
		}
		now = t0.Add(ClosedRetention)
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		if compacted, _ := readRecord(t, b, testPR); !compacted.Closed || compacted.ClosedAt != 0 || len(compacted.Triggers) != 0 {
			t.Fatalf("the scan at 60 days left the record closed %t, ClosedAt %d and %d GUIDs; want it compacted, with no GUID: the close's, 57 days old, is past GitHub's three days", compacted.Closed, compacted.ClosedAt, len(compacted.Triggers))
		}
	})
	t.Run("a later close after a reopen the listener never took meets the compaction", func(t *testing.T) {
		t0 := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		now := t0
		subs := staticSubscribers{}
		l, b, _ := newTestListener(subs)
		l.Now = func() time.Time { return now }
		if _, _, err := update(b, testPR, true, func(r *Record) error {
			r.Base = "main"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.Observe(context.Background(), "guid-close-1", "pull_request", closing); err != nil {
			t.Fatal(err)
		}
		// The pull request reopens on the next day, and the listener never takes that delivery.
		laterClose := t0.Add(59 * 24 * time.Hour)
		now = laterClose
		if err := l.Observe(context.Background(), "guid-close-2", "pull_request", closing); err != nil {
			t.Fatal(err)
		}
		now = laterClose.Add(time.Hour)
		subs[testPR] = []string{"s1"}
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		readClosed(t, b, now)
		now = t0.Add(ClosedRetention)
		if err := l.Scan(); err != nil {
			t.Fatal(err)
		}
		compacted, _ := readRecord(t, b, testPR)
		if !compacted.Closed || compacted.ClosedAt != 0 {
			t.Fatalf("UNKNOWN: the scan at 60 days did not compact the record: %+v", compacted)
		}
		if len(compacted.Triggers) != 1 {
			t.Errorf("the compaction kept %d GUIDs, want 1: the later close's, which GitHub can still redeliver, and not the first close's, 60 days old", len(compacted.Triggers))
		}
		now = laterClose.Add(25 * time.Hour)
		if age := now.Sub(laterClose); age >= 72*time.Hour {
			t.Fatalf("UNKNOWN: the redelivery comes %s after the later close, past GitHub's three days", age)
		}
		if err := l.Observe(context.Background(), "guid-close-2", "pull_request", closing); err != nil {
			t.Fatal(err)
		}
		after, _ := readRecord(t, b, testPR)
		if after.OwedSeq != compacted.OwedSeq || !after.Closed || after.Due(now) {
			t.Fatalf("GitHub's redelivery of the later close, %s after it and after the compaction, owes %d more reads, left the record closed %t and due %t; want no read owed, closed, not due",
				now.Sub(laterClose), after.OwedSeq-compacted.OwedSeq, after.Closed, after.Due(now))
		}
	})
}

// A redelivery is itself a delivery GitHub can redeliver for three days after it, so a repeat
// renews its GUID. Here a synchronize, a push to the base or a close comes at 0 hours, 100 pushes to
// the base come over the next 70 hours, GitHub redelivers the first delivery at 70 hours and
// redelivers that redelivery at 140 hours: neither owes a read.
func TestARedeliveryRenewsItsGUIDForThreeMoreDays(t *testing.T) {
	for _, tc := range []struct {
		event string
		body  map[string]any
	}{
		{"pull_request", pullRequestBody("synchronize", "open", "main")},
		{"push", basePushBody()},
		{"pull_request", pullRequestBody("closed", "closed", "main")},
	} {
		name := tc.event
		if action, ok := tc.body["action"].(string); ok {
			name += " " + action
		}
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
			now := start
			l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
			l.Now = func() time.Time { return now }
			if _, _, err := update(b, testPR, true, func(r *Record) error {
				r.Base = "main"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := l.Observe(context.Background(), "guid-renewed", tc.event, tc.body); err != nil {
				t.Fatal(err)
			}
			for i := range 100 {
				now = start.Add(time.Duration(i+1) * 42 * time.Minute)
				if err := l.Observe(context.Background(), githubGUID(i), "push", basePushBody()); err != nil {
					t.Fatalf("push %d: %v", i, err)
				}
			}
			if r, _ := readRecord(t, b, testPR); r.OwedSeq != 101 {
				t.Fatalf("UNKNOWN: 101 distinct deliveries owe %d reads, want 101: the pushes did not reach the record", r.OwedSeq)
			}
			for _, at := range []time.Duration{70 * time.Hour, 140 * time.Hour} {
				now = start.Add(at)
				before, _ := readRecord(t, b, testPR)
				if err := l.Observe(context.Background(), "guid-renewed", tc.event, tc.body); err != nil {
					t.Fatal(err)
				}
				if after, _ := readRecord(t, b, testPR); after.OwedSeq != before.OwedSeq {
					t.Fatalf("the delivery redelivered at %s owes %d more reads, want none", at, after.OwedSeq-before.OwedSeq)
				}
			}
		})
	}
}

// A record forgets a GUID once GitHub can no longer redeliver it, so it holds the GUIDs of its last
// three days alone. Here a synchronize comes four days after another: the record holds one GUID.
func TestARecordForgetsAGUIDGitHubCanNoLongerRedeliver(t *testing.T) {
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	now := start
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	sync := pullRequestBody("synchronize", "open", "main")
	for i, at := range []time.Duration{0, 96 * time.Hour} {
		now = start.Add(at)
		if err := l.Observe(context.Background(), githubGUID(i), "pull_request", sync); err != nil {
			t.Fatal(err)
		}
	}
	if r, _ := readRecord(t, b, testPR); r.OwedSeq != 2 || len(r.Triggers) != 1 {
		t.Fatalf("two synchronizes four days apart owe %d reads and leave %d GUIDs, want 2 reads and 1 GUID", r.OwedSeq, len(r.Triggers))
	}
}

// A record keeps at most triggerMemory GUIDs, and at that cap it still fits the bucket's value: the
// bucket sets no max value size, so the hub's max_payload of 1 MiB bounds it. The cap holds four
// times the busiest three days measured, 709 pushes to legion's main. Here a pull request takes
// triggerMemory+1 synchronizes of GitHub's 36-byte GUIDs a minute apart, within three days: the
// record keeps all of the first 2,836, then drops the first past the cap, and its GUIDs take at most
// 53 bytes each, a quarter of 1 MiB at most for the whole record. A repeat of a kept GUID owes no
// read, and of the dropped one owes one.
func TestARecordKeepsAtMostTriggerMemoryGUIDsAndFitsItsValue(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	now := start
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	l.Now = func() time.Time { return now }
	sync := pullRequestBody("synchronize", "open", "main")
	observe := func(guid string) Record {
		t.Helper()
		if err := l.Observe(context.Background(), guid, "pull_request", sync); err != nil {
			t.Fatalf("delivery %s: %v", guid, err)
		}
		r, _ := readRecord(t, b, testPR)
		return r
	}
	const busiest = 4 * 709
	for i := range max(triggerMemory+1, busiest) {
		now = start.Add(time.Duration(i) * time.Minute)
		if err := l.Observe(context.Background(), githubGUID(i), "pull_request", sync); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
		if i+1 != busiest {
			continue
		}
		if r, _ := readRecord(t, b, testPR); len(r.Triggers) != busiest {
			t.Fatalf("%d deliveries within %s leave %d GUIDs, want all %d", busiest, now.Sub(start), len(r.Triggers), busiest)
		}
	}
	r, _ := readRecord(t, b, testPR)
	if len(r.Triggers) != triggerMemory {
		t.Fatalf("%d deliveries leave %d GUIDs, want the cap, %d", triggerMemory+1, len(r.Triggers), triggerMemory)
	}
	triggers, err := json.Marshal(r.Triggers)
	if err != nil {
		t.Fatal(err)
	}
	record, err := encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(triggers) > triggerMemory*53+1 || len(record) > 1<<18 {
		t.Fatalf("at the cap the GUIDs take %d bytes and the record %d, want at most %d and %d", len(triggers), len(record), triggerMemory*53+1, 1<<18)
	}
	now = now.Add(time.Minute)
	if again := observe(githubGUID(1)); again.OwedSeq != r.OwedSeq {
		t.Fatalf("a repeat of a kept GUID owes %d more reads, want none", again.OwedSeq-r.OwedSeq)
	}
	if again := observe(githubGUID(0)); again.OwedSeq != r.OwedSeq+1 {
		t.Fatalf("a repeat of the GUID dropped at the cap owes %d more reads, want one", again.OwedSeq-r.OwedSeq)
	}
}

// No signature covers X-GitHub-Delivery, so a signed body sent again under a forged header chooses
// the GUID, of any length and bytes. A record keeps such an id in at most 64 bytes, as JSON writes
// it, so its cap still bounds its size, and a repeat of the id still owes no read while another
// id owes its own. Here a synchronize comes under a 4,096-byte id, under one that differs only in
// its last byte, and under a 64-byte one that JSON writes in 384, and then each again.
func TestARecordKeepsAnyDeliveryIDInBoundedBytes(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	sync := pullRequestBody("synchronize", "open", "main")
	long := strings.Repeat("a", 4095)
	ids := []string{long + "1", long + "2", strings.Repeat("<", 64)}
	for range 2 {
		for _, id := range ids {
			if err := l.Observe(context.Background(), id, "pull_request", sync); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, _ := readRecord(t, b, testPR)
	if r.OwedSeq != uint64(len(ids)) {
		t.Errorf("%d ids told twice each owe %d reads, want %d", len(ids), r.OwedSeq, len(ids))
	}
	triggers, err := json.Marshal(r.Triggers)
	if err != nil {
		t.Fatal(err)
	}
	if bound := 2 + len(ids)*(64+2+1+13+1) - 1; len(triggers) > bound {
		t.Errorf("the record keeps %d ids in %d bytes of JSON, want at most %d: 64 bytes for each id", len(ids), len(triggers), bound)
	}
}
