//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reconcileInterval is the delivery reconcile's interval, the deadline of a pass these tests run.
const reconcileInterval = 5 * time.Minute

// beforeClaimLease is the last migration before the claim lease (20261228181952).
const beforeClaimLease = 20261228150503

// leaseAccount is the one account of the lease rig, whose App installation is leaseInstallation and
// whose objects are check runs of leaseAccount/app.
const (
	leaseAccount      = "acme"
	leaseInstallation = int64(101)
)

// A read GitHub may have served keeps its claim when its answer is lost, so a later pass inside the
// claim's lease does not read the object again. GitHub starts answering acme's one object and drops
// the connection before the body ends; the pass's read fails after its request went out. The
// receipt stays claimed, and the next pass sends no request for it. The control: a pass that
// released the claim of every read that failed would leave the receipt owed and read it again.
func TestAReadWhoseAnswerIsLostKeepsItsClaim(t *testing.T) {
	t.Parallel()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := rig.github.taken().drops
	if first == 0 {
		t.Fatal("the pass sent no read of the object whose answer GitHub drops")
	}
	if owed := rig.owed(); owed != 0 {
		t.Fatalf("after a read whose answer was lost %d receipts are owed, want none: the read may have reached GitHub", owed)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if again := rig.github.taken().drops; again != first {
		t.Errorf("the next pass sent %d more reads of the object, want none", again-first)
	}
}

// A read whose object request a recorded rate-limit hold refuses before it goes out releases its
// claim at once, so its receipt stays owed: no request of the read reached GitHub. The shared rate
// limits hold acme's installation, so the client refuses the object request before it sends it,
// after the read took its claim. The receipt holds no claim after the pass, and once the hold is
// gone the next pass reads the object once. The control: a read that kept its claim whenever it
// failed would leave the receipt claimed and unread for a whole lease.
func TestAReadRefusedBeforeItWentOutReleasesItsClaim(t *testing.T) {
	t.Parallel()
	holds := &leaseHolds{}
	rig := newLeaseRigWith(t, leaseSetup{objects: 1, limits: holds})
	installation := githubapp.InstallationScope(leaseInstallation)
	asked := 0
	holds.set(func(scope string) time.Duration {
		if scope != installation {
			return 0
		}
		asked++
		return time.Minute
	})
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); asked != 1 || got.reads+got.drops+got.redirects != 0 {
		t.Fatalf("the pass asked the hold of the installation %d times and GitHub served %d object requests, want one"+
			" object request, refused before it went out", asked, got.reads+got.drops+got.redirects)
	}
	if claim, owed := rig.claimOf("receipt-1"), rig.owed(); claim != 0 || owed != 1 {
		t.Fatalf("after the refusal the receipt's claim is %s and %d receipts are owed, want it released and owed",
			claimState(claim), owed)
	}
	holds.set(nil)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.owed() != 0 {
		t.Errorf("once the hold was gone the pass read the object %d times and left %d receipts owed, want one read"+
			" and none owed", reads, rig.owed())
	}
}

// An App credential request runs before the read's claim, so a token mint the pass's budget refuses
// takes no claim and the receipt stays owed: the claim belongs to the object request. The process
// has no token of acme/app, and the pass may send 1 request: the lookup of the repository's
// installation spends it and the mint is refused. No object request goes out and the receipt holds
// no claim; a pass that may send 3 requests mints the token and reads the object once. The control:
// a claim taken before the mint, or kept past a refused mint, would hold the receipt unread for a
// whole lease.
func TestACredentialRequestTheBudgetRefusesTakesNoClaim(t *testing.T) {
	t.Parallel()
	rig := newLeaseRigWith(t, leaseSetup{objects: 1, cold: true})
	rig.step.ReadsPerPass = 1
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()
	if got.lookups != 1 || got.mints != 0 || got.reads+got.drops+got.redirects != 0 {
		t.Fatalf("the pass sent %d lookups, %d mints and %d object requests, want the lookup alone: the budget refuses"+
			" the mint", got.lookups, got.mints, got.reads+got.drops+got.redirects)
	}
	if claim, owed := rig.claimOf("receipt-1"), rig.owed(); claim != 0 || owed != 1 {
		t.Fatalf("after the refused mint the receipt's claim is %s and %d receipts are owed, want no claim and one owed",
			claimState(claim), owed)
	}
	rig.step.ReadsPerPass = 3
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.mints != 1 || rig.github.reads()["70000"] != 1 || rig.owed() != 0 {
		t.Errorf("the next pass sent %d mints in all, read the object %d times and left %d receipts owed, want one mint,"+
			" one read and none owed", got.mints, rig.github.reads()["70000"], rig.owed())
	}
}

// A read whose first request went out keeps its claim when the pass's budget refuses the redirect's
// follow-up: GitHub may have served the first request, so the read counts as sent, and its claim
// lapses after CIRepairClaimLease, so the object is read again. acme's one object has moved: GitHub
// answers its read with a redirect, and the pass may send 1 request, so the follow-up is refused.
// The receipt stays claimed, and a pass inside the lease sends nothing. Once the claim is 31 minutes
// old, a pass that may send 2 requests reads the object once. The control: a repair that keeps every
// claim it does not release at once never reads the object again.
func TestARefusedRedirectFollowUpKeepsItsClaimUntilItLapses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.move("70000")
	rig.step.ReadsPerPass = 1
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, claim := rig.github.taken(), rig.claimOf("receipt-1"); got.redirects != 1 || got.reads != 0 || claim == 0 {
		t.Fatalf("the pass sent %d first requests GitHub redirected and %d follow-ups, and the receipt's claim is %s,"+
			" want one redirect, its follow-up refused and the claim kept", got.redirects, got.reads, claimState(claim))
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.redirects != 1 || got.reads != 0 {
		t.Fatalf("a pass inside the claim's lease sent %d more requests, want none", got.redirects-1+got.reads)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.ReadsPerPass = 2
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.redirects != 2 || rig.github.reads()["70000"] != 1 || rig.owed() != 0 {
		t.Errorf("with the claim 31 minutes old the pass sent %d redirected requests in all, read the object %d times and"+
			" left %d receipts owed, want the second redirect, one read and none owed", got.redirects,
			rig.github.reads()["70000"], rig.owed())
	}
}

// A receipt that arrives while a refused read's claim is released does not keep the claim: a
// receipt that inherits an object's claim takes the object's lock, which the release takes too, and
// copies the claim again under it. While the client checks the shared rate limits before acme's
// object request, a second receipt of the same object, of the copy after the lost one, is applied in
// a transaction that inherits the claim and commits once the release waits on that lock; the hold
// then refuses the object request before it goes out. The release waits for that commit and clears
// both receipts, so the next pass reads the object once. The control: a receipt that inherited the
// claim without the lock, or a release that took none, would commit holding the claim after the
// release cleared only the first receipt, and the late receipt would stay claimed with nothing read.
func TestAReleasedClaimIsNotKeptByAReceiptArrivingAcrossTheRelease(t *testing.T) {
	t.Parallel()
	holds := &leaseHolds{}
	rig := newLeaseRigWith(t, leaseSetup{objects: 1, limits: holds})
	installation := githubapp.InstallationScope(leaseInstallation)
	committed := make(chan error, 1)
	holds.set(func(scope string) time.Duration {
		if scope != installation {
			return 0
		}
		holds.set(nil)
		tx, err := rig.pool.Begin(t.Context())
		if err != nil {
			committed <- err
			return time.Minute
		}
		late := Message{PublishedAt: time.Now(), StreamSeq: 1000, Receipt: &contracts.GitHubCIReceipt{
			Repository: contracts.GitHubCIReceiptRepository{FullName: leaseAccount + "/app", ID: 1}, HeadSHA: readerSHA,
			Kind: contracts.GithubCheckRun, ObjectID: 70000, DeliveryGUID: "late-1", RawStream: cievidence.CopiesStream,
			RawSequence: 2, RawEpoch: rig.epoch,
		}}
		if _, err := applyReceipt(t.Context(), tx, late); err != nil {
			_ = tx.Rollback(t.Context())
			committed <- err
			return time.Minute
		}
		go func() {
			// The commit waits for the release to wait on the object's lock, or 5 s, past which a
			// release that took no lock has ended without the late receipt.
			lockWaitIn(context.WithoutCancel(t.Context()), rig.pool, 5*time.Second)
			committed <- tx.Commit(context.WithoutCancel(t.Context()))
		}()
		return time.Minute
	})
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if err := testwait.Receive(t, "the late receipt's commit", committed); err != nil {
		t.Fatalf("apply the late receipt: %v", err)
	}
	if owed := rig.owed(); owed != 2 {
		t.Fatalf("after the release %d receipts of the object are owed, want both, the late one included", owed)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); reads["70000"] != 1 {
		t.Errorf("the next pass read object 70000 %d times, want once", reads["70000"])
	}
}

// A claim whose read did not end is released once CIRepairClaimLease has passed, so its receipt is
// owed again and its object read: a process that stops after its claim commits, before the request
// goes out or before the answer is published, leaves its claim as a read whose answer is lost
// leaves it. GitHub cuts off the answer to acme's read of its one object, so the read keeps its
// claim. A pass with the claim 29 minutes old leaves it; a pass with the claim 31 minutes old
// releases it and reads the object again, publishes the answer and ends the claim's lease, so the
// claim stays and no later pass reads the object. The control: a repair that kept every claim it
// did not release reads the object once.
func TestALapsedClaimIsReleasedAndItsObjectReadAgain(t *testing.T) {
	t.Parallel()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	age := func(by time.Duration) {
		t.Helper()
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts
			set claimed_at = claimed_at - $1::bigint * interval '1 microsecond' where claimed_at is not null`,
			by.Microseconds()); err != nil {
			t.Fatalf("age the claim: %v", err)
		}
	}
	sent := func() int {
		got := rig.github.taken()
		return got.reads + got.drops
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := sent()
	if first == 0 || rig.owed() != 0 {
		t.Fatalf("the first pass sent %d reads and left %d receipts owed, want the read whose answer GitHub cut off and its claim kept",
			first, rig.owed())
	}
	rig.drop("70000", false)
	age(29 * time.Minute)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first || rig.owed() != 0 {
		t.Fatalf("with the claim 29 minutes old the pass sent %d more reads and left %d receipts owed, want none: the lease holds",
			got-first, rig.owed())
	}
	age(2 * time.Minute)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first+1 || rig.github.reads()["70000"] != 1 || rig.owed() != 0 {
		t.Fatalf("with the claim 31 minutes old the pass sent %d more reads, read the object %d times and left %d receipts"+
			" owed, want the one read that answers and none owed", got-first, rig.github.reads()["70000"], rig.owed())
	}
	var leased int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where claimed_at < 'infinity'`).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 0 {
		t.Errorf("after the published read %d receipts hold a claim on a lease, want none: the read ended", leased)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first+1 {
		t.Errorf("the pass after the published read sent %d more reads, want none", got-first-1)
	}
}

// A process that stops after the broker stored a read's answer costs no second read of the object,
// however long the answer waits to be applied: the fourth crash run of proof 2 in the CI lane's
// runbook (docs/site/src/content/docs/dispatch/ci-lane.md) asks one GitHub read in all. acme's one
// object is read, its answer stored, and the process stops there. The answer is not applied before
// a pass runs with the claim 31 minutes old; then the CI intake applies it, and a last pass runs.
// Neither pass sends GitHub anything, the answer settles the receipt, and the object was read once.
// The control: a lapsed claim whose search does not find the stored answer is released, and the
// object is read again.
func TestAStoredAnswerWhoseProcessStoppedIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	stopped := 0
	rig.step.stopAfterStore = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := rig.github.taken().requests()
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 || rig.owed() != 0 {
		t.Fatalf("the first pass read the object %d times, stopped %d reads after the store and left %d receipts owed;"+
			" want one read, stopped after its answer was stored, and none owed", reads, stopped, rig.owed())
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts
		set claimed_at = claimed_at - $1::bigint * interval '1 microsecond' where claimed_at is not null`,
		(CIRepairClaimLease + time.Minute).Microseconds()); err != nil {
		t.Fatalf("age the claim: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := rig.github.taken().requests(), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Fatalf("with the stored answer not yet applied and the claim 31 minutes old the pass sent %d more requests"+
			" and the object was read %d times in all, want none more and one read", got-first, reads)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Errorf("the stored answer, applied, settled %d receipts, want acme's one", settled)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := rig.github.taken().requests(), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Errorf("after the stored answer was applied the pass sent %d more requests and the object was read %d times"+
			" in all, want none more and one read", got-first, reads)
	}
}

// A stored answer settles its receipt after the claim it answered was released, as when a release
// did not see the answer: the answer's boundary covers the receipt's copy whatever the claim says
// now. acme's one object is read, its answer stored, and the process stops there; the claim is then
// released as a pass that missed the answer would. The CI intake applies the stored answer, and it
// settles the receipt. The control: an intake that settles a dedicated receipt only while the claim
// it answered stands settles nothing.
func TestAStoredAnswerSettlesItsReceiptAfterItsClaimWasReleased(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.stopAfterStore = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers() != 1 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers())
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null`); err != nil {
		t.Fatalf("release the claim: %v", err)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Errorf("the stored answer, applied after its claim was released, settled %d receipts, want acme's one", settled)
	}
}

// A claim an older release took carries no time, and the first pass of this release gives it one,
// so it lapses 30 minutes later and its object is read once more, as a claim this release took
// would. GitHub cuts off the answer to acme's read, so the read keeps its claim; the claim's time is
// then cleared, as an older release writes it. A pass leaves it; a pass 29 minutes later leaves it;
// a pass 31 minutes after the first reads the object once more. The control: a repair that releases
// only claims with a time never reads the object again.
func TestAClaimAnOlderReleaseTookLapsesAndItsObjectIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_at = null where claimed_through > 0`); err != nil {
		t.Fatalf("clear the claim's time: %v", err)
	}
	rig.drop("70000", false)
	reads := func() int { return rig.github.reads()["70000"] }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 0 || rig.owed() != 0 {
		t.Fatalf("the pass that found the claim with no time answered the object %d times and left %d receipts owed,"+
			" want none: the claim's lease starts there", reads(), rig.owed())
	}
	rig.ageClaims(29 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 0 {
		t.Fatalf("with the claim's lease 29 minutes old the pass read the object %d times, want none", reads())
	}
	rig.ageClaims(2 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 1 || rig.owed() != 0 {
		t.Errorf("with the claim's lease 31 minutes old the pass answered the object %d times and left %d receipts"+
			" owed, want one read and none owed", reads(), rig.owed())
	}
}

// A read GitHub answers with 200 and another object's body keeps its claim's lease, so the claim
// lapses and the object is read again: no answer of the object was stored. acme's object is
// answered with another object's body; a pass 31 minutes later reads it again, GitHub answers it,
// and the answer is stored. The control: a read that ends its lease on the mismatch never reads the
// object again.
func TestAMismatchingAnswerKeepsItsLeaseAndTheObjectIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.mismatch("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers() != 0 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one read and none stored",
			reads, rig.storedAnswers())
	}
	rig.mismatch("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.storedAnswers() != 1 {
		t.Errorf("31 minutes after the mismatching answer the pass had read the object %d times in all and stored %d"+
			" answers, want the second read and its answer", reads, rig.storedAnswers())
	}
}

// A claim's time is when its write ran, not when its transaction began: a claim that waited on the
// object's lock starts its lease when it took the lock. Another transaction holds acme's object's
// lock while the pass's claim waits on it; the database's clock is read while the claim waits, and
// the lock is then let go. GitHub cuts off the read's answer, so the claim keeps its time. The
// claim's time is at or after that reading, and its answer_after, the earliest time its read's
// answer can be stored, is that same time. The controls: a claim that takes its transaction's start
// time is before it, and one that reads the clock apart for answer_after, or writes none, gives the
// claim's answer another time.
func TestAClaimsTimeIsWhenItsWriteRan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	var o lanerepair.Object
	if err := rig.pool.QueryRow(ctx, `select repo, head_sha, kind, object_id, context, attempt from ci_receipt_debts`).
		Scan(&o.Repo, &o.HeadSHA, &o.Kind, &o.ID, &o.Name, &o.Attempt); err != nil {
		t.Fatal(err)
	}
	holder, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if err := lockReceiptObject(ctx, holder, receiptLockKey(cievidence.CopiesStream, rig.epoch, o)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	}()
	lockWaitIn(ctx, rig.pool, 30*time.Second)
	var waited time.Time
	if err := rig.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&waited); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the pass that waited on the object's lock", done)
	var claimed time.Time
	var after *time.Time
	if err := rig.pool.QueryRow(ctx, `select claimed_at, answer_after from ci_receipt_debts where claimed_through > 0`).
		Scan(&claimed, &after); err != nil {
		t.Fatalf("read the claim's time: %v", err)
	}
	if claimed.Before(waited) {
		t.Errorf("the claim's time is %s, before %s, when the claim was still waiting on the object's lock",
			claimed.Format(time.RFC3339Nano), waited.Format(time.RFC3339Nano))
	}
	if after == nil || !after.Equal(claimed) {
		t.Errorf("the claim's answer_after is %v, want its time %s: one reading of the clock times both",
			after, claimed.Format(time.RFC3339Nano))
	}
}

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
	rig := newLeaseRigWith(t, leaseSetup{objects: 1, store: database})
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	rig.databaseAt("the database's clock past the stored answer by more than the answer clock skew",
		stored.Add(rig.step.AnswerClockSkew+time.Second))
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the claim lease: %v", err)
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("receipt-1").Add(rig.step.ClaimLease))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	reads, claim := rig.github.reads()["70000"], rig.claimOf("receipt-1")
	if settled := rig.applyStoredAnswer(); reads != 1 || claim == 0 || settled != 1 {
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
	rig := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	rig.databaseAt("the database's clock past the stored answer by more than the answer clock skew",
		stored.Add(rig.step.AnswerClockSkew+time.Second))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim := rig.github.reads()["70000"], rig.claimOf("receipt-1"); reads != 1 || claim == 0 {
		t.Fatalf("the pass that timed the older release's claim read the object %d times in all and the claim is %s, want"+
			" no more reads and the claim kept: its lease starts there", reads, claimState(claim))
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("receipt-1").Add(rig.step.ClaimLease))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	reads, claim := rig.github.reads()["70000"], rig.claimOf("receipt-1")
	if settled := rig.applyStoredAnswer(); reads != 1 || claim == 0 || settled != 1 {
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
	rig := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	through := rig.claimOf("receipt-1")
	rig.lapsedLease("receipt-1", stored.Add(rig.step.AnswerClockSkew+time.Second))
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
	rig := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	stored := rig.readAsThePreviousRelease()
	through := rig.claimOf("receipt-1")
	first := rig.storeOthers(others)
	if !stored.Before(first.Truncate(time.Microsecond)) {
		t.Fatalf("UNKNOWN: the answer was stored at %s and the first other message at %s, in one microsecond, which the"+
			" database's time cannot tell apart", stored.Format(time.RFC3339Nano), first.Format(time.RFC3339Nano))
	}
	rig.lapsedLease("receipt-1", first.Add(rig.step.AnswerClockSkew))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim, ended := rig.github.reads()["70000"], rig.claimOf("receipt-1"), rig.endedReceipts(through); reads != 1 ||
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
// answer_after, and the claim is released. Where a recorded rate-limit hold refuses the object
// request before it goes out, the read releases its claim at once. Where GitHub cuts off the read's
// answer, the claim keeps its lease; with the claim 31 minutes old the release of lapsed claims
// releases it, before any read of the pass claims the object again. After each release the receipt
// holds no claim and no answer_after. The controls: a release at once, or a release of a lapsed
// claim, that leaves answer_after leaves the read's claim time on the released receipt.
func TestAReleasedClaimKeepsNoTimeOfItsOwn(t *testing.T) {
	t.Parallel()
	t.Run("a read refused before it went out", func(t *testing.T) {
		t.Parallel()
		holds := &leaseHolds{}
		rig := newLeaseRigWith(t, leaseSetup{objects: 1, limits: holds})
		installation := githubapp.InstallationScope(leaseInstallation)
		asked := 0
		holds.set(func(scope string) time.Duration {
			if scope != installation {
				return 0
			}
			asked++
			return time.Minute
		})
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if asked != 1 {
			t.Fatalf("the pass asked the hold of the installation %d times, want the object request's once, sent under its claim", asked)
		}
		if claim, after := rig.claimOf("receipt-1"), rig.answerAfterOf("receipt-1"); claim != 0 || after != nil {
			t.Errorf("after the hold refused the object request the receipt's claim is %s with answer_after %v, want it"+
				" released with none", claimState(claim), after)
		}
	})
	t.Run("a lapsed claim", func(t *testing.T) {
		t.Parallel()
		rig := newLeaseRig(t, 1)
		rig.drop("70000", true)
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if drops, after := rig.github.taken().drops, rig.answerAfterOf("receipt-1"); drops != 1 || after == nil {
			t.Fatalf("the first pass sent %d reads whose answer GitHub cut off and left the receipt answer_after %v, want one"+
				" read and its claim's time", drops, after)
		}
		rig.drop("70000", false)
		rig.ageClaims(CIRepairClaimLease + time.Minute)
		if err := rig.step.releaseLapsedClaims(t.Context()); err != nil {
			t.Fatal(err)
		}
		if claim, after := rig.claimOf("receipt-1"), rig.answerAfterOf("receipt-1"); claim != 0 || after != nil {
			t.Errorf("after the release of the lapsed claim the receipt's claim is %s with answer_after %v, want it"+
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
	rig := newLeaseRig(t, 1)
	rig.step.ClaimLease, rig.step.AnswerClockSkew = time.Second, time.Second
	rig.storeOthers(others)
	rig.readAsThePreviousRelease()
	through := rig.claimOf("receipt-1")
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads, claim := rig.github.reads()["70000"], rig.claimOf("receipt-1"); reads != 1 || claim != through ||
		rig.answerAfterOf("receipt-1") != nil {
		t.Fatalf("the pass that timed the older release's claim read the object %d times in all and left the claim %s,"+
			" answer_after %v, want no more reads and the claim kept with no answer_after", reads, claimState(claim),
			rig.answerAfterOf("receipt-1"))
	}
	rig.databaseAt("the database's clock past the claim's lease", rig.claimTimeOf("receipt-1").Add(rig.step.ClaimLease))
	for pass, want := range []int{0, 1} {
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
		if reads, claim, ended := rig.github.reads()["70000"], rig.claimOf("receipt-1"), rig.endedReceipts(through); reads != 1 ||
			claim != through || ended != want {
			t.Fatalf("after pass %d of the search for an answer stored after %d other messages the object was read %d times"+
				" in all and the claim is %s, %d receipts ended, want the previous release's one read, the claim kept and"+
				" %d ended: the search reads 1,000 messages a pass from the subject's first", pass+1, others, reads,
				claimState(claim), ended, want)
		}
	}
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
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("the first pass read the object %d times, want once", reads)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Fatalf("the first read's answer, applied, settled %d receipts, want the object's one", settled)
	}
	first, last := rig.loseCopies(3)
	rig.receive(contracts.GithubCheckRun, "lease-second", first)
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if claim := rig.claimOf("lease-second"); rig.github.taken().drops != 1 || claim != last+1 {
		t.Fatalf("the second pass sent %d reads whose answer GitHub cut off and left the second receipt claimed through %d,"+
			" want one read and the claim through %d", rig.github.taken().drops, claim, last+1)
	}
	rig.receive(contracts.GithubCheckRun, "lease-third", first+1)
	if claim, third := rig.answerAfterOf("lease-second"), rig.answerAfterOf("lease-third"); claim == nil || third == nil ||
		!third.Equal(*claim) {
		t.Fatalf("the delayed receipt inherited answer_after %v, want %v, its claim's own", third, claim)
	}
	rig.drop("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.owed() != 0 {
		t.Errorf("with the claim through %d 31 minutes old the pass read the object %d times in all and left %d receipts owed,"+
			" want the second read and none owed: the delayed receipt holds the claim's own lease", last+1, reads, rig.owed())
	}
}

// A claim an older release takes over a receipt that inherited an ended lease holds no lease of its
// own, and the pass gives it one, so it lapses 30 minutes later and its object is read again. acme's
// object is read and its answer stored and applied, so its receipt holds the ended claim through 2,
// whose lease is 'infinity'. A second receipt of the object, of a copy lost after that, inherits that
// claim, and the older release then claims it through 6: its claim writes claimed_through alone, so
// the receipt holds the claim through 6 and the ended lease's 'infinity', and the read stops before
// its answer is stored. The next pass reads nothing, as the claim's lease starts there; once that
// lease is 31 minutes old the pass reads the object again. The control: a repair that gives a lease
// only to a claim with no time never reads the object again.
func TestAClaimAnOlderReleaseTookOverAnEndedLeaseLapses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("the first pass read the object %d times, want once", reads)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Fatalf("the first read's answer, applied, settled %d receipts, want the object's one", settled)
	}
	first, last := rig.loseCopies(3)
	rig.receive(contracts.GithubCheckRun, "lease-second", first)
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = $1 where delivery_guid = 'lease-second'`,
		last+1); err != nil {
		t.Fatalf("claim the receipt as the older release does: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.owed() != 0 {
		t.Fatalf("the pass that found the older release's claim read the object %d times in all and left %d receipts owed,"+
			" want no more reads and none owed: the claim's lease starts there", reads, rig.owed())
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.owed() != 0 {
		t.Errorf("with the older release's claim through %d 31 minutes into its lease the pass read the object %d times in"+
			" all and left %d receipts owed, want the second read and none owed", last+1, reads, rig.owed())
	}
}

// The search for a lapsed claim's answer is bounded in each pass and goes on in the next from where
// it stopped, so a long run of other messages on its repository's repair subject neither holds the
// claim for good nor takes the pass from its reads. acme's loss is two ranges, its first object alone
// and then 7 more, and the pass may read 2 objects. GitHub cuts off the answer to the first object's
// read, so its claim stays, and 20,000 other messages are then stored on acme/app's repair subject.
// With the claim 31 minutes old, each of two passes of 1 s reads an object of the second range. The
// claim's search reads at most 1,000 messages a pass, so within 20 more passes of 5 minutes the claim
// is released and its object read again. The control: a repair that never releases the claim never
// reads its object again.
func TestALapsedClaimsSearchBehindALongSubjectLeavesThePassToItsReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const prefix, searchReads = 20000, 1000
	rig := newLeaseRigWith(t, leaseSetup{objects: 8, cuts: []int{1}})
	rig.step.ReadsPerPass = 2
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if drops := rig.github.taken().drops; drops != 1 {
		t.Fatalf("the first pass sent %d reads whose answer GitHub cut off, want the first object's read", drops)
	}
	rig.publishOthers(prefix)
	rig.drop("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	for pass := 1; pass <= 2; pass++ {
		before := rig.github.taken().reads
		rig.step.Run(ctx, time.Now().Add(time.Second))
		if got := rig.github.taken().reads - before; got == 0 || rig.github.reads()["70000"] != 0 {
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
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers() != 1 {
		t.Fatalf("the first pass read the check run %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers())
	}
	through := rig.claimOf("receipt-1")
	rig.receive(contracts.GithubCheckSuite, "lease-suite", 1)
	suite := receiptDebt{object: lanerepair.Object{Kind: contracts.GithubCheckSuite, Repo: leaseAccount + "/app", HeadSHA: readerSHA,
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
	if claim := rig.claimOf("receipt-1"); claim != through {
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
	rig := newLeaseRig(t, 1)
	rig.step.stopAfterStore = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers() != 1 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers())
	}
	answered := rig.claimOf("receipt-1")
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null`); err != nil {
		t.Fatalf("release the claim: %v", err)
	}
	rig.copies(3)
	rig.step.stopAfterStore = nil
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if later := rig.claimOf("receipt-1"); rig.github.taken().drops != 1 || later != answered+3 {
		t.Fatalf("the second pass sent %d reads whose answer GitHub cut off and left the receipt claimed through %d,"+
			" want one read and the claim through %d", rig.github.taken().drops, later, answered+3)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Errorf("the stored answer through %d, applied under the later claim through %d, settled %d receipts, want acme's one",
			answered, answered+3, settled)
	}
}

// A claim the pass releases behind its range's cursor is read in that pass: the release moves the
// cursor back to the released receipt and gives the range the first turn, so the first pass after a
// lease lapses reads the object again, as the crash runs of proof 2 in the CI lane's runbook
// (docs/site/src/content/docs/dispatch/ci-lane.md) count on. acme's 15 objects are one range, and the
// pass may read 5. GitHub cuts off the answer to the first object's read, so its claim stays, and two
// passes leave the range's cursor past the first object with receipts still owed. With the first
// object's claim 31 minutes old, the next pass reads it again. The control: a release that leaves the
// cursor where it was reads later objects in that pass, and the first only once the range comes round.
func TestAClaimReleasedBehindTheCursorIsReadInThatPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 15)
	rig.step.ReadsPerPass = 5
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.drops != 1 || got.reads == 0 || rig.owed() == 0 {
		t.Fatalf("two passes sent %d reads whose answer GitHub cut off, read %d objects and left %d receipts owed,"+
			" want the first object's read, others read and some owed, so the cursor is past the first object",
			got.drops, got.reads, rig.owed())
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
	rig := newLeaseRig(t, 1)
	rig.serverErr("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	var ended bool
	if err := rig.pool.QueryRow(ctx, `select coalesce(bool_or(claimed_at = 'infinity'), false) from ci_receipt_debts`).
		Scan(&ended); err != nil {
		t.Fatal(err)
	}
	if reads := rig.github.reads()["70000"]; reads != 1 || ended || rig.storedAnswers() != 1 {
		t.Fatalf("the pass read the object %d times, stored %d answers and ended its claim's lease: %t, want one read"+
			" GitHub answered with 502, its answer stored and the lease kept", reads, rig.storedAnswers(), ended)
	}
	rig.serverErr("70000", false)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 {
		t.Fatalf("with the claim 31 minutes old the pass read the object %d times in all, want the second read: the stored"+
			" answer is GitHub's 502", reads)
	}
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Errorf("the second read's answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// leaseCounts are the requests the lease rig's GitHub answered: the installation lookups, the
// token mints, the object reads GitHub answered whole (reads), cut off (drops) or redirected.
type leaseCounts struct {
	reads, mints, lookups, redirects, drops int
}

func (c leaseCounts) requests() int {
	return c.reads + c.mints + c.lookups + c.redirects + c.drops
}

// leaseGitHub is the GitHub of the lease rig: the App is installed on leaseAccount, installation
// leaseInstallation, and answers reads of the check runs of leaseAccount/app.
type leaseGitHub struct {
	t      *testing.T
	mu     sync.Mutex
	counts leaseCounts
	// objects counts the reads GitHub answered whole, by object id.
	objects map[string]int
	// moved names objects whose read GitHub answers with a redirect.
	moved map[string]bool
	// dropped names objects whose read's answer GitHub cuts off.
	dropped map[string]bool
	// mismatched names objects whose read GitHub answers with 200 and the body of another object.
	mismatched map[string]bool
	// serverError names objects whose read GitHub answers with 502.
	serverError map[string]bool
}

func (g *leaseGitHub) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/"+leaseAccount+"/app/installation":
		g.mu.Lock()
		g.counts.lookups++
		g.mu.Unlock()
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`, leaseInstallation)
	case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", leaseInstallation):
		g.mu.Lock()
		g.counts.mints++
		g.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_lease","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && (len(parts) == 5 && parts[0] == "repos" && parts[1] == leaseAccount && parts[2] == "app" &&
		parts[3] == "check-runs" || len(parts) == 4 && parts[0] == "repositories" && parts[2] == "check-runs"):
		id := parts[len(parts)-1]
		g.mu.Lock()
		if parts[0] == "repos" && g.moved[id] {
			g.counts.redirects++
			g.mu.Unlock()
			http.Redirect(w, r, githubtest.URL(r, "/repositories/1/check-runs/"+id), http.StatusMovedPermanently)
			return
		}
		if g.dropped[id] {
			g.counts.drops++
			g.mu.Unlock()
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":`))
			return
		}
		g.counts.reads++
		g.objects[id]++
		answerID, failed := id, g.serverError[id]
		if g.mismatched[id] {
			answerID = "1" + id
		}
		g.mu.Unlock()
		if failed {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, answerID, readerSHA)
	default:
		g.t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

func (g *leaseGitHub) taken() leaseCounts {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts
}

func (g *leaseGitHub) reads() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make(map[string]int, len(g.objects))
	for id, n := range g.objects {
		out[id] = n
	}
	return out
}

// leaseHolds is the shared rate-limit store (githubapp.Limits) as the client reads it before each
// request: no hold, unless hold is set, which answers the wait for the request's scope.
type leaseHolds struct {
	mu   sync.Mutex
	hold func(scope string) time.Duration
}

func (h *leaseHolds) set(hold func(scope string) time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.hold = hold
}

func (h *leaseHolds) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	h.mu.Lock()
	hold := h.hold
	h.mu.Unlock()
	if hold == nil {
		return 0, time.Time{}, nil
	}
	return hold(scope), time.Now(), nil
}

func (h *leaseHolds) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return h.Wait(ctx, scope)
}

func (h *leaseHolds) Record(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

func (h *leaseHolds) RecordRESTPrimary(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

func (h *leaseHolds) Strike(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	return ratelimit.Limit{}, nil
}

// A loss range does not finish while one of its receipts holds a claim whose lease has not ended:
// the claim's read may have lost its answer, and the release of a lapsed claim opens no range that
// has finished. acme's one object is read once and GitHub cuts off the answer, so its receipt keeps
// its claim. The range's coverage window then ends, 73 hours after the loss was observed, and a pass
// scans no owed receipt: the range stays ready. Once the claim is 31 minutes old the pass reads the
// object again, and the pass after that, with the read's lease ended, finishes the range. The
// control: a range that finishes with the claim held never reads the object again.
func TestALossRangeDoesNotFinishWhileAClaimInItHoldsALease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	phase := func() string {
		t.Helper()
		var p string
		if err := rig.pool.QueryRow(ctx, `select phase from ci_loss_recovery where first_seq = 1`).Scan(&p); err != nil {
			t.Fatalf("read the range's phase: %v", err)
		}
		return p
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.drops != 1 || rig.owed() != 0 {
		t.Fatalf("the first pass cut off %d answers and left %d receipts owed, want the one read whose answer GitHub cut"+
			" off and its claim kept", got.drops, rig.owed())
	}
	rig.drop("70000", false)
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`); err != nil {
		t.Fatalf("end the range's coverage window: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := phase(); got != "ready" {
		t.Fatalf("after its coverage window, with its one receipt claimed under a lease, the range is %s, want ready:"+
			" the claim's answer may be lost", got)
	}
	rig.ageClaims(31 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.owed() != 0 {
		t.Fatalf("with the claim 31 minutes old the pass read the object %d times and left %d receipts owed, want one"+
			" read and none owed", reads, rig.owed())
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := phase(); got != "finished" {
		t.Errorf("with the read's lease ended the range is %s, want finished", got)
	}
}

// A loss range does not finish when an overlapping pass releases a claim in it after this pass's
// scan. acme's one object is read once and GitHub cuts off the answer, so its receipt keeps its claim
// under a lease, and the range's coverage window then ends. A pass scans no owed receipt; as it checks
// whether the range finishes, another pass, for which the claim's lease has lapsed, releases it. The
// range stays ready, and the next pass reads the object again. The control: a range that finishes on
// that scan, with its receipt owed again, never reads the object again.
func TestALossRangeDoesNotFinishWhenAnOverlappingPassReleasesItsClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.drops != 1 || rig.owed() != 0 {
		t.Fatalf("the first pass cut off %d answers and left %d receipts owed, want the one read whose answer GitHub cut"+
			" off and its claim kept", got.drops, rig.owed())
	}
	rig.drop("70000", false)
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`); err != nil {
		t.Fatalf("end the range's coverage window: %v", err)
	}
	overlapped, checks := rig.overlappedStep(atFinishCheck, `update ci_receipt_debts set claimed_through = 0, claimed_at = null,
		lease_through = null, answer_after = null`)
	overlapped.Run(ctx, time.Now().Add(reconcileInterval))
	if checks.Load() == 0 {
		t.Fatal("the pass made no check of whether the range finishes, want one after its scan found no owed receipt")
	}
	var phase string
	if err := rig.pool.QueryRow(ctx, `select phase from ci_loss_recovery where first_seq = 1`).Scan(&phase); err != nil {
		t.Fatalf("read the range's phase: %v", err)
	}
	if phase != "ready" {
		t.Fatalf("after another pass released the range's one claim as this pass checked whether the range finishes,"+
			" the range is %s, want ready: its receipt is owed again", phase)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.owed() != 0 {
		t.Errorf("the next pass read the object %d times and left %d receipts owed, want one read and none owed",
			reads, rig.owed())
	}
}

// A loss range does not finish while a receipt in it is owed under an ended lease. A receipt can be
// owed and still carry 'infinity': one the intake inserts after its object's claim through an earlier
// boundary ended copies that claim, and the release before this one clears a claim's boundary alone.
// acme's one object is read, its answer is stored and its lease ends, and the range's coverage window
// then ends. As a pass checks whether the range finishes, receipt-1 is left owed under its ended
// lease. The range stays ready, and the next pass reads the object again. The control: a check that
// takes every ended lease for a receipt with no work finishes the range with receipt-1 owed.
func TestALossRangeDoesNotFinishWhileAReceiptInItIsOwedUnderAnEndedLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	var ended int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where claimed_at = 'infinity'`).
		Scan(&ended); err != nil || ended != 1 || rig.github.reads()["70000"] != 1 {
		t.Fatalf("the first pass read the object %d times and ended %d leases (%v), want one read and its lease ended",
			rig.github.reads()["70000"], ended, err)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`); err != nil {
		t.Fatalf("end the range's coverage window: %v", err)
	}
	overlapped, checks := rig.overlappedStep(atFinishCheck, `update ci_receipt_debts set claimed_through = 0
		where delivery_guid = 'receipt-1'`)
	overlapped.Run(ctx, time.Now().Add(reconcileInterval))
	if checks.Load() == 0 {
		t.Fatal("the pass made no check of whether the range finishes, want one after its scan found no owed receipt")
	}
	var phase string
	if err := rig.pool.QueryRow(ctx, `select phase from ci_loss_recovery where first_seq = 1`).Scan(&phase); err != nil {
		t.Fatalf("read the range's phase: %v", err)
	}
	if phase != "ready" {
		t.Fatalf("with receipt-1 owed under its ended lease as the pass checked whether the range finishes, the range"+
			" is %s, want ready", phase)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.owed() != 0 {
		t.Errorf("the next pass left the object read %d times in all and %d receipts owed, want the second read and"+
			" none owed", reads, rig.owed())
	}
}

// A loss range does not finish while a checked receipt in it holds a claim whose lease has not
// ended. A claim's write takes every receipt of its object at or before its boundary, so it takes a
// receipt the loss scan checked as well. acme's one object is read once and GitHub cuts off the
// answer, so receipt-1 keeps its claim under a lease; receipt-1 is then checked, and the range's
// coverage window ends. The range stays ready. Once the claim is 31 minutes old the pass releases it,
// gives receipt-1 back to the scan and reads the object again. The control: a check that passes over
// checked receipts finishes the range, and the claim's lost answer is never read again.
func TestALossRangeDoesNotFinishWhileACheckedReceiptInItHoldsALease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.drop("70000", true)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.drops != 1 || rig.owed() != 0 {
		t.Fatalf("the first pass cut off %d answers and left %d receipts owed, want the one read whose answer GitHub cut"+
			" off and its claim kept", got.drops, rig.owed())
	}
	rig.drop("70000", false)
	rig.setDebt("receipt-1", `recovery_checked = true`)
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`); err != nil {
		t.Fatalf("end the range's coverage window: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.rangePhase(); got != "ready" {
		t.Fatalf("after its coverage window, with its one receipt checked and claimed under a lease, the range is %s,"+
			" want ready: the claim's answer may be lost", got)
	}
	rig.ageClaims(31 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("with the claim 31 minutes old the pass read the object %d times, want once", reads)
	}
}

// A loss range does not finish while a receipt in it holds a claim that the release before this one
// took over an ended lease. That release writes claimed_through alone, so its claim keeps the
// 'infinity' of the lease that ended, whose boundary is another. acme's one object is read, its
// answer is stored and its lease ends, and the range's coverage window then ends. As a pass checks
// whether the range finishes, such a release claims receipt-1 through 3. The range stays ready. The
// control: a check that takes 'infinity' for an ended lease whatever its boundary finishes the range
// under that claim, whose answer may be lost.
func TestALossRangeDoesNotFinishWhileAClaimInItTookOverAnEndedLease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if ended := rig.endedReceipts(rig.claimOf("receipt-1")); ended != 1 || rig.github.reads()["70000"] != 1 {
		t.Fatalf("the first pass read the object %d times and ended %d leases, want one read and its lease ended",
			rig.github.reads()["70000"], ended)
	}
	if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours'`); err != nil {
		t.Fatalf("end the range's coverage window: %v", err)
	}
	overlapped, checks := rig.overlappedStep(atFinishCheck, `update ci_receipt_debts set claimed_through = 3
		where delivery_guid = 'receipt-1'`)
	overlapped.Run(ctx, time.Now().Add(reconcileInterval))
	if checks.Load() == 0 {
		t.Fatal("the pass made no check of whether the range finishes, want one after its scan found no owed receipt")
	}
	if got := rig.rangePhase(); got != "ready" {
		t.Fatalf("with receipt-1 claimed through 3 over the ended lease through 2 as the pass checked whether the range"+
			" finishes, the range is %s, want ready", got)
	}
}

// The loss scan does not check a receipt whose covering claim an overlapping pass released after the
// scan read it. The scan passes over a receipt that a claim at or after its sequence covers, and
// checks it, so it reads it no more. receipt-prior of copy 1 holds a claim through 2 under a lease,
// with its own delivery's answer through 1, and receipt-1 of copy 1 holds none. A pass reads
// receipt-1 on its scan's page; before it acts on the page, another pass releases the claim, and in
// the second case also claims receipt-1 for a read of its own. receipt-1 is not checked. The
// control: a scan that checks what its page found covered leaves receipt-1 checked, so it is never
// read again once the claim is released with its answer lost.
func TestTheLossScanChecksNoReceiptWhoseCoveringClaimWasReleased(t *testing.T) {
	t.Parallel()
	for _, overlap := range []struct{ name, write string }{
		{"the claim released", `update ci_receipt_debts set claimed_through = 0, claimed_at = null, lease_through = null,
			answer_after = null where delivery_guid = 'receipt-prior'`},
		{"the claim released and receipt-1 claimed", `update ci_receipt_debts
			set claimed_through = case when delivery_guid = 'receipt-1' then 2 else 0 end,
				claimed_at = case when delivery_guid = 'receipt-1' then clock_timestamp() end,
				lease_through = case when delivery_guid = 'receipt-1' then 2 end,
				answer_after = case when delivery_guid = 'receipt-1' then clock_timestamp() end
			where delivery_guid in ('receipt-1', 'receipt-prior')`},
	} {
		t.Run(overlap.name, func(t *testing.T) {
			t.Parallel()
			rig := newLeaseRig(t, 1)
			rig.addDebt("receipt-prior", 1)
			rig.setDebt("receipt-prior", `claimed_through = 2, lease_through = 2, answered_through = 1,
				claimed_at = clock_timestamp(), answer_after = clock_timestamp()`)
			overlapped, pages := rig.overlappedStep(afterScannedPage, overlap.write)
			overlapped.Run(t.Context(), time.Now().Add(reconcileInterval))
			if pages.Load() == 0 {
				t.Fatal("the pass read no page of the loss scan that holds a receipt, want receipt-1's")
			}
			if rig.checked("receipt-1") {
				t.Fatalf("after %s as the scan acted on its page, receipt-1 is checked, want unchecked", overlap.name)
			}
		})
	}
}

// A lapsed claim's release gives the loss scan back the receipts the claim covered that the scan
// checked: the scan reads a checked receipt no more, and where the claim's own receipt is answered
// through its own delivery, the released claim leaves no other receipt owed. receipt-prior of copy 1
// holds a claim through 2 whose lease lapsed 1 minute ago, with its own delivery's answer through 1,
// and receipt-1 of copy 1, which the claim missed, is checked. The pass finds no stored answer of
// the claim, releases it and reads the object once. The control: a release that leaves receipt-1
// checked reads nothing.
func TestALapsedClaimsReleaseGivesTheScanBackTheReceiptsItCovered(t *testing.T) {
	t.Parallel()
	rig := newLeaseRig(t, 1)
	rig.addDebt("receipt-prior", 1)
	rig.setDebt("receipt-prior", `claimed_through = 2, lease_through = 2, answered_through = 1,
		claimed_at = clock_timestamp() - interval '31 minutes', answer_after = clock_timestamp() - interval '31 minutes'`)
	rig.setDebt("receipt-1", `recovery_checked = true`)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if claim := rig.claimOf("receipt-prior"); claim != 0 {
		t.Fatalf("after the pass receipt-prior's claim is %s, want released", claimState(claim))
	}
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("after the release of the claim that covered checked receipt-1 the pass read the object %d times,"+
			" want once", reads)
	}
}

// A claim released at once gives the loss scan back the receipts it covered that the scan checked, as
// a lapsed claim's release does. The shared rate limits hold acme's installation, so the client
// refuses the object request after the read claimed receipt-1. As the request waits, receipt-1's own
// delivery applies, which answers it through its own sequence, and a receipt of copy 1 that the
// claim's write missed is checked by an overlapping scan under the claim. The claim is released at
// once; once the hold is gone the next pass reads the object once. The control: a release that leaves
// that receipt checked reads nothing.
func TestAClaimReleasedAtOnceGivesTheScanBackTheReceiptsItCovered(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	holds := &leaseHolds{}
	rig := newLeaseRigWith(t, leaseSetup{objects: 1, limits: holds})
	installation := githubapp.InstallationScope(leaseInstallation)
	var once sync.Once
	holds.set(func(scope string) time.Duration {
		if scope != installation {
			return 0
		}
		once.Do(func() {
			if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set answered_through = 1 where delivery_guid = 'receipt-1'`); err != nil {
				t.Errorf("apply receipt-1's own delivery: %v", err)
			}
			if _, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id,
				context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, recovery_checked)
				select repo, repository_id, head_sha, kind, object_id, context, attempt, 'receipt-late', stream_epoch, raw_seq,
					received_at, receipt_seq + 100, raw_stream, true
				from ci_receipt_debts where delivery_guid = 'receipt-1'`); err != nil {
				t.Errorf("add the receipt the claim's write missed: %v", err)
			}
		})
		return time.Minute
	})
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got := rig.github.taken(); got.reads+got.drops+got.redirects != 0 || rig.claimOf("receipt-1") != 0 {
		t.Fatalf("GitHub served %d object requests and receipt-1's claim is %s, want none served and the claim released",
			got.reads+got.drops+got.redirects, claimState(rig.claimOf("receipt-1")))
	}
	holds.set(nil)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Fatalf("once the hold was gone the pass read the object %d times, want once", reads)
	}
}

// rangePhase is the phase of the rig's one loss range.
func (rig *leaseRig) rangePhase() string {
	rig.t.Helper()
	var phase string
	if err := rig.pool.QueryRow(rig.t.Context(), `select phase from ci_loss_recovery where first_seq = 1`).Scan(&phase); err != nil {
		rig.t.Fatalf("read the range's phase: %v", err)
	}
	return phase
}

// checked is whether the loss scan checked the receipt of delivery guid.
func (rig *leaseRig) checked(guid string) bool {
	rig.t.Helper()
	var checked bool
	if err := rig.pool.QueryRow(rig.t.Context(), `select recovery_checked from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&checked); err != nil {
		rig.t.Fatal(err)
	}
	return checked
}

// overlappedStep is a repair step on a pool of its own, as another Dispatch process runs it. The
// first time a call of the step reaches the point at names, write runs on the rig's pool, as an
// overlapping writer's does; hits counts the times the step reached that point.
func (rig *leaseRig) overlappedStep(at func(store.Conn, func(context.Context)) store.Conn, write string) (*RepairStep,
	*atomic.Int32) {
	rig.t.Helper()
	inner, err := pgxpool.NewWithConfig(rig.t.Context(), rig.pool.Config())
	if err != nil {
		rig.t.Fatal(err)
	}
	hits := &atomic.Int32{}
	pool := store.NewPool(inner, func(c store.Conn) store.Conn {
		return at(c, func(ctx context.Context) {
			if hits.Add(1) != 1 {
				return
			}
			if _, err := rig.pool.Exec(ctx, write); err != nil {
				rig.t.Errorf("the overlapping write: %v", err)
			}
		})
	})
	rig.t.Cleanup(pool.Close)
	return NewRepairStep(pool, rig.step.Publisher, nil), hits
}

// atFinishCheck is the point before a pass's check of whether a loss range finishes.
func atFinishCheck(c store.Conn, hook func(context.Context)) store.Conn {
	return writeAtFinishCheck{Conn: c, write: hook}
}

// writeAtFinishCheck passes each call on to its Conn, and first runs write when the call is a pass's
// check of whether a loss range finishes.
type writeAtFinishCheck struct {
	store.Conn
	write func(context.Context)
}

func (c writeAtFinishCheck) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if sql == rangeHoldsLease {
		c.write(ctx)
	}
	return c.Conn.QueryRow(ctx, sql, args...)
}

// afterScannedPage is the point after a pass has read a page of a loss scan that holds a receipt,
// before it acts on the page.
func afterScannedPage(c store.Conn, hook func(context.Context)) store.Conn {
	return writeAfterPage{Conn: c, write: hook}
}

// writeAfterPage passes each call on to its Conn, and runs write once the pass has read the rows of
// a loss scan's page that holds a receipt.
type writeAfterPage struct {
	store.Conn
	write func(context.Context)
}

func (c writeAfterPage) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := c.Conn.Query(ctx, sql, args...)
	if err != nil || sql != rangeReceipts {
		return rows, err
	}
	return &pageRows{Rows: rows, done: func() { c.write(ctx) }}, nil
}

// pageRows runs done when it closes, once it has given a row.
type pageRows struct {
	pgx.Rows
	given bool
	done  func()
}

func (r *pageRows) Next() bool {
	next := r.Rows.Next()
	r.given = r.given || next
	return next
}

func (r *pageRows) Close() {
	r.Rows.Close()
	if r.given {
		r.done()
	}
}

// A pass settles a claimed receipt that an answer of its object missed. The CI intake applies an
// answer to the receipts it sees, and a receipt inserted beside that apply copies the claim and its
// ended lease but not the answer; unsettled, it keeps its commit's CI evidence incomplete for as long
// as it is kept. acme's one object is read and its answer applied, which settles receipt-1. A second
// receipt of copy 1 then holds the claim and its ended lease with no answer, as that race leaves it.
// The next pass settles it and sends no read. The control: a repair that settles receipts only as
// answers apply leaves it uncovered.
func TestAPassSettlesAClaimedReceiptAnAnswerMissed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Fatalf("the read's answer settled %d receipts, want receipt-1", settled)
	}
	tag, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, claimed_through, claimed_at,
		lease_through, answer_after, answered_through)
		select repo, repository_id, head_sha, kind, object_id, context, attempt, 'receipt-late', stream_epoch, raw_seq,
			received_at, receipt_seq + 100, raw_stream, claimed_through, claimed_at, lease_through, answer_after, 0
		from ci_receipt_debts where delivery_guid = 'receipt-1' and claimed_at = 'infinity'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the receipt the answer missed: %v", err)
	}
	uncovered := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_uncovered where delivery_guid = 'receipt-late'`).
			Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := uncovered(); n != 1 {
		t.Fatalf("before the pass the receipt the answer missed is uncovered %d times, want once", n)
	}
	before := rig.github.taken()
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if n := uncovered(); n != 0 {
		t.Fatalf("after the pass the receipt the answer missed is uncovered %d times, want none: the answer through"+
			" the claim's boundary covers it", n)
	}
	if got := rig.github.taken(); got.reads+got.drops != before.reads+before.drops {
		t.Errorf("the pass sent %d reads, want none", got.reads+got.drops-before.reads-before.drops)
	}
}

// A receipt's own applied delivery settles no other receipt: the retention of applied deliveries
// marks a receipt whose own delivery applied with answered_through at its own sequence, which says
// nothing of another receipt's copy. acme's one object is read and its lease ends, but its answer is
// not yet applied. A receipt of copy 2, whose own delivery applied, carries that mark. The next pass
// leaves receipt-1 unsettled, and the read's own answer then settles it. The control: a pass that
// takes that mark for an answer settles receipt-1 with no answer.
func TestAPassSettlesNoReceiptFromAnotherReceiptsOwnDelivery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	tag, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, answered_through)
		select repo, repository_id, head_sha, kind, object_id, context, attempt, 'receipt-own', stream_epoch, raw_seq + 1,
			received_at, receipt_seq + 100, raw_stream, raw_seq + 1
		from ci_receipt_debts where delivery_guid = 'receipt-1' and claimed_at = 'infinity'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the receipt whose own delivery applied: %v", err)
	}
	unsettled := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_uncovered where delivery_guid = 'receipt-1'`).
			Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if n := unsettled(); n != 1 {
		t.Fatalf("after the pass receipt-1 is uncovered %d times, want once: no answer of its object has applied", n)
	}
	rig.applyStoredAnswer()
	if n := unsettled(); n != 0 {
		t.Errorf("after the read's answer applied receipt-1 is uncovered %d times, want none", n)
	}
}

// A pass settles a receipt that saw no claim and that an answer of its object missed: the receipt
// was inserted while the object's claim was taken and its answer applied, so it holds neither, and
// the loss scan, finding the claim at or after its sequence, marks it checked. acme's one object is
// read and its answer applied, which settles receipt-1. A second receipt of copy 1 then holds no
// claim, no answer and the checked mark, as that race and the scan leave it. The next pass settles
// it and sends no read. The control: a repair that settles only claimed receipts leaves it uncovered.
func TestAPassSettlesAReceiptThatSawNoClaimWhenAnAnswerMissedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if settled := rig.applyStoredAnswer(); settled != 1 {
		t.Fatalf("the read's answer settled %d receipts, want receipt-1", settled)
	}
	tag, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, recovery_checked)
		select repo, repository_id, head_sha, kind, object_id, context, attempt, 'receipt-late', stream_epoch, raw_seq,
			received_at, receipt_seq + 100, raw_stream, true
		from ci_receipt_debts where delivery_guid = 'receipt-1'`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("add the receipt that saw no claim: %v", err)
	}
	uncovered := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_uncovered where delivery_guid = 'receipt-late'`).
			Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := uncovered(); n != 1 {
		t.Fatalf("before the pass the receipt that saw no claim is uncovered %d times, want once", n)
	}
	before := rig.github.taken()
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if n := uncovered(); n != 0 {
		t.Fatalf("after the pass the receipt that saw no claim is uncovered %d times, want none: the answer through"+
			" the claim's boundary covers it", n)
	}
	if got := rig.github.taken(); got.reads+got.drops != before.reads+before.drops {
		t.Errorf("the pass sent %d reads, want none", got.reads+got.drops-before.reads-before.drops)
	}
}

// setDebt writes columns of the receipt of delivery guid, as a sequence of writes would leave them.
func (rig *leaseRig) setDebt(guid, set string) {
	rig.t.Helper()
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts set `+set+` where delivery_guid = $1`, guid)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("write %s on receipt %s: %v", set, guid, err)
	}
}

// addDebt adds a receipt of acme's one object, as receipt-1 but for delivery guid at sequence raw.
func (rig *leaseRig) addDebt(guid string, raw int) {
	rig.t.Helper()
	tag, err := rig.pool.Exec(rig.t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id,
		context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		select repo, repository_id, head_sha, kind, object_id, context, attempt, $1, stream_epoch, $2::bigint, received_at,
			$2::bigint + 100, raw_stream
		from ci_receipt_debts where delivery_guid = 'receipt-1'`, guid, raw)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("add receipt %s: %v", guid, err)
	}
}

// uncoveredReceipt is how many rows of the uncovered receipts' view the receipt of guid has.
func (rig *leaseRig) uncoveredReceipt(guid string) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_uncovered where delivery_guid = $1`, guid).
		Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

// A missed receipt is settled from an answer whose boundary is the read receipt's own sequence: a
// copy stream purged through its last sequence answers a read with that sequence as its boundary.
// A receipt of copy 2 holds a claim through its own sequence 2 and that answer, and receipt-1 of
// copy 1 holds the claim with no answer, as the race leaves it. The next pass settles receipt-1 and
// sends no read. The control: a pass that takes an answer only from a boundary above the read
// receipt's own sequence leaves receipt-1 uncovered.
func TestAPassSettlesAMissedReceiptFromAnAnswerAtTheReadReceiptsSequence(t *testing.T) {
	t.Parallel()
	rig := newLeaseRig(t, 1)
	rig.addDebt("receipt-read", 2)
	rig.setDebt("receipt-read", `claimed_through = 2, claimed_at = 'infinity', lease_through = 2, answered_through = 2`)
	rig.setDebt("receipt-1", `claimed_through = 2, claimed_at = 'infinity', lease_through = 2`)
	if n := rig.uncoveredReceipt("receipt-1"); n != 1 {
		t.Fatalf("before the pass receipt-1 is uncovered %d times, want once", n)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if n := rig.uncoveredReceipt("receipt-1"); n != 0 {
		t.Fatalf("after the pass receipt-1 is uncovered %d times, want none: the answer through 2 covers it", n)
	}
	if got := rig.github.taken(); got.reads+got.drops != 0 {
		t.Errorf("the pass sent %d reads, want none", got.reads+got.drops)
	}
}

// A mark a receipt copied when it was inserted is no answer for another receipt. receipt-1 of copy 1
// holds a claim through 4 whose stored answer settled nothing, so its lease ended with no answer. A
// receipt of copy 3 whose own delivery applied is marked answered through 3, and a later receipt of
// copy 2 copied that mark and the claim through 4 when it was inserted. The next pass leaves
// receipt-1 unsettled: no answer through 4 has applied. The control: a pass that takes any mark above
// a receipt's own sequence for an answer settles receipt-1.
func TestAPassSettlesNoReceiptFromAMarkAnotherReceiptCopied(t *testing.T) {
	t.Parallel()
	rig := newLeaseRig(t, 1)
	rig.setDebt("receipt-1", `claimed_through = 4, claimed_at = 'infinity', lease_through = 4`)
	rig.addDebt("receipt-own", 3)
	rig.setDebt("receipt-own", `answered_through = 3`)
	rig.addDebt("receipt-copy", 2)
	rig.setDebt("receipt-copy", `claimed_through = 4, claimed_at = 'infinity', lease_through = 4, answered_through = 3`)
	if n := rig.uncoveredReceipt("receipt-1"); n != 1 {
		t.Fatalf("before the pass receipt-1 is uncovered %d times, want once", n)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if n := rig.uncoveredReceipt("receipt-1"); n != 1 {
		t.Fatalf("after the pass receipt-1 is uncovered %d times, want once: no answer through its claim's boundary"+
			" has applied", n)
	}
}

// A pass that settles a receipt an answer missed marks owed the check states of the issue that holds
// an open pull request at its head, as the CI intake marks a head whose served facts change: the
// settler may have read the head while the receipt was uncovered, published its CI evidence
// incomplete and taken the intake's marks, and nothing else reads the head again. GVUP-7 holds an
// open pull request at receipt-1's head. A receipt of copy 2 holds a claim through 2 and its answer,
// and receipt-1 holds that claim with no answer, as the race leaves them; GVUP-7's marks are taken.
// The pass settles receipt-1 and leaves GVUP-7 one mark. The control: a settle that marks nothing
// leaves GVUP-7 with no mark, and its published CI evidence incomplete.
func TestAPassThatSettlesAMissedReceiptMarksItsHeadOwed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newLeaseRig(t, 1)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('GVUP', 'GVUP', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('GVUP-7', 'GVUP', 7, 'GVUP-7', 'todo', '{"kind":"system","id":"test"}', 'GVUP-7')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key)
			select repo, 7, head_sha, 'open', 'GVUP-7' from ci_receipt_debts where delivery_guid = 'receipt-1'`,
	} {
		if _, err := rig.pool.Exec(ctx, statement); err != nil {
			t.Fatalf("open GVUP-7's pull request at receipt-1's head: %v", err)
		}
	}
	rig.addDebt("receipt-read", 2)
	rig.setDebt("receipt-read", `claimed_through = 2, claimed_at = 'infinity', lease_through = 2, answered_through = 2`)
	rig.setDebt("receipt-1", `claimed_through = 2, claimed_at = 'infinity', lease_through = 2`)
	if _, err := rig.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatalf("take the marks: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if n := rig.uncoveredReceipt("receipt-1"); n != 0 {
		t.Fatalf("after the pass receipt-1 is uncovered %d times, want none: the answer through 2 covers it", n)
	}
	var marks int
	if err := rig.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = 'GVUP-7'`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if marks != 1 {
		t.Fatalf("after the pass settled receipt-1 GVUP-7 holds %d marks, want one: its published CI evidence was"+
			" read with receipt-1 uncovered", marks)
	}
}

type leaseSetup struct {
	objects int
	// cuts splits the rig's one lost range after each of these sequences.
	cuts []int
	// store, where set, is the rig's database in place of a fresh one at this tree's last migration.
	store *store.Store
	// limits, where set, is the client's shared rate-limit store.
	limits githubapp.Limits
	// cold leaves the process with no token of leaseAccount/app, so the first read looks up the
	// repository's installation and mints its token.
	cold bool
}

// leaseRig is a CI repair whose copies 1 to objects of the copy stream were purged unread: one
// receipt of each, receipt-N of copy N, names check run 70000+N-1 of leaseAccount/app, and one proved
// range holds them all.
type leaseRig struct {
	t      *testing.T
	epoch  int64
	pool   *store.Pool
	github *leaseGitHub
	client *githubapp.Client
	step   *RepairStep
}

func newLeaseRig(t *testing.T, objects int) *leaseRig {
	t.Helper()
	return newLeaseRigWith(t, leaseSetup{objects: objects})
}

func newLeaseRigWith(t *testing.T, setup leaseSetup) *leaseRig {
	t.Helper()
	ctx := t.Context()
	database := setup.store
	if database == nil {
		database = storetest.Open(t)
	}
	rig := &leaseRig{t: t, pool: database.Pool}
	_, url := testnats.Start(t)
	busClient := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := busClient.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 256<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	receipts, err := busClient.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	total := setup.objects
	copyTopic := cievidence.CopiesSubjectPrefix + leaseAccount + ".app.check_run.completed"
	for range total + 1 {
		if _, err := js.PublishAsync(copyTopic, []byte("copy")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(total + 1)}); err != nil {
		t.Fatal(err)
	}
	copies, err := busClient.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != uint64(total+1) || copies.LastSeq != uint64(total+1) {
		t.Fatalf("the copy stream after the purge: %+v, %v; want sequence %d alone", copies, err, total+1)
	}
	rig.epoch = copies.Epoch
	consumer, err := busClient.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	ids, seqs := make([]int64, total), make([]int64, total)
	for i := range total {
		ids[i], seqs[i] = int64(70000+i), int64(i+1)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		select $1, 1, $2, $3, t.id, '', 0, 'receipt-' || t.seq, $4, t.seq, now(), t.seq, $5
		from unnest($6::bigint[], $7::bigint[]) as t(id, seq)`,
		leaseAccount+"/app", readerSHA, contracts.GithubCheckRun, copies.Epoch, cievidence.CopiesStream, ids, seqs); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,0,now(),now(),0), ($3,0,$4,0,now(),now(),$5)`,
		bus.DispatchCICopiesPosition, copies.Epoch, cievidence.ReceiptsDurable, receipts.Epoch, consumer.Created); err != nil {
		t.Fatal(err)
	}
	var unknown string
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		unknown, err = CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copies.Epoch, 0, receipts.Now, copies)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var waiting int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_loss_recovery where phase = 'waiting' and first_seq = 1 and last_seq = $1`,
		total).Scan(&waiting); err != nil || unknown != "" || waiting != 1 {
		t.Fatalf("the rig's loss of copies 1 to %d: %d waiting ranges, unknown %q, %v; want one proved range", total, waiting, unknown, err)
	}
	for _, cut := range setup.cuts {
		if _, err := rig.pool.Exec(ctx, `with last as (update ci_loss_recovery set last_seq = $1 where last_seq = $2 returning *)
			insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			select stream_epoch, $1 + 1, $2, retained_through, earliest_at, observed_at, phase from last`, cut, total); err != nil {
			t.Fatal(err)
		}
	}
	rig.github = &leaseGitHub{t: t, objects: map[string]int{}, moved: map[string]bool{}, dropped: map[string]bool{},
		mismatched: map[string]bool{}, serverError: map[string]bool{}}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.github.serve})
	_, key := githubtest.Key(t)
	options := []githubapp.Option{githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if setup.limits != nil {
		options = append(options, githubapp.WithLimits(setup.limits))
	}
	rig.client, err = githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: busClient, GitHub: rig.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	if !setup.cold {
		if _, err := rig.client.RepositoryToken(ctx, leaseAccount, "app"); err != nil {
			t.Fatalf("mint %s/app's token: %v", leaseAccount, err)
		}
		rig.github.mu.Lock()
		rig.github.counts = leaseCounts{}
		rig.github.mu.Unlock()
	}
	return rig
}

// drop makes GitHub cut off, or no longer cut off, the answers to reads of object id.
func (rig *leaseRig) drop(id string, cut bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.dropped[id] = cut
}

// serverErr makes GitHub answer reads of object id with 502, or no longer.
func (rig *leaseRig) serverErr(id string, fail bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.serverError[id] = fail
}

// mismatch makes GitHub answer reads of object id with another object's body, or no longer.
func (rig *leaseRig) mismatch(id string, other bool) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.mismatched[id] = other
}

// move makes GitHub answer reads of object id by its repository's path with a redirect to its
// repository's id.
func (rig *leaseRig) move(id string) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.moved[id] = true
}

// owed is how many receipts no claim covers.
func (rig *leaseRig) owed() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts where raw_seq > claimed_through`).
		Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

// claimOf is the boundary of the claim the receipt of delivery guid holds, 0 for none.
func (rig *leaseRig) claimOf(guid string) int64 {
	rig.t.Helper()
	var through int64
	if err := rig.pool.QueryRow(rig.t.Context(), `select claimed_through from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&through); err != nil {
		rig.t.Fatalf("read the claim of %s: %v", guid, err)
	}
	return through
}

func claimState(through int64) string {
	if through == 0 {
		return "released"
	}
	return fmt.Sprintf("kept through %d", through)
}

// ageClaims moves every claim's time and every answer_after back by d, as d passing would.
func (rig *leaseRig) ageClaims(d time.Duration) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts
		set claimed_at = case when claimed_at < 'infinity' then claimed_at - $1::bigint * interval '1 microsecond' else claimed_at end,
			answer_after = answer_after - $1::bigint * interval '1 microsecond'
		where claimed_at < 'infinity' or answer_after is not null`, d.Microseconds()); err != nil {
		rig.t.Fatalf("age the claims: %v", err)
	}
}

// lapsedLease gives the claim the receipt of delivery guid holds a lease of its own a minute old,
// past the rig's claim lease, and answerAfter as its answer_after, as a time from another boundary.
func (rig *leaseRig) lapsedLease(guid string, answerAfter time.Time) {
	rig.t.Helper()
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts
		set claimed_at = clock_timestamp() - interval '1 minute', lease_through = claimed_through, answer_after = $2
		where delivery_guid = $1 and claimed_through > 0`, guid, answerAfter)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("give the claim of %s a lapsed lease: %v", guid, err)
	}
}

// receive applies, as the CI intake does, a receipt of kind for leaseAccount/app's object 70000 at
// head readerSHA, delivery guid, of the copy at raw.
func (rig *leaseRig) receive(kind, guid string, raw int64) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	msg := Message{PublishedAt: time.Now(), StreamSeq: uint64(1000 + raw), Receipt: &contracts.GitHubCIReceipt{
		Repository: contracts.GitHubCIReceiptRepository{FullName: leaseAccount + "/app", ID: 1}, HeadSHA: readerSHA,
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

// receiveAsThePreviousRelease applies a receipt of leaseAccount/app's check run 70000, delivery
// guid, of the copy at raw, as the release before the claim lease does: it inherits the object's
// claim and writes claimed_through alone.
func (rig *leaseRig) receiveAsThePreviousRelease(guid string, raw int64) {
	rig.t.Helper()
	rig.receive(contracts.GithubCheckRun, guid, raw)
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts set claimed_at = null, lease_through = null,
		answer_after = null where delivery_guid = $1 and claimed_through > 0`, guid)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("leave the receipt %s claimed_through alone: %v", guid, err)
	}
}

// readAsThePreviousRelease reads the rig's one object as the release before the claim lease does:
// its claim writes claimed_through alone, and the broker stores the read's answer, which no CI intake
// applies. It answers when the broker stored the answer.
func (rig *leaseRig) readAsThePreviousRelease() time.Time {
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
	answer, err := rig.step.Publisher.Bus.LastStoredMessage(ctx, contracts.GithubCIRepairSubject(leaseAccount, "app"))
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	return answer.Time
}

// databaseAt returns once the database's clock is at or past at.
func (rig *leaseRig) databaseAt(what string, at time.Time) {
	rig.t.Helper()
	testwait.Until(rig.t, what, func() (time.Time, bool) {
		var now time.Time
		if err := rig.pool.QueryRow(rig.t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			rig.t.Fatalf("read the database's clock: %v", err)
		}
		return now, !now.Before(at)
	})
}

// claimTimeOf is the time of the claim the receipt of delivery guid holds.
func (rig *leaseRig) claimTimeOf(guid string) time.Time {
	rig.t.Helper()
	var at *time.Time
	if err := rig.pool.QueryRow(rig.t.Context(), `select claimed_at from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&at); err != nil || at == nil {
		rig.t.Fatalf("read the claim time of %s: %v, %v", guid, at, err)
	}
	return *at
}

// answerAfterOf is the answer_after of the receipt of delivery guid, nil for none.
func (rig *leaseRig) answerAfterOf(guid string) *time.Time {
	rig.t.Helper()
	var at *time.Time
	if err := rig.pool.QueryRow(rig.t.Context(), `select answer_after from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&at); err != nil {
		rig.t.Fatalf("read the answer_after of %s: %v", guid, err)
	}
	return at
}

// claimedReceipts is how many receipts hold the claim through boundary through.
func (rig *leaseRig) claimedReceipts(through int64) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts where claimed_through = $1 and $1 > 0`,
		through).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

// endedReceipts is how many receipts hold the claim through boundary through with its lease ended,
// the time 'infinity'.
func (rig *leaseRig) endedReceipts(through int64) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts
		where claimed_through = $1 and $1 > 0 and claimed_at = 'infinity'`, through).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *leaseRig) jetStream() natsgo.JetStreamContext {
	rig.t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		rig.t.Fatal(err)
	}
	return js
}

// publishOthers stores n messages on leaseAccount/app's repair subject, none an answer of a
// receipt's read.
func (rig *leaseRig) publishOthers(n int) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	js := rig.jetStream()
	subject := contracts.GithubCIRepairSubject(leaseAccount, "app")
	for sent := 0; sent < n; {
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
}

// storeOthers stores n messages on leaseAccount/app's repair subject, none an answer of a receipt's
// read, and answers when the broker stored the first.
func (rig *leaseRig) storeOthers(n int) time.Time {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	subject := contracts.GithubCIRepairSubject(leaseAccount, "app")
	ack, err := rig.jetStream().Publish(subject, []byte(`{"source":"another repair"}`))
	if err != nil {
		t.Fatal(err)
	}
	rig.publishOthers(n - 1)
	first, err := rig.step.Publisher.Bus.NextStoredMessage(ctx, subject, ack.Sequence)
	if err != nil || first.Sequence != ack.Sequence {
		t.Fatalf("read the first other message, stored at %d: sequence %d, %v", ack.Sequence, first.Sequence, err)
	}
	return first.Time
}

// copies stores n more copies on the copy stream, so the next read's boundary is n higher.
func (rig *leaseRig) copies(n int) {
	rig.t.Helper()
	js := rig.jetStream()
	for range n {
		if _, err := js.Publish(cievidence.CopiesSubjectPrefix+leaseAccount+".app.check_run.completed", []byte("copy")); err != nil {
			rig.t.Fatalf("store a copy: %v", err)
		}
	}
}

// loseCopies stores n copies and one more on the copy stream and purges the n, as a loss after the
// rig's own, and records their range as the rig's own range is recorded: it answers the range's
// first and last sequences. The copy after them bounds the next read.
func (rig *leaseRig) loseCopies(n int) (first, last int64) {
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

// storedAnswers is how many repair answers the notification stream holds on leaseAccount/app.
func (rig *leaseRig) storedAnswers() int {
	rig.t.Helper()
	info, err := rig.jetStream().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{
		SubjectsFilter: contracts.GithubCIRepairSubject(leaseAccount, "app")})
	if err != nil {
		rig.t.Fatal(err)
	}
	n := 0
	for _, count := range info.State.Subjects {
		n += int(count)
	}
	return n
}

// applyStoredAnswer applies the last repair answer the notification stream holds on
// leaseAccount/app, as the CI intake does (finishReceipt), and answers how many receipts are
// settled.
func (rig *leaseRig) applyStoredAnswer() int {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	stored, err := rig.jetStream().GetLastMsg(bus.Stream, contracts.GithubCIRepairSubject(leaseAccount, "app"))
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatalf("the stored answer is no envelope: %s: %v", stored.Data, err)
	}
	msg, err := Decode(envelopeRaw(t, envelope, rig.epoch+100, stored.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		return finishReceipt(ctx, tx, msg, []Applied{{Repo: leaseAccount + "/app", SHA: readerSHA}})
	}); err != nil {
		t.Fatalf("apply the stored answer: %v", err)
	}
	var settled int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	return settled
}

// lockWaitIn returns once a session of pool's database waits on a lock, or once bound has passed.
func lockWaitIn(ctx context.Context, pool *store.Pool, bound time.Duration) {
	end := time.NewTimer(bound)
	defer end.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waiting)
		if err == nil && waiting {
			return
		}
		select {
		case <-end.C:
			return
		case <-tick.C:
		}
	}
}
