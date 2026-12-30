package cievents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const beforeClaimLease = 20261229114100

// A claim the release before the claim lease took, whose read's answer the broker stored before the
// migration ran, finds that answer once it lapses after the migration, so the object is not read
// again. The database is migrated to just before the claim lease. The release before the lease reads
// acme's one object: its claim writes claimed_through alone, the broker stores GitHub's answer, and
// no CI intake applies it. More than the answer clock skew after the answer was stored, the
// migration gives the claim its time; the claim lease and the skew are 1 s. Once the claim's lease
// has lapsed a pass runs: it reads nothing, and the claim stays for the stored answer, which then
// settles the receipt. The control: a search that starts at the time the migration gave the claim,
// less the skew, finds nothing after it, releases the claim and reads the object again.
func TestAClaimThePreviousReleaseTookFindsItsStoredAnswerAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before the claim lease)", beforeClaimLease),
		func(databaseURL string) error {
			earlier, err := store.Open(context.Background(), databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			storetest.WithBuildDeadline(earlier)
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(context.Background(), beforeClaimLease)
		})
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{store: database}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	rig.databaseAt("the database's clock past the stored answer by more than the answer clock skew",
		stored.Add(rig.step.AnswerClockSkew+time.Second))
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the claim lease: %v", err)
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("budget-1").Add(rig.step.ClaimLease))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	reads, claim := rig.github.reads()["70000"], rig.claimOf("budget-1")
	if settled := rig.applyStoredAnswer(acme.name); reads != 1 || claim == 0 || settled != 1 {
		t.Errorf("after the migration the pass read the object %d times in all and the claim is %s (the stored answer"+
			" settles %d receipts), want the previous release's one read and the claim kept: its answer was stored before"+
			" the migration timed the claim", reads, claimState(claim), settled)
	}
}

// A claim the release before the claim lease took after this release booted finds its read's stored
// answer once it lapses, though this release timed the claim only after the answer was stored. The
// release before the lease reads acme's one object: its claim writes claimed_through alone, so the
// claim has no time and no lease of its own, the broker stores GitHub's answer, and no CI intake
// applies it. More than the answer clock skew later, a pass gives the claim its time
// (timeOlderClaims) and reads nothing; the claim lease and the skew are 1 s. Once the claim's lease
// has lapsed a second pass runs: it reads nothing, and the claim stays for the stored answer, which
// then settles the receipt. The control: a search that starts at the time the first pass gave the
// claim, less the skew, finds nothing after it, releases the claim and reads the object again.
func TestALateClaimOfThePreviousReleaseFindsItsStoredAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	rig.databaseAt("the database's clock past the stored answer by more than the answer clock skew",
		stored.Add(rig.step.AnswerClockSkew+time.Second))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim := rig.github.reads()["70000"], rig.claimOf("budget-1"); reads != 1 || claim == 0 {
		t.Fatalf("the pass that timed the older release's claim read the object %d times in all and the claim is %s, want"+
			" no more reads and the claim kept: its lease starts there", reads, claimState(claim))
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("budget-1").Add(rig.step.ClaimLease))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	reads, claim := rig.github.reads()["70000"], rig.claimOf("budget-1")
	if settled := rig.applyStoredAnswer(acme.name); reads != 1 || claim == 0 || settled != 1 {
		t.Errorf("the claim an older release took after this release booted: the pass read the object %d times in all"+
			" and the claim is %s (the stored answer settles %d receipts), want the previous release's one read and the"+
			" claim kept: its answer was stored before this release timed the claim", reads, claimState(claim), settled)
	}
}

// A lapsed claim one of whose receipts has no known answer_after searches for its read's answer
// from the subject's first message, whatever time its other receipts give, and whether or not that
// receipt's lease has lapsed. The release before the claim lease reads acme's one object: its claim
// writes claimed_through alone, the broker stores GitHub's answer, and no CI intake applies it. The
// receipt is then given a lease a minute old and an answer_after a second past the stored answer
// and the answer clock skew, a time from another boundary; the claim lease and the skew are 1 s. That
// release then adds a second receipt of the object, which carries claimed_through alone, so the pass
// gives it a lease of its own that has not lapsed and no answer_after (timeOlderClaims). The pass
// reads nothing and ends the claim's lease on the stored answer: both receipts keep the claim with
// the time 'infinity'. The controls: a search start taken over the lapsed receipts alone, or the
// earliest answer_after alone, which skips the receipt with none, starts after the answer and finds
// nothing, so the claim's lease does not end: the claim is released and its object read again, or
// left for the next pass where the release finds the claim's start earlier than the search's.
func TestAClaimWithOneReceiptOfUnknownTimeSearchesFromTheOldestMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, _ := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	through := rig.claimOf("budget-1")
	rig.lapsedLease("budget-1", stored.Add(rig.step.AnswerClockSkew+time.Second))
	rig.receiveAsThePreviousRelease("lease-second", 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, ended, all := rig.github.reads()["70000"], rig.endedReceipts(through), rig.claimedReceipts(through); reads != 1 ||
		all != 2 || ended != 2 {
		t.Errorf("with one receipt of the claim through %d of unknown answer time the pass read the object %d times in all"+
			" and left %d receipts holding the claim, %d of them ended, want the previous release's one read and both"+
			" receipts ended: the answer was stored before the other receipt's answer_after", through, reads, all, ended)
	}
}

// A search for a lapsed claim's answer that has not reached its end starts again from the claim's
// start once that start is earlier than the one the search began from. The release before the
// claim lease reads acme's one object: its claim writes claimed_through alone, the broker stores
// GitHub's answer, and no CI intake applies it; 1,001 other messages are then stored on acme/app's
// repair subject. The receipt is given a lease a minute old and an answer_after the answer clock
// skew past the first of the other messages, a time from another boundary; the claim lease and the
// skew are 1 s. The first pass reads 1,000 messages from that start, the answer not among them, and
// keeps the claim with its search left there. That release then adds a second receipt of the
// object, which carries claimed_through alone. The second pass gives it a lease and no answer_after
// (timeOlderClaims), so the claim's start is unknown, and the search starts again at the subject's
// first message: it finds the stored answer and ends the claim's lease, both receipts keep the claim
// with the time 'infinity', and the object is not read again. The control: a search that keeps its
// place when the start moves earlier reads the last message, finds nothing, and the claim is
// released and its object read again, or, where the release sees the start move, is left unended.
func TestASearchStartedLateRestartsWhenTheClaimsStartMovesEarlier(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const others, searchReads = 1001, 1000
	rig, _ := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	through := rig.claimOf("budget-1")
	first := rig.storeOthers(others)
	if !stored.Before(first.Truncate(time.Microsecond)) {
		t.Fatalf("UNKNOWN: the answer was stored at %s and the first other message at %s, in one microsecond, which the"+
			" database's time cannot tell apart", stored.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
	}
	rig.lapsedLease("budget-1", first.Add(rig.step.AnswerClockSkew))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim, ended := rig.github.reads()["70000"], rig.claimOf("budget-1"), rig.endedReceipts(through); reads != 1 ||
		claim != through || ended != 0 {
		t.Fatalf("the first pass read the object %d times in all and left the claim %s, %d receipts ended, want no more"+
			" reads and the claim kept unended: its search reads %d of the %d messages after its start, the answer not"+
			" among them", reads, claimState(claim), ended, searchReads, others)
	}
	rig.receiveAsThePreviousRelease("lease-second", 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, ended, all := rig.github.reads()["70000"], rig.endedReceipts(through), rig.claimedReceipts(through); reads != 1 ||
		all != 2 || ended != 2 {
		t.Errorf("after a receipt of unknown answer time joined the claim through %d the pass read the object %d times in"+
			" all and left %d receipts holding the claim, %d of them ended, want the previous release's one read and both"+
			" receipts ended: the search starts again at the subject's first message, the answer", through, reads, all, ended)
	}
}

// A claim the repair releases leaves its receipts no answer_after, whichever way it is released.
// In each case acme's one object is read once under a claim, which gives the receipt an
// answer_after, the claim is released, and the receipt is read right after the release, before any
// later pass gives a claim with no lease its time (timeOlderClaims), which clears answer_after too.
// Where GitHub refuses the read with a rate limit, the read releases its claim at once, and the
// installation stops for the pass. Where GitHub cuts off the read's answer, the claim keeps its
// lease; with the claim 31 minutes old and acme's window 10 short of its limit, the pass releases
// the lapsed claim and claims nothing again. After each release the receipt holds no claim and no
// answer_after. The controls: a release at once, or a release of a lapsed claim, that leaves
// answer_after leaves the read's claim time on the released receipt.
func TestAReleasedClaimKeepsNoTimeOfItsOwn(t *testing.T) {
	t.Parallel()
	t.Run("a read GitHub refuses with a rate limit", func(t *testing.T) {
		t.Parallel()
		rig, acme := newLeaseRig(t, 1)
		rig.github.mu.Lock()
		rig.github.limited["70000"] = true
		rig.github.mu.Unlock()
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if limits := rig.github.taken()[acme.name].limits; limits != 1 {
			t.Fatalf("the pass sent %d reads GitHub refused with a rate limit, want the object's one, sent under its claim", limits)
		}
		if claim, after := rig.claimOf("budget-1"), rig.answerAfterOf("budget-1"); claim != 0 || after != nil {
			t.Errorf("after GitHub refused the read with a rate limit the receipt's claim is %s with answer_after %v, want"+
				" it released with none", claimState(claim), after)
		}
	})
	t.Run("a lapsed claim", func(t *testing.T) {
		t.Parallel()
		rig, acme := newLeaseRig(t, 1)
		rig.drop("70000", true)
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if drops, after := rig.github.taken()[acme.name].drops, rig.answerAfterOf("budget-1"); drops != 1 || after == nil {
			t.Fatalf("the first pass sent %d reads whose answer GitHub cut off and left the receipt answer_after %v, want one"+
				" read and its claim's time", drops, after)
		}
		rig.drop("70000", false)
		rig.github.mu.Lock()
		acme.used = gitHubLimit - 10
		rig.github.mu.Unlock()
		rig.window(acme)
		rig.ageClaims(CIRepairClaimLease + time.Minute)
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if claim, after := rig.claimOf("budget-1"), rig.answerAfterOf("budget-1"); claim != 0 || after != nil {
			t.Errorf("after the pass released the lapsed claim the receipt's claim is %s with answer_after %v, want it"+
				" released with none", claimState(claim), after)
		}
	})
}

// The search for the answer of a claim whose answer time is unknown reads the subject from its
// first message, 1,000 messages a pass, until it reaches the answer, however far past the first
// 1,000 the answer was stored. 1,499 other messages are stored on acme/app's repair subject; the
// release before the claim lease then reads acme's one object: its claim writes claimed_through
// alone, the broker stores GitHub's answer, message 1,500 of the subject, and no CI intake applies
// it. A pass gives the claim its time and no answer_after (timeOlderClaims); the claim lease and the
// answer clock skew are 1 s. Once the lease has lapsed, the first pass of the search reads the
// subject's first 1,000 messages and keeps the claim, and the second reads on, finds the answer and
// ends the claim's lease; the object is not read again. The control: a search from the first
// message that stops for good at 1,000 messages releases the claim and reads the object again.
func TestAnUnknownTimeClaimFindsItsAnswerPastTheFirstThousandMessages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const others = 1499
	rig, _ := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	rig.storeOthers(others)
	rig.readAsThePreviousRelease()
	through := rig.claimOf("budget-1")
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim := rig.github.reads()["70000"], rig.claimOf("budget-1"); reads != 1 || claim != through ||
		rig.answerAfterOf("budget-1") != nil {
		t.Fatalf("the pass that timed the older release's claim read the object %d times in all and left the claim %s,"+
			" answer_after %v, want no more reads and the claim kept with no answer_after", reads, claimState(claim),
			rig.answerAfterOf("budget-1"))
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("budget-1").Add(rig.step.ClaimLease))
	for pass, want := range []int{0, 1} {
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
		if reads, claim, ended := rig.github.reads()["70000"], rig.claimOf("budget-1"), rig.endedReceipts(through); reads != 1 ||
			claim != through || ended != want {
			t.Fatalf("after pass %d of the search for an answer stored after %d other messages the object was read %d times"+
				" in all and the claim is %s, %d receipts ended, want the previous release's one read, the claim kept and"+
				" %d ended: the search reads 1,000 messages a pass from the subject's first", pass+1, others, reads,
				claimState(claim), ended, want)
		}
	}
}

func (rig *budgetRig) lapsedLease(guid string, answerAfter time.Time) {
	rig.t.Helper()
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts
		set claimed_at = clock_timestamp() - interval '1 minute', lease_through = claimed_through, answer_after = $2
		where delivery_guid = $1 and claimed_through > 0`, guid, answerAfter)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("give the claim of %s a lapsed lease: %v", guid, err)
	}
}

func (rig *budgetRig) receiveAsThePreviousRelease(guid string, raw int64) {
	rig.t.Helper()
	rig.receive(contracts.GithubCheckRun, guid, raw)
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts set claimed_at = null, lease_through = null,
		answer_after = null where delivery_guid = $1 and claimed_through > 0`, guid)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("leave the receipt %s claimed_through alone: %v", guid, err)
	}
}

func (rig *budgetRig) storeOthers(n int) time.Time {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	js := rig.jetStream()
	subject := contracts.GithubCIRepairSubject("acme", "app")
	ack, err := js.Publish(subject, []byte(`{"source":"another repair"}`))
	if err != nil {
		t.Fatal(err)
	}
	for sent := 1; sent < n; {
		for range min(1000, n-sent) {
			if _, err := js.PublishAsync(subject, []byte(`{"source":"another repair"}`)); err != nil {
				t.Fatal(err)
			}
			sent++
		}
		select {
		case <-js.PublishAsyncComplete():
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	first, err := rig.step.Publisher.Bus.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil || first.Sequence != ack.Sequence {
		t.Fatalf("read the first other message, stored at %d: sequence %d, %v", ack.Sequence, first.Sequence, err)
	}
	return first.Time
}

func (rig *budgetRig) answerAfterOf(guid string) *time.Time {
	rig.t.Helper()
	var at *time.Time
	if err := rig.pool.QueryRow(rig.t.Context(), `select answer_after from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&at); err != nil {
		rig.t.Fatalf("read the answer_after of %s: %v", guid, err)
	}
	return at
}

func (rig *budgetRig) claimedReceipts(through int64) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts where claimed_through = $1 and $1 > 0`,
		through).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *budgetRig) endedReceipts(through int64) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts
		where claimed_through = $1 and $1 > 0 and claimed_at = 'infinity'`, through).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *budgetRig) readAsThePreviousRelease() time.Time {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	var o lanerepair.Object
	if err := rig.pool.QueryRow(ctx, `select repo, head_sha, kind, object_id, context, attempt from ci_receipt_debts`).
		Scan(&o.Repo, &o.HeadSHA, &o.Kind, &o.ID, &o.Name, &o.Attempt); err != nil {
		t.Fatal(err)
	}
	read, sent, err := rig.step.Publisher.ReadInEpoch(ctx, o, RepairCaller, rig.epoch, func(boundary uint64) (bool, error) {
		tag, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = $1
			where object_id = $2 and claimed_through < raw_seq and raw_seq <= $1`, int64(boundary), o.ID)
		return err == nil && tag.RowsAffected() > 0, err
	})
	if err != nil || !sent {
		t.Fatalf("the previous release's read of object %d: sent %t, %v", o.ID, sent, err)
	}
	if _, err := rig.step.Publisher.PublishRead(ctx, read, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: receiptNeed}); err != nil {
		t.Fatalf("store the previous release's answer: %v", err)
	}
	answer, err := rig.step.Publisher.Bus.LastStoredMessage(ctx, contracts.GithubCIRepairSubject("acme", "app"))
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	return answer.Time
}

func (rig *budgetRig) databaseAt(what string, at time.Time) {
	rig.t.Helper()
	testwait.Until(rig.t, what, func() (time.Time, bool) {
		var now time.Time
		if err := rig.pool.QueryRow(rig.t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			rig.t.Fatalf("read the database's clock: %v", err)
		}
		return now, !now.Before(at)
	})
}

func (rig *budgetRig) claimTimeOf(guid string) time.Time {
	rig.t.Helper()
	var at *time.Time
	if err := rig.pool.QueryRow(rig.t.Context(), `select claimed_at from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&at); err != nil || at == nil {
		rig.t.Fatalf("read the claim time of %s: %v, %v", guid, at, err)
	}
	return *at
}

func claimState(through int64) string {
	if through == 0 {
		return "released"
	}
	return fmt.Sprintf("kept through %d", through)
}

// A receipt that inherits its object's claim takes the claim's own lease, never another claim's: a
// claim's boundary and its times come from one receipt. acme's object is read and its answer stored
// and applied, so its receipt holds the ended claim through 2, whose lease is 'infinity'. A second
// receipt of the object, of a copy lost after that, is read under a claim through 6, and GitHub cuts
// off the answer, as a process that stops before the broker stores the answer leaves the claim. A
// third receipt of the object, delayed, of a copy before 6, then inherits the claim and the second
// receipt's answer_after. Once the claim is 31 minutes old, the pass releases both receipts and reads
// the object again. The controls: a receipt that took the greatest boundary and the greatest time of
// the object's receipts apart holds the claim through 6 with the ended lease's 'infinity', which no
// lapse reaches, and that receipt keeps the object from being read again; one that takes no
// answer_after, or the earliest of the object's receipts, carries none or the first claim's.
func TestADelayedReceiptInheritsTheLeaseOfItsOwnClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("the first pass read the object %d times, want once", reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Fatalf("the first read's answer, applied, settled %d receipts, want the object's one", settled)
	}
	first, last := rig.loseCopies(3)
	rig.receive(contracts.GithubCheckRun, "lease-second", first)
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if claim := rig.claimOf("lease-second"); rig.github.taken()[acme.name].drops != 1 || claim != last+1 {
		t.Fatalf("the second pass sent %d reads whose answer GitHub cut off and left the second receipt claimed through %d,"+
			" want one read and the claim through %d", rig.github.taken()[acme.name].drops, claim, last+1)
	}
	rig.receive(contracts.GithubCheckRun, "lease-third", first+1)
	if claim, third := rig.answerAfterOf("lease-second"), rig.answerAfterOf("lease-third"); claim == nil || third == nil ||
		!third.Equal(*claim) {
		t.Fatalf("the delayed receipt inherited answer_after %v, want %v, its claim's own", third, claim)
	}
	rig.drop("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.owed(acme.name, 0) != 0 {
		t.Errorf("with the claim through %d 31 minutes old the pass read the object %d times in all and left %d receipts owed,"+
			" want the second read and none owed: the delayed receipt holds the claim's own lease", last+1, reads,
			rig.owed(acme.name, 0))
	}
}

// A claim an older release takes over a receipt that inherited an ended lease holds no lease of its
// own, and the pass gives it one, so it lapses 30 minutes later and its object is read again. acme's
// object is read and its answer stored and applied, so its receipt holds the ended claim through 2,
// whose lease is 'infinity'. A second receipt of the object, of a copy lost after that, inherits that
// claim, and the older release then claims it through 6: its claim writes claimed_through alone
// (063e8d9a), so the receipt holds the claim through 6 and the ended lease's 'infinity', and the read
// stops before its answer is stored. The next pass reads nothing, as the claim's lease starts there;
// once that lease is 31 minutes old the pass reads the object again. The control: a repair that gives
// a lease only to a claim with no time never reads the object again.
func TestAClaimAnOlderReleaseTookOverAnEndedLeaseLapses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("the first pass read the object %d times, want once", reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Fatalf("the first read's answer, applied, settled %d receipts, want the object's one", settled)
	}
	first, last := rig.loseCopies(3)
	rig.receive(contracts.GithubCheckRun, "lease-second", first)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = $1 where delivery_guid = 'lease-second'`,
		last+1); err != nil {
		t.Fatalf("claim the receipt as the older release does: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("the pass that found the older release's claim read the object %d times in all and left %d receipts owed,"+
			" want no more reads and none owed: the claim's lease starts there", reads, rig.owed(acme.name, 0))
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.owed(acme.name, 0) != 0 {
		t.Errorf("with the older release's claim through %d 31 minutes into its lease the pass read the object %d times in"+
			" all and left %d receipts owed, want the second read and none owed", last+1, reads, rig.owed(acme.name, 0))
	}
}

// The search for a lapsed claim's answer is bounded in each pass and goes on in the next from where
// it stopped, so a long run of other messages on its repository's repair subject neither holds the
// claim for good nor takes the pass from its reads. acme's loss is two ranges, its first object alone
// and then 7 more, and the pass may read 2 objects. GitHub cuts off the answer to the first object's
// read, so its claim stays, and 20,000 other messages are then stored on acme/app's repair subject.
// With the claim 31 minutes old, each of two passes of 1 s reads an object of the second range. The
// claim's search reads at most 1,000 messages a pass, so within 20 more passes of 5 minutes the claim
// is released and its object read again. The control: a search that reads the subject from its first
// message under the pass's deadline takes each 1 s pass whole, and the pass reads nothing.
func TestALapsedClaimsSearchBehindALongSubjectLeavesThePassToItsReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const prefix, searchReads = 20000, 1000
	acme := &budgetAccount{name: "acme", id: 101, objects: 8, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{cuts: []int{1}}, acme)
	rig.seen(acme)
	rig.step.ReadsPerPass, rig.step.ReadPace = 2, time.Millisecond
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if drops := rig.github.taken()[acme.name].drops; drops != 1 {
		t.Fatalf("the first pass sent %d reads whose answer GitHub cut off, want the first object's read", drops)
	}
	js := rig.jetStream()
	subject := contracts.GithubCIRepairSubject(acme.name, "app")
	for sent := 0; sent < prefix; {
		for range min(1000, prefix-sent) {
			if _, err := js.PublishAsync(subject, []byte(`{"source":"another repair"}`)); err != nil {
				t.Fatal(err)
			}
			sent++
		}
		select {
		case <-js.PublishAsyncComplete():
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	rig.drop("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	for pass := 1; pass <= 2; pass++ {
		before := rig.github.taken()[acme.name].reads
		rig.step.Run(ctx, time.Now().Add(time.Second))
		if got := rig.github.taken()[acme.name].reads - before; got == 0 || rig.github.reads()["70000"] != 0 {
			t.Fatalf("1 s pass %d, with the lapsed claim's search behind %d messages, read %d objects and the claim's object %d"+
				" times, want an object of the second range: the search leaves the pass to its reads", pass, prefix, got,
				rig.github.reads()["70000"])
		}
	}
	passes := 0
	for passes < prefix/searchReads && rig.github.reads()["70000"] == 0 {
		passes++
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	}
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Errorf("after %d more passes the lapsed claim's object was read %d times, want once: its search reads up to %d"+
			" messages a pass and goes on from where it stopped", passes, reads, searchReads)
	}
}

// The search for a lapsed claim's answer takes only an answer of the claim's own kind: a check run's
// answer does not keep the claim of a check suite with the same id, head, context and attempt. acme's
// check run 70000 is read and its answer stored; a check suite with the same id and head is then
// claimed at the check run's boundary, as a read of it whose answer was cut off leaves it. With the
// suite's claim 31 minutes old the release of lapsed claims frees it, so its receipt is owed again,
// and the check run's claim stays. The control: a search that matches no kind keeps the suite's
// claim for good on the check run's answer, which the CI intake applies to the check run alone.
func TestAnotherKindsAnswerDoesNotKeepALapsedClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("the first pass read the check run %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers(acme.name))
	}
	through := rig.claimOf("budget-1")
	rig.receive(contracts.GithubCheckSuite, "lease-suite", 1)
	suite := receiptDebt{object: lanerepair.Object{Kind: contracts.GithubCheckSuite, Repo: acme.name + "/app", HeadSHA: headSHA(70000),
		ID: 70000}, epoch: rig.epoch, rawSeq: 1, receiptSeq: 1001, delivery: "lease-suite"}
	if claimed, err := rig.step.claimExpiredReceipt(ctx, suite, through, false); err != nil || !claimed {
		t.Fatalf("claim the check suite through %d: %t, %v; want the claim", through, claimed, err)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	if err := rig.step.releaseLapsedClaims(ctx); err != nil {
		t.Fatal(err)
	}
	if claim := rig.claimOf("lease-suite"); claim != 0 {
		t.Errorf("the check suite's lapsed claim holds through %d, want it released: the stored answer is the check run's", claim)
	}
	if claim := rig.claimOf("budget-1"); claim != through {
		t.Errorf("the check run's claim holds through %d, want %d: its read's answer is stored", claim, through)
	}
}

// An answer through boundary B settles each receipt of its object at or before B, whatever claim the
// receipt holds when the CI intake applies it, a later read's claim through B2 > B included. acme's
// object is read, its answer stored through 2, and the process stops there; a pass that missed the
// answer releases the claim. 3 more copies arrive, the next pass claims the object through 5, and
// GitHub cuts off that read's answer. The CI intake then applies the stored answer through 2, and it
// settles the receipt. The control: an intake that settles a receipt only under its answer's own
// claim, or under none, settles nothing, and once the later claim lapses the receipt is read again
// though an applied answer covers it.
func TestAnAnswerSettlesItsReceiptUnderALaterClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.step.stopAfterStore = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers(acme.name))
	}
	answered := rig.claimOf("budget-1")
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null`); err != nil {
		t.Fatalf("release the claim: %v", err)
	}
	rig.copies(3)
	rig.step.stopAfterStore = nil
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if later := rig.claimOf("budget-1"); rig.github.taken()[acme.name].drops != 1 || later != answered+3 {
		t.Fatalf("the second pass sent %d reads whose answer GitHub cut off and left the receipt claimed through %d,"+
			" want one read and the claim through %d", rig.github.taken()[acme.name].drops, later, answered+3)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the stored answer through %d, applied under the later claim through %d, settled %d receipts, want acme's one",
			answered, answered+3, settled)
	}
}

// A claim the pass releases behind its range's cursor is read in that pass: the release moves the
// cursor back to the released receipt and gives the range the first turn, so the first pass after a
// lease lapses reads the object again, as the crash runs of proof 2 in the CI lane's runbook
// (docs/site/src/content/docs/dispatch/server/ci-lane.md) count on. acme's 15 objects are one range, and the
// pass may read 5. GitHub cuts off the answer to the first object's read, so its claim stays, and two
// passes leave the range's cursor past the first object with receipts still owed. With the first
// object's claim 31 minutes old, the next pass reads it again. The control: a release that leaves the
// cursor where it was reads later objects in that pass, and the first only once the range comes round.
func TestAClaimReleasedBehindTheCursorIsReadInThatPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 15)
	rig.step.ReadsPerPass = 5
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.drops != 1 || got.reads == 0 || rig.owed(acme.name, 0) == 0 {
		t.Fatalf("two passes sent %d reads whose answer GitHub cut off, read %d objects and left %d receipts owed,"+
			" want the first object's read, others read and some owed, so the cursor is past the first object",
			got.drops, got.reads, rig.owed(acme.name, 0))
	}
	rig.drop("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Errorf("the first pass after the first object's claim lapsed read it %d times, want once: its released receipt is"+
			" behind the range's cursor", reads)
	}
}

// An answer GitHub gives with a server error keeps its claim's lease, though the broker stores it:
// it settles no receipt and says nothing of the object, so the claim lapses and the object is read
// again. GitHub answers acme's one object with 502; the pass stores that answer, and the claim keeps
// a finite time. With the claim 31 minutes old, the lapsed claim's search finds the stored 502 and
// does not keep the claim for it, and the pass reads the object again; GitHub's 200 then settles the
// receipt. The controls: a repair that ends the lease on any stored answer, or whose search keeps a
// lapsed claim for a stored 502, never reads the object again.
func TestAServerErrorAnswerKeepsItsLeaseAndTheObjectIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.serverErr("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	var ended bool
	if err := rig.pool.QueryRow(ctx, `select bool_or(claimed_at = 'infinity') from ci_receipt_debts`).Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if reads := rig.github.reads()["70000"]; reads != 1 || ended {
		t.Fatalf("the pass read the object %d times and ended its claim's lease: %t, want one read GitHub answered with 502"+
			" and the lease kept", reads, ended)
	}
	rig.serverErr("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 {
		t.Fatalf("with the claim 31 minutes old the pass read the object %d times in all, want the second read: the stored"+
			" answer is GitHub's 502", reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the second read's answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// A read whose answer is stored ends the lease of every receipt of its claim, one that an older
// release added during the read included. GitHub holds acme's redirect while the release before the
// claim lease adds a second receipt of the object: it inherits claimed_through alone, so it holds no
// lease of its claim. The read then stores its answer, and the broker refuses each publish. The next
// pass, and one with every open lease 31 minutes older, send GitHub nothing and leave both leases
// ended. Once the broker takes the answer, it settles both receipts. The control: a store that
// writes the end of the lease and not the claim it belongs to leaves the second receipt with no
// lease of its claim, so the next pass gives it a new one, as if its read had not ended.
func TestAStoredAnswerEndsTheLeaseOfAReceiptAnOlderReleaseAddedDuringTheRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	redirected, resume, ran := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	rig.github.mu.Lock()
	rig.github.moved["70000"] = true
	rig.github.onRedirect = func() {
		close(redirected)
		<-resume
	}
	rig.github.mu.Unlock()
	rig.step.publishRefused = func() error { return errors.New("the broker refuses the publish") }
	go func() {
		defer close(ran)
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	}()
	select {
	case <-redirected:
	case <-ran:
		t.Fatal("the pass ended without reading acme's object")
	}
	rig.receiveAsThePreviousRelease("lease-second", 1)
	release()
	<-ran
	through := rig.claimOf("budget-1")
	if reads, ended := rig.github.reads()["70000"], rig.endedReceipts(through); reads != 1 || ended != 2 {
		t.Fatalf("the pass read the object %d times and ended the lease of %d of its receipts, want one read and both", reads, ended)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, ended := rig.github.reads()["70000"], rig.endedReceipts(through); reads != 1 || ended != 2 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("with the publish refused twice more the object was read %d times in all, %d of its receipts hold an ended lease"+
			" and the broker holds %d answers, want one read, both and none", reads, ended, rig.storedAnswers(acme.name))
	}
	rig.step.publishRefused = nil
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, stored := rig.github.reads()["70000"], rig.storedAnswers(acme.name); reads != 1 || stored != 1 {
		t.Fatalf("once the broker takes the publish the object was read %d times in all and the broker holds %d answers, want one of each",
			reads, stored)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 2 {
		t.Errorf("the published answer, applied, settled %d receipts, want both", settled)
	}
}

// A rollback loses no object whose answer was stored and never published. acme's one object is read
// and the process stops before the publish, so only ci_repair_outbox holds the answer; then the down
// file of its migration runs. It leaves the receipt unclaimed, so the release before reads the
// object, and its answer settles the receipt. The control: a down file that drops the table and
// keeps the claim leaves nothing for that release to read.
func TestTheOutboxsDownFileLeavesAnUnpublishedAnswersObjectToTheOlderRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 1)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, stored := rig.github.reads()["70000"], rig.storedAnswers(acme.name); reads != 1 || stored != 0 || rig.claimOf("budget-1") == 0 {
		t.Fatalf("the pass read the object %d times, the broker holds %d answers and the claim is %s, want one read, none and the claim kept",
			reads, stored, claimState(rig.claimOf("budget-1")))
	}
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return strings.HasSuffix(m.DownName, "_ci_repair_outbox.down.sql") })
	if at < 0 {
		t.Fatal("no embedded migration has a down file named for ci_repair_outbox")
	}
	if _, err := rig.pool.Exec(ctx, set[at].Down); err != nil {
		t.Fatalf("run %s: %v", set[at].DownName, err)
	}
	if claim := rig.claimOf("budget-1"); claim != 0 {
		t.Fatalf("after %s the claim is %s, want it released", set[at].DownName, claimState(claim))
	}
	rig.readAsThePreviousRelease()
	if reads := rig.github.reads()["70000"]; reads != 2 {
		t.Errorf("the object was read %d times in all, want the older release's second read", reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the older release's answer, applied, settled %d receipts, want acme's one", settled)
	}
}

func newLeaseRig(t *testing.T, objects int) (*budgetRig, *budgetAccount) {
	t.Helper()
	acme := &budgetAccount{name: "acme", id: 101, objects: objects, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	return rig, acme
}

func (rig *budgetRig) drop(id string, cut bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	if cut {
		rig.github.dropped[id] = true
	} else {
		delete(rig.github.dropped, id)
	}
}

func (rig *budgetRig) serverErr(id string, fail bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	if rig.github.serverError == nil {
		rig.github.serverError = map[string]bool{}
	}
	rig.github.serverError[id] = fail
}

func (rig *budgetRig) receive(kind, guid string, raw int64) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	msg := Message{PublishedAt: time.Now(), StreamSeq: uint64(1000 + raw), Receipt: &contracts.GitHubCIReceipt{
		Repository: contracts.GitHubCIReceiptRepository{FullName: movedAccount + "/app", ID: 1}, HeadSHA: headSHA(70000),
		Kind: kind, ObjectID: 70000, DeliveryGUID: guid, RawStream: cievidence.CopiesStream, RawSequence: uint64(raw),
		RawEpoch: rig.epoch,
	}}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		_, err := applyReceipt(ctx, tx, msg)
		return err
	}); err != nil {
		t.Fatalf("apply the receipt %s: %v", guid, err)
	}
}

func (rig *budgetRig) claimOf(guid string) int64 {
	rig.t.Helper()
	var through int64
	if err := rig.pool.QueryRow(rig.t.Context(), `select claimed_through from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&through); err != nil {
		rig.t.Fatalf("read the claim of %s: %v", guid, err)
	}
	return through
}

func (rig *budgetRig) jetStream() natsgo.JetStreamContext {
	rig.t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		rig.t.Fatal(err)
	}
	return js
}

func (rig *budgetRig) copies(n int) {
	rig.t.Helper()
	js := rig.jetStream()
	for range n {
		if _, err := js.Publish(cievidence.CopiesSubjectPrefix+"acme.app.check_run.completed", []byte("copy")); err != nil {
			rig.t.Fatalf("store a copy: %v", err)
		}
	}
}

func (rig *budgetRig) loseCopies(n int) (first, last int64) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	before, err := rig.step.Publisher.Bus.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	first, last = int64(before.LastSeq)+1, int64(before.LastSeq)+int64(n)
	rig.copies(n + 1)
	if err := rig.jetStream().PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(last + 1)}); err != nil {
		t.Fatal(err)
	}
	tag, err := rig.pool.Exec(ctx, `insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through,
			earliest_at, observed_at, phase, receipt_covered_at, receipt_covered_epoch)
		select stream_epoch, $1, $2, $3, earliest_at, observed_at, phase, receipt_covered_at, receipt_covered_epoch
		from ci_loss_recovery where first_seq = 1`, first, last, last+1)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the lost range %d to %d: %v", first, last, err)
	}
	return first, last
}
