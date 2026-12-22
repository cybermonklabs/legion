package delivery

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIOutageRepairsEachExpiredObjectOnce(t *testing.T) {
	t.Parallel()
	rig := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true})
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.Retention != natsgo.LimitsPolicy || !info.Config.AllowMsgTTL || info.Config.MaxAge != 72*time.Hour {
		t.Fatalf("unexpected notification stream configuration: %+v", info.Config)
	}
	t.Logf("NATS %s readback: Limits, per-message TTL enabled, MaxAge %s", rig.admin.ConnectedServerVersion(), info.Config.MaxAge)
	_, stop := rig.start()
	rig.awaitBound()
	sha, unknownHead, overlapHead := repairSHA(90), repairSHA(91), repairSHA(92)
	rig.openHead(90, sha)
	rig.openHead(91, unknownHead)
	rig.openHead(92, overlapHead)
	const contextName = "ci/new-on-same-head"
	const staleContext = "ci/stale-pass"
	const emptyContext = "ci/empty-answer"
	const failedContext = "ci/failed-answer"
	before := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	current := runSeed{id: 901, suite: 1901, sha: sha, status: "completed", conclusion: "success", at: before}
	rig.deliver(contracts.GithubCheckRun, "already-current", current.delivery("completed"))
	currentCopy := rig.publishDelivery(contracts.GithubCheckRun, "applied-with-receipt", current.delivery("completed"))
	rig.awaitAckFloor(currentCopy)
	publishTTLReceipt(t, rig, contracts.GithubCheckRun, currentCopy)
	rig.deliver(contracts.GithubStatusKind, "prior-status-success", receiptStatusBody(sha, staleContext, "success", before))
	// A rerun does not prove a missing earlier attempt if that attempt was already applied.
	prior := attemptSeed{run: 930, suite: 1930, attempt: 1, sha: sha, status: "completed", conclusion: "success",
		started: before.Add(-time.Minute), updated: before.Add(-time.Minute)}
	rig.deliver(contracts.GithubWorkflowRun, "prior-attempt", prior.delivery("completed"))
	queued := runSeed{id: 902, suite: 1902, sha: overlapHead, status: "queued", at: before}
	rig.deliver(contracts.GithubCheckRun, "ordinary-need-run", queued.delivery("created"))
	ended := suiteSeed{id: 1902, sha: overlapHead, status: "completed", conclusion: "failure", latest: 1, updated: before}
	rig.deliver(contracts.GithubCheckSuite, "ordinary-need-proof", ended.delivery("completed"))
	var ordinaryNeed bool
	if err := rig.pool.QueryRow(t.Context(), `select exists (
		select 1 from ci_repair_needs where kind = 'check_run' and object_id = 902 and need = 1)`).Scan(&ordinaryNeed); err != nil || !ordinaryNeed {
		t.Fatalf("expected ordinary need for run 902, got %v: %v", ordinaryNeed, err)
	}
	stop()

	// No new pull request event or push names these newly created or updated objects.
	missed := []runSeed{
		{id: 902, suite: 1902, sha: overlapHead, status: "completed", conclusion: "failure", at: before},
		{id: 903, suite: 1903, sha: sha, status: "completed", conclusion: "success", at: before},
	}
	var expired, receipts []uint64
	for _, run := range missed {
		delivery := fmt.Sprintf("missed-%d", run.id)
		seq := publishTTLCheck(t, rig, run, delivery, "3s")
		expired = append(expired, seq)
		receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubCheckRun, seq))
		rig.set(runRead(run.id), http.StatusOK, run.json())
	}
	repeated := publishTTLCheck(t, rig, missed[0], "second-event-same-run", "3s")
	expired = append(expired, repeated)
	receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubCheckRun, repeated))
	for _, name := range []string{contextName, staleContext, emptyContext, failedContext} {
		delivery := "missed-" + name
		body := receiptStatusBody(sha, name, "failure", before.Add(time.Second))
		raw := ciEnvelope(contracts.GithubStatusKind, delivery, body)
		raw.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.failure")
		seq := publishTTLRaw(t, rig, raw, "3s")
		expired = append(expired, seq)
		receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubStatusKind, seq))
	}
	for _, name := range []string{contextName, staleContext} {
		rig.set("graphql "+name, http.StatusOK,
			fmt.Sprintf(`{"data":{"repository":{"object":{"status":{"context":{"context":%q,"state":"FAILURE","createdAt":%q,"creator":null}}}}}}`, name, githubTime(before.Add(time.Second))))
	}
	rig.set("graphql "+emptyContext, http.StatusOK, `{"data":{"repository":{"object":{"status":{"context":null}}}}}`)
	rig.set("graphql "+failedContext, http.StatusBadGateway, `{"message":"upstream unavailable"}`)
	attempt := attemptSeed{run: 930, suite: 1930, attempt: 2, sha: sha, status: "completed", conclusion: "failure", started: before, updated: before}
	attemptRoute := "GET /repos/" + repairRepo + "/actions/runs/930/attempts/2"
	rig.set(attemptRoute, http.StatusOK, attempt.json())
	raw := ciEnvelope(contracts.GithubWorkflowRun, "missed-attempt", attempt.delivery("completed"))
	seq := publishTTLRaw(t, rig, raw, "3s")
	expired = append(expired, seq)
	receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubWorkflowRun, seq))
	raw = ciEnvelope(contracts.GithubWorkflowJob, "missed-job", jobDelivery(901, 930, 2, sha, "completed", before))
	seq = publishTTLRaw(t, rig, raw, "3s")
	expired = append(expired, seq)
	receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubWorkflowJob, seq))
	jobRoute := "GET /repos/" + repairRepo + "/actions/jobs/901"
	rig.set(jobRoute, http.StatusOK, fmt.Sprintf(`{"id":901,"head_sha":%q,"run_id":930,"run_attempt":2,"status":"completed","conclusion":"success"}`, sha))
	newSuite := suiteSeed{id: 1930, app: actionsAppID, sha: sha, status: "completed", conclusion: "failure", updated: before.Add(time.Second)}
	raw = ciEnvelope(contracts.GithubCheckSuite, "missed-suite", newSuite.delivery("completed"))
	seq = publishTTLRaw(t, rig, raw, "3s")
	expired = append(expired, seq)
	receipts = append(receipts, publishTTLReceipt(t, rig, contracts.GithubCheckSuite, seq))
	rig.set(suiteRead(newSuite.id), http.StatusOK, newSuite.json())
	unseen := runSeed{id: 904, suite: 1904, sha: unknownHead, status: "completed", conclusion: "failure", at: before}
	expired = append(expired, publishTTLCheck(t, rig, unseen, "missing-receipt", "3s"))
	for _, seq := range expired {
		testwait.Until(t, fmt.Sprintf("broker TTL to expire raw copy %d", seq), func() (error, bool) {
			_, err := rig.js.GetMsg(bus.Stream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
	}
	var firstReceipt time.Time
	for _, seq := range receipts {
		msg, err := rig.js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read receipt %d after raw expiry: %v", seq, err)
		}
		if ttl := msg.Header.Get("Nats-TTL"); ttl != "24h0m0s" {
			t.Fatalf("receipt TTL on the broker = %q; want 24h", ttl)
		}
		if firstReceipt.IsZero() || msg.Time.Before(firstReceipt) {
			firstReceipt = msg.Time
		}
	}

	// A raw copy at the recent edge still applies without a read. A non-CI notice does not name a need.
	nonCI := ciEnvelope("push", "unrelated", `{ "kind": "push" }`)
	nonCI.Topic = contracts.GithubSubject("octo-org", "octo-repo", "push.branch.unrelated")
	rig.publish(nonCI)
	recent := runSeed{id: 905, suite: 1905, sha: sha, status: "completed", conclusion: "success", at: before}
	seq = publishTTLCheck(t, rig, recent, "within-window", "2m")
	last := publishTTLReceipt(t, rig, contracts.GithubCheckRun, seq)
	if _, err := rig.js.GetMsg(bus.Stream, seq); err != nil {
		t.Fatalf("read recent raw copy %d: %v", seq, err)
	}
	// The later stream position carries an earlier GitHub status under a distinct delivery GUID.
	older := ciEnvelope(contracts.GithubStatusKind, "delayed-older-success", receiptStatusBody(sha, contextName, "success", before))
	older.Topic = contracts.GithubSubject("octo-org", "octo-repo", "ci.status.success")
	olderSeq := publishTTLRaw(t, rig, older, "2m")
	last = max(last, publishTTLReceipt(t, rig, contracts.GithubStatusKind, olderSeq))
	// Keep the baseline reaching the repair step even if it does not subscribe to receipts.
	last = max(last, rig.publishDelivery(contracts.GithubCheckRun, "current-anchor", current.delivery("completed")))
	_, stop = rig.start()
	rig.awaitAckFloor(last)
	if contracts.GitHubCICopyTTL != 12*time.Hour {
		t.Fatalf("producer and recovery live copy TTL = %s; want 12h", contracts.GitHubCICopyTTL)
	}
	rig.step = rig.stepWith(cievents.Waits{W: time.Minute, G: 12*time.Hour + time.Minute}, rig.metrics)
	rig.pass(firstReceipt.Add(12*time.Hour - time.Microsecond))
	if got := rig.paths(); len(got) != 0 {
		t.Fatalf("just below the 12h receipt window, GitHub requests = %v; want none", got)
	}
	logicalResume := firstReceipt.Add(16 * time.Hour)
	pending := rig.head(sha)
	if !hasReceiptGap(pending, staleContext) || slices.ContainsFunc(pending.Statuses,
		func(st cievidence.Status) bool { return st.Context == staleContext }) {
		t.Fatalf("receipt waiting for its repair budget exposed the old status: %+v", pending)
	}
	if !hasReceiptGap(pending, contextName) || slices.ContainsFunc(pending.Statuses,
		func(st cievidence.Status) bool { return st.Context == contextName }) {
		t.Fatalf("delayed older success covered the expired failure: %+v", pending)
	}
	// On a cold installation the first request budget can be used by credential setup.
	// Its refusal must not consume the durable claim for an object GitHub did not read.
	rig.step.ReadsPerPass = 1
	rig.pass(logicalResume)
	if got := rig.paths(); len(got) != 0 || len(rig.gh.Requests()) == 0 {
		t.Fatalf("wanted credential setup but no CI request; got object reads %v and all calls %v", got, rig.gh.Requests())
	}
	rig.step.ReadsPerPass = 0
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var holdOnce sync.Once
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	rig.beforeAnswer = func(key string) {
		if key == "graphql "+staleContext {
			holdOnce.Do(func() {
				close(entered)
				<-release
			})
		}
	}
	rig.clock.set(logicalResume)
	go func() {
		defer close(done)
		rig.step.Run(t.Context(), time.Now().Add(time.Minute))
	}()
	testwait.Receive(t, "the named repair to ask GitHub before its answer", entered)
	pending = rig.head(sha)
	if !hasReceiptGap(pending, staleContext) || slices.ContainsFunc(pending.Statuses,
		func(st cievidence.Status) bool { return st.Context == staleContext }) {
		t.Fatalf("previous status is not unread while the named repair is waiting: %+v", pending.Missing)
	}
	unblock()
	testwait.Receive(t, "the repair pass to finish", done)
	rig.settle()
	want := []string{jobRoute, attemptRoute, runRead(902), runRead(903), suiteRead(newSuite.id),
		"POST /graphql", "POST /graphql", "POST /graphql", "POST /graphql"}
	slices.Sort(want)
	got := rig.paths()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("GitHub requests after raw broker expiry = %v; want %v exactly once by identity", got, want)
	}
	for _, run := range missed {
		if got := rig.storedRun(run.id); !got.held || got.status != "completed" {
			t.Fatalf("repaired run %d = %+v; want completed through the lane", run.id, got)
		}
	}
	known := rig.head(sha)
	if !slices.ContainsFunc(known.Suites, func(s cievents.Suite) bool {
		return s.ID == 1930 && s.Current && s.Conclusion == "failure" && s.Workflow != nil &&
			s.Workflow.RunID == 930 && len(s.Workflow.Attempts) == 2 && s.Workflow.Attempts[1].Number == 2 && s.Workflow.Attempts[1].Completed
	}) {
		t.Fatalf("suite and exact rerun attempt were not applied: %+v", known.Suites)
	}
	if known.Placed[901] != 2 {
		t.Fatalf("repaired job 901 was not placed in attempt 2: %+v", known.Placed)
	}
	for _, name := range []string{contextName, staleContext} {
		if hasReceiptGap(known, name) || !slices.ContainsFunc(known.Statuses, func(st cievidence.Status) bool {
			return st.Context == name && st.State == "failure"
		}) {
			t.Fatalf("repaired status %s is not a decided failure in %+v", name, known)
		}
	}
	if !hasReceiptGap(known, emptyContext) || !hasReceiptGap(known, failedContext) {
		t.Fatalf("empty and failed GitHub answers must leave both contexts unread: %+v", known.Missing)
	}
	if hasReceiptGap(known, "") {
		t.Fatalf("a retained or successfully repaired copy still holds the head: %+v", known.Missing)
	}
	if head := rig.head(unknownHead); head.Known && head.Whole() {
		t.Fatalf("head with no receipt or CI fact reads whole: %+v", head)
	}
	stop()
	_, stop = rig.start()
	defer stop()
	rig.step = rig.newStep(rig.metrics)
	rig.pass(logicalResume.Add(7 * time.Hour))
	got = rig.paths()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("GitHub requests after restart = %v; a second read of an identity must not happen", got)
	}
	for _, req := range rig.ciReads() {
		if req.Caller != cievents.RepairCaller {
			t.Fatalf("GitHub request caller = %q; want %s", req.Caller, cievents.RepairCaller)
		}
	}
	gotStatuses := rig.readStatuses()
	slices.SortFunc(gotStatuses, func(a, b statusRead) int { return cmp.Compare(a.Context, b.Context) })
	wantStatuses := []statusRead{
		{Owner: "octo-org", Repo: "octo-repo", SHA: sha, Context: emptyContext},
		{Owner: "octo-org", Repo: "octo-repo", SHA: sha, Context: failedContext},
		{Owner: "octo-org", Repo: "octo-repo", SHA: sha, Context: contextName},
		{Owner: "octo-org", Repo: "octo-repo", SHA: sha, Context: staleContext},
	}
	if !slices.Equal(gotStatuses, wantStatuses) {
		t.Fatalf("GraphQL status identities = %+v; want %+v", gotStatuses, wantStatuses)
	}
	t.Logf("16h logical outage, real 3s broker TTL: requests after restart %v; exact status reads %+v", got, gotStatuses)
}

func publishTTLCheck(t *testing.T, rig *repairRig, run runSeed, delivery, ttl string) uint64 {
	t.Helper()
	return publishTTLRaw(t, rig, ciEnvelope(contracts.GithubCheckRun, delivery, run.delivery("completed")), ttl)
}

func publishTTLRaw(t *testing.T, rig *repairRig, item contracts.Envelope, ttl string) uint64 {
	t.Helper()
	return publishTTLItem(t, rig, item, item.SourceEventID, ttl)
}

func publishTTLItem(t *testing.T, rig *repairRig, item contracts.Envelope, msgID, ttl string) uint64 {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	msg := &natsgo.Msg{Subject: item.Topic, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}, "Nats-TTL": {ttl}}}
	ack, err := rig.js.PublishMsg(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.js.GetMsg(bus.Stream, ack.Sequence); err != nil {
		t.Fatalf("read %s before expiry: %v", item.SourceEventID, err)
	}
	return ack.Sequence
}

func publishTTLReceipt(t *testing.T, rig *repairRig, kind string, seq uint64) uint64 {
	t.Helper()
	return publishTTLReceiptFor(t, rig, kind, seq, contracts.GitHubCIReceiptTTL.String())
}

func publishTTLReceiptFor(t *testing.T, rig *repairRig, kind string, seq uint64, ttl string) uint64 {
	t.Helper()
	raw, err := rig.js.GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatal(err)
	}
	var copied contracts.Envelope
	var body map[string]any
	if err := json.Unmarshal(raw.Data, &copied); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(copied.Payload), &body); err != nil {
		t.Fatal(err)
	}
	item, err := contracts.GitHubCIReceiptFor(contracts.GithubEnvelopeInput{
		Event: kind, Delivery: copied.SourceEventID, Body: body, EventID: copied.EventID, TraceID: copied.TraceID,
	}, seq)
	if err != nil {
		t.Fatal(err)
	}
	return publishTTLItem(t, rig, item, item.DedupeKey, ttl)
}

func receiptStatusBody(sha, name, state string, at time.Time) string {
	id := 77001
	if state == "failure" {
		id = 77002
	}
	return fmt.Sprintf(`{"id":%d,"sha":%q,"context":%q,"state":%q,"created_at":%q,"repository":{"id":%d,"full_name":%q}}`,
		id, sha, name, state, githubTime(at), repairRepoID, repairRepo)
}

func hasReceiptGap(h cievents.Head, name string) bool {
	return slices.ContainsFunc(h.Missing, func(g cievents.Gap) bool { return g.Reason == cievents.GapCICopyNotApplied && g.Name == name })
}

func TestCIReceiptFilterUpgradeKeepsPendingCopies(t *testing.T) {
	t.Parallel()
	rig := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true})
	original := rig.consumer()
	legacy := original.Config
	legacy.FilterSubjects = slices.DeleteFunc(slices.Clone(legacy.FilterSubjects), func(s string) bool {
		return s == contracts.GitHubCIReceiptFilter
	})
	if _, err := rig.js.UpdateConsumer(bus.Stream, &legacy); err != nil {
		t.Fatal(err)
	}
	run := runSeed{id: 991, suite: 1991, sha: repairSHA(99), status: "completed", conclusion: "success", at: time.Now().UTC()}
	seq := publishTTLCheck(t, rig, run, "pending-at-filter-upgrade", "2m")
	receipt := publishTTLReceipt(t, rig, contracts.GithubCheckRun, seq)
	before := rig.consumer()
	if before.NumPending != 1 || slices.Contains(before.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) {
		t.Fatalf("legacy durable: %+v; want the pending copy but not the receipt filter", before)
	}
	_, stop := rig.start()
	defer stop()
	rig.awaitAckFloor(receipt)
	after := rig.consumer()
	if !after.Created.Equal(original.Created) || !slices.Contains(after.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) ||
		after.AckFloor.Stream < seq || !rig.storedRun(run.id).held {
		t.Fatalf("updated durable or its pending copy was lost: before %+v, after %+v", before, after)
	}
}

func TestCIReceiptBeyondReceiptRetentionDoesNotInventAnObject(t *testing.T) {
	t.Parallel()
	rig := newRepairRigWithOptions(t, ciRigOptions{maxAge: 72 * time.Hour, limitsTTL: true})
	_, stop := rig.start()
	rig.awaitBound()
	stop()
	sha := repairSHA(98)
	rig.openHead(98, sha)
	run := runSeed{id: 981, suite: 1981, sha: sha, status: "completed", conclusion: "failure", at: time.Now().UTC()}
	raw := publishTTLCheck(t, rig, run, "whole-window-lost", "2s")
	receipt := publishTTLReceiptFor(t, rig, contracts.GithubCheckRun, raw, "5s")
	for _, seq := range []uint64{raw, receipt} {
		testwait.Until(t, fmt.Sprintf("the broker to drop sequence %d", seq), func() (error, bool) {
			_, err := rig.js.GetMsg(bus.Stream, seq)
			return err, errors.Is(err, natsgo.ErrMsgNotFound)
		})
		if seq == raw {
			if _, err := rig.js.GetMsg(bus.Stream, receipt); err != nil {
				t.Fatalf("the receipt must outlive the raw copy: %v", err)
			}
		}
	}
	_, stop = rig.start()
	defer stop()
	run.id, run.sha = 982, repairSHA(96)
	rig.deliver(contracts.GithubCheckRun, "resumption-wake", run.delivery("completed"))
	rig.pass(time.Now().Add(25 * time.Hour))
	if head := rig.head(sha); head.Known || len(rig.paths()) != 0 {
		t.Fatalf("out-of-window object became known or was fetched: %+v, %v", head, rig.paths())
	}
}
