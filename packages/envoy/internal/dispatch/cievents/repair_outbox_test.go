//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A read whose process stopped after GitHub answered and before the broker stored the answer costs
// no second GitHub read. The pass reads run 70000 and stops before the publish, so the broker holds
// no answer. The claim's plain lease (CIRepairClaimLease) then passes and a pass runs: it reads
// nothing, publishes the stored answer, and the intake's apply of it covers receipt-1 and ends the
// claim. The control: a read that keeps its answer only by publishing it lets the claim lapse after
// the plain lease, and the next pass reads run 70000 again (2 reads, 1 reread counted lease).
func TestAnAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.pass(nil)
	rig.step.stopBeforePublish = nil
	if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 1 || stored != 0 {
		t.Fatalf("the first pass read run 70000 %d times and left %d answers in the broker, want 1 read and none stored", reads, stored)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.pass(nil)
	if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 1 || stored != 1 {
		t.Fatalf("with the plain lease past, the next pass left run 70000 read %d times in all and %d answers in the broker,"+
			" want 1 read and the stored answer published", reads, stored)
	}
	if n := rig.rereads("lease"); n != 0 {
		t.Errorf("the repair counted %d rereads of a lapsed lease, want 0", n)
	}
	rig.intake()
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the published answer applied receipt-1 is uncovered %d times, want 0", n)
	}
	if c := rig.claim(70000, ""); c.through != 0 {
		t.Errorf("after its answer applied the claim is %+v, want none", c)
	}
}

// A stored answer keeps its claim while the broker refuses its publish. The pass reads run 70000
// and stops before the publish; the plain lease passes, and the next pass's publish of the stored
// answer is refused: that pass reads nothing and the broker holds no answer. Once the broker takes
// it and the answer's retry wait has passed, a pass publishes it and the intake's apply covers
// receipt-1. The control: a claim held only by a published answer lapses, and the refused pass reads
// run 70000 again.
func TestAStoredAnswerKeepsItsClaimWhileTheBrokerRefusesItsPublish(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.pass(nil)
	rig.step.stopBeforePublish = nil
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	refused := 0
	rig.step.publishRefused = func(string) error {
		refused++
		return errors.New("the broker refuses the publish")
	}
	rig.pass(nil)
	if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 1 || refused == 0 || stored != 0 {
		t.Fatalf("with the plain lease past and %d publishes refused, the next pass left run 70000 read %d times in all and"+
			" %d answers in the broker, want a refused publish, 1 read and none stored", refused, reads, stored)
	}
	rig.step.publishRefused = nil
	rig.exec(`update ci_repair_outbox set retry_at = clock_timestamp()`)
	rig.pass(nil)
	if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 1 || stored != 1 {
		t.Fatalf("once the broker takes the publish the next pass left run 70000 read %d times in all and %d answers in the"+
			" broker, want 1 read and the answer published", reads, stored)
	}
	rig.intake()
	if n := rig.uncovered("receipt-1"); n != 0 {
		t.Errorf("after the published answer applied receipt-1 is uncovered %d times, want 0", n)
	}
}

// One subject whose publish the broker refuses does not hold back the others. alpha's and beta's
// stored answers wait to be published, alpha's the older. The broker refuses alpha's subject: the
// replay goes on and publishes beta's, and alpha's answer waits outboxRetryWait (5 minutes) with one
// failure. A replay inside that wait does not try alpha's again. The control: a replay that returns
// at its first refused row leaves beta's unpublished.
func TestAStoredAnswerTheBrokerRefusesDoesNotHoldBackTheOthers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	alpha := rig.seedAnswer("alpha", 1)
	beta := rig.seedAnswer("beta", 2)
	rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '1 minute' where subject = $1`, alpha)
	refused := 0
	rig.step.publishRefused = func(subject string) error {
		if subject != alpha {
			return nil
		}
		refused++
		return errors.New("the broker refuses alpha's subject")
	}
	_, _ = rig.step.publishOutbox(ctx)
	if refused != 1 || rig.answersOn(beta) != 1 || rig.answersOn(alpha) != 0 {
		t.Fatalf("with alpha's publish refused %d times the replay left %d of beta's answers and %d of alpha's in the"+
			" broker, want alpha's refused once and beta's published", refused, rig.answersOn(beta), rig.answersOn(alpha))
	}
	if n := rig.outboxRows(`subject = '` + alpha + `' and failures = 1 and retry_at between
		clock_timestamp() + interval '4 minutes' and clock_timestamp() + interval '6 minutes'`); n != 1 {
		t.Errorf("%d of alpha's stored answers wait about 5 minutes with one failure, want 1", n)
	}
	if n := rig.outboxRows(`subject = '` + beta + `'`); n != 0 {
		t.Errorf("%d of beta's stored answers stay after their publish, want none", n)
	}
	if _, err := rig.step.publishOutbox(ctx); err != nil {
		t.Errorf("the replay inside alpha's retry wait: %v", err)
	}
	if refused != 1 {
		t.Errorf("the replay inside alpha's retry wait tried its refused publish again: %d refusals in all, want 1", refused)
	}
}

// Stored answers the broker refuses hold back no other subject's answer past one replay. The
// refused subjects' answers are the older.
//   - alpha's three answers are refused: the replay tries one of them, its other two wait with it,
//     and the replay publishes delta's.
//   - alpha's, beta's and gamma's answers are refused: the replay stops after three subjects fail in
//     a row (outboxFailuresInARow), as when the broker refuses every publish, and delta's waits; once
//     the refused answers' retry waits pass, the next replay tries delta's first, as its publish
//     never failed, and publishes it.
//
// The control: a replay that tries each refused answer in turn tries alpha's three; one that does not
// stop after three refused subjects publishes delta's on the first replay; one that takes the oldest
// answers first, whatever their failures, stops again after the three refused subjects and leaves
// delta's unpublished.
func TestRefusedStoredAnswersHoldBackNoOtherSubjectPastAReplay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused map[string]int
		replays int
	}{
		{"one subject's three answers", map[string]int{"alpha": 3}, 1},
		{"three subjects' answers", map[string]int{"alpha": 1, "beta": 1, "gamma": 1}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			refused, id := map[string]bool{}, int64(0)
			for owner, n := range row.refused {
				for range n {
					id++
					refused[rig.seedAnswer(owner, id)] = true
				}
			}
			delta := rig.seedAnswer("delta", id+1)
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '1 minute' where subject <> $1`, delta)
			tried := map[string]int{}
			rig.step.publishRefused = func(subject string) error {
				if !refused[subject] {
					return nil
				}
				tried[subject]++
				return errors.New("the broker refuses the subject")
			}
			for replay := range row.replays {
				if replay > 0 {
					rig.exec(`update ci_repair_outbox set retry_at = clock_timestamp()`)
				}
				clear(tried)
				_, _ = rig.step.publishOutbox(ctx)
				if len(tried) != len(row.refused) {
					t.Fatalf("replay %d tried %d refused subjects, want each of the %d once", replay+1, len(tried), len(row.refused))
				}
				for subject, n := range tried {
					if n != 1 {
						t.Fatalf("replay %d tried the refused subject %s %d times, want once: its other answers wait with it",
							replay+1, subject, n)
					}
				}
				if replay == 0 && len(row.refused) == outboxFailuresInARow && rig.answersOn(delta) != 0 {
					t.Fatalf("the replay published delta's answer after %d subjects failed in a row, want it to wait",
						outboxFailuresInARow)
				}
			}
			if n := rig.answersOn(delta); n != 1 {
				t.Fatalf("after %d replays the broker holds %d of delta's answers, want its one answer published", row.replays, n)
			}
			want := 0
			for _, n := range row.refused {
				want += n
			}
			if n := rig.outboxRows(fmt.Sprintf(`failures = %d`, row.replays)); n != want {
				t.Errorf("%d stored answers record %d failures, want each of the %d refused", n, row.replays, want)
			}
		})
	}
}

// A stored answer that does not decode to its row's message is set aside: no later replay selects it
// again, and the lease of its claim ends 30 minutes after it was stored at the latest, so run 70000
// is read once more once that lease ends. The pass reads run 70000 and stops before the publish; the
// stored answer is then overwritten, with bytes that are no JSON, or with JSON that is no repair
// answer ({}), whose message id is not the row's. The next pass logs it at ERROR once and the pass
// after does not log it again; once the lease has ended a pass reads run 70000 again, counted as a
// reread of a lapsed lease. The control: a replay that keeps an undecodable row in its selection logs
// it on every pass; one that publishes any JSON publishes the {} row; and one that leaves the claim's
// day-long lease reads run 70000 no more that day.
func TestAStoredAnswerThatDoesNotDecodeIsSetAside(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, answer string }{
		{"bytes that are no JSON", "not json"},
		{"JSON that is no answer of the row", "{}"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			var logs bytes.Buffer
			rig.step.Logger = slog.New(slog.NewTextHandler(&logs, nil))
			rig.step.stopBeforePublish = func() bool { return true }
			rig.pass(nil)
			rig.step.stopBeforePublish = nil
			if n := rig.outboxRows(""); n != 1 {
				t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
			}
			rig.exec(`update ci_repair_outbox set answer = convert_to($1, 'UTF8')`, row.answer)
			logged := func() int { return strings.Count(logs.String(), "a stored answer does not decode") }
			rig.pass(nil)
			if logged() != 1 || rig.storedAnswers() != 0 || rig.outboxRows(`state = 'set_aside'`) != 1 {
				t.Fatalf("the pass after the answer was overwritten logged it %d times, published %d answers and set aside %d,"+
					" want one ERROR line, none published and the answer set aside", logged(), rig.storedAnswers(),
					rig.outboxRows(`state = 'set_aside'`))
			}
			if n := rig.count(`select count(*) from ci_receipt_repairs c join ci_repair_outbox o on c.claim_gen = o.claim_gen
				where c.claim_until <= o.stored_at + interval '30 minutes' and c.answer_stored_at is null and c.claim_through > 0`); n != 1 {
				t.Errorf("%d claims of the set-aside answer end within 30 minutes of its store and name no stored answer, want 1", n)
			}
			rig.pass(nil)
			if logged() != 1 {
				t.Fatalf("the next pass selected the undecodable answer again: %d ERROR lines in all, want 1", logged())
			}
			rig.ageClaims(CIRepairClaimLease + time.Minute)
			rig.pass(nil)
			if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 2 || stored != 1 {
				t.Errorf("once the claim's lease ended run 70000 was read %d times in all and the broker holds %d answers, want the"+
					" second read and its answer", reads, stored)
			}
			if n := rig.rereads("lease"); n != 1 {
				t.Errorf("the repair counted %d rereads of a lapsed lease, want 1", n)
			}
		})
	}
}

// A stored answer the broker may have forgotten is not published again: the notification stream
// remembers a message id for its duplicate window (contracts.DeliveryDuplicateWindow, 72 hours), and
// only in the incarnation that stored it. The pass reads run 70000 and stops before the publish.
//   - The stored answer is 71 hours old (outboxReplayWindow): the replay does not publish it,
//     deletes it, and ends the claim's lease 30 minutes after the store, so a pass reads run 70000
//     again.
//   - The notification stream is replaced: the same.
//   - The stored answer is 70 hours 59 minutes old (control): the replay publishes it, and the
//     claim stays for the day from its first store.
//
// The control: a replay that ignores the answer's age or the stream's replacement publishes it, and
// its claim stays for a day.
func TestAStoredAnswerTheBrokerMayHaveForgottenIsNotPublishedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		forget    func(rig *keyRig)
		published int
		reads     int
	}{
		{"stored 71 hours before", func(rig *keyRig) {
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '71 hours'`)
		}, 0, 2},
		{"stored before the notification stream was replaced", func(rig *keyRig) { rig.replaceStream(bus.Stream) }, 0, 2},
		{"stored 70 hours 59 minutes before", func(rig *keyRig) {
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '70 hours 59 minutes'`)
		}, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			rig.step.stopBeforePublish = func() bool { return true }
			rig.pass(nil)
			rig.step.stopBeforePublish = nil
			if n := rig.outboxRows(""); n != 1 {
				t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
			}
			row.forget(rig)
			published := 0
			rig.step.publishRefused = func(string) error {
				published++
				return nil
			}
			_, _ = rig.step.publishOutbox(t.Context())
			rig.step.publishRefused = nil
			if published != row.published {
				t.Fatalf("the replay published the stored answer %d times, want %d", published, row.published)
			}
			if n := rig.outboxRows(""); n != 0 {
				t.Fatalf("after the replay %d answers stay stored, want none", n)
			}
			if c, kept := rig.claim(70000, ""), row.published == 1; c.stored != kept {
				t.Fatalf("after the replay the claim is %+v; want it to name a stored answer: %t", c, kept)
			}
			rig.ageClaims(CIRepairClaimLease + time.Minute)
			rig.pass(nil)
			if reads := rig.reads("70000"); reads != row.reads {
				t.Errorf("once the plain lease passed run 70000 was read %d times in all, want %d", reads, row.reads)
			}
		})
	}
}

// A stored answer of a copy stream that was replaced is not published, and its claim is released:
// the answer's boundary names a sequence of the old incarnation. The pass reads run 70000 and stops
// before the publish; the copy stream is then replaced. The next pass publishes nothing, deletes the
// stored answer, releases its claim, and reads nothing in the new incarnation. The control: a replay
// that does not compare the answer's copy stream incarnation with the current one publishes it.
func TestAStoredAnswerOfAReplacedCopyStreamIsNotPublished(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.pass(nil)
	rig.step.stopBeforePublish = nil
	if n := rig.outboxRows(""); n != 1 {
		t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
	}
	rig.replaceStream(cievidence.CopiesStream)
	published := 0
	rig.step.publishRefused = func(string) error {
		published++
		return nil
	}
	rig.pass(nil)
	if published != 0 {
		t.Fatalf("after the copy stream was replaced the pass published %d stored answers, want none", published)
	}
	if n, c := rig.outboxRows(""), rig.claim(70000, ""); n != 0 || c.through != 0 {
		t.Errorf("the pass left %d stored answers and the claim %+v, want the answer deleted and its claim released", n, c)
	}
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("GitHub answered run 70000 %d times, want once: the new incarnation authorizes no read", reads)
	}
}

// A stored answer holds its claim for CIRepairStoredAnswerLease from the time it was first stored,
// written once and only for the claim's own generation.
//   - A repeated store of the same answer, 23 hours after the first, leaves the claim's end where the
//     first store put it, and stores no second row.
//   - A store under another generation leaves the claim's lease and its stored time as they were.
//
// The control: a store that counts the lease from its own time moves the claim's end 23 hours
// later; one that does not match the generation holds the other generation's claim for a day.
func TestAStoredAnswerLeaseCountsFromItsFirstStore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		other bool
	}{
		{"a repeated store", false},
		{"a store under another generation", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.step.stopBeforePublish = func() bool { return true }
			rig.pass(nil)
			rig.step.stopBeforePublish = nil
			if n := rig.outboxRows(""); n != 1 {
				t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
			}
			var answer []byte
			var boundary int64
			if err := rig.pool.QueryRow(ctx, `select answer, boundary from ci_repair_outbox`).Scan(&answer, &boundary); err != nil {
				t.Fatal(err)
			}
			var in contracts.RepairInput
			if err := json.Unmarshal(answer, &in); err != nil {
				t.Fatal(err)
			}
			c := rig.claim(70000, "")
			gen := c.gen
			if row.other {
				gen = c.gen + 1000
				rig.exec(`delete from ci_repair_outbox`)
				rig.exec(`update ci_receipt_repairs set answer_stored_at = null, claim_until = clock_timestamp() + interval '10 minutes'
					where claim_gen = $1`, c.gen)
			} else {
				rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '23 hours'`)
				rig.exec(`update ci_receipt_repairs set answer_stored_at = answer_stored_at - interval '23 hours',
					claim_until = claim_until - interval '23 hours' where claim_gen = $1`, c.gen)
			}
			var before time.Time
			if err := rig.pool.QueryRow(ctx, `select claim_until from ci_receipt_repairs where claim_gen = $1`, c.gen).Scan(&before); err != nil {
				t.Fatal(err)
			}
			d := receiptDebt{object: lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: keyRepo, HeadSHA: readerSHA, ID: 70000},
				epoch: rig.epoch, rawSeq: 1, receiptSeq: 1, delivery: "receipt-1"}
			if _, err := rig.step.storeAnswers(ctx, d, gen, boundary, contracts.GithubCIRepairSubject(keyAccount, "app"),
				[]contracts.RepairInput{in}, outboxKeep); err != nil {
				t.Fatalf("store the answer again: %v", err)
			}
			var after time.Time
			var stored bool
			if err := rig.pool.QueryRow(ctx, `select claim_until, answer_stored_at is not null from ci_receipt_repairs
				where claim_gen = $1`, c.gen).Scan(&after, &stored); err != nil {
				t.Fatal(err)
			}
			if !after.Equal(before) || stored != !row.other {
				t.Errorf("the second store moved the claim's end from %s to %s (names a stored answer: %t), want it where it was"+
					" (%t)", before, after, stored, !row.other)
			}
			if n := rig.outboxRows(""); n != 1 {
				t.Errorf("after the second store %d answers are stored, want 1", n)
			}
		})
	}
}

// A 404 whose process stopped before its publish costs no second read: its store holds the claim for
// a day, also while the broker refuses the stored answer's publish, and once the broker takes it a
// pass publishes the stored answer, ends reads of receipt-1's version (ci_receipt_ends, not_found)
// and releases the claim. The pass after the plain lease (CIRepairClaimLease) finds the broker
// refusing every publish, so its replay leaves the 404 stored and its loss scan meets receipt-1
// still owed. The control: a store that holds the claim only for a covering answer lets the claim
// lapse after the plain lease, and that pass reads run 70000 again.
func TestANotFoundAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.answerWith("70000", http.StatusNotFound)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.pass(nil)
	rig.step.stopBeforePublish = nil
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	refused := 0
	rig.step.publishRefused = func(string) error {
		refused++
		return errors.New("the broker refuses the publish")
	}
	rig.pass(nil)
	rig.step.publishRefused = nil
	if reads := rig.reads("70000"); reads != 1 || refused == 0 {
		t.Fatalf("with the plain lease past and the stored 404's publish refused %d times, run 70000 was read %d times in all,"+
			" want 1 read and the publish refused", refused, reads)
	}
	rig.exec(`update ci_repair_outbox set retry_at = clock_timestamp()`)
	rig.pass(nil)
	if reads := rig.reads("70000"); reads != 1 {
		t.Fatalf("once the broker took the stored 404, run 70000 was read %d times in all, want 1", reads)
	}
	if n := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'not_found'
		and ended_through > 0`); n != 1 || rig.storedAnswers() != 1 {
		t.Errorf("after the replay ci_receipt_ends holds %d not_found rows of run 70000 and the broker %d answers, want 1 of each",
			n, rig.storedAnswers())
	}
	if c := rig.claim(70000, ""); c.through != 0 {
		t.Errorf("after the replay of the 404 the claim is %+v, want it released", c)
	}
}

// The replay of a terminal answer ends reads of its receipt's version and releases only the claim of
// the answer's own generation. A 404 is stored and its publish stopped; the key's claim then moves
// to a newer generation, as a takeover does. The replay publishes the answer and records the end,
// and the newer claim stays live. The control: a release that does not match the generation ends
// the newer claim.
func TestAReplayedTerminalAnswerLeavesANewerClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	rig.answerWith("70000", http.StatusNotFound)
	rig.step.stopBeforePublish = func() bool { return true }
	rig.pass(nil)
	rig.step.stopBeforePublish = nil
	if n := rig.outboxRows(""); n != 1 {
		t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
	}
	rig.exec(`update ci_receipt_repairs set claim_gen = nextval('ci_receipt_claim_gen') where claim_through > 0`)
	newer := rig.claim(70000, "")
	if _, err := rig.step.publishOutbox(ctx); err != nil {
		t.Fatalf("replay the stored answer: %v", err)
	}
	if n := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'not_found'`); n != 1 ||
		rig.storedAnswers() != 1 {
		t.Fatalf("after the replay ci_receipt_ends holds %d not_found rows of run 70000 and the broker %d answers, want 1 of each",
			n, rig.storedAnswers())
	}
	if c := rig.claim(70000, ""); c != newer || !c.live {
		t.Errorf("the replay of the older generation's 404 changed the newer claim %+v to %+v, want it live as it was", newer, c)
	}
}

// A stored answer the hub stores without its body ends reads once a replay publishes it, as the read
// that publishes it does (too_large). The pass reads run 70000, whose answer is past the hub's
// payload, and stops before the publish; the plain lease passes, and the next pass publishes the
// answer without its body, ends reads of receipt-1's version and releases the claim. The control: a
// replay that keeps the claim of an answer the hub stored without its body reads nothing that day,
// and one that skips the claim effects of a publish leaves no end.
func TestAReplayedAnswerTheHubStoresWithoutItsBodyEndsReads(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	rig.github.padded = map[string]int{"70000": 20_000}
	capped := bustest.Client(t, rig.client.Connection().ConnectedUrl(),
		bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")), bus.WithMaxPayloadCap(8<<10))...)
	publisher := *rig.step.Publisher
	publisher.Bus = capped
	step := NewRepairStep(rig.pool, &publisher, nil)
	step.Rereads = rig.step.Rereads
	step.stopBeforePublish = func() bool { return true }
	rig.pass(step)
	step.stopBeforePublish = nil
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.pass(step)
	if reads := rig.reads("70000"); reads != 1 {
		t.Fatalf("with the plain lease past, the next pass left run 70000 read %d times in all, want 1", reads)
	}
	if n := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'too_large'
		and ended_through > 0`); n != 1 {
		t.Errorf("ci_receipt_ends holds %d too_large rows of run 70000, want 1", n)
	}
	if c := rig.claim(70000, ""); c.through != 0 {
		t.Errorf("after the replay the claim is %+v, want it released", c)
	}
}

// A replayed answer settles by the copy the broker kept, which the replay's own publish need not
// match where the two publishes meet different payload limits: the broker answers the replay as a
// duplicate of the message id it holds. Run 70000's answer is past an 8 KiB client's payload, and the
// pass that reads it stops right after the broker store (stopAfterStore).
//   - The 8 KiB client stored it without its body; the replay's client sends the body. The replay
//     ends reads of receipt-1's version (too_large) and releases the claim.
//   - A client without that limit stored it with its body; the replay's 8 KiB client sends none. The
//     replay records no end and keeps the claim, and the intake's apply of the stored answer covers
//     receipt-1.
//
// The control: a replay that settles by its own publish keeps the first claim for a day with no end,
// and records a false too_large end for the second.
func TestAReplayedAnswerSettlesByTheCopyTheBrokerKept(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		firstCapped bool
	}{
		{"stored without its body, replayed with it", true},
		{"stored with its body, replayed without it", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeyRig(t, 1)
			rig.github.padded = map[string]int{"70000": 20_000}
			client := bustest.Client(t, rig.client.Connection().ConnectedUrl(),
				bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")), bus.WithMaxPayloadCap(8<<10))...)
			publisher := *rig.step.Publisher
			publisher.Bus = client
			capped := NewRepairStep(rig.pool, &publisher, nil)
			capped.Rereads = rig.step.Rereads
			first, replay := rig.step, capped
			if row.firstCapped {
				first, replay = capped, rig.step
			}
			first.stopAfterStore = func() bool { return true }
			rig.pass(first)
			first.stopAfterStore = nil
			if n, stored := rig.outboxRows(""), rig.storedAnswers(); n != 1 || stored != 1 {
				t.Fatalf("the read that stopped after the broker store left %d stored answers and %d in the broker, want 1 of each",
					n, stored)
			}
			rig.pass(replay)
			ends := rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'too_large'
				and ended_through > 0`)
			c := rig.claim(70000, "")
			if row.firstCapped && (ends != 1 || c.through != 0) {
				t.Errorf("the replay of the answer the broker holds without its body left %d too_large ends and the claim %+v,"+
					" want 1 end and the claim released", ends, c)
			}
			if !row.firstCapped && (ends != 0 || c.through == 0) {
				t.Errorf("the replay of the answer the broker holds with its body left %d too_large ends and the claim %+v,"+
					" want no end and the claim kept", ends, c)
			}
			if n, reads := rig.outboxRows(""), rig.reads("70000"); n != 0 || reads != 1 {
				t.Errorf("after the replay %d answers stay stored and run 70000 was read %d times, want none and 1", n, reads)
			}
			if !row.firstCapped {
				rig.intake()
				if n := rig.uncovered("receipt-1"); n != 0 {
					t.Errorf("after the stored answer with its body applied receipt-1 is uncovered %d times, want 0", n)
				}
			}
		})
	}
}

// A store that fails publishes nothing and holds the claim no longer than its plain lease
// (CIRepairClaimLease). A check constraint on ci_receipt_repairs refuses a claim that names a stored
// answer, so the transaction of storeAnswers fails at its lease. The pass reads run 70000 once and
// logs the constraint's error; it stores no answer, the broker holds none, and the claim stays live
// with no stored answer. Once the constraint is gone and the plain lease has passed, a pass reads run
// 70000 again and publishes its answer. The control: a read that ignores the failed store logs
// nothing, and one that publishes before its store, or without it, puts an answer in the broker.
func TestAStoreThatFailsPublishesNothing(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	var logs bytes.Buffer
	rig.step.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	rig.exec(`alter table ci_receipt_repairs add constraint test_refuses_a_stored_answer
		check (answer_stored_at is null) not valid`)
	rig.pass(nil)
	if reads, stored, n := rig.reads("70000"), rig.storedAnswers(), rig.outboxRows(""); reads != 1 || stored != 0 || n != 0 {
		t.Fatalf("with the store refused the pass read run 70000 %d times, left %d answers in the broker and stored %d,"+
			" want 1 read and none published or stored", reads, stored, n)
	}
	if c := rig.claim(70000, ""); !c.live || c.stored {
		t.Fatalf("after the refused store the claim is %+v, want it live with no stored answer", c)
	}
	if !strings.Contains(logs.String(), "test_refuses_a_stored_answer") {
		t.Fatalf("the pass logged no error of the refused store; logs:\n%s", logs.String())
	}
	rig.exec(`alter table ci_receipt_repairs drop constraint test_refuses_a_stored_answer`)
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.pass(nil)
	if reads, stored := rig.reads("70000"), rig.storedAnswers(); reads != 2 || stored != 1 {
		t.Errorf("once the plain lease passed with the store taken, run 70000 was read %d times in all and the broker holds"+
			" %d answers, want 2 reads and the answer published", reads, stored)
	}
}

// A stored answer stays stored until every write its publish leads to has committed: a 404's end of
// reads (ci_receipt_ends) and then the release of its claim. The pass reads run 70000, which GitHub
// answers with 404, and stops before the publish; a check constraint then refuses one of the two
// writes, and a replay publishes the answer.
//   - The constraint refuses the end: no end is recorded.
//   - The constraint refuses the release: the end is recorded.
//
// Either way the answer stays stored, waiting with one failure, and its claim stays live. Once the
// constraint is gone and the retry wait has passed, a replay publishes it again, which the broker
// takes as a duplicate, records the end, releases the claim and deletes the answer. The control: a
// replay that deletes the answer whatever its writes did leaves no stored answer after the refused
// write, and a claim held for a day with its end or its release never written.
func TestAStoredAnswerStaysUntilEveryEffectOfItsPublishIsWritten(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, table, check string
		ends               int
	}{
		{"the end refused", "ci_receipt_ends", "ended_reason <> 'not_found'", 0},
		{"the release refused", "ci_receipt_repairs", "claim_through > 0", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.answerWith("70000", http.StatusNotFound)
			rig.step.stopBeforePublish = func() bool { return true }
			rig.pass(nil)
			rig.step.stopBeforePublish = nil
			if n := rig.outboxRows(""); n != 1 {
				t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
			}
			ends := func() int {
				return rig.count(`select count(*) from ci_receipt_ends where object_id = 70000 and ended_reason = 'not_found'
					and ended_through > 0`)
			}
			rig.exec(`alter table ` + row.table + ` add constraint test_refuses_a_write check (` + row.check + `) not valid`)
			_, _ = rig.step.publishOutbox(ctx)
			if n, stored, e := rig.outboxRows(`state = 'pending' and failures = 1`), rig.storedAnswers(), ends(); n != 1 ||
				stored != 1 || e != row.ends {
				t.Fatalf("after the replay whose write was refused %d answers wait with one failure, the broker holds %d and"+
					" ci_receipt_ends %d not_found rows, want 1 waiting, 1 in the broker and %d ends", n, stored, e, row.ends)
			}
			if c := rig.claim(70000, ""); !c.live {
				t.Fatalf("after the replay whose write was refused the claim is %+v, want it live", c)
			}
			rig.exec(`alter table ` + row.table + ` drop constraint test_refuses_a_write`)
			rig.exec(`update ci_repair_outbox set retry_at = clock_timestamp()`)
			if _, err := rig.step.publishOutbox(ctx); err != nil {
				t.Fatalf("replay the stored answer once its writes are taken: %v", err)
			}
			if n, stored, e, c := rig.outboxRows(""), rig.storedAnswers(), ends(), rig.claim(70000, ""); n != 0 || stored != 1 ||
				e != 1 || c.through != 0 {
				t.Errorf("after the second replay %d answers stay stored, the broker holds %d, ci_receipt_ends %d not_found rows"+
					" and the claim is %+v, want none stored, 1 in the broker, 1 end and the claim released", n, stored, e, c)
			}
		})
	}
}

// A replay whose publish lost the NATS connection ends the pass: the stored answers wait for the next
// pass as they are, and the pass sends no GitHub read. alpha's and beta's answers are stored, alpha's
// the older, and run 70000 is owed. alpha's publish loses the connection: the pass tries no other
// answer, records no failure, and reads nothing. The next pass, with the connection back, publishes
// both and reads run 70000. The control: a replay that counts the loss as a refused subject records a
// failure and publishes beta's; a pass that goes on to its reads after the loss reads run 70000.
func TestAReplayThatLostItsConnectionEndsThePass(t *testing.T) {
	t.Parallel()
	rig := newKeyRig(t, 1)
	alpha := rig.seedAnswer("alpha", 1)
	beta := rig.seedAnswer("beta", 2)
	rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '1 minute' where subject = $1`, alpha)
	var tried []string
	rig.step.publishRefused = func(subject string) error {
		tried = append(tried, subject)
		if subject == alpha {
			return fmt.Errorf("publish: %w", bus.ErrRequestLostWithConnection)
		}
		return nil
	}
	rig.pass(nil)
	if !slices.Equal(tried, []string{alpha}) || rig.answersOn(beta) != 0 {
		t.Fatalf("with alpha's publish losing the connection the pass tried %v and left %d of beta's answers in the broker,"+
			" want alpha's alone tried and beta's waiting", tried, rig.answersOn(beta))
	}
	if n := rig.outboxRows(`failures = 0 and retry_at <= clock_timestamp()`); n != 2 {
		t.Fatalf("after the lost connection %d stored answers wait as they were, with no failure, want both", n)
	}
	if reads := rig.reads("70000"); reads != 0 {
		t.Fatalf("the pass whose replay lost the connection read run 70000 %d times, want none", reads)
	}
	rig.step.publishRefused = nil
	rig.pass(nil)
	if a, b, n := rig.answersOn(alpha), rig.answersOn(beta), rig.outboxRows(""); a != 1 || b != 1 || n != 0 {
		t.Errorf("with the connection back the next pass left %d of alpha's answers and %d of beta's in the broker and %d"+
			" stored, want each published once and none stored", a, b, n)
	}
	if reads := rig.reads("70000"); reads != 1 {
		t.Errorf("with the connection back the next pass read run 70000 %d times, want once", reads)
	}
}

// A publish that succeeds starts the count of subjects failed in a row (outboxFailuresInARow) again.
// Five subjects' answers are stored in order, and the broker refuses the first, the second and the
// fourth: the replay tries all five in order and publishes the third's and the fifth's, and the three
// refused answers wait with one failure each. The control: a count that a success does not start
// again stops the replay at the fourth subject and leaves the fifth's unpublished.
func TestASuccessfulPublishStartsTheFailureCountAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	owners := []string{"one", "two", "three", "four", "five"}
	subjects := make([]string, len(owners))
	for i, owner := range owners {
		subjects[i] = rig.seedAnswer(owner, int64(i+1))
		rig.exec(`update ci_repair_outbox set stored_at = clock_timestamp() - $2::bigint * interval '1 minute'
			where subject = $1`, subjects[i], int64(len(owners)-i))
	}
	refused := map[string]bool{subjects[0]: true, subjects[1]: true, subjects[3]: true}
	var tried []string
	rig.step.publishRefused = func(subject string) error {
		tried = append(tried, subject)
		if refused[subject] {
			return errors.New("the broker refuses the subject")
		}
		return nil
	}
	_, _ = rig.step.publishOutbox(ctx)
	if !slices.Equal(tried, subjects) {
		t.Fatalf("the replay tried %v, want each of the five subjects once, in the order stored: %v", tried, subjects)
	}
	if third, fifth := rig.answersOn(subjects[2]), rig.answersOn(subjects[4]); third != 1 || fifth != 1 {
		t.Errorf("the broker holds %d of the third subject's answers and %d of the fifth's, want each published", third, fifth)
	}
	if n := rig.outboxRows(`failures = 1`); n != 3 {
		t.Errorf("%d stored answers wait with one failure, want the 3 refused", n)
	}
}

// A refused subject's answers wait twice as long after each failure, and at most outboxMostRetryWait
// (1 hour). One subject holds four stored answers: three whose retry wait has passed, after 0, 1 and
// 4 failures, and one that waits two more hours. The broker refuses the subject: the three wait 5, 10
// and 60 minutes (80, capped), and the fourth's wait and failures stay as they were. The control: a
// wait that does not double waits 5 minutes after one failure; one with no cap waits 80 minutes.
func TestARefusedSubjectWaitsLongerAfterEachFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newKeyRig(t, 1)
	for id := int64(1); id <= 4; id++ {
		rig.seedAnswer("alpha", id)
	}
	rig.exec(`update ci_repair_outbox set failures = case object_id when 2 then 1 when 3 then 4 else 0 end`)
	rig.exec(`update ci_repair_outbox set retry_at = clock_timestamp() + interval '2 hours' where object_id = 4`)
	refused := 0
	rig.step.publishRefused = func(string) error {
		refused++
		return errors.New("the broker refuses the subject")
	}
	_, _ = rig.step.publishOutbox(ctx)
	if refused != 1 {
		t.Fatalf("the replay tried the refused subject %d times, want once", refused)
	}
	for _, want := range []struct {
		id, failures int
		from, to     string
	}{
		{1, 1, "4 minutes", "6 minutes"},
		{2, 2, "9 minutes", "11 minutes"},
		{3, 5, "59 minutes", "61 minutes"},
		{4, 0, "1 hour 58 minutes", "2 hours"},
	} {
		if n := rig.outboxRows(fmt.Sprintf(`object_id = %d and failures = %d and retry_at between
			clock_timestamp() + interval '%s' and clock_timestamp() + interval '%s'`, want.id, want.failures, want.from,
			want.to)); n != 1 {
			t.Errorf("stored answer %d does not wait between %s and %s with %d failures", want.id, want.from, want.to,
				want.failures)
		}
	}
}

// Retiring a stored answer the replay may not publish touches only the claim of the answer's own
// generation. A pass reads run 70000 and stops before the publish; the key's claim then moves to a
// newer generation that names no stored answer, as a takeover does.
//   - The stored answer is 72 hours old: the replay drops it, and the newer claim's lease stays.
//   - The copy stream is replaced: the replay drops it, and the newer claim stays held.
//
// The control: a retirement that does not match the generation ends the newer claim's lease 30
// minutes after the old store, or releases it.
func TestRetiringAStoredAnswerLeavesANewerClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		retire func(rig *keyRig)
	}{
		{"stored 72 hours before", func(rig *keyRig) {
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '72 hours'`)
		}},
		{"of a replaced copy stream", func(rig *keyRig) { rig.replaceStream(cievidence.CopiesStream) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newKeyRig(t, 1)
			rig.step.stopBeforePublish = func() bool { return true }
			rig.pass(nil)
			rig.step.stopBeforePublish = nil
			if n := rig.outboxRows(""); n != 1 {
				t.Fatalf("the read that stopped before its publish stored %d answers, want 1", n)
			}
			rig.exec(`update ci_receipt_repairs set claim_gen = nextval('ci_receipt_claim_gen'), answer_stored_at = null,
				claim_until = clock_timestamp() + interval '10 minutes' where claim_through > 0`)
			newer := rig.claim(70000, "")
			row.retire(rig)
			published := 0
			rig.step.publishRefused = func(string) error {
				published++
				return nil
			}
			if _, err := rig.step.publishOutbox(ctx); err != nil {
				t.Fatalf("replay the stored answers: %v", err)
			}
			if n := rig.outboxRows(""); published != 0 || n != 0 {
				t.Fatalf("the replay published %d answers and left %d stored, want the old answer dropped unpublished",
					published, n)
			}
			if c := rig.claim(70000, ""); c != newer || !c.live {
				t.Errorf("retiring the older generation's answer changed the newer claim %+v to %+v, want it live as it was",
					newer, c)
			}
		})
	}
}

// outboxRows counts the rows of ci_repair_outbox that hold where, or every row where where is "".
func (rig *keyRig) outboxRows(where string) int {
	rig.t.Helper()
	query := `select count(*) from ci_repair_outbox`
	if where != "" {
		query += ` where ` + where
	}
	return rig.count(query)
}

// seedAnswer stores, as storeAnswers does, a check run answer of id in owner's app repository with
// no claim of its own, and answers its subject.
func (rig *keyRig) seedAnswer(owner string, id int64) string {
	rig.t.Helper()
	ctx := rig.t.Context()
	in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: owner + "/app", ObjectID: id, Need: receiptNeed,
		HeadSHA: readerSHA, Reason: contracts.RepairOverdue, Boundary: 1, BoundaryEpoch: rig.epoch, ReadAt: time.Now(),
		Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)),
		ClaimGeneration: 1}
	answer, err := json.Marshal(in)
	if err != nil {
		rig.t.Fatal(err)
	}
	notifications, err := rig.client.NotificationStreamInfo(ctx)
	if err != nil {
		rig.t.Fatal(err)
	}
	subject := contracts.GithubCIRepairSubject(owner, "app")
	rig.exec(`insert into ci_repair_outbox (message_id, subject, answer, raw_stream, stream_epoch, repo, head_sha, head_key,
			kind, object_id, context, attempt, claim_gen, boundary, effect, notification_epoch)
		values ($1, $2, $3, $4, $5, $6, $7, '', $8, $9, '', 0, 1, 1, 'none', $10)`,
		contracts.RepairMessageID(in), subject, answer, cievidence.CopiesStream, rig.epoch, in.Repo, readerSHA, in.Kind, id,
		notifications.Epoch)
	return subject
}

// answersOn counts the messages the notification stream holds on subject.
func (rig *keyRig) answersOn(subject string) int {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		rig.t.Fatal(err)
	}
	n := 0
	for seq := max(info.State.FirstSeq, 1); seq <= info.State.LastSeq; seq++ {
		msg, err := rig.js.GetMsg(bus.Stream, seq)
		if err == nil && msg.Subject == subject {
			n++
		}
	}
	return n
}

// replaceStream deletes the stream name and adds it again with the same configuration, as an
// operator who replaces it does: the new incarnation holds no message and remembers no message id.
func (rig *keyRig) replaceStream(name string) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	info, err := rig.js.StreamInfo(name)
	if err != nil {
		t.Fatal(err)
	}
	before, err := rig.client.CIStreamInfo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.js.DeleteStream(name); err != nil {
		t.Fatal(err)
	}
	config := info.Config
	if _, err := rig.js.AddStream(&config); err != nil {
		t.Fatal(err)
	}
	after, err := rig.client.CIStreamInfo(ctx, name)
	if err != nil || after.Epoch == before.Epoch {
		t.Fatalf("the replaced stream %s has epoch %d, the old one %d (%v), want a new epoch", name, after.Epoch, before.Epoch, err)
	}
}
