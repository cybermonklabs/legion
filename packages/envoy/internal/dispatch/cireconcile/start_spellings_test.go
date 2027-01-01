package cireconcile

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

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

// TestAStartReadBesideAMarkTheLeaderCannotReadJudgesEachHead: a read of the marks that left a record out
// still names every repository, so the start read finds the head with no record.
func TestAStartReadBesideAMarkTheLeaderCannotReadJudgesEachHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		return marksPartlyUnread{writer, new([]cirecord.MarksCursor), false}, err
	}
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	recorded, unrecorded := head(93), head(94)
	run := atHead(gitHubRepository, recorded.sha, checkRun(93, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, recorded.number), "d93")
	for _, pull := range []fakePull{recorded, unrecorded} {
		h.seedHead(rowRepository, pull.number, pull.sha, "open", longAgo)
	}

	h.pass()

	wantStartMissing(t, h, unrecorded.number)
	wantStartCounts(t, startSummary(t, h), 2, 1, 0, true)
}

// TestAStartReadBesideAnAnswerOfAMemberThatIsStillStartingCountsNoHeadAsMissing: a member of the bucket's
// copies that has no Raft node yet holds nothing and names itself as the leader. The start read takes no
// names from its answer, so a head whose record the bucket holds under GitHub's spelling stays unjudged.
func TestAStartReadBesideAnAnswerOfAMemberThatIsStillStartingCountsNoHeadAsMissing(t *testing.T) {
	t.Parallel()
	member := testnats.StartStartingMember(t, testnats.URL(t), "KV_"+cievidence.BucketName)
	h := newHarnessOn(t, verdictAppID, member.URL())
	h.startListener()
	open := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		return marksOfAStartingMember{writer, member}, err
	}
	h.github.setRepository(rowRepository, gitHubRepository, repositoryID)
	recorded := head(95)
	run := atHead(gitHubRepository, recorded.sha, checkRun(95, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.post("check_run", webhookFor("check_run", run, recorded.number), "d95")
	h.seedHead(rowRepository, recorded.number, recorded.sha, "open", longAgo)

	h.pass()

	wantStartMissing(t, h)
	wantStartCounts(t, startSummary(t, h), 0, 0, 0, false)
	if line := h.passLine(); line["marks_read"] != false {
		t.Errorf("the pass line says %v, want marks_read false", line)
	}
}

type marksOfAStartingMember struct {
	Writer
	member *testnats.StartingMember
}

func (w marksOfAStartingMember) ReadMarks(ctx context.Context, now, since time.Time, cursor cirecord.MarksCursor) (cirecord.Marks, error) {
	w.member.Answers(func(ofSubjects bool) bool { return !ofSubjects })
	defer w.member.Answers(nil)
	return w.Writer.ReadMarks(ctx, now, since, cursor)
}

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
