package delivery

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

type listenerRecord struct{ refusal error }

func (r *listenerRecord) Record(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, r.refusal
}

func (r *listenerRecord) RecordSuite(context.Context, contracts.CIObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, r.refusal
}

func (r *listenerRecord) RecordSuiteEvent(context.Context, contracts.SuiteEventObservation) (cirecord.Decision, error) {
	return cirecord.DecisionNew, r.refusal
}

func (r *listenerRecord) RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cirecord.HeldRecord, error) {
	return nil, r.refusal
}

func (r *listenerRecord) RecordHeld(context.Context, contracts.CIObservation) ([]cirecord.HeldRecord, error) {
	return nil, r.refusal
}

func (r *listenerRecord) RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cirecord.HeldRecord, error) {
	return nil, r.refusal
}

type heardRig struct {
	dedicatedRepairRig
	record  *listenerRecord
	handler http.Handler
}

func newHeardRig(t *testing.T) heardRig {
	t.Helper()
	r := heardRig{dedicatedRepairRig: newDedicatedRepairRig(t), record: &listenerRecord{}}
	cieventstest.ActivateLongAgo(t, r.pool)
	epoch := r.copyEpoch()
	r.handler = webhooktest.GitHubHandler("fixture-only", "@legion", "", r.publisher.Bus, r.record,
		webhooktest.WithCICopies(true, func() int64 { return epoch }, func(context.Context) (int64, error) { return epoch, nil }))
	return r
}

func (r heardRig) hear(event, delivery, body string, want int) {
	r.t.Helper()
	request := httptest.NewRequestWithContext(r.t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader([]byte(body)))
	mac := hmac.New(sha256.New, []byte("fixture-only"))
	_, _ = mac.Write([]byte(body))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != want {
		r.t.Fatalf("the listener answered %s %s %d %q, want %d", event, delivery, response.Code, response.Body.String(), want)
	}
}

func (r heardRig) lastSequence(stream string) uint64 {
	r.t.Helper()
	info, err := r.js.StreamInfo(stream)
	if err != nil {
		r.t.Fatal(err)
	}
	return info.State.LastSeq
}

func (r heardRig) awaitCopiesAndReceipts() {
	r.t.Helper()
	r.awaitFloor(cievidence.CopiesStream, envoybustest.DispatchCIDurable, r.lastSequence(cievidence.CopiesStream))
	r.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, r.lastSequence(cievidence.ReceiptsStream))
}

func withSuiteCreated(body string, suite int64, at time.Time) string {
	id := fmt.Sprintf(`"id":%d`, suite)
	return strings.Replace(body, id, fmt.Sprintf(`%s,"created_at":%q`, id, githubTime(at)), 1)
}

func requireWholeWithRun(t *testing.T, head cievents.Head, run int64) {
	t.Helper()
	if !head.Known || !head.Whole() || len(head.Runs) != 1 || head.Runs[0].ID != run {
		t.Fatalf("Dispatch's record: known %t, runs %+v, gaps %+v; want run %d alone and no gap", head.Known, head.Runs, head.Missing, run)
	}
}

func TestAHeadReadsWholeWhereTheListenersRecordRefusedEachDeliveryAndNoneCameAgain(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(131), time.Now().UTC().Truncate(time.Second)
	const run, suite = 71010, 70010
	r.openHead(131, sha)
	defer r.startDedicated()()

	r.record.refusal = errors.New("the CI record takes no write")
	r.hear(contracts.GithubCheckRun, "refused-run", withSuiteCreated(
		runSeed{id: run, suite: suite, app: actionsAppID, sha: sha, status: "completed", conclusion: "success", at: at}.delivery("completed"), suite, at), http.StatusServiceUnavailable)
	r.hear(contracts.GithubCheckSuite, "refused-suite", withSuiteCreated(
		suiteSeed{id: suite, app: actionsAppID, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusServiceUnavailable)
	r.hear(contracts.GithubWorkflowRun, "refused-workflow-run",
		attemptSeed{run: run, suite: suite, attempt: 1, sha: sha, status: "completed", conclusion: "success", started: at, updated: at}.delivery("completed"), http.StatusServiceUnavailable)

	r.awaitCopiesAndReceipts()
	requireWholeWithRun(t, r.head(sha), run)
	if got := r.paths(); len(got) != 0 {
		t.Errorf("the head was read from GitHub with %q, want no read: its copies were stored", got)
	}
}

func TestARefusedDeliveryWhoseCopyIsLostIsReadFromGitHubByItsReceipt(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(132), time.Now().UTC().Truncate(time.Second)
	const run, suite = 71020, 70020
	r.openHead(132, sha)
	stop := r.startDedicated()
	r.hear(contracts.GithubCheckSuite, "recorded-suite", withSuiteCreated(
		suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusOK)
	r.awaitCopiesAndReceipts()
	if head := r.head(sha); head.Whole() {
		t.Fatalf("the head reads whole without its one run: %+v", head)
	}
	stop()

	r.record.refusal = errors.New("the CI record takes no write")
	lost := runSeed{id: run, suite: suite, sha: sha, status: "completed", conclusion: "success", at: at}
	r.hear(contracts.GithubCheckRun, "refused-run", withSuiteCreated(lost.delivery("completed"), suite, at), http.StatusServiceUnavailable)
	r.set(runRead(run), http.StatusOK, lost.json())
	r.expireCopies(r.lastSequence(cievidence.CopiesStream))

	defer r.startDedicated()()
	r.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, r.lastSequence(cievidence.ReceiptsStream))
	r.repairUntilRead()
	r.awaitFloor(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, r.lastSequence(testnatsstream.NotificationsStream))
	requireWholeWithRun(t, r.head(sha), run)
	if got := r.paths(); !slices.Equal(got, []string{runRead(run)}) {
		t.Errorf("GitHub was read with %q, want the lost run alone, %q", got, runRead(run))
	}
}

// GitHub answers the lost run with a 404, which does not prove it, so the commit's other owed object, a suite
// that lacks its run, waits 10 minutes from that read. The real intake applies the 404 as the last answer: no
// other answer and no copy comes after it. The pass then lists the suite's runs all the same, and the record
// holds the run. Mutants: the pass takes the row of the answers' position as it stands, which names the last
// answer as open until the next one is fetched; the pass does not wait.
func TestACommitsOwedSuiteIsReadThoughA404WasTheLastAnswer(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(133), time.Now().UTC().Truncate(time.Second)
	const lost, lostSuite, kept, suite = 71030, 70030, 71031, 70031
	r.openHead(133, sha)
	stop := r.startDedicated()
	r.hear(contracts.GithubCheckSuite, "recorded-suite", withSuiteCreated(
		suiteSeed{id: suite, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: at}.delivery("completed"), suite, at), http.StatusOK)
	r.awaitCopiesAndReceipts()
	stop()

	r.record.refusal = errors.New("the CI record takes no write")
	r.hear(contracts.GithubCheckRun, "refused-run", withSuiteCreated(
		runSeed{id: lost, suite: lostSuite, sha: sha, status: "completed", conclusion: "success", at: at}.delivery("completed"), lostSuite, at), http.StatusServiceUnavailable)
	r.set(listingPage(suite, 1), http.StatusOK, fmt.Sprintf(`{"total_count":1,"check_runs":[%s]}`,
		runSeed{id: kept, suite: suite, sha: sha, status: "completed", conclusion: "success", at: at}.json()))
	r.expireCopies(r.lastSequence(cievidence.CopiesStream))

	defer r.startDedicated()()
	r.awaitFloor(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, r.lastSequence(cievidence.ReceiptsStream))
	r.repairUntilRead()
	read := r.clock.Now()
	r.awaitFloor(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, r.lastSequence(testnatsstream.NotificationsStream))
	listing := fmt.Sprintf("GET /repos/%s/check-suites/%d/check-runs", repairRepo, suite)
	for _, pass := range []struct {
		after time.Duration
		want  []string
	}{{5 * time.Minute, []string{runRead(lost)}}, {11 * time.Minute, []string{runRead(lost), listing}}} {
		r.clock.set(read.Add(pass.after))
		r.step.Run(t.Context(), time.Now().Add(time.Minute))
		var got []string
		for _, request := range r.ciReads() {
			got = append(got, request.Method+" "+request.Path)
		}
		if !slices.Equal(got, pass.want) {
			t.Fatalf("%s after the read of the lost run GitHub was asked %q, want %q\n%s", pass.after, got, pass.want, r.stepLogs.String())
		}
	}
	r.awaitFloor(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, r.lastSequence(testnatsstream.NotificationsStream))
	if run := r.readRun(kept); run.readAt == nil {
		t.Errorf("the record holds run %d of the listed suite without a read: %+v", kept, run)
	}
}

// A status of an open head is older than each loss of copies, and copies of another commit come without end: no fetch
// of the copies is ever empty, as each waits a minute. The first lost copy left its receipt, which names what was
// lost, so its gap closes and no read of the status is owed. The receipts of the others are lost with them. While the
// intake has applied only copies from before a loss was seen, its gap is open and the status is not read. The third
// loss does not touch the second, so each has a gap of its own; after a copy from later both are closed and the status
// is read once. The fourth loss brings one more read. Mutants: only an empty fetch closes a gap; a copy with a number
// after the last lost one closes it; the receipts of the later losses stay.
func TestAGapEndsWhileCopiesKeepComing(t *testing.T) {
	t.Parallel()
	r := newHeardRig(t)
	sha, at := repairSHA(134), time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	r.openHead(134, sha)
	r.set("graphql ci/old", http.StatusOK, fmt.Sprintf(
		`{"data":{"repository":{"object":{"status":{"context":{"context":"ci/old","state":"FAILURE","createdAt":%q,"creator":null}}}}}}`, githubTime(at)))
	reads := func() (n int) {
		for _, read := range r.readStatuses() {
			if read.SHA == sha && read.Context == "ci/old" {
				n++
			}
		}
		return n
	}
	gaps := func() []string {
		t.Helper()
		rows, err := r.pool.Query(t.Context(), `select format('%s-%s %s', first_seq, last_seq, case when closed_at is null then 'open' else 'closed' end)
			from ci_event_gaps order by id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	var heard int64
	arrive := func() uint64 {
		t.Helper()
		heard++
		suite := 70100 + heard
		r.hear(contracts.GithubCheckRun, fmt.Sprintf("another-commit-%d", heard), withSuiteCreated(
			runSeed{id: 71100 + heard, suite: suite, sha: repairSHA(135), status: "completed", conclusion: "success", at: at}.delivery("completed"), suite, at), http.StatusOK)
		return r.lastSequence(cievidence.CopiesStream)
	}
	lose := func(from ...string) (lost uint64, stop func()) {
		t.Helper()
		lost = arrive()
		arrive()
		for _, stream := range from {
			if err := r.js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Sequence: r.lastSequence(stream)}); err != nil {
				t.Fatal(err)
			}
		}
		lane := -1
		stop = r.startDedicatedWith(func() *ciIntakeTuning {
			tuning := shortCIIntakeWaits()
			if lane++; dedicatedCILanes[lane].stream == cievidence.CopiesStream {
				tuning.fetchWait = time.Minute
			}
			return tuning
		})
		r.awaitCopiesAndReceipts()
		return lost, stop
	}
	want := func(when string, wantReads int, wantGaps ...string) {
		t.Helper()
		if gotReads, gotGaps := reads(), gaps(); gotReads != wantReads || !slices.Equal(gotGaps, wantGaps) {
			t.Fatalf("%s the status was read %d times and the gaps are %q, want %d and %q\n%s", when, gotReads, gotGaps, wantReads, wantGaps, r.stepLogs.String())
		}
	}
	passesWithoutANewCopy := func() {
		t.Helper()
		testwait.Until(t, "the receipts of the lost range to be matched", func() (string, bool) {
			r.runRepair()
			var waiting bool
			err := r.pool.QueryRow(t.Context(), `select exists (select 1 from ci_loss_recovery where phase = 'waiting')`).Scan(&waiting)
			return fmt.Sprintf("%v\n%s", err, r.stepLogs.String()), err == nil && !waiting
		})
		r.runRepair()
	}
	passesUntilRead := func(n int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("read %d of the status while copies come", n), func() (string, bool) {
			arrive()
			r.runRepair()
			return fmt.Sprintf("gaps %q\n%s", gaps(), r.stepLogs.String()), reads() >= n
		})
		r.awaitCopiesAndReceipts()
		r.awaitFloor(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, r.lastSequence(testnatsstream.NotificationsStream))
	}

	stop := r.startDedicated()
	status := ciEnvelope(contracts.GithubStatusKind, "old-status", receiptStatusBody(sha, "ci/old", "success", at))
	if ack, err := r.js.PublishMsg(ciMessage(t, status)); err != nil || ack.Stream != cievidence.CopiesStream {
		t.Fatalf("publish the old status: %+v, %v", ack, err)
	}
	r.awaitCopiesAndReceipts()
	stop()

	state := func(lost uint64, state string) string { return fmt.Sprintf("%d-%d %s", lost, lost, state) }
	named, stop := lose(cievidence.CopiesStream)
	passesWithoutANewCopy()
	want("behind the loss that a receipt names", 0, state(named, "open"))
	testwait.Until(t, "the gap to close while copies come", func() (string, bool) {
		arrive()
		r.runRepair()
		return fmt.Sprintf("gaps %q\n%s", gaps(), r.stepLogs.String()), slices.Equal(gaps(), []string{state(named, "closed")})
	})
	r.awaitCopiesAndReceipts()
	r.runRepair()
	want("past the loss that a receipt names", 0, state(named, "closed"))
	stop()

	both := []string{cievidence.CopiesStream, cievidence.ReceiptsStream}
	first, stop := lose(both...)
	passesWithoutANewCopy()
	want("behind the first loss without a receipt", 0, state(named, "closed"), state(first, "open"))
	stop()
	second, stop := lose(both...)
	passesWithoutANewCopy()
	want("behind the second loss without a receipt", 0, state(named, "closed"), state(first, "closed"), state(second, "open"))
	passesUntilRead(1)
	want("past the second loss without a receipt", 1, state(named, "closed"), state(first, "closed"), state(second, "closed"))
	stop()
	third, _ := lose(both...)
	passesWithoutANewCopy()
	want("behind the third loss without a receipt", 1, state(named, "closed"), state(first, "closed"), state(second, "closed"), state(third, "open"))
	passesUntilRead(2)
	want("past the third loss without a receipt", 2, state(named, "closed"), state(first, "closed"), state(second, "closed"), state(third, "closed"))
}
