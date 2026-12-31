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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
	"github.com/cybermonklabs/legion/packages/envoy/webhooktest"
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
