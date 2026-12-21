package mergestate

import (
	"context"
	"fmt"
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
