//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// One stored answer the broker keeps refusing does not hold back the others. acme's and beta's
// objects are read and each read stops before its publish; acme's stored answer is the older. The
// next pass's publish of acme's answer is refused, as every later one would be: the pass goes on
// and publishes beta's. The pass after it, inside acme's retry wait, does not try acme's again.
// The control: a replay that returns at its first refused row leaves beta's answer unpublished.
func TestAStoredAnswerTheBrokerRefusesDoesNotHoldBackTheOthers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: reset}
	beta := &budgetAccount{name: "beta", id: 102, objects: 1, used: 1, reset: reset}
	rig := newBudgetRig(t, budgetSetup{}, acme, beta)
	rig.seen(acme)
	rig.seen(beta)
	rig.step.ReadPace = time.Millisecond
	rig.step.stopBeforePublish = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.step.stopBeforePublish = nil
	if rows := rig.outboxRows(""); rows != 2 || rig.storedAnswers(acme.name) != 0 || rig.storedAnswers(beta.name) != 0 {
		t.Fatalf("the first pass left %d stored answers and the broker holds %d of acme's and %d of beta's, want two"+
			" stored and none in the broker", rows, rig.storedAnswers(acme.name), rig.storedAnswers(beta.name))
	}
	rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '1 minute' where repo = 'acme/app'`)
	refused := 0
	acmeSubject := contracts.GithubCIRepairSubject(acme.name, "app")
	rig.step.publishRefused = func(subject string) error {
		if subject != acmeSubject {
			return nil
		}
		refused++
		return errors.New("the broker refuses acme's repair subject")
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if refused != 1 || rig.storedAnswers(beta.name) != 1 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("with acme's older answer refused %d times the pass left %d of beta's answers and %d of acme's in the"+
			" broker, want acme's refused once and beta's published", refused, rig.storedAnswers(beta.name),
			rig.storedAnswers(acme.name))
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if refused != 1 {
		t.Errorf("the pass inside acme's retry wait tried its refused publish again: %d refusals in all, want 1", refused)
	}
	if reads := rig.github.reads(); reads["70000"] != 1 || reads["70001"] != 1 {
		t.Errorf("GitHub answered the objects %v times, want each once", reads)
	}
}

// Stored answers the broker refuses hold back no other repository's answer past one pass. Each read
// stops before its publish, and the refused repositories' answers are the older.
//   - acme's three answers are refused: the pass tries one of them, its other two wait with it, and
//     the pass publishes delta's.
//   - acme's, beta's and gamma's answers are refused: the pass stops after three refusals in a row,
//     as when the broker refuses every publish, and delta's waits; once the refused answers' retry
//     waits pass, the next pass publishes delta's first, as its publish never failed.
//
// The control: a replay that tries each refused answer in turn stops at acme's third and leaves
// delta's unpublished; one that takes the oldest answers first, whatever their failures, tries the
// three refused repositories again on the pass after their waits and leaves delta's unpublished.
func TestRefusedStoredAnswersHoldBackNoOtherRepositoryPastAPass(t *testing.T) {
	t.Parallel()
	type refusedAccount struct {
		name    string
		objects int
	}
	for _, row := range []struct {
		name    string
		refused []refusedAccount
		passes  int
	}{
		{"one repository's three answers", []refusedAccount{{"acme", 3}}, 1},
		{"three repositories' answers", []refusedAccount{{"acme", 1}, {"beta", 1}, {"gamma", 1}}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
			var accounts []*budgetAccount
			refused, stored := map[string]bool{}, 1
			for i, a := range row.refused {
				accounts = append(accounts, &budgetAccount{name: a.name, id: int64(101 + i), objects: a.objects, used: 1, reset: reset})
				refused[contracts.GithubCIRepairSubject(a.name, "app")] = true
				stored += a.objects
			}
			delta := &budgetAccount{name: "delta", id: 109, objects: 1, used: 1, reset: reset}
			accounts = append(accounts, delta)
			rig := newBudgetRig(t, budgetSetup{}, accounts...)
			for _, a := range accounts {
				rig.seen(a)
			}
			rig.step.ReadPace = time.Millisecond
			rig.step.stopBeforePublish = func() bool { return true }
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			rig.step.stopBeforePublish = nil
			if rows := rig.outboxRows(""); rows != stored {
				t.Fatalf("the first pass left %d stored answers, want %d", rows, stored)
			}
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '1 minute' where repo <> 'delta/app'`)
			tried := map[string]int{}
			rig.step.publishRefused = func(subject string) error {
				if !refused[subject] {
					return nil
				}
				tried[subject]++
				return errors.New("the broker refuses the subject")
			}
			for pass := range row.passes {
				if pass > 0 {
					rig.exec(`update ci_repair_outbox set retry_at = now()`)
				}
				clear(tried)
				rig.step.Run(ctx, time.Now().Add(reconcileInterval))
				for subject, n := range tried {
					if n != 1 {
						t.Fatalf("pass %d tried the refused subject %s %d times, want once: its other answers wait with it",
							pass+1, subject, n)
					}
				}
			}
			if n := rig.storedAnswers(delta.name); n != 1 {
				t.Fatalf("after %d passes the broker holds %d of delta's answers, want its one answer published", row.passes, n)
			}
		})
	}
}

// A stored answer that does not decode is set aside: no later pass selects it again, so such rows
// cannot fill a pass's batch, and its claim gets back a lease from when it was stored, so its object
// is read once more once the lease lapses. acme's object is read and the read stops before its
// publish; the stored answer is then overwritten with bytes that are no JSON. The next pass logs it
// at ERROR once, and the pass after that does not log it again; with the claim 31 minutes old a pass
// reads the object again. The control: a replay that keeps an undecodable row in its selection logs
// it on every pass, and its claim, at 'infinity', never lets the object be read again.
func TestAStoredAnswerThatDoesNotDecodeIsSetAside(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.stopBeforePublish = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.step.stopBeforePublish = nil
	rig.exec(`update ci_repair_outbox set answer = convert_to('not json', 'UTF8')`)
	logged := func() int {
		return strings.Count(rig.logs.Lines(`a stored answer does not decode`), "\n")
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if logged() != 1 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("the pass after the answer was overwritten logged it %d times and left %d answers in the broker, want"+
			" one ERROR line and none published", logged(), rig.storedAnswers(acme.name))
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if logged() != 1 {
		t.Fatalf("the next pass selected the undecodable answer again: %d ERROR lines in all, want 1", logged())
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.storedAnswers(acme.name) != 1 {
		t.Errorf("with the claim 31 minutes old the object was read %d times in all and the broker holds %d answers,"+
			" want the second read and its answer", reads, rig.storedAnswers(acme.name))
	}
}

// A stored answer the broker may have forgotten is not published again: the notification stream
// remembers a message id for its duplicate window (contracts.DeliveryDuplicateWindow, 72 hours), and
// only in the incarnation that stored it. acme's object is read, the broker stores the answer, and
// the process stops before it records the store. In the first case the stored row is then 72 hours
// old: the next pass does not publish it and gives its claim back a lease from when it was stored,
// and the claim, lapsed, stays, as the stream still holds the answer, so the object is read once. In
// the second the notification stream is replaced: the next pass does not publish the answer into
// the new stream, and the claim, with a lease again, is released once it lapses, as the new stream
// holds no answer, and the object read again. The control: a replay that ignores the row's age and
// the stream's replacement publishes it again.
func TestAStoredAnswerTheBrokerMayHaveForgottenIsNotPublishedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		forget   func(rig *budgetRig)
		replaced bool
	}{
		{"the row is 72 hours old", func(rig *budgetRig) {
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '72 hours'`)
		}, false},
		{"the notification stream was replaced", func(rig *budgetRig) { rig.replaceStream(bus.Stream) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.seen(acme)
			rig.step.ReadPace = time.Millisecond
			rig.step.stopAfterStore = func() bool { return true }
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			rig.step.stopAfterStore = nil
			if rows := rig.outboxRows(""); rows != 1 || rig.storedAnswers(acme.name) != 1 {
				t.Fatalf("the first pass left %d stored answers and %d in the broker, want one of each", rows,
					rig.storedAnswers(acme.name))
			}
			row.forget(rig)
			published := 0
			rig.step.publishRefused = func(string) error {
				published++
				return nil
			}
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			if published != 0 || row.replaced && rig.storedAnswers(acme.name) != 0 {
				t.Fatalf("the next pass published the stored answer %d times and the broker holds %d answers, want none"+
					" published: the broker may have forgotten its id", published, rig.storedAnswers(acme.name))
			}
			if rows := rig.outboxRows(""); rows != 0 {
				t.Fatalf("after the pass %d answers stay stored to publish, want none", rows)
			}
			want := 1
			if row.replaced {
				rig.ageClaims(CIRepairClaimLease + time.Minute)
				rig.step.Run(ctx, time.Now().Add(reconcileInterval))
				want = 2
			}
			if reads := rig.github.reads()["70000"]; reads != want || rig.storedAnswers(acme.name) != 1 {
				t.Errorf("the object was read %d times in all and the broker holds %d answers, want %d reads and one answer",
					reads, rig.storedAnswers(acme.name), want)
			}
		})
	}
}

// A stored answer of a copy stream that was replaced is not published, and its claim is released:
// the answer's boundary names a sequence of the old incarnation, and the intake records the new
// one. acme's object is read and the read stops before its publish; the copy stream is then
// replaced. The next pass publishes nothing, deletes the stored answer and releases its claim, and
// reads nothing in the new incarnation. The control: a replay that does not compare the row's copy
// stream incarnation with the current one publishes the old answer.
func TestAStoredAnswerOfAReplacedCopyStreamIsNotPublished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.stopBeforePublish = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	rig.step.stopBeforePublish = nil
	if rows := rig.outboxRows(""); rows != 1 {
		t.Fatalf("the first pass left %d stored answers, want one", rows)
	}
	rig.replaceStream(cievidence.CopiesStream)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("after the copy stream was replaced the pass published %d answers, want none", rig.storedAnswers(acme.name))
	}
	var claimed int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where claimed_through > 0`).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if rows := rig.outboxRows(""); rows != 0 || claimed != 0 {
		t.Errorf("the pass left %d stored answers and %d claimed receipts, want the answer deleted and its claim released",
			rows, claimed)
	}
	if reads := rig.github.reads()["70000"]; reads != 1 {
		t.Errorf("GitHub answered the object %d times, want once: the new incarnation authorizes no read", reads)
	}
}

// An answered claim whose answer is neither stored to publish nor in the notification stream, and
// whose message the CI intake did not take, is released, so its receipt is owed again, and its
// object read once more; one whose answer the stream holds, or whose message the intake applied,
// stays. A pass looks for a published answer 30 minutes after its publish, and again every 30
// minutes while the stream holds it and the intake has not taken it. In each case acme's object is
// read first.
//   - The read stops before its publish and the stored row is lost: the next pass releases the
//     claim and reads the object again.
//   - The answer is published and the broker loses it before the intake applies it: the first pass
//     30 minutes after the publish releases the claim and reads the object again.
//   - The answer is published and the broker keeps it: the pass 30 minutes later finds it, and the
//     claim stays.
//   - The broker loses the answer after a pass found it: the next look, 30 minutes later, releases
//     the claim and reads the object again.
//   - The answer is published and its stored row lost, as a claim whose lease a pass ended on
//     finding its answer in the stream is: the next pass finds the answer and records it, and the
//     look 30 minutes later finds it again, so the claim stays. The look allows the clocks 1 µs of
//     skew, so the answer is older than that when the look starts: it looks from the claim's time.
//   - The same, and the stream then loses the answer: the look 30 minutes later releases the claim
//     and reads the object again.
//   - The answer is published and applied, and the stream loses it: no pass reads the object again.
//   - The broker stores the answer and the process stops before it records the publish; the intake
//     applies the message, the stored row ages past the replay window, and the stream loses the
//     answer: the claim stays, and no pass reads the object again.
//   - The broker stores the answer and the process stops before it records the publish, and the
//     stored answer then does not decode: a pass sets it aside, and the pass that finds the claim's
//     lease lapsed finds the answer in the stream and keeps the claim; once the stream loses the
//     answer, the next pass releases the claim and reads the object again.
//
// The control: a repair with no sweep of answered claims leaves the claim of a lost answer at
// 'infinity', and one that stops looking once it found an answer in the stream, or that counts a
// set-aside row as an answer, does so once the stream loses it: no pass reads the object again. One
// that releases a claim whose answer the stream holds, or whose message the intake applied, or that
// looks for the answer of a claim with no row from the time of its look, reads the object again.
func TestAnAnsweredClaimWhoseAnswerIsNowhereIsReleased(t *testing.T) {
	t.Parallel()
	pass := func(rig *budgetRig) { rig.step.Run(rig.t.Context(), time.Now().Add(reconcileInterval)) }
	later := func(rig *budgetRig) {
		rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '31 minutes',
			retry_at = retry_at - interval '31 minutes'`)
	}
	applied := func(rig *budgetRig) {
		if n := rig.outboxRows(""); n != 1 {
			rig.t.Fatalf("%d stored answers before the intake applies the answer, want one", n)
		}
		rig.exec(`insert into applied_deliveries (delivery_id, effect) select message_id, 'ci_check_run' from ci_repair_outbox`)
	}
	stopBeforePublish := func(rig *budgetRig) { rig.step.stopBeforePublish = func() bool { return true } }
	stopAfterStore := func(rig *budgetRig) { rig.step.stopAfterStore = func() bool { return true } }
	smallSkew := func(rig *budgetRig) { rig.step.AnswerClockSkew = time.Microsecond }
	for _, row := range []struct {
		name    string
		first   func(rig *budgetRig)
		between func(rig *budgetRig)
		reads   int
	}{
		{"the stored row is lost before the publish", stopBeforePublish, func(rig *budgetRig) {
			rig.exec(`delete from ci_repair_outbox`)
		}, 2},
		{"the broker loses the published answer", nil, func(rig *budgetRig) {
			rig.purgeAnswers("acme")
			later(rig)
		}, 2},
		{"the broker keeps the published answer", nil, later, 1},
		{"the broker loses the answer after a pass found it", nil, func(rig *budgetRig) {
			later(rig)
			pass(rig)
			rig.purgeAnswers("acme")
			later(rig)
		}, 2},
		{"the stored row of a published answer is lost", smallSkew, func(rig *budgetRig) {
			rig.exec(`delete from ci_repair_outbox`)
			pass(rig)
			later(rig)
		}, 1},
		{"the stored row of a published answer is lost and the stream loses the answer", nil, func(rig *budgetRig) {
			rig.exec(`delete from ci_repair_outbox`)
			pass(rig)
			rig.purgeAnswers("acme")
			later(rig)
		}, 2},
		{"the published answer is applied", nil, func(rig *budgetRig) {
			applied(rig)
			rig.purgeAnswers("acme")
			later(rig)
		}, 1},
		{"the intake applies an answer whose publish was not recorded", stopAfterStore, func(rig *budgetRig) {
			applied(rig)
			rig.purgeAnswers("acme")
			rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '72 hours'`)
		}, 1},
		{"a set-aside answer the broker stored is lost", stopAfterStore, func(rig *budgetRig) {
			rig.exec(`update ci_repair_outbox set answer = convert_to('not json', 'UTF8')`)
			pass(rig)
			rig.ageClaims(CIRepairClaimLease + time.Minute)
			pass(rig)
			if reads := rig.github.reads()["70000"]; reads != 1 {
				rig.t.Fatalf("with the answer in the stream the passes read the object %d times in all, want once", reads)
			}
			rig.purgeAnswers("acme")
		}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
			rig := newBudgetRig(t, budgetSetup{}, acme)
			rig.seen(acme)
			rig.step.ReadPace = time.Millisecond
			if row.first != nil {
				row.first(rig)
			}
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			rig.step.stopBeforePublish, rig.step.stopAfterStore = nil, nil
			if reads := rig.github.reads()["70000"]; reads != 1 {
				t.Fatalf("the first pass read the object %d times, want once", reads)
			}
			row.between(rig)
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			if reads := rig.github.reads()["70000"]; reads != row.reads {
				t.Fatalf("the next pass left the object read %d times in all, want %d", reads, row.reads)
			}
			rig.step.Run(ctx, time.Now().Add(reconcileInterval))
			if reads := rig.github.reads()["70000"]; reads != row.reads {
				t.Errorf("the pass after it left the object read %d times in all, want %d", reads, row.reads)
			}
		})
	}
}

// An answered claim the outbox releases behind its range's cursor is read in that pass: the release
// moves the cursor back to the released receipt and gives the range the first turn, as the release
// of a lapsed claim does. acme's 15 objects are one range, and a pass may read 5. The first pass
// reads and publishes the first objects, so the range's cursor is past them with receipts still
// owed. The broker then loses the published answers, and 31 minutes later the next pass's looks
// find none of them: it releases their claims and reads the first object again. The control: a
// release that leaves the cursor where it was reads later objects in that pass, and the first only
// once the range comes round.
func TestAnAnsweredClaimReleasedBehindTheCursorIsReadInThatPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig, acme := newLeaseRig(t, 15)
	rig.step.ReadsPerPass = 5
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	published := rig.outboxRows("state = 'published'")
	if reads := rig.github.reads()["70000"]; reads != 1 || published == 0 || rig.owed(acme.name, 0) == 0 {
		t.Fatalf("the first pass read the first object %d times, published %d answers and left %d receipts owed, want the"+
			" first object read and published and some owed, so the cursor is past it", reads, published, rig.owed(acme.name, 0))
	}
	rig.purgeAnswers(acme.name)
	rig.exec(`update ci_repair_outbox set stored_at = stored_at - interval '31 minutes',
		retry_at = retry_at - interval '31 minutes'`)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 {
		t.Errorf("the pass that released the first object's answered claim read it %d times in all, want twice: its"+
			" released receipt is behind the range's cursor", reads)
	}
}

// outboxRows counts the rows of ci_repair_outbox that hold where, or every row where where is "".
func (rig *budgetRig) outboxRows(where string) int {
	rig.t.Helper()
	query := `select count(*) from ci_repair_outbox`
	if where != "" {
		query += ` where ` + where
	}
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), query).Scan(&n); err != nil {
		rig.t.Fatalf("count the stored answers: %v", err)
	}
	return n
}

func (rig *budgetRig) exec(sql string) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), sql); err != nil {
		rig.t.Fatalf("%s: %v", sql, err)
	}
}

// replaceStream deletes the stream name and adds it again with the same configuration, as an
// operator who replaces it does: the new incarnation holds no message and remembers no message id.
func (rig *budgetRig) replaceStream(name string) {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(name)
	if err != nil {
		t.Fatal(err)
	}
	before, err := rig.step.Publisher.Bus.CIStreamInfo(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(name); err != nil {
		t.Fatal(err)
	}
	config := info.Config
	if _, err := js.AddStream(&config); err != nil {
		t.Fatal(err)
	}
	after, err := rig.step.Publisher.Bus.CIStreamInfo(ctx, name)
	if err != nil || after.Epoch == before.Epoch {
		t.Fatalf("the replaced stream %s has epoch %d, the old one %d (%v), want a new epoch", name, after.Epoch, before.Epoch, err)
	}
}

// purgeAnswers removes from the notification stream every repair answer of account's app
// repository, as a broker that lost them would.
func (rig *budgetRig) purgeAnswers(account string) {
	rig.t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		rig.t.Fatal(err)
	}
	if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.GithubCIRepairSubject(account, "app")}); err != nil {
		rig.t.Fatal(err)
	}
	if n := rig.storedAnswers(account); n != 0 {
		rig.t.Fatalf("after the purge the stream holds %d of %s's answers, want none", n, account)
	}
}
