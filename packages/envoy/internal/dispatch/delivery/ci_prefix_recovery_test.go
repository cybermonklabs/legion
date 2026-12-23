package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stepFExpiredTTL = "3s"

// stepF does not write a synthetic sequence checkpoint. An actual intake applies the
// anchor, commits its position and stops before any of the missed copies arrive.
type stepFRig struct {
	*repairRig
	sha    string
	origin time.Time
	floor  uint64
	epoch  int64
	lost   []uint64
}

func newStepFRig(t *testing.T, anchorTTL string) *stepFRig {
	t.Helper()
	r := &stepFRig{repairRig: newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true}), sha: repairSHA(121)}
	r.openHead(121, r.sha)
	_, stop := r.start()
	r.awaitBound()
	// A completed status at another, untracked head does not invent ordinary repair debt.
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	anchor := ciEnvelope(contracts.GithubStatusKind, "step-f-checkpoint", receiptStatusBody(repairSHA(120), "anchor", "success", at))
	anchor.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.success")
	r.floor = publishTTLRaw(t, r.repairRig, anchor, anchorTTL)
	r.awaitAckFloor(r.floor)
	stream := r.stream()
	p, ok := r.ciRig.position()
	if !ok || p.epoch != stream.Epoch || p.lastApplied != int64(r.floor) {
		t.Fatalf("real committed checkpoint: got %+v, want epoch %d seq %d", p, stream.Epoch, r.floor)
	}
	r.epoch = p.epoch
	r.origin = at
	stop()
	return r
}

func (r *stepFRig) stream() bus.NotificationStreamState {
	r.t.Helper()
	state, err := r.publisher.Bus.NotificationStreamInfo(r.t.Context())
	if err != nil || state.Now.IsZero() || state.Epoch == 0 {
		r.t.Fatalf("read stock broker position: %+v, %v", state, err)
	}
	return state
}

func (r *stepFRig) miss(kind, guid, body string) contracts.Envelope {
	r.t.Helper()
	raw := ciEnvelope(kind, guid, body)
	if kind == contracts.GithubStatusKind {
		raw.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.failure")
	}
	seq := publishTTLRaw(r.t, r.repairRig, raw, stepFExpiredTTL)
	r.lost = append(r.lost, seq)
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		r.t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptFor(contracts.GithubEnvelopeInput{
		Event: kind, Delivery: guid, Body: fields, EventID: raw.EventID, TraceID: raw.TraceID,
	}, seq)
	if err != nil {
		r.t.Fatal(err)
	}
	return receipt
}

func (r *stepFRig) receipt(msg contracts.Envelope) uint64 {
	r.t.Helper()
	return publishTTLItem(r.t, r.repairRig, msg, msg.DedupeKey, contracts.GitHubCIReceiptTTL.String())
}

func (r *stepFRig) expire(prefix bool) bus.NotificationStreamState {
	r.t.Helper()
	r.waitExpired()
	state := r.stream()
	lastLost := r.lost[len(r.lost)-1]
	if state.Epoch != r.epoch || (prefix && state.FirstSeq <= lastLost) || (!prefix && state.FirstSeq > r.floor+1) {
		r.t.Fatalf("real prefix proof=%t: checkpoint %d/%d, last expired copy %d, stream %+v", prefix, r.epoch, r.floor, lastLost, state)
	}
	return state
}

func (r *stepFRig) waitExpired() {
	r.t.Helper()
	if len(r.lost) == 0 {
		r.t.Fatal("no missed copies published")
	}
	for _, seq := range r.lost {
		testwait.Until(r.t, fmt.Sprintf("stock NATS to expire copy %d", seq), func() (error, bool) {
			_, err := r.js.GetMsg(bus.Stream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
	}
}

func (r *stepFRig) debts() (held, answered int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `select count(*), count(*) filter (where answered_through >= raw_seq)
		from ci_receipt_debts where repo = $1 and head_sha = $2`, repairRepo, r.sha).Scan(&held, &answered); err != nil {
		r.t.Fatal(err)
	}
	return held, answered
}

func (r *stepFRig) unknown(reason string) bool {
	if reason == "receipt_window_incomplete" {
		return r.coverageAlarms() != 0
	}
	for _, line := range strings.Split(r.stepLogs.String()+r.logs.String(), "\n") {
		if strings.Contains(line, "dispatch ci loss recovery: unknown") && strings.Contains(line, reason) {
			return true
		}
	}
	return false
}

func (r *stepFRig) coverageAlarms() int {
	count := 0
	for _, line := range strings.Split(r.stepLogs.String()+r.logs.String(), "\n") {
		var entry struct {
			Level   string `json:"level"`
			Message string `json:"msg"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Level == "ERROR" &&
			entry.Message == "dispatch ci intake: messages left the stream before Dispatch read them" &&
			entry.Reason == "receipt_window_incomplete" {
			count++
		}
	}
	return count
}

func (r *stepFRig) missedRun(id int64, guid string) contracts.Envelope {
	r.t.Helper()
	run := runSeed{id: id, suite: 70001, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	r.set(runRead(id), http.StatusOK, run.json())
	return r.miss(contracts.GithubCheckRun, guid, run.delivery("completed"))
}

func TestStepFPrefixRecoveryReadsCanonicalObjectsOnce(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	a := r.missedRun(71001, "step-f-first-copy")
	dup := r.missedRun(71001, "step-f-another-delivery")
	lateDup := r.missedRun(71001, "step-f-late-duplicate-receipt")
	var receipts []contracts.Envelope
	receipts = append(receipts, a, dup)
	var want []string
	want = append(want, runRead(71001))
	for _, attempt := range []int{1, 2} {
		w := attemptSeed{run: 71002, suite: 70002, attempt: attempt, sha: r.sha, status: "completed",
			conclusion: "success", started: r.origin, updated: r.origin}
		path := fmt.Sprintf("GET /repos/%s/actions/runs/71002/attempts/%d", repairRepo, attempt)
		r.set(path, http.StatusOK, w.json())
		want = append(want, path)
		receipts = append(receipts, r.miss(contracts.GithubWorkflowRun, fmt.Sprintf("step-f-attempt-%d", attempt), w.delivery("completed")))
	}
	for _, name := range []string{"ci/step-f-first", "ci/step-f-second"} {
		r.set("graphql "+name, http.StatusOK, fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":"FAILURE","createdAt":%q,"creator":null}}}}}}`, name, githubTime(r.origin)))
		want = append(want, "POST /graphql")
		receipts = append(receipts, r.miss(contracts.GithubStatusKind, "step-f-missing-"+name, receiptStatusBody(r.sha, name, "failure", r.origin)))
	}
	late := r.missedRun(71003, "step-f-late-new-receipt")
	var tail uint64
	for _, receipt := range receipts {
		tail = r.receipt(receipt)
	}
	r.expire(true)
	if held, _ := r.debts(); held != 0 {
		t.Fatalf("stopped receipt intake must be empty, found %d rows", held)
	}
	// Observe the proved prefix while the receipt intake is still behind. No read
	// or final empty coverage is allowed before the existing receipt lane catches up.
	r.step.Run(t.Context(), time.Now().Add(20*time.Second))
	if got := r.paths(); len(got) != 0 {
		t.Errorf("lagging receipt intake cannot authorize reads: got %v", got)
	}
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, answered := r.debts(); held != len(receipts) || answered != 0 {
		t.Fatalf("retained broker receipts must be committed and initially unread: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("proved prefix reads each canonical object, attempt and context exactly once: got %v, want %v", got, want)
	}
	var contexts []string
	for _, call := range r.readStatuses() {
		contexts = append(contexts, call.Context)
	}
	slices.Sort(contexts)
	if !slices.Equal(contexts, []string{"ci/step-f-first", "ci/step-f-second"}) {
		t.Errorf("status context reads: got %v", contexts)
	}
	if _, answered := r.debts(); answered != len(receipts) {
		var trace string
		if err := r.pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object(
			'delivery',delivery_guid,'kind',kind,'object',object_id,'attempt',attempt,'context',context,
			'raw_seq',raw_seq,'claimed_through',claimed_through,'answered_through',answered_through)
			order by raw_seq),'[]'::jsonb)::text from ci_receipt_debts where repo=$1 and head_sha=$2`,
			repairRepo, r.sha).Scan(&trace); err != nil {
			trace = err.Error()
		}
		pos, _ := r.ciRig.position()
		t.Errorf("exact read answers must apply through the receipt arbiter: answered %d of %d; committed seq %d; receipts %s",
			answered, len(receipts), pos.lastApplied, trace)
	}
	stop()
	// Only the second receipt batch now exists. A fresh step/process must retain the
	// proved range and the earlier claims, but make progress on the new identity.
	r.receipt(lateDup)
	tail = r.receipt(late)
	_, stop = r.start()
	defer stop()
	r.awaitAckFloor(tail)
	r.step = r.newStep()
	r.pass(r.stream().Now)
	r.pass(r.stream().Now)
	want = append(want, runRead(71003))
	slices.Sort(want)
	got = r.paths()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("late receipts: recover the new object, never repeat the earlier send across restart: got %v, want %v", got, want)
	}
}

func TestStepFInteriorHoleDoesNotAuthorizeRecovery(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, "2m")
	receipt := r.missedRun(72001, "step-f-interior")
	tail := r.receipt(receipt)
	state := r.expire(false)
	// The gap evidence must not masquerade as a FirstSeq trigger, or as clean.
	lost := r.lost[0]
	if _, err := r.pool.Exec(t.Context(), `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		values ($1, $2, $2, $3, $4)`, state.Epoch, int64(lost), r.origin, state.Now); err != nil {
		t.Fatal(err)
	}
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	if held, _ := r.debts(); held != 1 {
		t.Fatalf("interior receipt did not commit: %d", held)
	}
	// The legacy age-only rule would now read this copy; the broker never proved
	// checkpoint+1 below FirstSeq. The scheduler clock cannot change that fact.
	r.pass(state.Now.Add(13 * time.Hour))
	if got := r.paths(); len(got) != 0 {
		t.Errorf("retained checkpoint does not authorize an interior-hole read: got %v", got)
	}
	if !r.unknown("interior_gap_unproved") {
		t.Error("an interior gap with evidence must remain explicitly unknown, not clean")
	}
}

func TestStepFUnrelatedPrefixDoesNotInventCIWork(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	push := ciEnvelope("push", "step-f-unrelated-expired", `{}`)
	push.Topic = contracts.GithubSubject("octo-org", "octo-repo", "push.branch.unrelated")
	r.lost = append(r.lost, publishTTLRaw(t, r.repairRig, push, stepFExpiredTTL))
	anchor := ciEnvelope(contracts.GithubStatusKind, "step-f-unrelated-retained", receiptStatusBody(repairSHA(120), "anchor", "success", r.origin))
	anchor.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.success")
	tail := r.publish(anchor)
	r.expire(true)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	r.pass(r.stream().Now)
	logs := r.logs.String() + r.stepLogs.String()
	if got := r.paths(); len(got) != 0 || strings.Contains(logs, ciGapsLost) ||
		strings.Contains(logs, "dispatch ci loss recovery: unknown") {
		t.Errorf("a covered mixed-stream prefix with no CI receipt invents neither requests nor unknown: got %v", got)
	}
}

func TestStepFUnprovablePrefixReportsUnknown(t *testing.T) {
	for _, mode := range []string{"receipt_window_incomplete", "stream_identity_changed"} {
		t.Run(mode, func(t *testing.T) {
			r := newStepFRig(t, stepFExpiredTTL)
			if mode == "receipt_window_incomplete" {
				_, err := r.pool.Exec(t.Context(), `update ci_event_positions set last_applied_published_at = $1
					where durable = $2 and worker = 0`, r.stream().Now.Add(-25*time.Hour), bus.DispatchCIDurable)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if err := r.js.DeleteStream(bus.Stream); err != nil {
					t.Fatal(err)
				}
				r.makeStream()
				r.makeDurable()
				if state := r.stream(); state.Epoch == r.epoch {
					t.Fatal("expected a real replacement stream identity")
				}
			}
			tail := r.receipt(r.missedRun(73001, "step-f-unprovable-"+mode))
			if mode == "receipt_window_incomplete" {
				r.expire(true)
			} else {
				r.waitExpired()
			}
			_, stop := r.start()
			defer stop()
			r.awaitAckFloor(tail)
			r.pass(r.stream().Now)
			if got := r.paths(); len(got) != 0 {
				t.Errorf("unprovable %s cannot guess a GitHub read: got %v", mode, got)
			}
			if !r.unknown(mode) {
				t.Errorf("unprovable prefix must report explicit unknown: %s", mode)
			}
			if mode == "receipt_window_incomplete" {
				r.pass(r.stream().Now)
				if count := r.coverageAlarms(); count != 1 {
					t.Errorf("receipt-window-only unknown must page the existing gap alarm once: got %d", count)
				}
			}
		})
	}
}

func TestStepFReceiptCoverageLostWhileWaitingPagesOnce(t *testing.T) {
	r := newStepFRig(t, stepFExpiredTTL)
	tail := r.receipt(r.missedRun(73002, "step-f-coverage-lost-while-waiting"))
	state := r.expire(true)
	_, stop := r.start()
	defer stop()
	r.awaitAckFloor(tail)
	tag, err := r.pool.Exec(t.Context(), `update ci_loss_recovery set earliest_at=$1
		where stream_epoch=$2 and phase='waiting'`, state.Now.Add(-25*time.Hour), state.Epoch)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected one proved range still waiting for receipt coverage: %v (%v)", tag, err)
	}
	r.pass(r.stream().Now)
	r.step = r.newStep()
	r.pass(r.stream().Now)
	if got, count := r.paths(), r.coverageAlarms(); len(got) != 0 || count != 1 {
		t.Errorf("coverage lost after proof must page once across restart and never read: alarms=%d, reads=%v", count, got)
	}
}

func TestStepFLargePrefixResumesWithoutRetryingAClaim(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t, stepFExpiredTTL)
	// A duplicate-rich range exercises the receipt scan cap independently of
	// the smaller request cap. Claiming it must not read a duplicate.
	const distinct, duplicates, budget = 44, 90, 6
	var receipts []contracts.Envelope
	var want []string
	for i := range duplicates {
		receipts = append(receipts, r.missedRun(74000, fmt.Sprintf("step-f-large-dup-%d", i)))
	}
	for i := range distinct {
		id := int64(74000 + i)
		receipts = append(receipts, r.missedRun(id, fmt.Sprintf("step-f-large-%d", i)))
		want = append(want, runRead(id))
	}
	var tail uint64
	for _, receipt := range receipts {
		tail = r.receipt(receipt)
	}
	r.expire(true)
	_, stop := r.start()
	r.awaitAckFloor(tail)
	if held, _ := r.debts(); held != len(receipts) {
		t.Fatalf("large receipt intake checkpoint: got %d debts, want %d", held, len(receipts))
	}
	if _, err := r.publisher.GitHub.RepositoryToken(t.Context(), "octo-org", "octo-repo"); err != nil {
		t.Fatal(err)
	}
	var inFlight, peak atomic.Int32
	r.beforeAnswer = func(string) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for p := peak.Load(); p < n && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		// Hold the stand-in's response long enough for concurrent requests to overlap.
		release := time.NewTimer(10 * time.Millisecond)
		defer release.Stop()
		select {
		case <-release.C:
		case <-t.Context().Done():
		}
	}
	r.step.ReadsPerPass = budget
	r.pass(r.stream().Now)
	first := len(r.paths())
	if first < 1 || first > budget {
		t.Errorf("large prefix must make nonempty progress within request cap: first pass sent %d, want 1..%d", first, budget)
	}
	stop()
	_, stop = r.start()
	defer stop()
	r.step = r.newStep()
	r.step.ReadsPerPass = budget
	for range 2*distinct/budget + 5 {
		before := len(r.paths())
		r.pass(r.stream().Now)
		after := len(r.paths())
		if after-before > budget {
			t.Errorf("restarted pass sent %d reads, above budget %d", after-before, budget)
		}
		if after >= distinct {
			break
		}
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) || peak.Load() != 1 {
		t.Errorf("bounded recovery must resume durably and send each identity once, one at a time: reads %v, peak %d", got, peak.Load())
	}
	var nonemptyBoundedScan bool
	for _, line := range strings.Split(r.stepLogs.String(), "\n") {
		var entry struct {
			Message string `json:"msg"`
			Scanned int    `json:"scanned"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Message != "dispatch ci loss recovery: scan" {
			continue
		}
		if entry.Scanned > 128 {
			t.Errorf("receipt scan exceeded the 128-row cap: %d", entry.Scanned)
		}
		nonemptyBoundedScan = nonemptyBoundedScan || entry.Scanned > 0 && entry.Scanned < len(receipts)
	}
	if !nonemptyBoundedScan {
		t.Error("large prefix did not report a nonempty bounded receipt scan")
	}
}

func TestStepFUnusableObjectAnswersRemainUnread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"denied", http.StatusForbidden, `{"message":"not authorized"}`},
		{"rate_limited", http.StatusTooManyRequests, `{"message":"rate limit exceeded"}`},
		{"ambiguous_200", http.StatusOK, `{"id":99999,"status":"completed"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStepFRig(t, stepFExpiredTTL)
			tail := r.receipt(r.missedRun(75001, "step-f-unread-"+tc.name))
			r.set(runRead(75001), tc.status, tc.body)
			r.expire(true)
			_, stop := r.start()
			defer stop()
			r.awaitAckFloor(tail)
			r.pass(r.stream().Now)
			r.step = r.newStep()
			r.pass(r.stream().Now)
			if got := r.paths(); !slices.Equal(got, []string{runRead(75001)}) {
				t.Errorf("unusable %s answer needs exactly one actual object send, without replay on ambiguity: got %v", tc.name, got)
			}
			if held, answered := r.debts(); held != 1 || answered != 0 || !hasReceiptGap(r.head(r.sha), "") {
				t.Errorf("unusable %s must stay explicitly unread: held=%d answered=%d", tc.name, held, answered)
			}
		})
	}
}
