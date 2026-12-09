package cireconcile

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
)

// The lines of the start read (readStart) and of a repair (noteRepair), as an operator reads them.
const (
	startMissingLine = "ci reconcile start: no record for head"
	startSummaryLine = "ci reconcile start: records read"
	repairedLine     = "ci reconcile repaired a head's CI record"
)

// startSummary is the one summary line of h's start read, which fails the test where there is not
// exactly one.
func startSummary(t *testing.T, h *harness) map[string]any {
	t.Helper()
	lines := h.lines(startSummaryLine)
	if len(lines) != 1 {
		t.Fatalf("the process logged %d start summaries, want one:\n%s", len(lines), h.logs.String())
	}
	return lines[0]
}

// wantStartCounts fails the test unless summary counts inspected heads, missing records and
// uncarried records as given and says whether the read was complete as given.
func wantStartCounts(t *testing.T, summary map[string]any, inspected, missing, uncarried int, complete bool) {
	t.Helper()
	got := [3]int{number(t, summary, "heads_inspected"), number(t, summary, "records_missing"), number(t, summary, "records_uncarried")}
	if got != [3]int{inspected, missing, uncarried} || summary["complete"] != complete {
		t.Errorf("the start summary is %v, want heads_inspected %d, records_missing %d, records_uncarried %d, complete %t",
			summary, inspected, missing, uncarried, complete)
	}
}

// wantStartMissing fails the test unless the start read named exactly the heads of these numbers
// missing, in any order.
func wantStartMissing(t *testing.T, h *harness, numbers ...int64) {
	t.Helper()
	lines := h.lines(startMissingLine)
	named := map[float64]bool{}
	for _, line := range lines {
		pr, _ := line["pr"].(float64)
		named[pr] = true
	}
	ok := len(lines) == len(numbers)
	for _, n := range numbers {
		ok = ok && named[float64(n)]
	}
	if !ok {
		t.Errorf("the start read named %d heads missing: %v; want exactly pull requests %v", len(lines), lines, numbers)
	}
}

// putRecordAt writes st as the record of pull at the key owner and repo spell (cistore.Key), as a
// pass writes a head's record under its row's lower-cased spelling before a read taught it the
// name GitHub gives the repository, the record a key in that spelling holds.
func (h *harness) putRecordAt(owner, repo string, pull fakePull, st cistore.State) {
	h.t.Helper()
	st.Owner, st.Repo, st.Number, st.SHA = owner, repo, strconv.FormatInt(pull.number, 10), pull.sha
	st.Schema, st.Generation = 1, 1
	raw, err := json.Marshal(st)
	if err != nil {
		h.t.Fatalf("encode the record of %s/%s#%d: %v", owner, repo, pull.number, err)
	}
	if _, err := h.ci.Put(cistore.Key(owner, repo, st.Number, pull.sha), raw); err != nil {
		h.t.Fatalf("store the record of %s/%s#%d: %v", owner, repo, pull.number, err)
	}
}

// completedRecord is a record that holds one run, ci-ok, completed with success, as GitHub lists
// the harness repository's run 1 (checkRun), with no webhook mark, its last event now on the
// harness's clock.
func (h *harness) completedRecord() cistore.State {
	return cistore.State{
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, URL: "https://github.com/" + gitHubRepository + "/runs/1", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
}

// A row a rename pair maps is stored lower-cased, while the listener keys a webhook's record by
// the name GitHub gives the repository, and a new process knows no GitHub name yet. Its start read
// finds the record under the spelling the bucket's keys hold of the repository, letter case aside
// (cistore's KeySpellings), so it names no such head missing, and names missing only the row's
// head that has no record at all. The control is a start read keyed by the row's own spelling,
// which names the recorded head missing too.
func TestTheStartReadFindsTheRecordOfALowerCasedRowUnderGitHubsSpelling(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	recorded, unrecorded := head(81), head(82)
	run := atHead(gitHubRepository, recorded.sha, checkRun(81, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, recorded.number), "d81")
	h.seedHead(rowRepository, recorded.number, recorded.sha, "open", longAgo)
	h.seedHead(rowRepository, unrecorded.number, unrecorded.sha, "open", longAgo)
	if state := h.stateAt(rowRepository, recorded.number, recorded.sha); state != nil {
		t.Fatalf("the webhook wrote a record under the row's lower-cased name: %+v", state)
	}

	h.pass()

	wantStartMissing(t, h, unrecorded.number)
	wantStartCounts(t, startSummary(t, h), 2, 1, 0, true)
}

// The bucket can spell one repository in two letter cases on different heads: the name GitHub
// gives it, on a record a webhook wrote, and a row's lower-cased spelling, on a record a pass wrote
// before a read taught it GitHub's. The start read looks for each head's record under both, so a
// head whose record is under either spelling is no missing head, a record no webhook marked counts
// as carrying nothing, and only the head with a record under neither is named missing. The control
// is a start read under one spelling of the repository, which names the head whose record is under
// the other missing.
func TestTheStartReadLooksUnderEverySpellingOfARepositoryTheBucketHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	githubSpelled, rowSpelled, unrecorded := head(83), head(84), head(85)
	run := atHead(gitHubRepository, githubSpelled.sha, checkRun(83, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, githubSpelled.number), "d83")
	h.putRecordAt(rowOwner, rowName, rowSpelled, h.completedRecord())
	for _, pull := range []fakePull{githubSpelled, rowSpelled, unrecorded} {
		h.seedHead(rowRepository, pull.number, pull.sha, "open", longAgo)
	}

	h.pass()

	wantStartMissing(t, h, unrecorded.number)
	wantStartCounts(t, startSummary(t, h), 3, 1, 1, true)
}

// A start read whose pass could not read the bucket's keys whole proves no spelling of a
// repository, so it reads each head's record under its row's lower-cased spelling alone, and
// judges a head only where the record found there carries it. A head whose record under that
// spelling carries nothing while its record under GitHub's, which a webhook marked, carries it is
// left unjudged, and so is a head with no record at all: the read names no head missing, counts no
// record uncarried and says it is not complete. The control is a start read that takes the row
// spelling's record for the head's and the miss for an absent record, which counts the first head
// uncarried and names the last missing.
func TestAStartReadWhoseMarksReadFailedJudgesOnlyAHeadItsRowsSpellingFindsCarried(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	failingMarks(h.reconciler)
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	twoSpellings, carriedAtTheRow, unrecorded := head(86), head(87), head(89)
	run := atHead(gitHubRepository, twoSpellings.sha, checkRun(86, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, twoSpellings.number), "d86")
	h.putRecordAt(rowOwner, rowName, twoSpellings, h.completedRecord())
	carried := h.completedRecord()
	carried.Webhook, carried.WebhookAt = true, h.ciClock.Now().UnixMilli()
	h.putRecordAt(rowOwner, rowName, carriedAtTheRow, carried)
	for _, pull := range []fakePull{twoSpellings, carriedAtTheRow, unrecorded} {
		h.seedHead(rowRepository, pull.number, pull.sha, "open", longAgo)
	}

	h.pass()

	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), 1, 0, 0, false)
}

// A read that restores only what a record's snapshot leaves out -- here the App id of a run, which
// a listener of an earlier release drops at its writes -- changes the record, which the pass line's
// records counts, and repairs nothing, so it logs no repair line; the read that makes a head's
// missing record in the same pass logs one. The control is a repair line for every read that
// changed a record, which names the head whose App id was restored too.
func TestAReadThatRestoresOnlyMetadataLogsNoRepair(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	restored, missing := fakePull{number: 7, sha: headSHA}, head(88)
	h.listHeads(restored, missing)
	h.putOlderListenerRecord(h.completedRecord())
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.github.setCheckRuns(gitHubRepository, missing.sha,
		atHead(gitHubRepository, missing.sha, checkRun(88, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))

	h.pass()

	if state := h.stateAt(gitHubRepository, restored.number, restored.sha); state == nil || state.Checks["ci-ok"].AppID != strconv.Itoa(otherApp) {
		t.Fatalf("the read left the record %+v, want ci-ok's App id restored", state)
	}
	if records := number(t, h.passLine(), "records"); records != 2 {
		t.Errorf("the pass line counts %d records changed, want the restored one and the made one", records)
	}
	repairs := h.lines(repairedLine)
	if len(repairs) != 1 || repairs[0]["pr"] != float64(missing.number) || repairs[0]["sha"] != missing.sha {
		t.Errorf("the pass logged the repairs %v, want only pull request %d's", repairs, missing.number)
	}
}
