//go:build testhooks

package writes_test

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestResultRoutesHoldCIAbsenceWhileAReceiptIsUnprocessed(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	_, url := testnats.Start(t)
	takeRequests := testnats.WatchJetStreamRequests(t, url)
	client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(cievidence.ReceiptsSubjectPrefix+"acme.matrix-records.check_run.completed", []byte("receipt not yet seen by Dispatch"))
	if err != nil || ack == nil || ack.Stream != cievidence.ReceiptsStream {
		t.Fatalf("store receipt: ack=%+v, error=%v", ack, err)
	}
	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", nats.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	held, err := sub.Fetch(1, nats.MaxWait(5*time.Second))
	if err != nil || len(held) != 1 {
		t.Fatalf("hold receipt: got %d messages, error=%v", len(held), err)
	}
	info, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || info.NumPending != 0 || info.NumAckPending != 1 || info.AckFloor.Stream >= ack.Sequence {
		t.Fatalf("receipt %d must be delivered but unacknowledged: %+v, error=%v", ack.Sequence, info, err)
	}
	wantConsumerInfo := "$JS.API.CONSUMER.INFO." + cievidence.ReceiptsStream + "." + cievidence.ReceiptsDurable
	if seen := takeRequests(); !slices.ContainsFunc(seen, func(r testnats.JetStreamRequest) bool { return r.Subject == wantConsumerInfo }) {
		t.Fatalf("wire control missed %s: %v", wantConsumerInfo, seen)
	}

	var githubCalls atomic.Int64
	family := writeMatrixFamilies["records"]
	family.options = func(t *testing.T) testserver.TestServerOptions {
		return matrixRecordsServers(t, &githubCalls)
	}
	rig := newWriteMatrixRig(t, family, "browser")
	ci := apitest.NewCIRecordRig(t)
	ci.Attach(rig.Database.Pool)
	ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
		Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})

	checkBudget := func(path string) {
		t.Helper()
		requests, calls := takeRequests(), githubCalls.Swap(0)
		t.Logf("%s: hub=%d GitHub=%d", path, len(requests), calls)
		if len(requests) != 0 || calls != 0 {
			t.Errorf("%s made unexpected requests: hub=%v GitHub=%d", path, requests, calls)
		}
	}
	githubCalls.Store(0)
	path := "/api/v1/issues/" + matrixRecord(matrixCIChecks) + "/results"
	input := matrixCIResult(apitest.NewHeadCommit)
	deps := api.ServerDepsForTest(rig.Served)
	deps.CIEvidence = cievents.StoreReader{Queryer: rig.Database.Pool}
	control := rig.Serve(rig.class.Request(t, http.MethodPost, path+"/dry-run", input))
	apitest.RequireTaken(t, "the CI absence dry run with the receipt check bypassed", control, http.StatusOK)
	checkBudget("control dry run")

	deps.CIEvidence = cievents.NewServingReader(rig.Database.Pool, nil)
	want := apitest.CallWant{Status: http.StatusConflict, Code: "CHECK_PROVED_BY_CI",
		Message: "Dispatch has not processed every CI receipt stored at the broker"}
	requireCIResultCall(t, rig, input, want)
	checkBudget("CI-absent result write")
	response := rig.Serve(rig.class.Request(t, http.MethodGet, path, nil))
	apitest.RequireTaken(t, "read results while the CI receipt is held", response, http.StatusOK)
	if !strings.Contains(response.Body.String(), want.Message) {
		t.Errorf("results did not report the incomplete receipt record: %s", response.Body)
	}
	checkBudget("results request")
	requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 0)
}
