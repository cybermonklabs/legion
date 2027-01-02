//go:build testhooks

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

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const stepFPastReceiptWindow = contracts.GitHubCIReceiptTTL + time.Hour

type stepFRig struct {
	dedicatedRepairRig
	sha    string
	origin time.Time
	floor  uint64
	epoch  int64
	lost   []uint64
}

func newStepFRig(t *testing.T) *stepFRig {
	t.Helper()
	r := &stepFRig{dedicatedRepairRig: newDedicatedRepairRig(t), sha: repairSHA(121)}
	r.openHead(121, r.sha)
	stop := r.startDedicated()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	anchor := ciEnvelope(contracts.GithubStatusKind, "step-f-checkpoint", receiptStatusBody(repairSHA(120), "anchor", "success", at))
	anchor.Topic = ciCopySubjectOf(contracts.GithubStatusKind, "success")
	r.floor = r.publish(anchor)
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

func (r *stepFRig) stream() envoybustest.NotificationStreamState {
	r.t.Helper()
	state, err := r.publisher.Bus.CIStreamInfo(r.t.Context(), ciRigStream)
	if err != nil || state.Now.IsZero() || state.Epoch == 0 {
		r.t.Fatalf("read stock broker position: %+v, %v", state, err)
	}
	return state
}

func (r *stepFRig) miss(kind, guid, body string) contracts.Envelope {
	r.t.Helper()
	seq, receipt := r.copyWithReceipt(kind, guid, body)
	r.lost = append(r.lost, seq)
	return receipt
}

func (r *stepFRig) expire() envoybustest.NotificationStreamState {
	r.t.Helper()
	if len(r.lost) == 0 {
		r.t.Fatal("no missed copies published")
	}
	lastLost := r.lost[len(r.lost)-1]
	r.expireCopies(lastLost)
	state := r.stream()
	if state.Epoch != r.epoch || state.FirstSeq <= lastLost {
		r.t.Fatalf("real prefix proof: checkpoint %d/%d, last expired copy %d, stream %+v", r.epoch, r.floor, lastLost, state)
	}
	return state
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
	return r.missedRunAt(r.sha, id, guid)
}

func (r *stepFRig) answers() []string {
	r.t.Helper()
	var objects []string
	for _, message := range r.repairMessages() {
		data, err := json.Marshal(message)
		if err != nil {
			r.t.Fatal(err)
		}
		var answer contracts.CIRepair
		if err := json.Unmarshal(data, &answer); err != nil {
			r.t.Fatal(err)
		}
		objects = append(objects, answerOf(answer.Kind, answer.ObjectID, answer.Attempt, answer.ObjectName))
	}
	slices.Sort(objects)
	return objects
}

func answerOf(kind string, id int64, attempt int, name string) string {
	switch kind {
	case contracts.GithubStatusKind:
		return kind + " " + name
	case contracts.GithubWorkflowRun:
		return fmt.Sprintf("%s %d attempt %d", kind, id, attempt)
	default:
		return fmt.Sprintf("%s %d", kind, id)
	}
}

func checkRunAnswers(ids ...int64) []string {
	var objects []string
	for _, id := range ids {
		objects = append(objects, answerOf(contracts.GithubCheckRun, id, 0, ""))
	}
	return objects
}

func (r *stepFRig) checkRunList() string {
	return fmt.Sprintf("GET /repos/%s/commits/%s/check-runs?filter=all&page=1&per_page=100", repairRepo, r.sha)
}

func (r *stepFRig) missedRunAt(sha string, id int64, guid string) contracts.Envelope {
	r.t.Helper()
	run := runSeed{id: id, suite: 70001, sha: sha, status: "completed", conclusion: "success", at: r.origin}
	r.set(runRead(id), http.StatusOK, run.json())
	return r.miss(contracts.GithubCheckRun, guid, run.delivery("completed"))
}

func TestDedicatedCICopyOutageReadsEachMissedObjectOnce(t *testing.T) {
	t.Parallel()
	r := newDedicatedRepairRig(t)
	sha := repairSHA(121)
	r.openHead(121, sha)
	const prior, missed = 71000, 71001
	at := time.Now().UTC().Truncate(time.Second)
	put := func(item contracts.Envelope, expected string) *natsgo.PubAck {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := r.js.Publish(item.Topic, data)
		if err != nil || ack.Stream != expected {
			t.Fatalf("publish %s: %+v, %v", item.Topic, ack, err)
		}
		return ack
	}
	copies := func(eventID string, objectID int64) (contracts.GithubEnvelopeInput, contracts.Envelope, uint64) {
		t.Helper()
		seed := runSeed{id: objectID, suite: 70001, sha: sha, status: "completed", conclusion: "success", at: at}
		body := seed.delivery("completed")
		input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: eventID, EventID: eventID, TraceID: eventID}
		if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
			t.Fatal(err)
		}
		item, ok := contracts.GithubCICopy(input, []byte(body))
		if !ok {
			t.Fatal("reserve a copy: the signed event fixture did not yield one")
		}
		item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
		return input, item, put(item, cievidence.CopiesStream).Sequence
	}
	stop := r.startDedicated()
	_, _, floor := copies("last-applied-before-outage", prior)
	r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, floor)
	stop()
	epoch := r.copyEpoch()
	var lastCopy, lastReceipt uint64
	// Each attempt stores what the listener stores: the receipt that names a lower bound of the
	// copy's sequence, the copy, and the receipt that names the sequence the broker acknowledged. The
	// lower bound alone proves no copy, so the repair reads only by the second receipt.
	for _, delivery := range []string{"missed-before-reconnect", "missed-before-reconnect-redelivery"} {
		input, raw, seq := copies(delivery, missed)
		lastCopy = seq
		for _, receipt := range []func(contracts.GithubEnvelopeInput, uint64, int64) (contracts.Envelope, error){
			contracts.GitHubCIReceiptFirstForCopy, contracts.GitHubCIAcceptedCopy,
		} {
			item, err := receipt(input, seq, epoch)
			if err != nil {
				t.Fatal(err)
			}
			lastReceipt = put(contracts.GitHubCIReceiptForDispatch(raw, item), cievidence.ReceiptsStream).Sequence
		}
	}
	seed := runSeed{id: missed, suite: 70001, sha: sha, status: "completed", conclusion: "success", at: at}
	r.set(runRead(missed), http.StatusOK, seed.json())
	r.expireCopies(lastCopy)
	if got := r.paths(); len(got) != 0 {
		t.Fatalf("stopped intake spent a read: %v", got)
	}
	stop = r.startDedicated()
	defer stop()
	r.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, lastReceipt)
	r.repairUntilRead()
	answer, err := r.js.GetLastMsg(testnatsstream.NotificationsStream, contracts.GithubCIRepairSubject("octo-org", "octo-repo"))
	if err != nil {
		t.Fatalf("repair must publish on the notification stream: %v", err)
	}
	r.awaitFloor(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, answer.Sequence)
	var answered int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where raw_stream=$1
		and stream_epoch=$2 and head_sha=$3 and answered_through >= raw_seq`, cievidence.CopiesStream, epoch, sha).Scan(&answered); err != nil || answered != 2 {
		t.Fatalf("the notification repair should settle both receipts: %d, %v", answered, err)
	}
	for range 3 {
		r.runRepair()
	}
	if got := r.paths(); !slices.Equal(got, []string{runRead(missed)}) {
		t.Fatalf("two retained receipts for the same lost object made reads %v, want one %s", got, runRead(missed))
	}
}

func TestStepFPrefixRecoveryReadsCanonicalObjectsOnce(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	a := r.missedRun(71001, "step-f-first-copy")
	dup := r.missedRun(71001, "step-f-another-delivery")
	lateDup := r.missedRun(71001, "step-f-late-duplicate-receipt")
	var receipts []contracts.Envelope
	receipts = append(receipts, a, dup)
	want, wantAnswers := []string{runRead(71001), "POST /graphql"}, checkRunAnswers(71001)
	for _, attempt := range []int{1, 2} {
		w := attemptSeed{run: 71002, suite: 70002, attempt: attempt, sha: r.sha, status: "completed",
			conclusion: "success", started: r.origin, updated: r.origin}
		path := fmt.Sprintf("GET /repos/%s/actions/runs/71002/attempts/%d", repairRepo, attempt)
		r.set(path, http.StatusOK, w.json())
		want = append(want, path)
		wantAnswers = append(wantAnswers, answerOf(contracts.GithubWorkflowRun, 71002, attempt, ""))
		receipts = append(receipts, r.miss(contracts.GithubWorkflowRun, fmt.Sprintf("step-f-attempt-%d", attempt), w.delivery("completed")))
	}
	for _, name := range []string{"ci/step-f-first", "ci/step-f-second"} {
		r.set("graphql "+name, http.StatusOK, fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":"FAILURE","createdAt":%q,"creator":null}}}}}}`, name, githubTime(r.origin)))
		wantAnswers = append(wantAnswers, answerOf(contracts.GithubStatusKind, 0, 0, name))
		receipts = append(receipts, r.miss(contracts.GithubStatusKind, "step-f-missing-"+name, receiptStatusBody(r.sha, name, "failure", r.origin)))
	}
	late := r.missedRun(71003, "step-f-late-new-receipt")
	var tail uint64
	for _, receipt := range receipts {
		tail = r.publishReceipt(receipt)
	}
	r.expire()
	if held, _ := r.debts(); held != 0 {
		t.Fatalf("stopped receipt intake must be empty, found %d rows", held)
	}
	r.step.Run(t.Context(), time.Now().Add(20*time.Second))
	if got := r.paths(); len(got) != 0 {
		t.Errorf("lagging receipt intake cannot authorize reads: got %v", got)
	}
	stop := r.startDedicated()
	r.awaitReceipts(tail)
	if held, answered := r.debts(); held != len(receipts) || answered != 0 {
		t.Fatalf("retained broker receipts must be committed and initially unread: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("proved prefix reads each canonical object and attempt once and both contexts with one query: got %v, want %v", got, want)
	}
	slices.Sort(wantAnswers)
	if got := r.answers(); !slices.Equal(got, wantAnswers) {
		t.Errorf("proved prefix answers each canonical object, attempt and context exactly once: got %v, want %v", got, wantAnswers)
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
	r.publishReceipt(lateDup)
	tail = r.publishReceipt(late)
	defer r.startDedicated()()
	r.awaitReceipts(tail)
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
	wantAnswers = append(wantAnswers, checkRunAnswers(71003)...)
	slices.Sort(wantAnswers)
	if got := r.answers(); !slices.Equal(got, wantAnswers) {
		t.Errorf("late receipts: answer the new object once and no earlier one again: got %v, want %v", got, wantAnswers)
	}
}

func TestStepFRetainedUnappliedCopyDoesNotSendHTTP(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	run := runSeed{id: 72002, suite: 70002, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	raw, receipt := r.copyWithReceipt(contracts.GithubCheckRun, "step-f-retained-unapplied", run.delivery("completed"))
	tail := r.publishReceipt(receipt)
	sub, err := r.js.PullSubscribe(cievidence.CopiesSubjects, "", natsgo.Bind(ciRigStream, envoybustest.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := batch[0].Metadata()
	if err != nil || meta.Sequence.Stream != raw {
		t.Fatalf("skip only the retained raw sequence %d: metadata=%+v err=%v", raw, meta, err)
	}
	if err := batch[0].AckSync(natsgo.Context(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	defer r.startDedicated()()
	r.awaitReceipts(tail)
	if held, answered := r.debts(); held != 1 || answered != 0 {
		t.Fatalf("retained raw copy must have a committed but unanswered receipt: got %d/%d", held, answered)
	}
	r.pass(r.stream().Now.Add(13 * time.Hour))
	if _, err := r.js.GetMsg(ciRigStream, raw); err != nil {
		t.Fatalf("the exact unapplied raw sequence must still be retained: %v", err)
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("retained copy must not send any HTTP request, even with scheduler time advanced: got %v", got)
	}
}

func TestStepFOldReceiptCannotUseReplacementStreamAbsence(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	tail := r.publishReceipt(r.missedRun(72008, "step-f-old-epoch-receipt"))
	_, stop := r.startLane(cievidence.ReceiptsDurable)
	r.awaitReceipts(tail)
	if held, answered := r.debts(); held != 1 || answered != 0 {
		t.Fatalf("the original epoch must leave a usable unapplied receipt: got %d/%d", held, answered)
	}
	stop()
	if err := r.js.DeleteStream(ciRigStream); err != nil {
		t.Fatal(err)
	}
	r.makeStream()
	r.makeDurable()
	state := r.stream()
	_, stop = r.startLane(envoybustest.DispatchCIDurable)
	testwait.Until(t, "the copies position to name the replacement stream", func() (ciRigPosition, bool) {
		p, ok := r.position()
		return p, ok && p.epoch == state.Epoch
	})
	stop()
	var reused uint64
	for i := uint64(1); i <= r.lost[0]; i++ {
		reused = r.publishDelivery(contracts.GithubCheckRun, fmt.Sprintf("step-f-reused-sequence-%d", i), `{}`)
	}
	if reused != r.lost[0] {
		t.Fatal("replacement stream did not reuse the old raw copy's sequence")
	}
	r.purge(reused + 1)
	state = r.stream()
	if _, err := r.js.GetMsg(ciRigStream, reused); !errors.Is(err, natsgo.ErrMsgNotFound) ||
		state.FirstSeq <= reused || state.LastSeq < reused || state.Epoch == r.epoch {
		t.Fatalf("need exact absence at the same sequence in a different broker epoch: state=%+v err=%v", state, err)
	}
	defer r.startDedicated()()
	testwait.Until(t, "the replacement stream's lost prefix to be recorded", func() (int, bool) {
		var ranges int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_loss_recovery
			where stream_epoch = $1 and $2 between first_seq and last_seq`, state.Epoch, int64(reused)).Scan(&ranges); err != nil {
			t.Fatal(err)
		}
		return ranges, ranges == 1
	})
	r.step.Run(t.Context(), time.Now().Add(10*time.Second))
	if p, ok := r.ciRig.position(); !ok || p.epoch != state.Epoch || !strings.Contains(r.logs.String(), ciGapStreamRecreated) {
		t.Fatalf("the intake must record and report replacement before attempting recovery: %+v", p)
	}
	if got := r.gh.Requests(); len(got) != 0 {
		t.Errorf("absence at a reused number in another stream must not send HTTP: got %v", got)
	}
}

func TestStepFStatusReceiptDoesNotHoldASameNameCheckRun(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	run := runSeed{id: 72003, suite: 70003, sha: r.sha, status: "completed", conclusion: "success", at: r.origin}
	stop := r.startDedicated()
	check := r.publishDelivery(contracts.GithubCheckRun, "step-f-same-name-check", run.delivery("completed"))
	r.awaitAckFloor(check)
	stop()
	const name = "job-72003"
	tail := r.publishReceipt(r.miss(contracts.GithubStatusKind, "step-f-same-name-status",
		receiptStatusBody(r.sha, name, "failure", r.origin)))
	r.expire()
	defer r.startDedicated()()
	r.awaitReceipts(tail)
	head := r.head(r.sha)
	if !hasReceiptGap(head, name) || len(head.Runs) != 1 || head.Runs[0].Name != name || head.Runs[0].Conclusion != "success" {
		t.Fatalf("need a real successful check after sequence %d and an unapplied status receipt of %q: %+v", check, name, head)
	}
	if hasReceiptGap(head.Checks(), name) {
		t.Errorf("the status receipt must remain a gap only in the full record, not in check selection for %q", name)
	}
}

func TestStepFUnprovablePrefixReportsUnknown(t *testing.T) {
	for _, mode := range []string{"receipt_window_incomplete", "stream_identity_changed"} {
		t.Run(mode, func(t *testing.T) {
			r := newStepFRig(t)
			if mode == "receipt_window_incomplete" {
				_, err := r.pool.Exec(t.Context(), `update ci_event_positions set last_applied_published_at = $1
					where durable = $2 and worker = 0`, r.stream().Now.Add(-stepFPastReceiptWindow), ciRigPositionKey)
				if err != nil {
					t.Fatal(err)
				}
			}
			tail := r.publishReceipt(r.missedRun(73001, "step-f-unprovable-"+mode))
			if mode == "receipt_window_incomplete" {
				r.expire()
			} else {
				if err := r.js.DeleteStream(ciRigStream); err != nil {
					t.Fatal(err)
				}
				r.makeStream()
				r.makeDurable()
				if state := r.stream(); state.Epoch == r.epoch {
					t.Fatal("expected a real replacement stream identity")
				}
			}
			defer r.startDedicated()()
			r.awaitReceipts(tail)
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
	t.Parallel()
	r := newStepFRig(t)
	tail := r.publishReceipt(r.missedRun(73002, "step-f-coverage-lost-while-waiting"))
	state := r.expire()
	defer r.startDedicated()()
	r.awaitReceipts(tail)
	tag, err := r.pool.Exec(t.Context(), `update ci_loss_recovery set earliest_at=$1
		where stream_epoch=$2 and phase='waiting'`, state.Now.Add(-stepFPastReceiptWindow), state.Epoch)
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

func TestStepFGrowingUnprovablePrefixPagesOnce(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	tag, err := r.pool.Exec(t.Context(), `update ci_event_positions set last_applied_published_at = $1
		where durable = $2 and worker = 0`, r.stream().Now.Add(-stepFPastReceiptWindow), ciRigPositionKey)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expected one committed checkpoint older than the receipt window: %v (%v)", tag, err)
	}
	for i := range int64(4) {
		r.missedRun(73010+i, fmt.Sprintf("step-f-growing-%d", i))
	}
	intake, client := r.openLane(ciRigDurable)
	defer client.Close()
	for _, lost := range r.lost[:3] {
		r.purge(lost + 1)
		if err := intake.watch(t.Context()); err != nil {
			t.Fatal(err)
		}
		var ranges, last int64
		if err := r.pool.QueryRow(t.Context(), `select count(*), coalesce(max(last_seq), 0) from ci_loss_recovery`).Scan(&ranges, &last); err != nil {
			t.Fatal(err)
		}
		if count := r.coverageAlarms(); count != 1 || ranges != 1 || last != int64(lost) {
			t.Errorf("copies lost through %d: alarms=%d, ranges=%d through %d; want one alarm and one range through the last lost copy", lost, count, ranges, last)
		}
	}
}

func TestStepFLargePrefixResumesWithoutRetryingAClaim(t *testing.T) {
	t.Parallel()
	r := newStepFRig(t)
	const distinct, together, duplicates, budget = 44, 8, 90, 6
	var receipts []contracts.Envelope
	var ids []int64
	want := []string{r.checkRunList()}
	for i := range duplicates {
		receipts = append(receipts, r.missedRun(74000, fmt.Sprintf("step-f-large-dup-%d", i)))
	}
	for i := range distinct {
		id := int64(74000 + i)
		ids = append(ids, id)
		sha := r.sha
		if i >= together {
			sha = repairSHA(200 + i)
			want = append(want, runRead(id))
		}
		receipts = append(receipts, r.missedRunAt(sha, id, fmt.Sprintf("step-f-large-%d", i)))
	}
	var tail uint64
	for _, receipt := range receipts {
		tail = r.publishReceipt(receipt)
	}
	r.expire()
	stop := r.startDedicated()
	r.awaitReceipts(tail)
	var held int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where repo = $1`, repairRepo).Scan(&held); err != nil || held != len(receipts) {
		t.Fatalf("large receipt intake checkpoint: got %d debts, want %d: %v", held, len(receipts), err)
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
	defer r.startDedicated()()
	r.step = r.newStep()
	r.step.ReadsPerPass = budget
	for range 2*distinct/budget + 5 {
		before := len(r.paths())
		r.pass(r.stream().Now)
		after := len(r.paths())
		if after-before > budget {
			t.Errorf("restarted pass sent %d reads, above budget %d", after-before, budget)
		}
		if after >= len(want) {
			break
		}
	}
	r.pass(r.stream().Now)
	got := r.paths()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) || peak.Load() < 1 || peak.Load() > min(budget, cievents.CIRepairReadsAtOnce) {
		t.Errorf("bounded recovery must resume durably and send each request once, at most %d at a time: reads %v, peak %d",
			min(budget, cievents.CIRepairReadsAtOnce), got, peak.Load())
	}
	if got := r.answers(); !slices.Equal(got, checkRunAnswers(ids...)) {
		t.Errorf("bounded recovery must answer each lost check run once: got %v", got)
	}
	const listed = duplicates + together
	var nonemptyBoundedScan, scannedTheList bool
	for _, line := range strings.Split(r.stepLogs.String(), "\n") {
		var entry struct {
			Message string `json:"msg"`
			Scanned int    `json:"scanned"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || entry.Message != "dispatch ci loss recovery: scan" {
			continue
		}
		if entry.Scanned > 4*budget {
			if scannedTheList || entry.Scanned > 4*budget+listed {
				t.Errorf("receipt scan exceeded its cap of 4 rows a read of the %d-read budget, and once the %d rows that the list stands for: %d",
					budget, listed, entry.Scanned)
			}
			scannedTheList = true
		}
		nonemptyBoundedScan = nonemptyBoundedScan || entry.Scanned > 0 && entry.Scanned < len(receipts)
	}
	if !nonemptyBoundedScan {
		t.Error("large prefix did not report a nonempty bounded receipt scan")
	}
}

// An answer that does not carry the object leaves its receipt unread and explicitly owed. A denied
// read and an answer whose body is not the object asked for are read once and not read again: the
// read reached GitHub, so repeating it would ask the same question. A rate-limited read never
// reached its object, so its claim is released and the next pass asks again.
func TestStepFUnusableObjectAnswersRemainUnread(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		sends  int
	}{
		{"denied", http.StatusForbidden, `{"message":"not authorized"}`, 1},
		{"rate_limited", http.StatusTooManyRequests, `{"message":"rate limit exceeded"}`, 2},
		{"ambiguous_200", http.StatusOK, `{"id":99999,"status":"completed"}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStepFRig(t)
			tail := r.publishReceipt(r.missedRun(75001, "step-f-unread-"+tc.name))
			r.set(runRead(75001), tc.status, tc.body)
			r.expire()
			defer r.startDedicated()()
			r.awaitReceipts(tail)
			r.pass(r.stream().Now)
			r.step = r.newStep()
			r.pass(r.stream().Now)
			want := slices.Repeat([]string{runRead(75001)}, tc.sends)
			if got := r.paths(); !slices.Equal(got, want) {
				t.Errorf("unusable %s answer needs %d actual object sends, without replay on ambiguity: got %v", tc.name, tc.sends, got)
			}
			if held, answered := r.debts(); held != 1 || answered != 0 || !hasReceiptGap(r.head(r.sha), "") {
				t.Errorf("unusable %s must stay explicitly unread: held=%d answered=%d", tc.name, held, answered)
			}
		})
	}
}
