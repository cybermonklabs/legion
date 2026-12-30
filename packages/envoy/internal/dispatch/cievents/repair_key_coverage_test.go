//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (rig *keyRig) keyAnswer(kind string, id int64, context string, boundary int64, body string, gen int64) Raw {
	rig.t.Helper()
	return rig.answerOfNeed(receiptNeed, kind, id, context, boundary, body, gen)
}

func (rig *keyRig) answerOfNeed(need, kind string, id int64, context string, boundary int64, body string, gen int64) Raw {
	rig.t.Helper()
	rig.crafted++
	in := contracts.RepairInput{Kind: kind, Repo: keyRepo, ObjectID: id, ObjectName: context, Need: need,
		HeadSHA: readerSHA, Reason: contracts.RepairOverdue, Boundary: uint64(boundary), BoundaryEpoch: rig.epoch,
		ReadAt: time.Now(), Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(body),
		ClaimGeneration: gen}
	raw := envelopeRaw(rig.t, contracts.GithubCIRepairEnvelope(in), rig.epoch+100, 1_000_000+rig.crafted)
	return raw
}

func (rig *keyRig) applyAnswers(raws ...Raw) []Result {
	rig.t.Helper()
	results := applyCommitted(rig.t, rig.pool, keyRegistry(), raws...)
	for i, r := range results {
		if r.Refused != "" || r.Parked != "" {
			rig.t.Fatalf("the intake refused or parked answer %d: %+v", i, r)
		}
	}
	return results
}

func runBody(id int64) string {
	return fmt.Sprintf(`{"id":%d,"name":"build","head_sha":%q,"status":"completed","conclusion":"success",`+
		`"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":900}}`, id, readerSHA)
}

func statusBody(statuses ...map[string]any) string {
	return string(contracts.StatusListAnswerBody(statuses))
}

func graphStatus(context string, created time.Time) map[string]any {
	return map[string]any{"context": context, "state": "success", "created_at": created.UTC().Format(time.RFC3339),
		"description": nil, "target_url": nil}
}

// An answer covers each receipt of its object at or below its boundary, whichever commits first: the
// receipt's insert or the answer's apply. The pass reads acme's run 70000 for receipt-1 and the
// broker stores the answer, through copy 3. A second receipt of the run, receipt-2 of copy 2, is
// inserted by a receipts transaction that commits only after the intake applied the answer (a), and
// by one that commits while the intake's transaction is open and has applied it (b). Either way
// receipt-2 is covered, and the next pass sends no request for the run. The release before copies
// the object's claim and answer onto an inserted row from its snapshot, so its row of receipt-2 holds
// the claim and no answer (fails: receipt-2 is uncovered 1 times).
func TestAnAnswerCoversAReceiptInsertedInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"receipt commits after the answer", "answer commits after the receipt"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.pass(nil)
			if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 1 || stored != 1 {
				t.Fatalf("the pass read run 70000 %d times and stored %d answers, want one of each", reads, stored)
			}
			first, err := rig.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = first.Rollback(context.WithoutCancel(ctx)) }()
			if order == "receipt commits after the answer" {
				if _, err := ApplyBatch(ctx, first, NewRegistry(), []Raw{rig.receiptRaw("receipt-2",
					contracts.GitHubCIReceipt{Kind: contracts.GithubCheckRun, ObjectID: 70000, RawSequence: 2})}); err != nil {
					t.Fatal(err)
				}
				rig.intake()
			} else {
				if _, err := ApplyBatch(ctx, first, keyRegistry(), rig.stored()); err != nil {
					t.Fatal(err)
				}
				rig.receiveRun("receipt-2", 70000, readerSHA, 2)
				rig.skipStored()
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if n := rig.receipts("receipt-2"); n != 1 {
				t.Fatalf("ci_receipt_debts holds %d rows of receipt-2, want 1", n)
			}
			if n := rig.uncovered("receipt-2"); n != 0 {
				t.Fatalf("receipt-2 is uncovered %d times, want 0: the answer through 3 covers copy 2", n)
			}
			rig.pass(nil)
			if reads := rig.reads("70000"); reads != 1 {
				t.Errorf("after receipt-2 the next pass read run 70000 again: %d reads, want 1", reads)
			}
		})
	}
}

// A loss range does not finish while one of its receipts is owed, a claimed one included: the claim's
// read may have lost its answer. acme's run 70000 is read once and GitHub cuts the answer off, so its
// claim stays. The range's coverage window then ends and a pass runs: the range's phase stays as it
// was and the derived finish (rangeFinished) is false. Once the claim's lease ends the next pass
// reads the run again. The release before writes the empty page's range 'finished' (fails: range
// phase finished); a derived finish that left out a claimed receipt answers true (fails).
func TestALossRangeIsNotFinishedWhileAReceiptInItIsClaimed(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	id := rig.rangeID(1)
	rig.drop("70000", true)
	rig.pass(nil)
	if rig.drops() != 1 {
		t.Fatalf("the pass sent %d reads GitHub cut off, want 1", rig.drops())
	}
	rig.drop("70000", false)
	rig.endWindow()
	rig.pass(nil)
	if phase := rig.phase(id); phase == "finished" {
		t.Fatalf("range phase %s, want ready: receipt-1 is owed", phase)
	}
	if rig.finished(id) {
		t.Fatal("the range reads finished while receipt-1's claim is live, want not finished")
	}
	if reads := rig.reads("70000"); reads != 1 {
		t.Fatalf("a pass inside the claim's lease read run 70000: %d reads, want 1", reads)
	}
	rig.ageClaims(31 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Errorf("after the claim's lease the pass read run 70000 %d times in all, want 2", reads)
	}
}

// A receipt committed into a range while a pass decides the range is read by a later pass: no pass
// stores that a range is done. acme's run 70000 is read and its answer applied, and a pass marks
// receipt-1 covered; the range's window then ends. A pass then runs on a pool of its own, and a
// receipt of run 70005 in the range commits at one point of it: after its page came back empty (a),
// before its cursor write (b), before its finish read (c). The next pass reads run 70005 once. A
// receipt behind a cursor the pass left part-way is read too (d; control). The release before writes
// the empty page's range 'finished' and never scans it again (a, b fail: run 70005 read 0 times); it
// has no finish read (c fails: the hook ran 0 times).
func TestALateReceiptAtTheFinishCheckIsReadByTheNextPass(t *testing.T) {
	t.Parallel()
	for _, at := range []struct{ name, fragment string }{
		{"after an empty page", ""},
		{"before the cursor write", "update ci_loss_recovery set after_raw"},
		{"before the finish read", rangeFinished},
	} {
		t.Run(at.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.pass(nil)
			rig.intake()
			rig.pass(nil)
			rig.endWindow()
			var once sync.Once
			hits := 0
			late := func(context.Context, uint32) {
				once.Do(func() {
					hits++
					rig.receiveRun("late", 70005, readerSHA, 1)
				})
			}
			var step *RepairStep
			if at.fragment == "" {
				step = NewRepairStep(afterEmptyPage(t, rig.pool, late), rig.step.Publisher, nil)
				step.Rereads = rig.step.Rereads
			} else {
				step = rig.hooked(at.fragment, late)
			}
			step.Run(ctx, time.Now().Add(keyPass))
			if hits != 1 {
				t.Fatalf("the late receipt's hook ran %d times, want 1", hits)
			}
			rig.pass(nil)
			if reads := rig.reads("70005"); reads != 1 {
				t.Errorf("the pass after the late receipt read run 70005 %d times, want 1", reads)
			}
		})
	}
	t.Run("behind the cursor", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 2)
		rig.step.ReadsPerPass = 1
		rig.pass(nil)
		rig.receiveRun("late", 70005, readerSHA, 1)
		for range 3 {
			rig.pass(nil)
		}
		if reads := rig.reads("70005"); reads != 1 {
			t.Errorf("three passes after a receipt behind the cursor read run 70005 %d times, want 1", reads)
		}
	})
}

func afterEmptyPage(t *testing.T, pool *store.Pool, at func(context.Context, uint32)) *store.Pool {
	t.Helper()
	return hookedAfterQuery(t, pool, rangeReceipts, at)
}

// A delayed release of an earlier claim leaves a newer claim of the object alone: each release names
// its generation. Pass A reads acme's run 70000 and GitHub cuts the answer off; the claim's lease
// ends and pass B takes the claim again, through the same copy, and GitHub cuts its answer off too.
// A's release then arrives, naming A's generation, and a pass runs inside B's lease: it reads
// nothing. The release before has no lease, so pass B reads nothing (fails: run read 1 times); a
// release by boundary would end B's claim, and the last pass would read again (fails: 3 reads).
func TestAnOlderGenerationsReleaseLeavesTheNewClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	rig.drop("70000", true)
	rig.pass(nil)
	first := rig.claim(70000, "")
	rig.ageClaims(31 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Fatalf("after A's lease ended pass B read run 70000 %d times in all, want 2", reads)
	}
	second := rig.claim(70000, "")
	if !second.live || second.gen == first.gen || second.through != first.through {
		t.Fatalf("pass B's claim %+v after A's %+v, want a live claim of another generation through the same copy", second, first)
	}
	o := lanerepair.Object{Repo: keyRepo, HeadSHA: readerSHA, Kind: contracts.GithubCheckRun, ID: 70000}
	if err := rig.step.releaseClaim(ctx, receiptDebt{object: o, epoch: rig.epoch, rawSeq: 1, delivery: "receipt-1"}, first.gen, nil); err != nil {
		t.Fatal(err)
	}
	if after := rig.claim(70000, ""); after != second {
		t.Fatalf("A's release changed B's claim %+v to %+v", second, after)
	}
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Errorf("a pass inside B's lease read run 70000: %d reads in all, want 2", reads)
	}
}

// A read whose answer is lost is read again once its claim's lease ends, and the read counts as a
// reread of a lapsed lease. GitHub answers run 70000's first read and cuts the answer off; after the
// lease the pass reads it again. The release before keeps the claim for good (fails: 1 read).
func TestALostAnswerIsReadAgainAfterTheLease(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.drop("70000", true)
	rig.pass(nil)
	if rig.drops() != 1 || rig.storedAnswers() != 0 {
		t.Fatalf("the first pass: %d reads cut off, %d answers stored; want one read GitHub cut off and no answer", rig.drops(), rig.storedAnswers())
	}
	rig.drop("70000", false)
	rig.ageClaims(31 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Fatalf("after the claim's lease the pass read run 70000 %d times in all, want 2", reads)
	}
	if n := rig.rereads("lease"); n != 1 {
		t.Errorf("the repair counted %d rereads of a lapsed lease, want 1", n)
	}
	rig.intake()
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the second read's answer applied receipt-1 is uncovered %d times, want 0", n)
	}
}

// A stopped repair leaves the same acknowledged answer for a fresh pass to publish. Applying it
// before that pass covers its receipt, and replay before intake keeps the original answer and lease.
func TestAStoredAnswerIsAppliedAndNotReadAgain(t *testing.T) {
	t.Parallel()
	t.Run("applied before the lease ends", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		rig.step.stopAfterStore = func() bool { return true }
		rig.pass(nil)
		rig.intake()
		if n := rig.uncovered("receipt-1"); n != 0 {
			t.Fatalf("after the stored answer applied receipt-1 is uncovered %d times, want 0", n)
		}
		if c := rig.claim(70000, ""); c.through != 0 {
			t.Errorf("after its answer applied the claim is %+v, want none", c)
		}
		rig.step.stopAfterStore = nil
		rig.ageClaims(31 * time.Minute)
		rig.pass(nil)
		if reads := rig.reads("70000"); reads != 1 {
			t.Errorf("after the answer applied a pass read run 70000 again: %d reads, want 1", reads)
		}
	})
	t.Run("the worker restarts before the answer applies", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		rig.step.stopAfterStore = func() bool { return true }
		rig.pass(nil)
		original := rig.stored()
		if len(original) != 1 || rig.reads("70000") != 1 {
			t.Fatalf("before restart got %d broker answers after %d object reads, want one of each", len(original), rig.reads("70000"))
		}
		var want contracts.Envelope
		if err := json.Unmarshal(original[0].Data, &want); err != nil {
			t.Fatal(err)
		}
		conn := rig.client.Connection()
		replayed, err := conn.SubscribeSync(want.Topic)
		if err != nil {
			t.Fatal(err)
		}
		defer replayed.Unsubscribe()
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		if n := rig.exec(`update ci_repair_outbox set lease_until = lease_until - interval '31 minutes'`); n != 1 {
			t.Fatalf("aged %d pending answers after the crash, want one", n)
		}
		before := rig.wireRequests()
		rig.pass(NewRepairStep(rig.pool, rig.step.Publisher, nil))
		if sent := rig.wireRequests() - before; sent != 0 || rig.storedAnswers() != 1 {
			t.Fatalf("after restart sent %d GitHub requests and left %d broker answers, want zero requests and one answer", sent, rig.storedAnswers())
		}
		msg, err := replayed.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("receive the resent answer: %v", err)
		}
		var got contracts.Envelope
		if err := json.Unmarshal(msg.Data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Payload != want.Payload || got.EventID != want.EventID || got.TraceID != want.TraceID ||
			msg.Header.Get(natsgo.MsgIdHdr) != want.SourceEventID || got.SourceEventID != want.SourceEventID {
			t.Errorf("replay did not preserve the original answer, event identity and broker message ID")
		}
		if c := rig.claim(70000, ""); !c.live || !c.stored {
			t.Errorf("after replay the covering answer's claim is %+v, want a live acknowledged claim", c)
		}
		rig.intake()
		if n := rig.uncovered("receipt-1"); n != 0 {
			t.Errorf("after the replay applied receipt-1 is uncovered %d times, want 0", n)
		}
	})
}

// A server error tells nothing of the object, so its claim lapses with its lease and the object is
// read again. GitHub answers run 70000 with 502; the answer is stored and applied; after the lease
// the pass reads the run again and its answer covers receipt-1. The release before keeps a claim
// whose read failed (fails: 1 read).
func TestAServerErrorAnswerIsReadAgainAfterTheLease(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.answerWith("70000", http.StatusBadGateway)
	rig.pass(nil)
	rig.intake()
	rig.answerWith("70000", 0)
	rig.ageClaims(31 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Fatalf("after a 502 and the claim's lease the pass read run 70000 %d times in all, want 2", reads)
	}
	rig.intake()
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the second answer applied receipt-1 is uncovered %d times, want 0", n)
	}
}

// A live claim hides nothing: its receipt stays owed and in the loss page, and no request goes out
// for it until its 30-minute lease ends. GitHub cuts run 70000's answer off. Inside the lease
// receipt-1 is in ci_receipt_owed, and a pass 29 minutes after the read sends nothing; a pass 31
// minutes after the read reads the run again. The release before keeps the claim for good (fails:
// after 31 minutes, 1 read); a lease shorter than 29 minutes lets the first of those passes read
// (fails: 2 reads after 29 minutes), and one longer than 31 minutes holds the second (fails: 1 read
// after 31 minutes).
func TestALiveClaimLeavesTheReceiptOwedAndSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.drop("70000", true)
	rig.pass(nil)
	rig.drop("70000", false)
	if n := rig.owed("receipt-1"); n != 1 {
		t.Fatalf("inside the claim's lease receipt-1 is owed %d times, want 1", n)
	}
	rig.ageClaims(29 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Fatalf("a pass 29 minutes after the read, inside the claim's lease, read run 70000: %d reads in all, want 1", reads)
	}
	rig.ageClaims(2 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Errorf("a pass 31 minutes after the read, past the claim's lease, read run 70000 %d times in all, want 2", reads)
	}
}

// A terminal answer ends reads of its receipt's version and leaves the receipt uncovered evidence.
// A restart after the broker acknowledges the 404 finishes that outcome using the original answer.
func TestANotFoundAnswerEndsReadsAndLeavesTheReceiptUncovered(t *testing.T) {
	t.Parallel()
	t.Run("recorded at the read", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		id := rig.rangeID(1)
		rig.answerWith("70000", http.StatusNotFound)
		rig.pass(nil)
		rig.intake()
		rig.ageClaims(31 * time.Minute)
		rig.pass(nil)
		if reads := rig.reads("70000"); reads != 1 {
			t.Fatalf("after a 404 the pass read run 70000 %d times in all, want 1", reads)
		}
		if n := rig.uncovered("receipt-1"); n != 1 {
			t.Fatalf("after a 404 receipt-1 is uncovered %d times, want 1: no answer covers it", n)
		}
		rig.endWindow()
		rig.pass(nil)
		if !rig.finished(id) {
			t.Error("with receipt-1's reads ended and its window over, the range is not finished")
		}
	})
	t.Run("a stop right after the store", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		rig.answerWith("70000", http.StatusNotFound)
		rig.step.stopAfterStore = func() bool { return true }
		rig.pass(nil)
		if rig.reads("70000") != 1 || rig.storedAnswers() != 1 {
			t.Fatal("the first pass did not read and publish the 404 before stopping")
		}
		rig.ageClaims(31 * time.Minute)
		before := rig.wireRequests()
		resumed := NewRepairStep(rig.pool, rig.step.Publisher, nil)
		rig.pass(resumed)
		rig.ageClaims(31 * time.Minute)
		rig.pass(resumed)
		if sent := rig.wireRequests() - before; sent != 0 || rig.storedAnswers() != 1 {
			t.Errorf("after the 404 restart sent %d GitHub requests and left %d broker answers, want zero requests and one answer", sent, rig.storedAnswers())
		}
		if n := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'not_found' and ended_through > 0`); n != 1 {
			t.Errorf("after replay got %d terminal records, want one", n)
		}
		if n := rig.uncovered("receipt-1"); n != 1 {
			t.Errorf("after replay receipt-1 is uncovered %d times, want 1", n)
		}
	})
}

// A status version GitHub never shows is read 3 times, then no more. The receipt names status 9 of
// ci/x, created at c, and GitHub's list shows only an older status of ci/x. Each of 3 passes, 31
// minutes apart, reads the list once and the intake applies its answer; the fourth scheduled pass
// sends nothing. Without the cap, or with a cap of 4, the fourth pass reads again (fails: 4 reads
// after the fourth pass); a cap of 2 leaves the third pass unsent (fails: 2 reads after pass 3).
func TestAStatusVersionNeverShownEndsAfterThreeReads(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig.receiveStatus("st-1", "ci/x", 1, c, 9, true)
	rig.statuses([]map[string]any{restStatus(5, "ci/x", "pending", c.Add(-time.Minute))}, nil)
	for pass := 1; pass <= 3; pass++ {
		rig.pass(nil)
		rig.intake()
		rig.ageClaims(31 * time.Minute)
		if reads := rig.reads("statuses"); reads != pass {
			t.Fatalf("after pass %d, GitHub never showing status 9, the passes read the list %d times in all, want %d", pass, reads, pass)
		}
	}
	rig.pass(nil)
	if reads := rig.reads("statuses"); reads != 3 {
		t.Errorf("the fourth scheduled pass, after 3 reads that never showed status 9, read the list again: %d reads in all, want 3", reads)
	}
}

// Misses count per status version: two misses of one version and its own delivery leave a newer
// version of the same context its own 3 reads. Receipt v1 names status 11; the
// list shows an older one twice; v1's delivery then applies. Receipt v2 names status 12: the list
// still shows the older status once, then status 12, and v2 is covered. A count kept by context would
// end v2 after its first miss (fails: v2 owed 0 times after one miss).
func TestAMissCountBelongsToItsStatusVersion(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	older := restStatus(5, "ci/v", "pending", c.Add(-time.Hour))
	rig.receiveStatus("v1", "ci/v", 1, c, 11, true)
	rig.statuses([]map[string]any{older}, nil)
	for range 2 {
		rig.pass(nil)
		rig.intake()
		rig.ageClaims(31 * time.Minute)
	}
	if reads := rig.reads("statuses"); reads != 2 {
		t.Fatalf("two passes read the list %d times, want 2", reads)
	}
	rig.ownDelivery("v1", contracts.GithubStatusKind)
	rig.receiveStatus("v2", "ci/v", 1, c.Add(time.Minute), 12, true)
	rig.pass(nil)
	rig.intake()
	rig.ageClaims(31 * time.Minute)
	if n := rig.owed("v2"); n != 1 {
		t.Fatalf("after its first miss receipt v2 is owed %d times, want 1: v1's misses are not v2's", n)
	}
	rig.statuses([]map[string]any{restStatus(12, "ci/v", "success", c.Add(time.Minute)), older}, nil)
	rig.pass(nil)
	rig.intake()
	if n := rig.uncovered("v2"); n != 0 {
		t.Errorf("after the list showed status 12 receipt v2 is uncovered %d times, want 0", n)
	}
}

// A proof starts the miss count of a status version again only where its copy boundary reaches the
// receipts of that version: those it covers. Receipt st-2 names status 9 of ci/x at copy 2, and
// GitHub's list shows only an older status of ci/x, so two passes 31 minutes apart send the list twice
// and count two misses. An answer through copy 1 that shows status 9 then applies: its proof covers
// no receipt at copy 2 (the first subtest). The third pass sends the list, and its miss is the third,
// which ends reads of the version; a fourth scheduled pass sends nothing: 3 sends in all. An answer
// through copy 2 covers st-2 and starts the count again (the second subtest; control: the miss row
// reads 0). A proof that starts the count of every version it shows, whatever its boundary, lets the
// fourth pass send (fails: 4 list reads, want 3).
func TestAProofStartsTheMissCountAgainOnlyThroughItsCopyBoundary(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	missTwice := func(t *testing.T) *keyRig {
		t.Helper()
		rig := newKeyRig(t, 2)
		rig.receiveStatus("st-2", "ci/x", 2, c, 9, true)
		rig.statuses([]map[string]any{restStatus(5, "ci/x", "pending", c.Add(-time.Minute))}, nil)
		for pass := 1; pass <= 2; pass++ {
			rig.pass(nil)
			rig.intake()
			rig.ageClaims(31 * time.Minute)
			if reads := rig.reads("statuses"); reads != pass {
				t.Fatalf("after pass %d the passes read the list %d times in all, want %d", pass, reads, pass)
			}
		}
		if n := rig.misses("ci/x"); n != 2 {
			t.Fatalf("after two lists without status 9 its miss row reads %d, want 2", n)
		}
		return rig
	}
	prove := func(rig *keyRig, through int64) {
		rig.t.Helper()
		rig.applyAnswers(rig.keyAnswer(contracts.GithubStatusKind, 0, "ci/x", through, statusBody(restStatus(9, "ci/x", "success", c)), 0))
		if n := rig.count(`select count(*) from ci_receipt_proofs where context = 'ci/x' and covered_through = $1
			and covered_status_id = 9`, through); n != 1 {
			rig.t.Fatalf("control: the answer through copy %d added %d proofs of status 9, want 1", through, n)
		}
	}
	t.Run("a proof through an earlier copy", func(t *testing.T) {
		t.Parallel()
		rig := missTwice(t)
		prove(rig, 1)
		if n := rig.uncovered("st-2"); n != 1 {
			t.Fatalf("after the proof through copy 1 st-2 at copy 2 is uncovered %d times, want 1", n)
		}
		for range 2 {
			rig.pass(nil)
			rig.intake()
			rig.ageClaims(31 * time.Minute)
		}
		if reads := rig.reads("statuses"); reads != 3 {
			t.Errorf("after the proof through copy 1 the passes read the list %d times in all, want 3: the proof does not reach st-2 at copy 2", reads)
		}
		if owed, uncovered := rig.owed("st-2"), rig.uncovered("st-2"); owed != 0 || uncovered != 1 {
			t.Errorf("after 3 misses st-2 is owed %d and uncovered %d times, want 0 and 1", owed, uncovered)
		}
	})
	t.Run("a proof through the receipt's copy", func(t *testing.T) {
		t.Parallel()
		rig := missTwice(t)
		prove(rig, 2)
		if n := rig.uncovered("st-2"); n != 0 {
			t.Fatalf("after the proof through copy 2 st-2 is uncovered %d times, want 0", n)
		}
		if n := rig.misses("ci/x"); n != 0 {
			t.Errorf("control: after the proof through copy 2 the miss row of status 9 reads %d, want 0", n)
		}
	})
}

// A rate-limit refusal ends nothing: the receipt stays owed and is read again after the lease, also
// where the refusal was stored by a process with no claim generation. GitHub answers run 70000 with
// 403. The release before keeps the claim for good (fails: 1 read after the lease).
func TestARateLimitRefusalStaysOwed(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.answerWith("70000", http.StatusForbidden)
	rig.pass(nil)
	rig.intake()
	in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: keyRepo, ObjectID: 70000, Need: receiptNeed, HeadSHA: readerSHA,
		Reason: contracts.RepairReadFailed, Boundary: uint64(rig.boundary()), BoundaryEpoch: rig.epoch, ReadAt: time.Now(),
		Status: http.StatusForbidden, Phase: contracts.RepairPhaseObject}
	rig.applyAnswers(envelopeRaw(t, contracts.GithubCIRepairEnvelope(in), rig.epoch+100, 2_000_000))
	if n := rig.owed("receipt-1"); n != 1 {
		t.Fatalf("after two 403 answers receipt-1 is owed %d times, want 1", n)
	}
	rig.answerWith("70000", 0)
	rig.ageClaims(31 * time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 2 {
		t.Errorf("after a 403 and the claim's lease the pass read run 70000 %d times in all, want 2", reads)
	}
}

// An answer covers a status receipt that arrives after it and names an older version. A REST answer
// names status 9 of ci/r, created at c; a receipt of a status created a second before then arrives
// and is covered. A GraphQL answer, which names no id, covers a later receipt of an earlier second and
// none of its own second (a key of its own). The release before copies only an equal version onto a
// new row (fails: the older receipt uncovered 1 times).
func TestAnOlderStatusVersionArrivingAfterTheAnswerIsCovered(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	t.Run("REST", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		rig.receiveStatus("r-new", "ci/r", 1, c, 9, true)
		rig.statuses([]map[string]any{restStatus(9, "ci/r", "success", c)}, nil)
		rig.pass(nil)
		rig.intake()
		rig.receiveStatus("r-old", "ci/r", 1, c.Add(-time.Second), 3, true)
		if n := rig.uncovered("r-old"); n != 0 {
			t.Errorf("the receipt of an older status is uncovered %d times, want 0", n)
		}
	})
	t.Run("GraphQL", func(t *testing.T) {
		t.Parallel()
		rig := newKeyRig(t, 1)
		rig.receiveStatus("g-1", "ci/g", 1, time.Time{}, 0, false)
		rig.statuses(nil, map[string]string{"ci/g": statusContextAt("ci/g", "success", c)})
		rig.pass(nil)
		rig.intake()
		rig.receiveStatus("g-same", "ci/g", 1, c, 4, true)
		if n := rig.uncovered("g-same"); n != 1 {
			t.Errorf("the receipt of the GraphQL answer's own second is uncovered %d times, want 1", n)
		}
		rig.receiveStatus("g-old", "ci/g", 1, c.Add(-time.Second), 2, true)
		if n := rig.uncovered("g-old"); n != 0 {
			t.Errorf("the receipt of an earlier second is uncovered %d times, want 0", n)
		}
	})
}

// The scan marks a covered receipt only while the row it marks is still covered. Status receipt st-1
// of ci/m names no version, and a GraphQL answer covers it. A pass then reaches its mark of st-1,
// and before the mark a receipt transaction gives the row a newer version and holds its lock; the
// mark waits, the transaction commits, and the mark leaves the row. st-1 is uncovered and the next
// pass reads it. This runs on this release's scan alone (the release before has no mark: the hook
// runs 0 times). A mark that judged coverage by the view's snapshot marks the new row (fails: st-1
// uncovered 0 times).
func TestTheScanMarksNoReceiptWhoseVersionArrivesDuringTheMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig.receiveStatus("st-1", "ci/m", 1, time.Time{}, 0, false)
	rig.statuses(nil, map[string]string{"ci/m": statusContextAt("ci/m", "success", c)})
	rig.pass(nil)
	rig.intake()
	if n := rig.uncovered("st-1"); n != 0 {
		t.Fatalf("after the GraphQL answer st-1 is uncovered %d times, want 0", n)
	}
	var once sync.Once
	hits := 0
	done := make(chan error, 1)
	step := rig.hooked("set covered_seq", func(context.Context, uint32) {
		once.Do(func() {
			hits++
			tx, err := rig.pool.Begin(ctx)
			if err != nil {
				done <- err
				return
			}
			if _, err := ApplyBatch(ctx, tx, NewRegistry(), []Raw{rig.receiptRaw("st-1", contracts.GitHubCIReceipt{
				Kind: contracts.GithubStatusKind, Context: "ci/m", RawSequence: 1,
				StatusCreatedAt: c.Add(time.Minute).Format(time.RFC3339), StatusID: 7})}); err != nil {
				_ = tx.Rollback(ctx)
				done <- err
				return
			}
			holder := backend(t, tx)
			go func() {
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if err := blockedBy(ctx, rig.pool, holder, 20*time.Second); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(ctx)
			}()
		})
	})
	step.Run(ctx, time.Now().Add(keyPass))
	if hits != 1 {
		t.Fatalf("the mark's hook ran %d times, want 1", hits)
	}
	if err := <-done; err != nil {
		t.Fatalf("the version's transaction: %v", err)
	}
	if n := rig.uncovered("st-1"); n != 1 {
		t.Fatalf("after the version arrived during the mark st-1 is uncovered %d times, want 1", n)
	}
	before := rig.reads("status:ci/m") + rig.reads("statuses")
	rig.pass(nil)
	if after := rig.reads("status:ci/m") + rig.reads("statuses"); after == before {
		t.Error("the next pass sent no status read, want st-1 read")
	}
}

func openBeforeRepairs(t *testing.T) *store.Store {
	t.Helper()
	const before = 20261228151438
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (before the receipt repairs)", before),
		func(databaseURL string) error {
			earlier, err := store.Open(context.Background(), databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			storetest.WithBuildDeadline(earlier)
			defer earlier.Pool.Close()
			return earlier.MigrateThrough(context.Background(), before)
		})
}

// A range the release before wrote 'finished', with a receipt it marked checked, is scanned again:
// this release reads neither as done. On a database of the release before, the range is finished
// and receipt-1 recovery_checked; the migration runs and one pass reads run 70000 once. The release
// before passes over finished ranges (fails: 0 reads).
func TestAFinishedRangeOfThePreviousReleaseIsScannedAgain(t *testing.T) {
	t.Parallel()
	database := openBeforeRepairs(t)
	rig := newKeyRigWith(t, keySetup{objects: 1, store: database})
	rig.exec(`update ci_loss_recovery set phase = 'finished'`)
	rig.exec(`update ci_receipt_debts set recovery_checked = true`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate through the receipt repairs: %v", err)
	}
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("after the migration the pass read run 70000 %d times, want 1", reads)
	}
}

// A mark the release before wrote covers nothing once that release is drained: its provenance
// cannot be proved. On a database of the release before, receipt-3, an independent receipt of acme's
// run 70000, holds the mark 1 that release's insert copied onto it from receipt-1's own delivery, and
// receipt-4 holds a claimed answer of that release through copy 3; before the migration both are
// covered. After the migration both are uncovered. While a process of the release before lives, its
// rule holds (TestTheRepairWaitsForThePreviousReleaseToDrain). The release before trusts the marks
// (fails: receipt-3 uncovered 0 times).
func TestAPreviousReleaseMarkCoversNothingAfterTheDrain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openBeforeRepairs(t)
	rig := newKeyRigWith(t, keySetup{objects: 1, store: database})
	for _, row := range []struct {
		guid              string
		claimed, answered int64
	}{{"receipt-3", 0, 1}, {"receipt-4", 3, 3}} {
		rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
				stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, claimed_through, answered_through)
			values ($1, 1, $2, $3, 70000, '', 0, $4, $5, 1, now(), 1, $6, $7, $8)`,
			keyRepo, readerSHA, contracts.GithubCheckRun, row.guid, rig.epoch, cievidence.CopiesStream, row.claimed, row.answered)
		if n := rig.uncovered(row.guid); n != 0 {
			t.Fatalf("before the migration %s is uncovered %d times, want 0: the release before's mark covers it", row.guid, n)
		}
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the receipt repairs: %v", err)
	}
	for _, guid := range []string{"receipt-3", "receipt-4"} {
		if n := rig.uncovered(guid); n != 1 {
			t.Errorf("after the drain %s, marked by the release before, is uncovered %d times, want 1", guid, n)
		}
	}
}

// The repair waits for the release before to drain: while a live process has no registration of
// this release's repair, ci_receipt_covered reads that release's marks and no pass of this release
// claims or reads. A live process of the release before serves; run 70000's receipt is owed and
// receipt-2 holds that release's mark. A pass reads nothing and receipt-2 is covered. The process
// registers this release's repair: receipt-2 is uncovered and a pass reads both runs. The release
// before has no gate (fails: the pass read 1 times while the release before serves).
func TestTheRepairWaitsForThePreviousReleaseToDrain(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 2)
	rig.exec(`update ci_receipt_debts set answered_through = raw_seq where delivery_guid = 'receipt-2'`)
	var instance string
	if err := rig.pool.QueryRow(t.Context(), `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), '{key}', now(), $1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 0 {
		t.Fatalf("the pass read run 70000 %d times while the release before serves, want 0", reads)
	}
	if c := rig.claim(70000, ""); c.through != 0 {
		t.Fatalf("the pass claimed run 70000 (%+v) while the release before serves", c)
	}
	if n := rig.uncovered("receipt-2"); n != 0 {
		t.Fatalf("while the release before serves receipt-2 is uncovered %d times, want 0: its rule holds", n)
	}
	rig.exec(`insert into server_process_ci_receipt_repair (instance, ci_receipt_repair) values ($1::uuid, 1)`, instance)
	if n := rig.uncovered("receipt-2"); n != 1 {
		t.Fatalf("once drained receipt-2 is uncovered %d times, want 1", n)
	}
	rig.pass(nil)
	if a, b := rig.reads("70000"), rig.reads("70001"); a != 1 || b != 1 {
		t.Errorf("once drained the pass read runs 70000 and 70001 %d and %d times, want once each", a, b)
	}
}

// A pass that passed the drain check claims, reads and marks nothing once a process of the release
// before serves again: a rollback can start between the check and the pass's writes, and that
// release's marks cannot be proved. Runs 70000 and 70001 are owed; receipt-2 holds that release's
// mark. Before the pass reads its ranges, a live process of the release before starts, so the page
// reads receipt-2 as covered by that release's rule. The pass reads nothing and marks nothing; once
// that process has gone, receipt-2 is uncovered. A mark that takes the rule in force marks receipt-2
// (fails: receipt-2 uncovered 0 times).
func TestAPassMarksNothingOnceTheReleaseBeforeServesAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 2)
	rig.exec(`update ci_receipt_debts set answered_through = raw_seq where delivery_guid = 'receipt-2'`)
	var instance string
	hits := 0
	step := rig.hooked("order by checked_at, id limit", func(context.Context, uint32) {
		hits++
		if hits != 1 {
			return
		}
		if err := rig.pool.QueryRow(ctx, `insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), '{key}', now(), $1) returning instance::text`, store.OwnerLockProtocol).Scan(&instance); err != nil {
			t.Errorf("start a process of the release before: %v", err)
		}
	})
	step.Run(ctx, time.Now().Add(keyPass))
	if hits != 1 {
		t.Fatalf("the discovery hook ran %d times, want 1", hits)
	}
	if a, b := rig.reads("70000"), rig.reads("70001"); a != 0 || b != 0 {
		t.Fatalf("with the release before serving again the pass read runs 70000 and 70001 %d and %d times, want 0", a, b)
	}
	rig.exec(`delete from server_processes where instance = $1::uuid`, instance)
	if n := rig.uncovered("receipt-2"); n != 1 {
		t.Errorf("once the release before has gone again receipt-2 is uncovered %d times, want 1", n)
	}
}

// A receipt parked for a replay is an accepted temporary disposition: not owed and not read while
// the park stands, and owed again once the replay parks it as poison. The release before marks it
// checked and never reads it (fails: 0 reads after the poison).
func TestAReceiptWhoseParkingEndsUnappliedIsRead(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.exec(`insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 1, $2, 'subject', 'receipt-1', 'no_handler', '{}', now())`, rig.epoch+100, contracts.GithubCheckRun)
	rig.pass(nil)
	if reads, owed := rig.reads("70000"), rig.owed("receipt-1"); reads != 0 || owed != 0 {
		t.Fatalf("with its delivery parked for a replay the pass read run 70000 %d times and receipt-1 is owed %d times, want neither", reads, owed)
	}
	rig.exec(`update ci_event_parked set reason = 'poison' where delivery = 'receipt-1'`)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("after the replay parked it as poison the pass read run 70000 %d times, want 1", reads)
	}
}

func (rig *keyRig) receiptsAge(n int) {
	rig.t.Helper()
	for range n {
		if _, err := rig.js.Publish(cievidence.ReceiptsSubjectPrefix+keyAccount+".app.check_run.completed", []byte("receipt")); err != nil {
			rig.t.Fatal(err)
		}
	}
	info, err := rig.client.CIStreamInfo(rig.t.Context(), cievidence.ReceiptsStream)
	if err != nil {
		rig.t.Fatal(err)
	}
	if err := rig.js.PurgeStream(cievidence.ReceiptsStream, &natsgo.StreamPurgeRequest{Sequence: info.LastSeq}); err != nil {
		rig.t.Fatal(err)
	}
}

// A range whose receipt window is complete stays in discovery when its receipts later age out of
// the receipts stream. A pass records the window, and a receipt of run 70003 then commits in the
// range; the window ends and the receipts stream's first retained receipt moves past it. The next
// pass reads run 70003 and the range is not 'unknown'. The release before checks the receipts
// stream again and writes 'unknown' (fails: range phase unknown).
func TestAWindowCompleteRangeStaysAfterItsReceiptsAgeOut(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	id := rig.rangeID(1)
	rig.pass(nil)
	rig.intake()
	rig.endWindow()
	rig.exec(`update ci_loss_recovery set receipt_covered_at = observed_at + interval '73 hours' where id = $1`, id)
	rig.receiveRun("late", 70003, readerSHA, 1)
	rig.receiptsAge(2)
	rig.pass(nil)
	if phase := rig.phase(id); phase == "unknown" {
		t.Fatalf("range phase %s, want ready: its window is complete", phase)
	}
	if reads := rig.reads("70003"); reads != 1 {
		t.Errorf("the pass read run 70003 %d times, want 1", reads)
	}
}

// A demotion to 'unknown' compares the window it read: a pass that read the range before another
// pass completed its window leaves the range in discovery. A pass records the window and a receipt
// of run 70003 commits; the receipts stream then ages past the recorded window. A second pass runs on
// a pool of its own, and just before its demotion the window is completed, as a concurrent pass
// would. The range stays out of 'unknown' and the next pass reads run 70003. The release before
// demotes by phase alone (fails: range phase unknown).
func TestAStaleDemotionLeavesACompletedWindowInDiscovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	id := rig.rangeID(1)
	rig.pass(nil)
	rig.intake()
	rig.receiveRun("late", 70003, readerSHA, 1)
	rig.receiptsAge(2)
	var once sync.Once
	hits := 0
	step := rig.hooked("update ci_loss_recovery l set phase='unknown'", func(context.Context, uint32) {
		once.Do(func() {
			hits++
			rig.exec(`update ci_loss_recovery set observed_at = observed_at - interval '73 hours',
				receipt_covered_at = now() where id = $1`, id)
		})
	})
	step.Run(ctx, time.Now().Add(keyPass))
	if hits != 1 {
		t.Fatalf("the demotion's hook ran %d times, want 1", hits)
	}
	if phase := rig.phase(id); phase == "unknown" {
		t.Fatalf("range phase %s, want ready: another pass completed its window before the demotion", phase)
	}
	rig.pass(nil)
	if reads := rig.reads("70003"); reads != 1 {
		t.Errorf("the next pass read run 70003 %d times, want 1", reads)
	}
}

// A range left 'unknown' for an incomplete receipt window whose recorded window is complete goes
// back to discovery, as the release before could leave it during the roll. The release before never
// reads an unknown range (fails: 0 reads).
func TestAnUnknownRangeWithACompleteWindowIsRestored(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	id := rig.rangeID(1)
	rig.pass(nil)
	rig.intake()
	rig.endWindow()
	rig.exec(`update ci_loss_recovery set receipt_covered_at = observed_at + interval '73 hours', phase = 'unknown',
		unknown_reason = $2 where id = $1`, id, CIReceiptWindowIncomplete)
	rig.receiveRun("late", 70003, readerSHA, 1)
	rig.pass(nil)
	if phase := rig.phase(id); phase == "unknown" {
		t.Fatalf("range phase %s, want ready: its recorded window is complete", phase)
	}
	if reads := rig.reads("70003"); reads != 1 {
		t.Errorf("the pass read run 70003 %d times, want 1", reads)
	}
}

// A receipt of another copy stream epoch is kept whatever an answer marked on its delivery's row of
// an earlier epoch: only its own delivery's apply keeps it out. Delivery d-1's status receipt of
// ci/e holds a mark in the rig's epoch; the same delivery's receipt arrives in a later epoch, without
// a version (E1) and with one (E2), and is kept. Where d-1's own delivery applied, the later receipt
// is not kept (control). The release before rejects it on the earlier row's mark (fails: kept 0
// times).
func TestAnUnversionedReceiptInAnotherEpochIsKept(t *testing.T) {
	t.Parallel()
	testReceiptInAnotherEpoch(t, false)
}

func TestAVersionedReceiptInAnotherEpochIsKept(t *testing.T) {
	t.Parallel()
	testReceiptInAnotherEpoch(t, true)
}

func testReceiptInAnotherEpoch(t *testing.T, version bool) {
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	later := func(rig *keyRig, guid string) contracts.GitHubCIReceipt {
		receipt := contracts.GitHubCIReceipt{Kind: contracts.GithubStatusKind, Context: "ci/e", RawSequence: 1, RawEpoch: rig.epoch + 7}
		if version {
			receipt.StatusCreatedAt, receipt.StatusID = c.Format(time.RFC3339), 21
		}
		return receipt
	}
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprintf("own delivery applied %t", applied), func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			rig.receiveStatus("d-1", "ci/e", 1, time.Time{}, 0, false)
			rig.exec(`update ci_receipt_debts set answered_through = raw_seq where delivery_guid = 'd-1'`)
			if applied {
				rig.ownDelivery("d-1", contracts.GithubStatusKind)
			}
			rig.receive("d-1", later(rig, "d-1"))
			kept := rig.count(`select count(*) from ci_receipt_debts where delivery_guid = 'd-1' and stream_epoch = $1`, rig.epoch+7)
			if want := map[bool]int{false: 1, true: 0}[applied]; kept != want {
				t.Errorf("the receipt of the later epoch is kept %d times, want %d", kept, want)
			}
		})
	}
}

// Two verified answers that each prove what the other does not both cover. A REST answer through
// copy 100 names status 9 of ci/f at c; a GraphQL answer through 110 names ci/f at c with no id.
// Receipt r90 (copy 90, status 9 at c) is covered by the first alone, r105 (copy 105, an earlier
// second) by the second alone, r95 by both: after both answers, in either order, all three are
// covered. A single largest (boundary, version) pair forgets one proof (fails).
func TestTwoIncomparableAnswersBothCover(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for _, restFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("REST first %t", restFirst), func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			rig.receiveStatus("r90", "ci/f", 90, c, 9, true)
			rig.receiveStatus("r95", "ci/f", 95, c.Add(-time.Second), 3, true)
			rig.receiveStatus("r105", "ci/f", 105, c.Add(-time.Second), 3, true)
			rest := rig.keyAnswer(contracts.GithubStatusKind, 0, "ci/f", 100, statusBody(restStatus(9, "ci/f", "success", c)), 0)
			graph := rig.keyAnswer(contracts.GithubStatusKind, 0, "ci/f", 110, statusBody(graphStatus("ci/f", c)), 0)
			if restFirst {
				rig.applyAnswers(rest)
				rig.applyAnswers(graph)
			} else {
				rig.applyAnswers(graph)
				rig.applyAnswers(rest)
			}
			for _, guid := range []string{"r90", "r95", "r105"} {
				if n := rig.uncovered(guid); n != 0 {
					t.Errorf("after both answers %s is uncovered %d times, want 0", guid, n)
				}
			}
		})
	}
}

// A later answer of the same second that names no id keeps an earlier answer's proof of a numbered
// status. A REST answer through 100 names status 9 of ci/s at c; a GraphQL answer through 110 then
// names ci/s at c. Receipt r90 of status 9 stays covered; r105 of status 4 at c is not covered,
// since no answer through 105 names an id of that second.
func TestALaterSameSecondAnswerWithoutAnIdKeepsTheRestProof(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig := newKeyRig(t, 1)
	rig.receiveStatus("r90", "ci/s", 90, c, 9, true)
	rig.receiveStatus("r105", "ci/s", 105, c, 4, true)
	rig.applyAnswers(rig.keyAnswer(contracts.GithubStatusKind, 0, "ci/s", 100, statusBody(restStatus(9, "ci/s", "success", c)), 0))
	rig.applyAnswers(rig.keyAnswer(contracts.GithubStatusKind, 0, "ci/s", 110, statusBody(graphStatus("ci/s", c)), 0))
	if n := rig.uncovered("r90"); n != 0 {
		t.Errorf("after the later GraphQL answer r90 is uncovered %d times, want 0", n)
	}
	if n := rig.uncovered("r105"); n != 1 {
		t.Errorf("r105, of the GraphQL answer's own second past the REST boundary, is uncovered %d times, want 1", n)
	}
}

// A cold-start answer that applies before any receipt of its object exists still covers the receipt
// that commits later. A cold-start status answer through copy 50 names status 30 of ci/c at c; a
// receipt of copy 40 naming status 30 then arrives and is covered. The release before writes an
// answer only onto rows it sees (fails: uncovered 1 times).
func TestAColdStartAnswerBeforeItsReceiptCovers(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig := newKeyRig(t, 1)
	in := contracts.RepairInput{Kind: contracts.GithubStatusKind, Repo: keyRepo, ObjectName: "ci/c", HeadSHA: readerSHA,
		Reason: contracts.RepairColdStart, Boundary: 50, BoundaryEpoch: rig.epoch, ReadAt: time.Now(), Status: http.StatusOK,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(statusBody(restStatus(30, "ci/c", "success", c)))}
	rig.applyAnswers(envelopeRaw(t, contracts.GithubCIRepairEnvelope(in), rig.epoch+100, 3_000_000))
	rig.receiveStatus("cold", "ci/c", 40, c, 30, true)
	if n := rig.receipts("cold"); n != 1 {
		t.Fatalf("ci_receipt_debts holds %d rows of the receipt after the cold-start answer, want 1", n)
	}
	if n := rig.uncovered("cold"); n != 0 {
		t.Errorf("the receipt after the cold-start answer is uncovered %d times, want 0", n)
	}
}

// An answer the hub stores without its body ends reads of its receipt's version (reason too_large),
// as GitHub's own too-large answer does: no later read can store the body either. GitHub answers run
// 70000 with a body past the 8 KiB payload of the pass's hub client, so the answer is stored with no
// body; ci_receipt_ends then holds run 70000's version, too_large, and a pass after the stored-answer
// lease sends nothing (control: the rig reads run 70000 once). A pass that takes the bodiless answer
// for GitHub's keeps a stored answer's lease (fails: ci_receipt_ends holds 0 too_large rows).
func TestAnAnswerTheHubStoresWithoutItsBodyEndsReads(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.github.padded = map[string]int{"70000": 20_000}
	capped := bustest.Client(t, rig.client.Connection().ConnectedUrl(),
		bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")), bus.WithMaxPayloadCap(8<<10))...)
	publisher := *rig.step.Publisher
	publisher.Bus = capped
	step := NewRepairStep(rig.pool, &publisher, nil)
	step.Rereads = rig.step.Rereads
	rig.pass(step)
	if reads := rig.reads("70000"); reads != 1 {
		t.Fatalf("the pass read run 70000 %d times, want 1", reads)
	}
	if n := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'too_large'
		and ended_through > 0`); n != 1 {
		t.Fatalf("ci_receipt_ends holds %d too_large rows of run 70000, want 1", n)
	}
	if results := rig.intake(); len(results) != 1 {
		t.Fatalf("the intake applied %d stored answers, want 1: the hub stores the answer without its body", len(results))
	}
	rig.ageClaims(24*time.Hour + time.Minute)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("after the stored-answer lease the pass read run 70000 %d times in all, want 1", reads)
	}
}

// A cold-start status answer read through boundary 0, before the copy stream held a copy, applies and
// adds no proof: no receipt has a copy at or below 0. The proof table refuses a proof through 0
// (covered_through > 0), so an answer that wrote one would fail its apply and stop the intake
// (fails: the intake's apply returns the constraint's error).
func TestAColdStartAnswerThroughBoundaryZeroAppliesWithNoProof(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig := newKeyRig(t, 1)
	in := contracts.RepairInput{Kind: contracts.GithubStatusKind, Repo: keyRepo, ObjectName: "ci/zero", HeadSHA: readerSHA,
		Reason: contracts.RepairColdStart, Boundary: 0, BoundaryEpoch: rig.epoch, ReadAt: time.Now(), Status: http.StatusOK,
		Phase: contracts.RepairPhaseObject, Body: json.RawMessage(statusBody(restStatus(31, "ci/zero", "success", c)))}
	rig.applyAnswers(envelopeRaw(t, contracts.GithubCIRepairEnvelope(in), rig.epoch+100, 3_000_001))
	if n := rig.count(`select count(*) from ci_receipt_proofs where context = 'ci/zero'`); n != 0 {
		t.Errorf("the answer through boundary 0 added %d proofs, want 0", n)
	}
	if n := rig.count(`select count(*) from ci_commit_statuses where context = 'ci/zero' and head_sha = $1`, readerSHA); n != 1 {
		t.Errorf("the record holds %d ci/zero statuses after the answer through boundary 0, want 1: the answer applies", n)
	}
}

// A loss the intake captures while a restore makes its range ready keeps the copies since then. The
// first capture finds copies 1 to 5 lost, from an intake whose last apply is older than the receipt
// window: it stores the range unknown. The restore makes that range ready (restoreCompleteWindows)
// and holds its row; a second capture, which finds copies 1 to 8 lost, extends no unknown range,
// since the range it waited for is ready once the restore commits. It stores 1 to 8 as a range of
// its own. The release before inserted only where no unknown range began at copy 1 when the capture
// started, so after the restore no range held copies 6 to 8 (mutant M17).
func TestALossCapturedWhileItsRangeIsRestoredKeepsTheCopiesSince(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	const epoch = int64(4242)
	old := time.Now().Add(-contracts.GitHubCIReceiptTTL - time.Hour)
	capture := func(first, last uint64) error {
		return commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := CaptureCILoss(ctx, tx, bus.DispatchCIDurable, epoch, 0, old,
				bus.NotificationStreamState{Epoch: epoch, FirstSeq: first, LastSeq: last, Now: time.Now()})
			return err
		})
	}
	if err := capture(6, 10); err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if tag, err := holder.Exec(ctx, `update ci_loss_recovery set phase = 'ready', unknown_reason = ''
		where stream_epoch = $1 and first_seq = 1 and last_seq = 5 and phase = 'unknown'`, epoch); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("the restore made %d unknown ranges 1 to 5 ready (%v), want 1", tag.RowsAffected(), err)
	}
	captured := make(chan error, 1)
	go func() { captured <- capture(9, 12) }()
	if err := blockedBy(ctx, pool, backend(t, holder), 20*time.Second); err != nil {
		t.Fatalf("the second capture never waited for the restore: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-captured:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the second capture did not end within 30 s")
	}
	var holding int
	if err := pool.QueryRow(ctx, `select count(*) from ci_loss_recovery
		where stream_epoch = $1 and first_seq <= 8 and last_seq >= 8`, epoch).Scan(&holding); err != nil {
		t.Fatal(err)
	}
	if holding != 1 {
		t.Errorf("after the restore %d ranges hold copy 8, want 1: the second capture lost copies 6 to 8", holding)
	}
}

// A stored answer the intake has not applied costs at most one reread a day. The pass reads run
// 70000 and the broker stores its answer, which no intake applies. Passes 31, 62 and 93 minutes
// after the store, past the plain 30-minute lease, and one 23 h 59 min after it send nothing; a pass
// 24 h 1 min after the store reads once, and the repair counts it as a reread of a stored answer
// (envoy_dispatch_ci_repair_rereads_total reason stored_answer). The release before never reads
// again (fails: 1 read after 24 h 1 min); a stored-answer lease shorter than 23 h 59 min reads early
// (fails: 2 reads at 23 h 59 min), and one longer than 24 h 1 min reads late (fails: 1 read at
// 24 h 1 min).
func TestAStoredAnswerPendingSendsNoRead(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.pass(nil)
	if rig.storedAnswers() != 1 {
		t.Fatalf("the pass stored %d answers, want 1", rig.storedAnswers())
	}
	rig.skipStored()
	since := time.Duration(0)
	passAt := func(at time.Duration) int {
		t.Helper()
		rig.ageClaims(at - since)
		since = at
		rig.pass(nil)
		return rig.reads("70000")
	}
	for _, at := range []time.Duration{31 * time.Minute, 62 * time.Minute, 93 * time.Minute} {
		if reads := passAt(at); reads != 1 {
			t.Fatalf("with its answer stored and unapplied, a pass %s after the store read run 70000 %d times in all, want 1", at, reads)
		}
	}
	if reads := passAt(23*time.Hour + 59*time.Minute); reads != 1 {
		t.Fatalf("a pass 23 h 59 min after the store read run 70000 %d times in all, want 1", reads)
	}
	if reads := passAt(24*time.Hour + time.Minute); reads != 2 {
		t.Fatalf("a pass 24 h 1 min after the store read run 70000 %d times in all, want 2", reads)
	}
	if n := rig.rereads("stored_answer"); n != 1 {
		t.Errorf("the repair counted %d rereads of a stored answer, want 1", n)
	}
}

// An answer that does not hold the object is read at most 3 times: GitHub's list and its GraphQL
// answer hold no status of ci/gone. Each of 3 passes, 31 minutes apart, reads the context once; the
// fourth scheduled pass sends nothing, and the receipt is no longer owed and stays uncovered. The
// release before keeps the claim of a read whose answer lacks the object (fails: 1 read after pass
// 2); a cap of 4 lets the fourth pass read (fails: 4 reads).
func TestAnAnswerMissingTheObjectEndsAfterThreeReads(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	rig.receiveStatus("gone", "ci/gone", 1, c, 9, true)
	rig.statuses(nil, nil)
	for pass := 1; pass <= 3; pass++ {
		rig.pass(nil)
		rig.intake()
		rig.ageClaims(31 * time.Minute)
		if reads := rig.reads("status:ci/gone"); reads != pass {
			t.Fatalf("after pass %d, GitHub holding no status of ci/gone, the passes read it %d times in all, want %d", pass, reads, pass)
		}
	}
	rig.pass(nil)
	if reads := rig.reads("status:ci/gone"); reads != 3 {
		t.Fatalf("the fourth scheduled pass read ci/gone again: %d reads in all, want 3", reads)
	}
	if owed, uncovered := rig.owed("gone"), rig.uncovered("gone"); owed != 0 || uncovered != 1 {
		t.Errorf("after the cap the receipt is owed %d and uncovered %d times, want 0 and 1", owed, uncovered)
	}
}

// A read paused after its claim committed sends nothing once its lease has ended: its request's
// deadline is the claim's end. The claim lease is 2 s. Pass A claims run 70000 and pauses; once the
// claim has lapsed, pass B takes it over and reads once. A then resumes and sends nothing. The
// release before never pauses here (fails: the takeover ran 0 times).
func TestAPausedReadSendsNothingAfterItsLeaseEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	rig.step.ClaimLease = 2 * time.Second
	paused := NewRepairStep(rig.pool, rig.step.Publisher, nil)
	paused.ClaimLease, paused.Rereads = rig.step.ClaimLease, rig.step.Rereads
	takeovers, takenOver := 0, 0
	paused.afterClaim = func() {
		var until time.Time
		if err := rig.pool.QueryRow(ctx, `select claim_until from ci_receipt_repairs where object_id = 70000`).Scan(&until); err != nil {
			t.Errorf("read the claim's end: %v", err)
			return
		}
		testwait.Until(t, "the database's clock past the claim's end", func() (time.Time, bool) {
			var now time.Time
			if err := rig.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Errorf("read the database's clock: %v", err)
				return now, true
			}
			return now, now.After(until)
		})
		takeovers++
		rig.pass(nil)
		takenOver = rig.reads("70000")
	}
	paused.Run(ctx, time.Now().Add(keyPass))
	if takeovers != 1 {
		t.Fatalf("the takeover ran %d times, want 1", takeovers)
	}
	if takenOver != 1 {
		t.Fatalf("the pass that took the lapsed claim over read run 70000 %d times, want 1", takenOver)
	}
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("run 70000 was read %d times in all, want once: the paused read sent %d", reads, reads-takenOver)
	}
}

// A claim whose commit outlasts its lease sends nothing: the request's deadline counts the lease from
// before the claim's statement, not from its commit. The claim lease is 2 s. Pass A's claim statement
// runs, and its commit waits 2.5 s; A then sends nothing. The next pass takes the lapsed claim over
// and reads run 70000 once (control: the rig reads). A deadline counted from the commit lets A send
// (fails: the slow claim read run 70000 1 times).
func TestAClaimWhoseCommitOutlastsItsLeaseSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	rig.step.ClaimLease = 2 * time.Second
	slow := NewRepairStep(rig.pool, rig.step.Publisher, nil)
	slow.ClaimLease, slow.Rereads = rig.step.ClaimLease, rig.step.Rereads
	waits := 0
	slow.beforeClaimCommit = func() {
		waits++
		time.Sleep(rig.step.ClaimLease + 500*time.Millisecond)
	}
	slow.Run(ctx, time.Now().Add(keyPass))
	if waits != 1 {
		t.Fatalf("the claim's commit waited %d times, want 1", waits)
	}
	if reads := rig.reads("70000"); reads != 0 {
		t.Fatalf("the slow claim read run 70000 %d times, want 0", reads)
	}
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("the next pass read run 70000 %d times, want 1", reads)
	}
}

// An answer that waits to create its object's claim row behind a claim being taken keeps the claim's
// generation: claim effects use the row as locked. Pass A's claim transaction inserts run 70000's
// claim row; before it locks the row, an answer of the run with no generation (gen 0) is applied by
// the intake and waits on that insert. A's claim commits; the answer applies its proof and leaves A's
// claim live. The release before takes no claim row (fails: the hook ran 0 times).
func TestAFirstKeyAnswerBehindAClaimKeepsTheLiveGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	var once sync.Once
	hits := 0
	done := make(chan error, 1)
	step := rig.hooked("select claim_gen from ci_receipt_repairs", func(_ context.Context, pid uint32) {
		once.Do(func() {
			hits++
			answer := rig.keyAnswer(contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0)
			go func() {
				tx, err := rig.pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if _, err := ApplyBatch(ctx, tx, keyRegistry(), []Raw{answer}); err != nil {
					done <- err
					return
				}
				done <- tx.Commit(ctx)
			}()
			if err := blockedBy(ctx, rig.pool, pid, 20*time.Second); err != nil {
				t.Error(err)
			}
		})
	})
	step.Run(ctx, time.Now().Add(keyPass))
	if hits != 1 {
		t.Fatalf("the claim lock's hook ran %d times, want 1", hits)
	}
	if err := <-done; err != nil {
		t.Fatalf("the answer's apply: %v", err)
	}
	if c := rig.claim(70000, ""); !c.live || c.gen == 0 {
		t.Errorf("after the generation 0 answer A's claim is %+v, want it live", c)
	}
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the answer receipt-1 is uncovered %d times, want 0", n)
	}
}

// The interior cursor moves only from the position it was read at: of two passes that read the same
// cursor, the one that writes second writes nothing, in either order. The release before overwrites
// a newer cursor with an older page's (fails).
func TestAStaleInteriorCursorLoses(t *testing.T) {
	t.Parallel()
	for _, firstWins := range []string{"A", "B"} {
		t.Run(firstWins+" writes first", func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.exec(`insert into ci_loss_interior_scan (stream_epoch, through_seq, after_raw, after_receipt, after_guid)
				values ($1, 10, 1, 1, 'a')`, rig.epoch)
			read := interiorCursor{epoch: rig.epoch, through: 10, after: lossPosition{1, 1, "a"}}
			moves := map[string]lossPosition{"A": {3, 3, "c"}, "B": {5, 5, "e"}}
			order := []string{"A", "B"}
			if firstWins == "B" {
				order = []string{"B", "A"}
			}
			for _, pass := range order {
				if err := rig.step.saveInteriorCursor(ctx, read, 10, moves[pass]); err != nil {
					t.Fatal(err)
				}
			}
			var got lossPosition
			if err := rig.pool.QueryRow(ctx, `select after_raw, after_receipt, after_guid from ci_loss_interior_scan where stream_epoch = $1`,
				rig.epoch).Scan(&got.raw, &got.receipt, &got.guid); err != nil {
				t.Fatal(err)
			}
			if want := moves[firstWins]; got != want {
				t.Errorf("after both writes the cursor is %+v, want %+v, the first write's", got, want)
			}
		})
	}
}

// A parked answer the replayer applies takes its object's claim row lock, as the intake's batch and
// a message applied alone do. Run 70000's answer is parked no_handler; a transaction holds the run's
// claim row; the replay waits on it, and once it commits the replay covers receipt-1. The release
// before takes no claim row (fails: the replay waited on no lock).
func TestAReplayedParkedAnswerTakesTheKeyLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	answer := rig.keyAnswer(contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0)
	if results := applyCommitted(t, rig.pool, NewRegistry(), answer); results[0].Parked != ParkedNoHandler {
		t.Fatalf("the answer with no check_run handler = %+v, want parked no_handler", results[0])
	}
	holder, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind, object_id, context, attempt, head_key)
		values ($1, $2, $3, $4, 70000, '', 0, '') on conflict do nothing`, cievidence.CopiesStream, rig.epoch, keyRepo, contracts.GithubCheckRun); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select from ci_receipt_repairs where object_id = 70000 for update`); err != nil {
		t.Fatal(err)
	}
	replayed := make(chan error, 1)
	go func() {
		_, err := NewReplayer(keyRegistry(), func(context.Context, contracts.Envelope) error { return nil }).Batch(ctx, rig.pool, time.Now().Add(time.Minute))
		replayed <- err
	}()
	waited := blockedBy(ctx, rig.pool, backend(t, holder), 20*time.Second)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-replayed; err != nil {
		t.Fatalf("the replay: %v", err)
	}
	if waited != nil {
		t.Fatalf("the replay did not wait on the claim row's lock: %v", waited)
	}
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the replay receipt-1 is uncovered %d times, want 0", n)
	}
}

// Eight ranges a pass defers cannot keep a ninth from its read: every range a pass inspects moves to
// the back of the queue. Eight ranges whose copies the copy stream still holds were inspected least
// recently; the rig's range, inspected after them, holds an owed receipt. Within two passes run
// 70000 is read. The release before moves only the ranges it scans (fails: 0 reads).
func TestEightDeferredRangesDoNotStarveANinth(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.exec(`update ci_loss_recovery set checked_at = now() where id = $1`, rig.rangeID(1))
	for i := range 8 {
		rig.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase, checked_at)
			values ($1, 3, $2, $2, now(), now(), 'ready', now() - interval '1 day')`, rig.epoch, int64(3+i))
	}
	rig.pass(nil)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("behind eight deferred ranges two passes read run 70000 %d times, want 1", reads)
	}
}

// The derived finish needs a dedicated range's recorded window: a ready range with no recorded
// window is not finished, whatever its age, and one whose window is complete is, once no receipt of
// its epoch in it is owed. A legacy range (the notification stream) records no window and counts its
// time since the loss (control: the finish read is this release's).
func TestADedicatedRangeWithNoWindowIsNotFinished(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	id := rig.rangeID(1)
	rig.exec(`update ci_receipt_debts set covered_seq = raw_seq`)
	rig.exec(`update ci_loss_recovery set phase = 'ready' where id = $1`, id)
	rig.endWindow()
	if rig.finished(id) {
		t.Fatal("a dedicated range with no recorded window reads finished")
	}
	var legacy bool
	if err := rig.pool.QueryRow(t.Context(), rangeFinished, id, bus.Stream, int64(1), contracts.GitHubCIReceiptTTL).Scan(&legacy); err != nil || !legacy {
		t.Fatalf("the legacy range 73 hours after its loss reads finished %t, %v; want finished", legacy, err)
	}
	rig.exec(`update ci_loss_recovery set receipt_covered_epoch = 1, receipt_covered_at = observed_at + interval '73 hours' where id = $1`, id)
	rig.receiveRun("elsewhere", 70009, readerSHA, 1)
	if rig.finished(id) {
		t.Fatal("a range whose receipt of run 70009 is owed reads finished")
	}
	rig.exec(`update ci_receipt_debts set stream_epoch = stream_epoch + 1 where delivery_guid = 'elsewhere'`)
	if !rig.finished(id) {
		t.Error("a dedicated range with a complete window and no owed receipt of its epoch reads not finished")
	}
}

// Coverage belongs to the head an answer names: an answer of run 70000 at readerSHA covers receipt-1
// and no receipt of the run at another head. The release before covers only a row its own claim
// names (fails: receipt-1 uncovered 1 times).
func TestAnAnswerForAnotherHeadCoversNothing(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	other := "0123456789abcdef0123456789abcdef01234567"
	rig.receiveRun("other-head", 70000, other, 1)
	rig.applyAnswers(rig.keyAnswer(contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0))
	if n := rig.uncovered("other-head"); n != 1 {
		t.Errorf("the receipt at another head is uncovered %d times, want 1", n)
	}
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("receipt-1 is uncovered %d times, want 0", n)
	}
}

// An answer that covers a receipt marks the check states at its head owed, though the run it answers
// is stored already as it answers it, so no row's served facts change. Run 70000 is stored from an
// answer of the same body that is no receipt read (need 3), and the marks that answer left are
// cleared. The intake then applies an answer of run 70000 through the copy stream's last copy with
// the build's handlers and MarkOwed in one transaction, as the CI intake commits a batch: the answer
// covers receipt-1, and check_states_owed holds one mark of GVUP-70, whose open pull request is at
// readerSHA. The same answer applied again adds no proof and marks nothing (control: the run's
// handler reports no change). Changed only where a row changed leaves GVUP-70 unmarked (mutant M10b;
// fails: 0 marks, want 1).
func TestACoverageAdvanceMarksItsHeadOwed(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	w := &world{t: t, pool: rig.pool}
	w.issue("GVUP-70")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 70, $2, 'open', 'GVUP-70')`,
		keyRepo, readerSHA)
	registry := NewRegistry(CheckRunHandler(), StatusHandler())
	intake := func(raw Raw) {
		t.Helper()
		ctx := t.Context()
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			results, err := ApplyBatch(ctx, tx, registry, []Raw{raw})
			if err != nil {
				return err
			}
			var applied []Applied
			for _, r := range results {
				if r.Refused != "" || r.Parked != "" {
					return fmt.Errorf("the intake refused or parked the answer: %+v", r)
				}
				applied = append(applied, r.Applied...)
			}
			return MarkOwed(ctx, tx, applied)
		}); err != nil {
			t.Fatalf("apply an answer of run 70000 as the CI intake commits a batch: %v", err)
		}
	}
	intake(rig.answerOfNeed("3", contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0))
	if n := rig.uncovered("receipt-1"); n != 1 {
		t.Fatalf("control: the answer that is no receipt read left receipt-1 uncovered %d times, want 1", n)
	}
	rig.exec(`delete from check_states_owed`)
	intake(rig.keyAnswer(contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0))
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Fatalf("the receipt read's answer left receipt-1 uncovered %d times, want 0", n)
	}
	if n := w.owed("GVUP-70"); n != 1 {
		t.Errorf("the answer that covered receipt-1 left GVUP-70 %d marks in check_states_owed, want 1", n)
	}
	rig.exec(`delete from check_states_owed`)
	intake(rig.keyAnswer(contracts.GithubCheckRun, 70000, "", rig.boundary(), runBody(70000), 0))
	if n := w.owed("GVUP-70"); n != 0 {
		t.Errorf("control: the same answer again, which adds no proof, left GVUP-70 %d marks, want 0", n)
	}
}

// An answer of an older claim generation still covers its receipts and leaves a newer claim live.
// The intake is paused until after the acknowledged answer's lease expires and a new read starts.
func TestAnOlderGenerationsAnswerStillCovers(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.pass(nil)
	if c := rig.claim(70000, ""); !c.live || !c.stored {
		t.Fatalf("after the first pass the claim is %+v, want a live acknowledged claim", c)
	}
	rig.copies(3)
	rig.ageClaims(CIRepairStoredAnswerLease + time.Minute)
	rig.drop("70000", true)
	rig.pass(nil)
	if rig.drops() != 1 {
		t.Fatalf("after A's claim lapsed pass B sent %d reads GitHub cut off, want 1", rig.drops())
	}
	b := rig.claim(70000, "")
	rig.intake()
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after A's answer applied receipt-1 is uncovered %d times, want 0", n)
	}
	if c := rig.claim(70000, ""); c != b || !c.live {
		t.Errorf("A's answer changed B's claim %+v to %+v, want it live as it was", b, c)
	}
}

func blockedBy(ctx context.Context, pool *store.Pool, holder uint32, within time.Duration) error {
	end := time.Now().Add(within)
	for {
		var blocked bool
		err := pool.QueryRow(context.WithoutCancel(ctx), `select exists (select from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, int32(holder)).Scan(&blocked)
		if err != nil {
			return err
		}
		if blocked {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("no session waited on backend " + fmt.Sprint(holder) + " within " + within.String())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestACommittedRepairAnswerIsRetriedWithoutGitHub(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	original := info.Config
	limited := original
	limited.MaxMsgs, limited.Discard = 1, natsgo.DiscardNew
	if _, err := rig.js.UpdateStream(&limited); err != nil {
		t.Fatal(err)
	}
	ack, err := rig.js.Publish(contracts.GithubCIRepairSubject(keyAccount, "app"), []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	rig.applied = ack.Sequence

	first := rig.wireRequests()
	rig.pass(nil)
	if sent := rig.wireRequests() - first; sent != 1 || rig.reads("70000") != 1 || rig.storedAnswers() != 0 {
		t.Fatalf("first pass sent %d GitHub requests and left %d broker answers, want one object read and no answer",
			sent, rig.storedAnswers())
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	if _, err := rig.js.UpdateStream(&original); err != nil {
		t.Fatal(err)
	}
	beforeRetry := rig.wireRequests()
	resumed := NewRepairStep(rig.pool, rig.step.Publisher, nil)
	resumed.Rereads = rig.step.Rereads
	rig.pass(resumed)
	if sent := rig.wireRequests() - beforeRetry; sent != 0 || rig.storedAnswers() != 1 {
		t.Fatalf("retry sent %d GitHub requests and left %d broker answers, want zero requests and one answer",
			sent, rig.storedAnswers())
	}
	rig.intake()
	if uncovered := rig.uncovered("receipt-1"); uncovered != 0 {
		t.Fatalf("receipt-1 is uncovered %d times after applying the replay, want zero", uncovered)
	}
}

func TestASentRepairIsNotReadAgainAfterItsLease(t *testing.T) {
	for _, failure := range []string{"truncated", "502"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			before := rig.wireRequests()
			if failure == "truncated" {
				rig.drop("70000", true)
			} else {
				rig.answerWith("70000", http.StatusBadGateway)
			}
			rig.pass(nil)
			first := rig.wireRequests() - before
			if first != 1 || rig.uncovered("receipt-1") != 1 {
				t.Fatalf("first pass sent %d requests and left %d uncovered receipt rows, want one each", first, rig.uncovered("receipt-1"))
			}
			rig.drop("70000", false)
			rig.answerWith("70000", 0)
			rig.ageClaims(CIRepairClaimLease + time.Minute)
			resumed := NewRepairStep(rig.pool, rig.step.Publisher, nil)
			rig.pass(resumed)
			total := rig.wireRequests() - before
			rig.intake()
			uncovered := rig.uncovered("receipt-1")
			t.Logf("failure=%s initial wire=%d restart wire=%d uncovered=%d", failure, first, total-first, uncovered)
			if total != 1 || uncovered != 1 {
				t.Fatalf("sent %d GitHub requests and left %d uncovered receipts, want one original request and one uncovered receipt after restart", total, uncovered)
			}
		})
	}
}

func TestALegacySentClaimRemainsOwedAfterTheRepairUpgrade(t *testing.T) {
	t.Parallel()
	database := openBeforeRepairs(t)
	rig := newKeyRigWith(t, keySetup{objects: 2, store: database})
	rig.exec(`delete from ci_receipt_debts where delivery_guid = 'receipt-2'`)
	rig.exec(`update ci_receipt_debts set claimed_through = raw_seq where delivery_guid = 'receipt-1'`)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the outstanding claim: %v", err)
	}
	before := rig.wireRequests()
	rig.pass(nil)
	if requests, open := rig.wireRequests()-before, rig.uncovered("receipt-1"); requests != 0 || open != 1 {
		t.Fatalf("after the old release drains, sent %d requests and left %d uncovered receipts, want 0 and 1", requests, open)
	}

	rig.receiveRun("later", 70000, readerSHA, 2)
	rig.pass(nil)
	rig.intake()
	if requests, open := rig.wireRequests()-before, rig.uncovered("later"); requests != 1 || open != 0 {
		t.Fatalf("after the later receipt, sent %d requests and left it uncovered %d times, want 1 and 0", requests, open)
	}
}

func TestAKeyedClaimRetainsTheRollbackBoundaryBeforeSending(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	before := rig.wireRequests()
	boundary := rig.boundary()
	checked := false
	rig.step.afterClaim = func() {
		checked = true
		var claimedThrough int64
		var versioned bool
		if err := rig.pool.QueryRow(t.Context(), `select claimed_through, claim_versioned
			from ci_receipt_debts where delivery_guid = 'receipt-1'`).Scan(&claimedThrough, &versioned); err != nil {
			t.Fatal(err)
		}
		if requests := rig.wireRequests() - before; requests != 0 || claimedThrough != boundary || !versioned {
			t.Fatalf("before the first send: requests=%d, old claim=%d/%t, want 0 and %d/true", requests, claimedThrough, versioned, boundary)
		}
	}
	rig.drop("70000", true)
	rig.pass(nil)
	if requests, open := rig.wireRequests()-before, rig.uncovered("receipt-1"); !checked || requests != 1 || open != 1 {
		t.Fatalf("sent repair checked=%t, requests=%d, uncovered=%d, want true, 1 and 1", checked, requests, open)
	}
}
