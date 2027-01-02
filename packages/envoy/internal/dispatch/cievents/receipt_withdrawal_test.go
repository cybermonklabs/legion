package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withdrawalEpoch is the copy stream incarnation the receipts below name.
const withdrawalEpoch int64 = 700

// checkRunReceiptRaw is a receipt of check run 7 at readerSHA, of delivery, in the copy stream of
// withdrawalEpoch, naming rawSeq, as the receipt stream holds it at receiptSeq. mark is "" for a first
// receipt, or the mark it carries besides receipt_first: copy_accepted or withdrawn. A check run's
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
		readerSHA, cievidence.CopiesStream, rawSeq, withdrawalEpoch, marks)
	raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: delivery,
		Topic: cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed", Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}, 900, receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	// A first receipt holds its context for 72 hours after it was published.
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

// The listener stores a withdrawn receipt where the attempt whose first receipt it stored ends with no
// receipt of an accepted copy; main stores no receipt there. The withdrawal ends the hold of the first
// receipt it names, and of a first receipt it names whose lower bound is at or below its own, so the
// check selection reads the context as main's record does, and the withdrawal marks the head changed
// only where it ends a hold. A withdrawal holds no row of its own: it is insert-only, and the intake can
// apply it before the receipt it names (a receipt handed back), or both in one batch.
// Controls: the first receipt holds build (the reader sees the hold); a withdrawal of another delivery,
// one whose bound is below the receipt's, and a second copy of the withdrawal each leave the hold or
// change nothing.
// Mutants: the intake ignores withdrawals (withdrawReceipt writes nothing; build stays held; fails);
// the view ignores withdrawals (build stays held; fails); every withdrawal marks its head changed (the
// control withdrawals change the head; fails).
func TestAWithdrawalEndsTheHoldOfTheFirstReceiptItNames(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	head := []string{testRepo + "@" + readerSHA}
	if buildHeld(t, pool) {
		t.Fatal("control: build is held before any receipt")
	}
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "failed-copy", 5, 1, ""))); !slices.Equal(got, head) {
		t.Errorf("the first receipt changed %v, want %v", got, head)
	}
	if !buildHeld(t, pool) {
		t.Fatal("control: the first receipt holds nothing")
	}
	for _, control := range []struct {
		name string
		raw  Raw
	}{
		{"a withdrawal of another delivery", checkRunReceiptRaw(t, "another-delivery", 5, 2, "withdrawn")},
		{"a withdrawal whose bound is below the receipt's", checkRunReceiptRaw(t, "failed-copy", 4, 3, "withdrawn")},
	} {
		if got := changedHeads(applyReceipts(t, pool, registry, control.raw)); len(got) != 0 {
			t.Errorf("%s changed %v, want nothing", control.name, got)
		}
		if !buildHeld(t, pool) {
			t.Errorf("%s ended the first receipt's hold", control.name)
		}
	}
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "failed-copy", 5, 4, "withdrawn"))); !slices.Equal(got, head) {
		t.Errorf("the withdrawal that ends the hold changed %v, want %v", got, head)
	}
	if buildHeld(t, pool) {
		t.Errorf("once the first receipt is withdrawn, build still reads %s; want it read as main's record, which holds no receipt", GapCICopyNotApplied)
	}
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "failed-copy", 5, 5, "withdrawn"))); len(got) != 0 {
		t.Errorf("a second copy of the withdrawal changed %v, want nothing", got)
	}
	var debts, withdrawals int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from ci_receipt_debts where delivery_guid = 'failed-copy'),
		(select count(*) from ci_receipt_withdrawals)`).Scan(&debts, &withdrawals); err != nil {
		t.Fatal(err)
	}
	if debts != 1 || withdrawals != 3 {
		t.Errorf("the record holds %d receipt rows of the delivery and %d withdrawals, want 1 and 3 (insert-only)", debts, withdrawals)
	}
}

// A withdrawal ends no hold of a receipt of an accepted copy: the listener withdraws a receipt whose
// copy_accepted receipt it could not store, and where that receipt was stored after all, main's one receipt
// was too, and holds the context until the copy applies.
// Control: the first receipt alone is withdrawn (the same withdrawal ends a hold).
// Mutant: a withdrawal ends the hold of any row of its delivery (build served while the accepted copy is
// not applied; fails).
func TestAWithdrawalLeavesTheReceiptOfAnAcceptedCopy(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 5, 1, ""), checkRunReceiptRaw(t, "accepted", 9, 2, "copy_accepted"))
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 5, 3, "withdrawn"))); len(got) != 0 {
		t.Errorf("a withdrawal after the receipt of the accepted copy changed %v, want nothing", got)
	}
	if !buildHeld(t, pool) {
		t.Errorf("a withdrawal ended the hold of the receipt of an accepted copy; want it held until the copy applies, as main's receipt holds it")
	}
	control, _ := testPool(t)
	applyReceipts(t, control, registry, checkRunReceiptRaw(t, "accepted", 5, 1, ""), checkRunReceiptRaw(t, "accepted", 5, 3, "withdrawn"))
	if buildHeld(t, control) {
		t.Errorf("control: the same withdrawal of a first receipt alone does not end its hold")
	}
}

// The intake can apply a withdrawal before the first receipt it names, or in the same batch; either way
// the first receipt holds nothing. A redelivery's first receipt, whose row keeps the lowest bound, holds
// nothing after the first attempt's withdrawal, as main stores nothing for it, and its receipt of the
// accepted copy holds the context until the copy applies, as main's receipt does.
// Controls: the redelivery's receipt of the accepted copy holds build (the hold is readable); the same
// batch without the withdrawal holds it.
// Mutants: a withdrawal applied before its receipt ends nothing (build held; fails); a withdrawal ends a
// row whose copy is accepted (build served while the copy is not applied; fails).
func TestAWithdrawalHoldsInAnyOrderTheIntakeAppliesIt(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	for _, order := range []struct {
		name    string
		batches [][]Raw
		held    bool
	}{
		{"the withdrawal before the receipt", [][]Raw{
			{checkRunReceiptRaw(t, "early", 5, 2, "withdrawn")}, {checkRunReceiptRaw(t, "early", 5, 1, "")},
		}, false},
		{"both in one batch", [][]Raw{
			{checkRunReceiptRaw(t, "early", 5, 1, ""), checkRunReceiptRaw(t, "early", 5, 2, "withdrawn")},
		}, false},
		{"control: the batch without the withdrawal", [][]Raw{{checkRunReceiptRaw(t, "early", 5, 1, "")}}, true},
	} {
		pool, _ := testPool(t)
		for _, batch := range order.batches {
			applyReceipts(t, pool, registry, batch...)
		}
		if got := buildHeld(t, pool); got != order.held {
			t.Errorf("%s: build held %t, want %t", order.name, got, order.held)
		}
	}

	pool, _ := testPool(t)
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "redelivered", 5, 1, ""))
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "redelivered", 5, 2, "withdrawn"))
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "redelivered", 8, 3, ""))
	if buildHeld(t, pool) {
		t.Errorf("the redelivery's first receipt holds build after the first attempt's withdrawal; want it served, as main stores nothing before the copy is accepted")
	}
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "redelivered", 11, 4, "copy_accepted"))
	if !buildHeld(t, pool) {
		t.Errorf("the redelivery's receipt of its accepted copy does not hold build; want it held until the copy applies, as main's receipt holds it")
	}
	if _, err := pool.Exec(t.Context(), `insert into applied_deliveries (delivery_id, effect) values ('redelivered', 'ci_check_run')`); err != nil {
		t.Fatal(err)
	}
	if buildHeld(t, pool) {
		t.Errorf("once the copy applies, build still reads %s", GapCICopyNotApplied)
	}
}

// ReadPastFirstReceipts answers the check selection's view, which holds a first receipt's context, and
// that it is whole but for first receipts, where main, which stores no receipt before the copy is
// accepted, holds nothing. A receipt of an accepted copy, which main's receipt stands for, leaves it
// not whole.
// Controls: with no receipt it is whole (the reader sees no other gap); the first receipt's gap is in
// the view (the check selection still holds the context).
// Mutant: a first receipt leaves it not whole (whole false while only the first receipt holds; fails);
// a receipt of an accepted copy leaves it whole (fails).
func TestReadPastFirstReceiptsIsWholeWhereOnlyAFirstReceiptHolds(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	read := func(step string, wantWhole, wantHeld bool) {
		t.Helper()
		view, whole, err := ReadPastFirstReceipts(t.Context(), pool, testRepo, readerSHA)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		held := slices.ContainsFunc(view.Touching("build"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied })
		if whole != wantWhole || held != wantHeld {
			t.Errorf("%s: whole %t and build held %t, want %t and %t (gaps %+v)", step, whole, held, wantWhole, wantHeld, view.Missing)
		}
	}
	read("control: with no receipt", true, false)
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "first", 5, 1, ""))
	read("while a first receipt holds", true, true)
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "first", 9, 2, "copy_accepted"))
	read("while the receipt of the accepted copy holds", false, true)
}
