package cievents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testnatsstream"
)

const beforeClaimLease = 20261229114100

// A claim that a release from before the claim lease took, and that GitHub answered with a 404, is read
// one more time after the migration, because nothing ended it: the answer settles no receipt, and that
// release did not store it with the end of the claim. The migration gives the claim its lease. The read
// after that lease ends the claim, so no later pass reads the object.
func TestAClaimFromBeforeTheClaimLeaseIsReadOnceMore(t *testing.T) {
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
			return storetest.MigrateThrough(context.Background(), earlier, beforeClaimLease)
		})
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{store: database}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.setGitHub(func(g *budgetGitHub) { g.deleted = map[string]bool{"70000": true} })
	rig.readAsThePreviousRelease()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the claim lease: %v", err)
	}
	rig.wantOneMoreRead()
}

func (rig *budgetRig) wantOneMoreRead() {
	rig.t.Helper()
	for _, pass := range []struct {
		when string
		want int
	}{{"before the claim's lease is over", 1}, {"after its lease", 2}, {"30 minutes later", 2}, {"an hour later", 2}} {
		rig.pass(rig.t.Context())
		if reads := rig.github.reads()["70000"]; reads != pass.want {
			rig.t.Fatalf("%s the object was read %d times in all, want %d", pass.when, reads, pass.want)
		}
		rig.ageClaims(CIRepairClaimLease + time.Minute)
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

func (rig *budgetRig) answerAfterOf(guid string) *time.Time {
	rig.t.Helper()
	var at *time.Time
	if err := rig.pool.QueryRow(rig.t.Context(), `select answer_after from ci_receipt_debts where delivery_guid = $1`,
		guid).Scan(&at); err != nil {
		rig.t.Fatalf("read the answer_after of %s: %v", guid, err)
	}
	return at
}

func (rig *budgetRig) readAsThePreviousRelease() {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	var o lanerepair.Object
	if err := rig.pool.QueryRow(ctx, `select r.repo, r.head_sha, r.kind, r.object_id, r.context, r.attempt from ci_receipt_debts r
		where r.raw_seq > r.claimed_through and r.raw_seq > r.answered_through and not r.recovery_checked and exists (
			select 1 from ci_loss_recovery l where l.phase in ('waiting', 'ready') and l.stream_epoch = r.stream_epoch
				and r.raw_seq between l.first_seq and l.last_seq)`).
		Scan(&o.Repo, &o.HeadSHA, &o.Kind, &o.ID, &o.Name, &o.Attempt); err != nil {
		t.Fatalf("find a receipt that the previous release reads: %v", err)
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
}

func storeOtherAnswers(t *testing.T, js natsgo.JetStreamContext, repo string, n int) (last uint64) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	for sent := 0; sent < n; {
		for range min(1000, n-sent) {
			if _, err := js.PublishAsync(contracts.GithubCIRepairSubject(owner, name), []byte(`{"source":"another repair"}`)); err != nil {
				t.Fatal(err)
			}
			sent++
		}
		select {
		case <-js.PublishAsyncComplete():
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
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

// A lapsed claim is released though the answer of an object of another kind with the same id, head,
// context and attempt has ended, and that object's claim stays. acme's check run 70000 is read and its
// answer stored; a check suite with the same id and head is then claimed at the check run's boundary, as
// a read of it whose answer was cut off leaves it. With the suite's claim 31 minutes old the release of
// lapsed claims frees it, so its receipt is owed again. The control: a release that matches no kind
// frees the check run's claim too.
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
	if claimed, err := rig.step.claimExpiredReceipt(ctx, suite, through); err != nil || !claimed {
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

// The release of lapsed claims ends a quarter of its time after it starts, its queries included. A lock
// holds the first query for 1.5 of 4 seconds, so the lapsed claim stays for the next pass, which
// releases it. The control: a limit worked out after the queries lets the release go on until 2.1 s.
func TestTheReleaseOfLapsedClaimsCountsItsQueries(t *testing.T) {
	t.Parallel()
	rig, acme := newLeaseRig(t, 1)
	rig.github.mu.Lock()
	rig.github.serverError = map[string]bool{"70000": true}
	rig.github.mu.Unlock()
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	through := rig.claimOf("budget-1")
	if reads := rig.github.reads()["70000"]; reads != 1 || through == 0 {
		t.Fatalf("GitHub failed %d reads of %s's check run and its claim holds through %d, want one read and its claim", reads, acme.name, through)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	tx, err := rig.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `lock table ci_receipt_debts in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	unlocked := make(chan error, 1)
	time.AfterFunc(1500*time.Millisecond, func() { unlocked <- tx.Rollback(context.WithoutCancel(ctx)) })
	if err := errors.Join(rig.step.releaseLapsedClaims(ctx), <-unlocked); err != nil {
		t.Fatal(err)
	}
	if claim := rig.claimOf("budget-1"); claim != through {
		t.Errorf("after a release whose queries took more than its quarter the claim holds through %d, want %d", claim, through)
	}
	if err := rig.step.releaseLapsedClaims(t.Context()); err != nil || rig.claimOf("budget-1") != 0 {
		t.Errorf("the next release answered %v and left the claim through %d, want it released", err, rig.claimOf("budget-1"))
	}
}
