//go:build testhooks

package cievents

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func (rig *budgetRig) receiveAsThePreviousRelease(guid string, raw int64) {
	rig.t.Helper()
	rig.receive(contracts.GithubCheckRun, guid, raw)
	tag, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts set claimed_at = null, lease_through = null,
		answer_after = null where delivery_guid = $1 and claimed_through > 0`, guid)
	if err != nil || tag.RowsAffected() != 1 {
		rig.t.Fatalf("leave the receipt %s claimed_through alone: %v", guid, err)
	}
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

// A rollback loses no object that this release claimed and that no published answer settles: the
// release before never ends a claim, and it reads no range that is finished. acme's one object is
// read and its claim kept, then the down file of the outbox's migration runs. The release before
// then reads the object, and its answer settles the receipt. The first release with this table finishes
// a range 72 hours after the loss although an answer still waits for its publish. Mutants: the down file keeps each claim; it frees
// only the claim of a stored answer; it leaves the range finished.
func TestTheOutboxsDownFileLeavesAnUnpublishedAnswersObjectToTheOlderRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                   string
		serverError, finishing bool
	}{
		{name: "its answer is stored"},
		{name: "its answer is stored and its range is finished", finishing: true},
		{name: "GitHub answered with a server error, which ends no claim", serverError: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig, acme := newLeaseRig(t, 1)
			if !c.serverError {
				rig.step.publishRefused = func() error { return errors.New("the broker refuses the publish") }
			}
			rig.serverErr("70000", c.serverError)
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			if c.finishing {
				if _, err := rig.pool.Exec(ctx, `update ci_loss_recovery set observed_at = observed_at - interval '73 hours', phase = 'finished'`); err != nil {
					t.Fatal(err)
				}
			}
			reads := rig.github.reads()["70000"]
			if kept := rig.count(`select count(*) from ci_repair_outbox`); (kept == 1) == c.serverError || rig.claimOf("budget-1") == 0 {
				t.Fatalf("before the down file %d answers wait for their publish and the claim is %s, want an answer only where"+
					" GitHub gave no server error, and the claim kept", kept, claimState(rig.claimOf("budget-1")))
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
			rig.serverErr("70000", false)
			rig.readAsThePreviousRelease()
			if after := rig.github.reads()["70000"]; after != reads+1 {
				t.Errorf("the object was read %d times in all, want one more than the %d before the down file", after, reads)
			}
			if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
				t.Errorf("the older release's answer, applied, settled %d receipts, want acme's one", settled)
			}
		})
	}
}

// Publishing stored answers takes a quarter of the pass at most, asked before each answer, so a slow
// broker leaves the pass its reads. 1,000 answers are stored and the pass lasts 8 seconds. Where the broker
// takes a second for each page of 50, two or three pages go. Where it takes 300 ms for each answer, as one
// that acknowledges only the second try, it is still at the first page after a quarter. Either way the log
// names each answer that went out, and the pass still reads the run that is owed. The controls: a limit
// asked after 1,000 answers, and one asked after a page, take the whole pass, which then reads nothing.
func TestPublishingToASlowBrokerLeavesThePassItsReads(t *testing.T) {
	t.Parallel()
	const stored, page = 1000, outboxAnswersPerCheck
	for _, tc := range []struct {
		name                 string
		eachPage, eachAnswer time.Duration
		least, most          int
	}{
		{"a second for each page", time.Second, 0, page, 3 * page},
		{"300 ms for each answer", 0, 300 * time.Millisecond, 1, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _, _ := newPageRig(t, 10)
			rig.step.stopBeforePublish = func() bool { return true }
			rig.passAt(mins(29), time.Minute)
			rig.step.stopBeforePublish = nil
			rig.exec(`insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch,
					raw_stream, claimed_through)
				select message_id || '-' || n, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, claimed_through
				from (select * from ci_repair_outbox order by message_id limit 1) o, generate_series(1, $1::int - 10) n`, stored)
			sha, ended := headSHA(771), mins(5)
			rig.openHead(testRepo, 2, sha)
			rig.run(runRow{ID: 4321, Repo: testRepo, HeadSHA: sha, runState: runState{AppID: otherApp, CheckSuiteID: 1, Status: "completed",
				Conclusion: "failure", CompletedAt: &ended}, FirstDeliveryAt: &ended, LastDeliveryAt: &ended, Unresolved: true, UnresolvedAt: &ended})
			rig.step.publishRefused = func() error {
				time.Sleep(tc.eachPage)
				return nil
			}
			rig.step.beforeEachAnswer = func() { time.Sleep(tc.eachAnswer) }
			read := rig.passAt(mins(34), 8*time.Second)
			went := stored - rig.count(storedAnswers)
			if went < tc.least || went > tc.most {
				t.Errorf("the pass published %d of %d stored answers, want %d to %d", went, stored, tc.least, tc.most)
			}
			if named := strings.Count(rig.logs.String(), `"msg":"dispatch ci loss recovery: published a stored answer"`); named != went {
				t.Errorf("the log names %d published answers, want the %d that went out", named, went)
			}
			if len(read) == 0 {
				t.Errorf("the pass sent no read after it published\n%s", rig.logs)
			}
		})
	}
}
