package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// receiptFirstEpoch is the copy stream incarnation the receipts below name.
const receiptFirstEpoch int64 = 700

// checkRunReceiptRaw is a receipt of check run 7 at readerSHA, of delivery, in the copy stream of
// receiptFirstEpoch, naming rawSeq, as the receipt stream holds it at receiptSeq. mark is "" for a first
// receipt, or the mark it carries besides receipt_first: copy_accepted. A check run's
// receipt names no context (contracts.GitHubCIReceipt), so its gap names none and touches every name,
// build too.
func checkRunReceiptRaw(t *testing.T, delivery string, rawSeq, receiptSeq uint64, mark string) Raw {
	t.Helper()
	marks := ""
	if mark != "" {
		marks = fmt.Sprintf(`,%q:true`, mark)
	}
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"check_run","object_id":7,`+
		`"raw_stream":%q,"raw_sequence":%d,"raw_epoch":%d,"receipt_first":true%s}`,
		readerSHA, cievidence.CopiesStream, rawSeq, receiptFirstEpoch, marks)
	raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed", Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, 900, receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	raw.PublishedAt = time.Now().UTC()
	return raw
}

// applyReceipts commits raws as one batch of the receipt intake, as applyCommitted does, and fails the
// test on a receipt that the intake refuses or parks.
func applyReceipts(t *testing.T, pool *store.Pool, registry *Registry, raws ...Raw) []Result {
	t.Helper()
	results := applyCommitted(t, pool, registry, raws...)
	for i, result := range results {
		if result.Refused != "" || result.Parked != "" {
			t.Fatalf("receipt %d of the batch: refused %q, parked %q", i, result.Refused, result.Parked)
		}
	}
	return results
}

// buildHeld is whether the check selection reads build at readerSHA as unread for an uncovered receipt.
func buildHeld(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	return slices.ContainsFunc(readHead(t, pool, testRepo, readerSHA).Touching("build"),
		func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied })
}

// changedHeads is the heads whose facts the batch's results say changed (Applied), one entry each.
func changedHeads(results []Result) []string {
	var heads []string
	for _, result := range results {
		for _, applied := range result.Applied {
			heads = append(heads, strings.ToLower(applied.Repo)+"@"+applied.SHA)
		}
	}
	return heads
}

// Main publishes its one receipt after the broker accepts the copy, so at the place of a first receipt
// in the receipt stream main's record holds no receipt. A first receipt alone (copy_seq 0) therefore
// holds no context and changes no head's facts, whatever comes after it that names no accepted copy:
// a redelivery's first receipt, in its own batch or the same one, or nothing at all. The receipt of the
// accepted copy holds build from its commit and marks the head, as main's receipt does, until the copy
// applies. The readers that choose between the record and GitHub read the same view, so they read the
// record past a first receipt, as main's read the record with no receipt.
// Control: the receipt of the accepted copy holds build and changes the head (the hold and the change
// are visible to these checks).
// Mutants: the view holds a first receipt (build held after it; fails); a first receipt marks its head
// changed (the head is changed after it; fails); the receipt of an accepted copy holds nothing (the
// control fails).
func TestAFirstReceiptAloneHoldsNoContextAndChangesNoHead(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	head := []string{testRepo + "@" + readerSHA}
	for _, order := range []struct {
		name    string
		batches [][]Raw
	}{
		{"a first receipt", [][]Raw{{checkRunReceiptRaw(t, "alone", 5, 1, "")}}},
		{"a first receipt, then a redelivery's first receipt", [][]Raw{
			{checkRunReceiptRaw(t, "alone", 5, 1, "")}, {checkRunReceiptRaw(t, "alone", 8, 3, "")},
		}},
		{"a redelivery's first receipt, then the first receipt it follows", [][]Raw{
			{checkRunReceiptRaw(t, "alone", 8, 3, "")}, {checkRunReceiptRaw(t, "alone", 5, 1, "")},
		}},
		{"two first receipts in one batch", [][]Raw{
			{checkRunReceiptRaw(t, "alone", 5, 1, ""), checkRunReceiptRaw(t, "alone", 8, 3, "")},
		}},
	} {
		pool, _ := testPool(t)
		for i, batch := range order.batches {
			if got := changedHeads(applyReceipts(t, pool, registry, batch...)); len(got) != 0 {
				t.Errorf("%s: batch %d changed %v, want nothing, as main's record holds no receipt there", order.name, i+1, got)
			}
		}
		if buildHeld(t, pool) {
			t.Errorf("%s: build reads %s; want it read as main's record, which holds no receipt", order.name, GapCICopyNotApplied)
		}
		view, err := Read(t.Context(), pool, testRepo, readerSHA)
		if err != nil {
			t.Fatal(err)
		}
		if checks := view.Checks(); !checks.Whole() {
			t.Errorf("%s: the readers' view is not whole (gaps %+v); want the record, as main's readers read it", order.name, checks.Missing)
		}
	}
	pool, _ := testPool(t)
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 9, 1, ""))
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 9, 2, "copy_accepted"))); !slices.Equal(got, head) {
		t.Errorf("control: the receipt of the accepted copy changed %v, want %v", got, head)
	}
	if !buildHeld(t, pool) {
		t.Fatal("control: the receipt of the accepted copy holds nothing; want build held until the copy applies, as main's receipt holds it")
	}
	if _, err := pool.Exec(t.Context(), `insert into applied_deliveries (delivery_id, effect) values ('accepted', 'ci_check_run')`); err != nil {
		t.Fatal(err)
	}
	if buildHeld(t, pool) {
		t.Errorf("once the copy applies, build still reads %s", GapCICopyNotApplied)
	}
}

// A receipt stored before its copy, with no copy accepted (copy_seq 0), is neither in the oldest unread
// head's age nor set aside, and the repair neither lists nor claims it, also in a ready loss range: main
// publishes its one receipt only after the broker accepts the copy, so main holds no receipt there.
// Control: the same receipt at the copy the stream accepted, in the range, is awaited and claimed.
// Mutant: the view holds a receipt with no accepted copy (it is set aside; fails).
func TestAFirstReceiptWithNoAcceptedCopyIsNeitherAwaitedNorSetAside(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	step := &RepairStep{Pool: rig.pool, Publisher: &lanerepair.Publisher{}}
	const guid = "receipt"
	for _, accepted := range []bool{false, true} {
		name := map[bool]string{false: "no copy accepted", true: "control: its copy accepted"}[accepted]
		rig.exec(`delete from ci_receipt_debts`)
		rig.exec(`delete from ci_loss_recovery`)
		bound, copySeq := int64(50), int64(0)
		if accepted {
			bound, copySeq = 30, 50
		}
		rig.store(guid, 91, awaitedStream, bound, cievidence.CopiesStream, 13*time.Hour)
		rig.exec(`update ci_receipt_debts set copy_seq = $1 where delivery_guid = $2`, copySeq, guid)
		rig.lose("ready", "")
		rig.store("newer", 99, awaitedStream, 160, cievidence.CopiesStream, 10*time.Minute)
		read, err := ReadCIReceipts(t.Context(), rig.pool)
		if err != nil {
			t.Fatal(err)
		}
		if !read.Serving || read.Oldest == nil {
			t.Fatalf("%s: the read is serving %t with the oldest receipt %v, want the newer one at least", name, read.Serving, read.Oldest)
		}
		if age := read.ReadAt.Sub(*read.Oldest); age > 30*time.Minute != accepted || read.SetAside != 0 {
			t.Errorf("%s: the oldest awaited receipt is %v old and %d are set aside; want the receipt awaited %t, else the newer one of 10 minutes, and none set aside",
				name, age, read.SetAside, accepted)
		}
		listed, err := step.receiptPage(t.Context(), "octo-org", awaitedStream, 50, 50, lossPosition{}, 1, gitHubLimits{})
		if err != nil {
			t.Fatal(err)
		}
		claimed := false
		if len(listed) == 1 && !listed[0].skippable {
			if claimed, err = step.claimExpiredReceipt(t.Context(), listed[0].receiptDebt, 1000); err != nil {
				t.Fatal(err)
			}
		}
		if claimed != accepted {
			t.Errorf("%s: the repair claims the receipt: %t, want %t", name, claimed, accepted)
		}
	}
}
