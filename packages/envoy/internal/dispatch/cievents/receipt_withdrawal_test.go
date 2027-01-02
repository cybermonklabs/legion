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
	// A first receipt holds its context until the intake applies a receipt published a minute after it.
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
// receipts of its delivery published before it whose lower bound is at or below its own, so the check
// selection reads the context as main's record does, and the withdrawal marks the head changed only
// where it ends a hold. A withdrawal changes no receipt row: it is insert-only, one row for each
// withdrawal message, and the intake can apply it before the receipt it names (a receipt handed back),
// or both in one batch.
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
	if debts != 1 || withdrawals != 4 {
		t.Errorf("the record holds %d receipt rows of the delivery and %d withdrawals, want 1 and 4 (insert-only)", debts, withdrawals)
	}
}

// A withdrawal ends no hold of a receipt of an accepted copy: the listener withdraws a receipt whose
// copy_accepted receipt it could not store, and where that receipt was stored after all, main's one receipt
// was too, and holds the context until the copy applies. Here no other copy came between the first
// receipt and the copy, so the copy's sequence is the first receipt's bound, and the withdrawal's.
// Control: the first receipt alone is withdrawn (the same withdrawal ends a hold).
// Mutant: a withdrawal ends the hold of any row of its delivery (build served while the accepted copy is
// not applied; fails).
func TestAWithdrawalLeavesTheReceiptOfAnAcceptedCopy(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 9, 1, ""), checkRunReceiptRaw(t, "accepted", 9, 2, "copy_accepted"))
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "accepted", 9, 3, "withdrawn"))); len(got) != 0 {
		t.Errorf("a withdrawal after the receipt of the accepted copy changed %v, want nothing", got)
	}
	if !buildHeld(t, pool) {
		t.Errorf("a withdrawal ended the hold of the receipt of an accepted copy; want it held until the copy applies, as main's receipt holds it")
	}
	control, _ := testPool(t)
	applyReceipts(t, control, registry, checkRunReceiptRaw(t, "accepted", 9, 1, ""), checkRunReceiptRaw(t, "accepted", 9, 3, "withdrawn"))
	if buildHeld(t, control) {
		t.Errorf("control: the same withdrawal of a first receipt alone does not end its hold")
	}
}

// The intake can apply a withdrawal before the first receipt it names, or in the same batch; either way
// the first receipt holds nothing. A redelivery is a later attempt of the delivery (the listener's
// repeat guard holds one attempt at a time), so its first receipt stands after the first attempt's
// withdrawal in the receipt stream: it holds build, as main's receipt of the redelivery holds it at
// the same position, until its own withdrawal, in whatever order the intake applies the two, or its
// receipt of the accepted copy, which holds build until the copy applies, as main's receipt does.
// Controls: the redelivery's receipt of the accepted copy holds build (the hold is readable); the same
// batch without the withdrawal holds it.
// Mutants: a withdrawal applied before its receipt ends nothing (build held; fails); a withdrawal ends
// the later attempts' first receipts (the redelivery's first receipt holds nothing; fails); a withdrawal
// ends a row whose copy is accepted (build served while the copy is not applied; fails).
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
	if buildHeld(t, pool) {
		t.Fatal("control: the first attempt's withdrawal does not end its first receipt's hold")
	}
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "redelivered", 8, 3, ""))); len(got) != 1 {
		t.Errorf("the redelivery's first receipt changed %v, want its head: it holds build again", got)
	}
	if !buildHeld(t, pool) {
		t.Errorf("the redelivery's first receipt holds nothing after the first attempt's withdrawal; want build held, as main's receipt of the redelivery holds it at the same position")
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

	for _, order := range []struct {
		name    string
		batches [][]Raw
	}{
		{"the redelivery's withdrawal after its first receipt", [][]Raw{
			{checkRunReceiptRaw(t, "twice", 5, 1, "")}, {checkRunReceiptRaw(t, "twice", 5, 2, "withdrawn")},
			{checkRunReceiptRaw(t, "twice", 8, 3, "")}, {checkRunReceiptRaw(t, "twice", 8, 4, "withdrawn")},
		}},
		{"the redelivery's withdrawal before its first receipt", [][]Raw{
			{checkRunReceiptRaw(t, "twice", 5, 1, "")}, {checkRunReceiptRaw(t, "twice", 5, 2, "withdrawn")},
			{checkRunReceiptRaw(t, "twice", 8, 4, "withdrawn")}, {checkRunReceiptRaw(t, "twice", 8, 3, "")},
		}},
	} {
		pool, _ := testPool(t)
		for _, batch := range order.batches {
			applyReceipts(t, pool, registry, batch...)
		}
		if buildHeld(t, pool) {
			t.Errorf("%s: build held; want it served once each attempt's first receipt is withdrawn, as main stores nothing", order.name)
		}
	}
}

// The intake can apply a withdrawal of an earlier attempt after a later attempt's first receipt (the
// withdrawal was handed back and delivered again). It stands before that first receipt in the receipt
// stream, so it ends no hold and marks nothing: the later attempt's first receipt holds build, as
// main's receipt of that attempt would, until its own withdrawal.
// Control: the later attempt's own withdrawal ends the hold and marks the head.
// Mutants: the view ignores the withdrawal's place (build served; fails); the withdrawal's mark ignores
// its place (the late withdrawal marks the head changed; fails).
func TestALateWithdrawalOfAnEarlierAttemptEndsNoHold(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "late", 5, 1, ""))
	applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "late", 8, 3, ""))
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "late", 5, 2, "withdrawn"))); len(got) != 0 {
		t.Errorf("the first attempt's withdrawal, applied after the redelivery's first receipt, changed %v; want nothing", got)
	}
	if !buildHeld(t, pool) {
		t.Errorf("the first attempt's withdrawal ended the redelivery's first receipt's hold; want build held until the redelivery's own withdrawal")
	}
	if got := changedHeads(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "late", 8, 4, "withdrawn"))); len(got) != 1 {
		t.Errorf("control: the redelivery's own withdrawal changed %v, want its head", got)
	}
	if buildHeld(t, pool) {
		t.Errorf("control: the redelivery's own withdrawal left build held")
	}
}

// A first receipt that no withdrawal ends holds until the intake applies a receipt published more than
// a minute after it. A redelivery's first receipt takes the row's place and time (first_receipt_at), so
// it holds for its own minute, as main's receipt of the redelivery holds at the same position, though
// its row was stored minutes before by the first attempt.
// Control: the first attempt's receipt holds until the later receipt's publish passes its minute.
// Mutant: the minute counts from the row's received_at (the redelivery's first receipt holds nothing;
// fails).
func TestARedeliverysFirstReceiptHoldsForItsOwnMinute(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	now := time.Now().UTC()
	appliedThrough := func(at time.Time) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at,
				last_commit_at, applied_receipt_published_at)
			values ($1, 0, 900, 0, $2, now(), $2)
			on conflict (durable, worker) do update set applied_receipt_published_at = excluded.applied_receipt_published_at`,
			cievidence.ReceiptsDurable, at); err != nil {
			t.Fatal(err)
		}
	}
	first := checkRunReceiptRaw(t, "slow", 5, 1, "")
	first.PublishedAt = now.Add(-5 * time.Minute)
	applyReceipts(t, pool, registry, first)
	appliedThrough(now.Add(-4*time.Minute - time.Second))
	if !buildHeld(t, pool) {
		t.Fatal("control: the first receipt holds nothing before a receipt published a minute after it is applied")
	}
	appliedThrough(now.Add(-3 * time.Minute))
	if buildHeld(t, pool) {
		t.Fatal("control: the first receipt still holds after the intake applied a receipt published two minutes after it")
	}
	redelivered := checkRunReceiptRaw(t, "slow", 8, 2, "")
	redelivered.PublishedAt = now.Add(-2*time.Minute - 30*time.Second)
	applyReceipts(t, pool, registry, redelivered)
	if !buildHeld(t, pool) {
		t.Errorf("the redelivery's first receipt, published 30 seconds before the newest receipt applied, holds nothing; want build held for its own minute")
	}
	appliedThrough(now)
	if buildHeld(t, pool) {
		t.Errorf("the redelivery's first receipt still holds after the intake applied a receipt published two minutes after it")
	}
}

// ReadChecksOrFirstReceipts answers the check selection's view, which holds a first receipt's context
// as main's receipt holds it, and whether first receipts alone hold it, with the head's evidence
// generation, which each receipt that changes the head raises: a reader that reads GitHub for such a
// head keeps that answer while the generation stands. A receipt of an accepted copy, which main's
// receipt stands for too, is no first receipt. At a head the record holds no run of (Head.Known
// false) the reader's answer is no record's on main either, where the broker did not accept the copy
// and main stores no receipt, so a first receipt there names no hold by first receipts: the reader
// reads GitHub on each ask, as main's does, and keeps no answer.
// Controls: with no receipt the view is whole (the reader sees no other gap); the first receipt's gap
// is in the view (the check selection holds the context); each gap of the view is a receipt's, so
// only the head's record or the accepted copy can end the hold by first receipts.
// Mutants: a first receipt at a head the record knows reads as no hold by first receipts (held false;
// fails); a first receipt at a head the record holds no run of reads as one (held true; fails); a
// receipt of an accepted copy reads as one (held true; fails); the generation stands through a receipt
// that changes the head (the same generation after the second first receipt; fails).
func TestReadChecksOrFirstReceiptsNamesAHeadThatOnlyFirstReceiptsHold(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	registry := NewRegistry()
	read := func(step string, wantHeld, wantBuildHeld bool) int64 {
		t.Helper()
		view, held, generation, err := ReadChecksOrFirstReceipts(t.Context(), pool, testRepo, readerSHA)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		buildHeld := slices.ContainsFunc(view.Touching("build"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied })
		if held != wantHeld || buildHeld != wantBuildHeld || view.Whole() == wantBuildHeld {
			t.Errorf("%s: held by first receipts %t, build held %t, whole %t; want %t, %t, %t (gaps %+v)",
				step, held, buildHeld, view.Whole(), wantHeld, wantBuildHeld, !wantBuildHeld, view.Missing)
		}
		if slices.ContainsFunc(view.Missing, func(gap Gap) bool { return gap.Reason != GapCICopyNotApplied }) {
			t.Fatalf("control: %s: the view has a gap that is no receipt's: %+v", step, view.Missing)
		}
		return generation
	}
	read("control: with no receipt, at a head the record holds no run of", false, false)
	markOwed := func(results []Result) {
		t.Helper()
		var applied []Applied
		for _, result := range results {
			applied = append(applied, result.Applied...)
		}
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if err := MarkOwed(t.Context(), tx, applied); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	markOwed(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "first", 5, 1, "")))
	read("while a first receipt holds a head the record holds no run of", false, true)
	// The head's record now holds a run, and its suite, whole.
	known := testRun{id: 71, suite: 500071, sha: readerSHA, repo: testRepo}
	insertRun(t, pool, known, 1)
	holdSuite(t, pool, known)
	before := read("while a first receipt holds", true, true)
	markOwed(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "second", 6, 2, "")))
	if after := read("while two first receipts hold", true, true); after == before {
		t.Errorf("the head's generation stood at %d through a second first receipt at the head; want it raised", after)
	}
	markOwed(applyReceipts(t, pool, registry, checkRunReceiptRaw(t, "first", 9, 3, "copy_accepted")))
	read("while the receipt of the accepted copy holds", false, true)
}
