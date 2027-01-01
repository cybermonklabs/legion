//go:build testhooks

package delivery_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// targetReportsAddress is where merge-bot-check reads the target reports of a staging commit.
const targetReportsAddress = "/api/internal/merge-bot/target-reports?"

func targetReportsJSON(t *testing.T, handler http.Handler, login, query string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, targetReportsAddress+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s%s as %s = %d %s; want 200", targetReportsAddress, query, login, response.Code, response.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// targetReportItems is the batches of an answer of the target reports, which holds them, their
// number and a null next, and no other key.
func targetReportItems(t *testing.T, answer map[string]any) []any {
	t.Helper()
	items, listed := answer["items"].([]any)
	next, hasNext := answer["next"]
	if !listed || answer["total"] != float64(len(items)) || !hasNext || next != nil || len(answer) != 3 {
		t.Fatalf("target reports = %#v; want the items, their total and a null next, and no other key", answer)
	}
	return items
}

func TestMergeBotTargetReportsRouteAnswersAnEmptyCommit(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	if items := targetReportItems(t, targetReportsJSON(t, handler, "alice", "repo=acme/widgets&commit=0123456789abcdef0123456789abcdef01234567")); len(items) != 0 {
		t.Fatalf("reports for a commit with no build run = %#v; want no item", items)
	}
}

// TestTheTargetReportsAnswerOnlyAtTheirInternalAddress: merge-bot-check reads the target reports at
// GET /api/internal/merge-bot/target-reports, with repo and commit alone: a kind is no key of it,
// and a read that names one is refused 400 QUERY_KEY_UNKNOWN. The API serves neither
// GET /api/internal/merges nor GET /api/v2/merge-bot/target-reports. (The router answers the v2
// address 410 API_ROUTE_ENDED, which names the internal address:
// TestTheMergeBotTargetReportsAnswerThatTheyMovedToTheInternalAddress.)
func TestTheTargetReportsAnswerOnlyAtTheirInternalAddress(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	const commit = "repo=acme/widgets&commit=0123456789abcdef0123456789abcdef01234567"
	kind := apitest.DispatchRequest(t, handler, http.MethodGet, targetReportsAddress+"kind=target_reports&"+commit, nil, "alice")
	apitest.RequireRefused(t, kind, http.StatusBadRequest, "QUERY_KEY_UNKNOWN")
	for _, old := range []string{"/api/internal/merges?kind=target_reports&", "/api/v2/merge-bot/target-reports?"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, old+commit, nil, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("GET %s answers %d %s; want 404: the API serves it no more", old+commit, response.Code, response.Body.String())
		}
	}
}

// TestTheTargetReportReadDoesNotMixOldAccessWithNewBatches: the read takes the batches before it
// reads the caller's projects again. VAULT turns private, and a second accepted batch of its pull
// request is stored, right after bob's projects are first read, as the router reads them for the
// request before the handler: bob finds no test of either batch, as VAULT is private to him now,
// and alice, VAULT's owner, reads the new batch.
func TestTheTargetReportReadDoesNotMixOldAccessWithNewBatches(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, writer, "VAULT")
	s := stageRankedForTargetReports(t, database, outsiderRank("VAULT-1"))
	digest, items := targetReportMessages(t, s, 1, false, false)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, database.Pool, 1, &seq, items...)
	recordAcceptedTargetRun(t, database, s, 1, digest)
	query := "repo=acme/widgets&commit=" + s.SHA
	const secret = "pkg.Example.secret"
	commits.Arm(func() {
		apitest.SeedExec(t, database, "VAULT made private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
		sendTargetReportPush(t, database, s, 2, mergebot.PushRunsAgain)
		later, parts := targetReportMessagesWithCases(t, s, 2, false, false, "FAILED", `[{"name":"`+secret+`","status":"FAILED"}]`)
		apitest.ApplyCIEnvelopes(t, database.Pool, 1, &seq, parts...)
		recordAcceptedTargetRun(t, database, s, 2, later)
	})
	response := apitest.DispatchRequest(t, reader, http.MethodGet, targetReportsAddress+query, nil, "bob")
	if !commits.Fired() {
		t.Fatal("no change landed while the request read bob's projects")
	}
	if response.Code != http.StatusOK {
		t.Fatalf("read as bob: status=%d body=%s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); strings.Contains(body, secret) || strings.Contains(body, "pkg.Example.ok") {
		t.Errorf("bob reads a test of VAULT's batches after VAULT turned private: %s", body)
	}
	if owner := apitest.DispatchRequest(t, writer, http.MethodGet, targetReportsAddress+query, nil, "alice"); owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), secret) {
		t.Errorf("alice cannot read the new batch: status=%d body=%s", owner.Code, owner.Body.String())
	}
}

const targetReportFixtureLabel = "//pkg:example_test"

func stageForTargetReports(t *testing.T, db *store.Store) mergebot.Staging {
	t.Helper()
	return stageRankedForTargetReports(t, db, mergewindow.DeliveryRank{})
}

func stageRankedForTargetReports(t *testing.T, db *store.Store, rank mergewindow.DeliveryRank) mergebot.Staging {
	t.Helper()
	s := mergebot.Staging{
		ID: uuid.MustParse("01940000-0000-7000-8000-000000000904"), Repo: "acme/widgets", Tester: mergebot.TesterBuild,
		Group: uuid.Must(uuid.NewV7()), StartedMode: mergebot.ModeStage,
		SHA: strings.Repeat("c", 40), BaseSHA: strings.Repeat("b", 40),
		Members: []mergebot.Member{{Number: 17, Head: strings.Repeat("a", 40), Rank: rank}},
	}
	records := mergebotstore.New(db.Pool)
	if ok, err := records.StartStaging(t.Context(), s, nil); err != nil || !ok {
		t.Fatalf("start build staging: %t, %v", ok, err)
	}
	if ok, err := records.RecordStagingBuild(t.Context(), s.Repo, s.ID, s.SHA, strings.Repeat("d", 40), []string{s.SHA}); err != nil || !ok {
		t.Fatalf("record staging build: %t, %v", ok, err)
	}
	sendTargetReportPush(t, db, s, 1, mergebot.PushFirst)
	return s
}

func sendTargetReportPush(t *testing.T, db *store.Store, s mergebot.Staging, push int, reason string) {
	t.Helper()
	records := mergebotstore.New(db.Pool)
	p := mergebot.StagingPush{N: push, Ref: fmt.Sprintf("automation/merge-bot-build/%s/%d", s.ID, push), Reason: reason}
	if ok, err := records.IntendPush(t.Context(), s.Repo, s.ID, push-1, 0, p); err != nil || !ok {
		t.Fatalf("intend staging push %d: %t, %v", push, ok, err)
	}
	if ok, err := records.MarkPushSent(t.Context(), s.Repo, s.ID, push); err != nil || !ok {
		t.Fatalf("mark staging push %d sent: %t, %v", push, ok, err)
	}
}

func targetReportMessages(t *testing.T, s mergebot.Staging, push int, missing, completeFirstChunk bool) (string, []contracts.Envelope) {
	t.Helper()
	result, cases := "PASSED", `[{"name":"pkg.Example.ok","status":"PASSED"}]`
	if missing {
		result, cases = "", "[]"
	}
	return targetReportMessagesWithCases(t, s, push, missing, completeFirstChunk, result, cases)
}

func targetReportMessagesWithCases(t *testing.T, s mergebot.Staging, push int, missing, completeFirstChunk bool, result, cases string) (string, []contracts.Envelope) {
	t.Helper()
	run := fmt.Sprintf("%s/%d", s.ID, push)
	body := []byte(fmt.Sprintf(`{"run":%q,"commit":%q,"reports":[{"target":"//pkg:example_test","result":%q,"cached":false,"external":false,"missing_output":%t,"cases":%s,"members":[{"number":17,"head":%q}]}],"selection":{"commit":%q,"base":%q,"reached":["//pkg:example_test"],"universe":["//pkg:example_test"],"not_selected":[],"members":[{"number":17,"head":%q}]}}`,
		run, s.SHA, result, missing, cases, s.Members[0].Head, s.SHA, s.BaseSHA, s.Members[0].Head))
	middle := len(body) / 2
	if completeFirstChunk {
		middle = len(body)
		body = append(body, '\n')
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	topic := contracts.GithubCIRepairSubject("acme", "widgets")
	var out []contracts.Envelope
	for index, chunk := range [][]byte{body[:middle], body[middle:]} {
		data, err := json.Marshal(map[string]any{"run": run, "digest": digest, "index": index, "count": 2, "data": chunk})
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("build-target-reports:%s:%s:%s:%d", s.Repo, run, digest, index)
		out = append(out, contracts.Envelope{EventID: uuid.NewString(), Source: "dispatch-repair", Topic: topic, SourceEventID: id, DedupeKey: id,
			Payload: fmt.Sprintf(`{"repair":true,"kind":"build_target_reports","repo":%q,"head_sha":%q,"reason":"cold_start","body":%s}`, s.Repo, s.SHA, data)})
	}
	return digest, out
}

func recordAcceptedTargetRun(t *testing.T, db *store.Store, s mergebot.Staging, push int, digest string) {
	t.Helper()
	event := mergebot.BuildEvent{Repo: s.Repo, Staging: s.ID, Push: push, Kind: mergebot.BuildResult, Result: "passed", Bound: true, TargetReportsDigest: digest}
	if err := mergebotstore.New(db.Pool).AppendBuildEvent(t.Context(), event); err != nil {
		t.Fatalf("record accepted build result: %v", err)
	}
}

func proveStagingTargetFixture(t *testing.T, db *store.Store, s mergebot.Staging, push int, target, testCase string) (bool, bool) {
	t.Helper()
	evidence, err := mergebotstore.New(db.Pool).GroupTargetReports(t.Context(), s, push)
	if err != nil {
		t.Fatalf("read staging target reports: %v", err)
	}
	if evidence == nil {
		return false, false
	}
	return evidence.Proves(s.Members[0].Number, s.Members[0].Head, mergebot.GroupTargetCheck{Target: target, Test: testCase})
}

func TestMergeBotTargetReportsRouteServesAcceptedCIIntakeBatch(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	digest, items := targetReportMessages(t, s, 1, false, false)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items[1], items[0])
	query := "repo=acme/widgets&commit=" + s.SHA
	if got := targetReportItems(t, targetReportsJSON(t, handler, "alice", query)); len(got) != 0 {
		t.Fatalf("reports before acceptance = %v; want none", got)
	}
	recordAcceptedTargetRun(t, db, s, 1, digest)
	batches := targetReportItems(t, targetReportsJSON(t, handler, "alice", query))
	if len(batches) != 1 {
		t.Fatalf("accepted batches = %v; want one", batches)
	}
	batch := batches[0].(map[string]any)
	report := batch["reports"].([]any)[0].(map[string]any)
	member := report["members"].([]any)[0].(map[string]any)
	if batch["run"] != s.ID.String()+"/1" || batch["commit"] != s.SHA || report["target"] != targetReportFixtureLabel || report["result"] != "PASSED" || member["number"] != float64(17) || member["head"] != s.Members[0].Head {
		t.Fatalf("unexpected accepted batch: %+v", batch)
	}
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, "pkg.Example.ok"); !selected || !passed {
		t.Fatalf("the accepted exact run gives selected=%t passed=%t; want both true", selected, passed)
	}
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, "pkg.Example.omitted"); !selected || passed {
		t.Fatalf("an omitted case gives selected=%t passed=%t; want the explicit case refused", selected, passed)
	}
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, "//pkg:omitted", ""); selected || passed {
		t.Fatalf("an omitted label gives selected=%t passed=%t; want neither", selected, passed)
	}
	unauthenticated := apitest.DispatchRequest(t, handler, http.MethodGet, targetReportsAddress+query, nil, "")
	if unauthenticated.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous reports response = %d; want 401", unauthenticated.Code)
	}
}

func TestMergeBotLegacyTargetReportsAreReadableAndCannotProveACheck(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	digest, items := targetReportMessages(t, s, 1, false, false)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items...)
	if err := mergebotstore.New(db.Pool).AppendBuildEvent(t.Context(), mergebot.BuildEvent{
		Repo: s.Repo, Staging: s.ID, Push: 1, Kind: mergebot.BuildResult, Result: "passed", TargetReportsDigest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	query := "repo=acme/widgets&commit=" + s.SHA
	if got := targetReportItems(t, targetReportsJSON(t, handler, "alice", query)); len(got) != 1 {
		t.Fatalf("historical reports = %v; want one batch", got)
	}
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); selected || passed {
		t.Fatalf("the legacy batch gives selected=%t passed=%t; want neither", selected, passed)
	}
	recordAcceptedTargetRun(t, db, s, 1, digest)
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); !selected || !passed {
		t.Fatalf("the rebound batch gives selected=%t passed=%t; want both true", selected, passed)
	}
}

// TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInTheTargetReports: a build staging tests a
// pull request that ranks by VAULT-1. Once VAULT is private, bob, whom its list does not name, reads
// the batch's run, commit, results and member, but no target, test case or selected target of it, as
// the staging page names him no test of a batch that holds a hidden pull request. Alice reads the
// bytes of before, and so does bob while VAULT is public.
func TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInTheTargetReports(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "VAULT")
	s := stageRankedForTargetReports(t, db, outsiderRank("VAULT-1"))
	digest, items := targetReportMessages(t, s, 1, false, false)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items...)
	recordAcceptedTargetRun(t, db, s, 1, digest)
	target := targetReportsAddress + "repo=acme/widgets&commit=" + s.SHA
	alice, bob := outsiderPerson(t, "alice"), outsiderPerson(t, "bob")
	before := outsiderAnswer(t, handler, alice(target))
	for _, word := range []string{targetReportFixtureLabel, "pkg.Example.ok", `"result":"PASSED"`, `"number":17`, s.Members[0].Head, s.ID.String() + "/1"} {
		if !strings.Contains(before, word) {
			t.Fatalf("the target reports lack %q before VAULT is private: %s", word, before)
		}
	}
	if got := outsiderAnswer(t, handler, bob(target)); got != before {
		t.Fatalf("bob reads, before VAULT is private,\n%s\nwant\n%s", got, before)
	}
	makeVault := func(visibility string) {
		t.Helper()
		apitest.SeedExec(t, db, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}
	makeVault("private")
	if got := outsiderAnswer(t, handler, alice(target)); got != before {
		t.Fatalf("alice reads, once VAULT is private,\n%s\nwant\n%s", got, before)
	}
	outside := outsiderAnswer(t, handler, bob(target))
	for _, word := range []string{targetReportFixtureLabel, "pkg.Example.ok", "VAULT"} {
		if strings.Contains(outside, word) {
			t.Errorf("the target reports show bob %q of a pull request of VAULT's: %s", word, outside)
		}
	}
	for _, word := range []string{`"result":"PASSED"`, `"number":17`, s.Members[0].Head, s.ID.String() + "/1", s.SHA} {
		if !strings.Contains(outside, word) {
			t.Errorf("the target reports no longer show bob %q: %s", word, outside)
		}
	}
	makeVault("public")
	if got := outsiderAnswer(t, handler, bob(target)); got != before {
		t.Fatalf("bob reads, once VAULT is public again,\n%s\nwant\n%s", got, before)
	}
}

// TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInABuildStaging: a build staging tests a pull
// request that ranks by VAULT-1. Its push's build run stores a test log, a pod of its worker ends with
// a container message that names a failed test, the run loses its Job over that log and ends with no
// result for a missing test output. Once VAULT is private, bob reads on the staging page the run's
// outcome, its Job, the pod, the container's exit code and the states, but not the result's reason,
// the Job's lost reason, the stored object's name or the container's message, which name the batch's
// test. Alice reads the bytes of before, and so does bob while VAULT is public.
func TestAnOutsiderFindsNoTestOfAPrivateProjectsPullRequestInABuildStaging(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice", "bob")
	apitest.CreateTestProject(t, handler, "VAULT")
	s := stageRankedForTargetReports(t, db, outsiderRank("VAULT-1"))
	const testLog = "testlogs/pkg/example_test/test.xml"
	const job = "mbb-x-1-a-plan"
	const failure = "--- FAIL: " + targetReportFixtureLabel
	records := mergebotstore.New(db.Pool)
	for _, event := range []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: job, Token: "t1", Role: mergebot.BuildRolePlan, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: job, Name: job + "-q7x2k", UID: "uid-m"},
		{Kind: mergebot.BuildJobAdmitted, Job: job, Worker: "dispatch"},
		{Kind: mergebot.BuildJobWorker, Job: job, Worker: "dispatch", Name: job + "-q7x2k", UID: "uid-w"},
		{Kind: mergebot.BuildPodEnd, Job: job, Worker: "dispatch", Pod: &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Failed",
			Ended: []mergebot.BuildContainerEnd{{Name: "test", ExitCode: 3, Message: failure}}}},
		{Kind: mergebot.BuildEvidence, Job: job, Digest: strings.Repeat("a", 64), Objects: []mergebot.BuildObjectRef{{Name: testLog, Generation: 5, SHA256: "s"}}},
		{Kind: mergebot.BuildJobLost, Job: job, Reason: "stored object " + testLog + " is truncated"},
		{Kind: mergebot.BuildResult, Result: "none", Reason: "missing test output for " + targetReportFixtureLabel},
	} {
		event.Repo, event.Staging, event.Push = s.Repo, s.ID, 1
		if err := records.AppendBuildEvent(t.Context(), event); err != nil {
			t.Fatalf("record build event %s: %v", event.Kind, err)
		}
	}
	var started time.Time
	if err := db.Pool.QueryRow(t.Context(), `select started_at from merge_bot_stagings where id=$1`, s.ID).Scan(&started); err != nil {
		t.Fatalf("read the staging's start: %v", err)
	}
	target := "/api/v2/merge-bot/staging?repo=acme/widgets&day=" + started.UTC().Format(time.DateOnly)
	alice, bob := outsiderPerson(t, "alice"), outsiderPerson(t, "bob")
	before := outsiderAnswer(t, handler, alice(target))
	for _, word := range []string{testLog, targetReportFixtureLabel, failure, `"exit_code":3`, `"outcome":"none"`, `"end":"lost"`, job, s.ID.String()} {
		if !strings.Contains(before, word) {
			t.Fatalf("the staging page lacks %q before VAULT is private: %s", word, before)
		}
	}
	if got := outsiderAnswer(t, handler, bob(target)); got != before {
		t.Fatalf("bob reads, before VAULT is private,\n%s\nwant\n%s", got, before)
	}
	makeVault := func(visibility string) {
		t.Helper()
		apitest.SeedExec(t, db, "VAULT made "+visibility, `update projects set owner = 'alice', visibility = $1 where key = 'VAULT'`, visibility)
	}
	makeVault("private")
	if got := outsiderAnswer(t, handler, alice(target)); got != before {
		t.Fatalf("alice reads, once VAULT is private,\n%s\nwant\n%s", got, before)
	}
	outside := outsiderAnswer(t, handler, bob(target))
	for _, word := range []string{testLog, targetReportFixtureLabel, "example_test", "--- FAIL", "VAULT"} {
		if strings.Contains(outside, word) {
			t.Errorf("the staging page shows bob %q of a pull request of VAULT's: %s", word, outside)
		}
	}
	for _, word := range []string{`"outcome":"none"`, `"end":"lost"`, job, `"generation":5`, `"uid":"uid-p"`, `"exit_code":3`, s.ID.String(), s.SHA} {
		if !strings.Contains(outside, word) {
			t.Errorf("the staging page no longer shows bob %q: %s", word, outside)
		}
	}
	makeVault("public")
	if got := outsiderAnswer(t, handler, bob(target)); got != before {
		t.Fatalf("bob reads, once VAULT is public again,\n%s\nwant\n%s", got, before)
	}
}

func TestPartialBuildTargetReportBatchProvesNoCheck(t *testing.T) {
	t.Parallel()
	_, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	digest, items := targetReportMessages(t, s, 1, false, true)
	recordAcceptedTargetRun(t, db, s, 1, digest)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items[0])
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); selected || passed {
		t.Fatalf("a partial batch gives selected=%t passed=%t; want neither", selected, passed)
	}
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items[1])
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); !selected || !passed {
		t.Fatalf("the completed batch gives selected=%t passed=%t; want both true", selected, passed)
	}
}

func TestOtherRunBuildTargetReportBatchProvesNoCheck(t *testing.T) {
	t.Parallel()
	_, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	digest, items := targetReportMessages(t, s, 1, false, false)
	recordAcceptedTargetRun(t, db, s, 1, digest)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items...)
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); !selected || !passed {
		t.Fatalf("the matching run gives selected=%t passed=%t; want both true", selected, passed)
	}
	sendTargetReportPush(t, db, s, 2, mergebot.PushRunsAgain)
	otherDigest, _ := targetReportMessages(t, s, 2, false, false)
	recordAcceptedTargetRun(t, db, s, 2, otherDigest)
	if selected, passed := proveStagingTargetFixture(t, db, s, 2, targetReportFixtureLabel, ""); selected || passed {
		t.Fatalf("the other run gives selected=%t passed=%t; want neither", selected, passed)
	}
}

func TestMissingBuildTargetReportOutputProvesNoCheck(t *testing.T) {
	t.Parallel()
	_, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	digest, items := targetReportMessages(t, s, 1, true, false)
	recordAcceptedTargetRun(t, db, s, 1, digest)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items...)
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, ""); !selected || passed {
		t.Fatalf("a reached target without XML gives selected=%t passed=%t; want selected only", selected, passed)
	}
}

func TestQualifiedSuppressionInAnAcceptedBuildReportProvesNoNamedCheck(t *testing.T) {
	t.Parallel()
	_, db := testserver.NewTestHandlerWithStore(t)
	s := stageForTargetReports(t, db)
	cases, err := mergebot.AppendJUnitCases(nil, []byte(`<testsuite xmlns:x="urn:foreign">
		<testcase classname="pkg.Example" name="ok"/>
		<testcase classname="pkg.Example" name="disabled" x:disabled="true"/>
		<testcase classname="pkg.Example" name="skipped" x:skipped="true"/>
	</testsuite>`))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	digest, items := targetReportMessagesWithCases(t, s, 1, false, false, "PASSED", string(encoded))
	recordAcceptedTargetRun(t, db, s, 1, digest)
	var seq atomic.Uint64
	apitest.ApplyCIEnvelopes(t, db.Pool, 1, &seq, items...)
	if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, "pkg.Example.ok"); !selected || !passed {
		t.Fatalf("the passing case gives selected=%t passed=%t; want both true", selected, passed)
	}
	for _, tc := range []string{"pkg.Example.disabled", "pkg.Example.skipped"} {
		if selected, passed := proveStagingTargetFixture(t, db, s, 1, targetReportFixtureLabel, tc); !selected || passed {
			t.Errorf("%s gives selected=%t passed=%t; want selected only", tc, selected, passed)
		}
	}
}
