//go:build testhooks

package cievents

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	uninstalledRepo = "octo-org/uninstalled-repo"
	gapEnd          = 30
)

type proofRig struct{ *silentRig }

func newProofRig(t *testing.T) *proofRig {
	t.Helper()
	return &proofRig{newSilentRig(t)}
}

func (rig *proofRig) endsGap(minute int) {
	rig.t.Helper()
	rig.gap(rig.epoch, mins(minute), true)
}

func (rig *proofRig) whole(n int) string {
	rig.t.Helper()
	sha := rig.head(n)
	rig.ended(n, sha, "", mins(0))
	rig.suites[sha] = []gitHubSuite{rig.passed(n, 0)}
	return sha
}

func (rig *proofRig) passed(n, minute int) gitHubSuite {
	return gitHubSuite{id: int64(n) * 10, app: testApp, status: "COMPLETED", conclusion: "SUCCESS", at: mins(minute)}
}

func (rig *proofRig) approve(n int, sha string) {
	rig.t.Helper()
	rig.exec(`insert into pull_request_window_facts (repo, number, head_sha, review_decision, review_decision_head) values ($1, $2, $3, 'APPROVED', $3)`, testRepo, n, sha)
}

func (rig *proofRig) unproved(sha string) (unproved bool) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), `select ci_head_unproved($1, $2)`, testRepo, sha).Scan(&unproved); err != nil {
		rig.t.Fatal(err)
	}
	return unproved
}

func (rig *proofRig) serveCounts() int64 {
	rig.t.Helper()
	state, err := ReadLaneState(rig.t.Context(), rig.pool)
	if err != nil {
		rig.t.Fatal(err)
	}
	return state.ComparisonsOwed
}

func (rig *proofRig) want(when, sha string, unproved bool, serve int64) {
	rig.t.Helper()
	if got, counts := rig.unproved(sha), rig.serveCounts(); got != unproved || counts != serve {
		rig.t.Fatalf("%s: the commit waits for its comparison %t and serve refuses for %d commits, want %t and %d\n%s", when, got, counts, unproved, serve, rig.logs)
	}
}

func (rig *proofRig) running(n int) string {
	rig.t.Helper()
	sha := rig.head(n)
	rig.goesOn(n, sha, "", mins(0))
	id := int64(n) * 10
	rig.suites[sha] = []gitHubSuite{{id: id, app: testApp, status: "IN_PROGRESS", at: mins(0)}}
	rig.showsCommit(sha, gitHubRun{id: id + 2, suite: id, app: testApp, attempt: 1, status: "in_progress", checks: []gitHubCheck{{id + 1, "in_progress", 1}}})
	return sha
}

func (rig *proofRig) ends(n int, sha string, at time.Time) {
	id := int64(n) * 10
	rig.suites[sha] = []gitHubSuite{{id: id, app: testApp, status: "COMPLETED", conclusion: "SUCCESS", at: at}}
	rig.showsCommit(sha, gitHubRun{id: id + 2, suite: id, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{id + 1, "completed", 1}}})
}

func (rig *proofRig) readsTheLists(minute int) {
	rig.t.Helper()
	if read := rig.readsAt(minute); len(read) != len(threeLists) {
		rig.t.Fatalf("the pass at %d minutes read %v, want the three lists of the commit\n%s", minute, read, rig.logs)
	}
}

func (rig *proofRig) readsAt(minute int) []string {
	rig.t.Helper()
	read := rig.passAt(mins(minute), time.Minute)
	rig.apply()
	return read
}

func (rig *proofRig) recordsFetch(published time.Time) {
	rig.t.Helper()
	rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at,
			fetched_published_at, oldest_open_published_at) values ($1, 0, $2, 0, $3, $3, $3, $3)
		on conflict (durable, worker) do update set fetched_published_at = $3, oldest_open_published_at = $3`,
		cievidence.NotificationsDurable, rig.epoch, published)
}

// After a gap of the lane no merge passes for an open head until GitHub's answer was
// compared with the record. The repair asks by itself, for each such commit at most a day, and a commit that
// it could not prove stays held, is named once and no longer holds serve back. GitHub makes a queued suite for
// each App at every push, and calls a suite queued while some of its runs have ended, so one counts only where its
// App has reported a run in the repository. A run that only the repair read has no repository id, and the runs of a
// renamed repository keep its old name. A status at a merge group's head is proved by a read of the whole commit, which lists the
// statuses too. A gap can be recorded after a whole read that began after its end, and that
// read proves the commit once the intake has applied its last answer. Controls: the question goes out
// at once and not 2 minutes after the gap; the time of a suite alone decides; the question that follows a read
// waits for its distance; a suite that the record holds open counts as known before the read; the read stops at
// its first list while a run goes on; a queued suite is passed over because the record holds no run of it; the
// verdict App alone is left out; the begin of a read is not compared with the gap's end; a commit is asked again
// after its day; a repository without an installation counts; serve does not count the commits; an answer counts as
// applied only once the row of the intake's position names none as open; an answer that is delivered and not
// acknowledged counts as applied; a durable that the hub lost counts as empty.
func TestAGapWithoutReceiptsHoldsAnOpenHeadUntilItIsCompared(t *testing.T) {
	t.Parallel()
	row := func(name string, run func(t *testing.T, rig *proofRig)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newProofRig(t))
		})
	}

	row("nothing was lost", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		generation := func() (n int64) {
			if err := rig.pool.QueryRow(t.Context(), `select generation from ci_window_evidence_stamp($1, $2)`, testRepo, sha).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		rig.want("before the gap", sha, false, 0)
		before := generation()
		rig.endsGap(gapEnd)
		rig.want("once the gap is recorded", sha, true, 1)
		rig.wantAsked(gapEnd + 1)
		rig.wantAsked(gapEnd+2, sha)
		rig.want("after the answer", sha, false, 0)
		if after := generation(); after != before {
			t.Errorf("the proof moved the generation from %d to %d, so the stored view no longer counts", before, after)
		}
		rig.wantAsked(gapEnd + 7)
		if lines := rig.gapLines(); !slices.Equal(lines, []string{"INFO started 1", "INFO ended 0"}) {
			t.Errorf("the passes logged %q, want one start with one head and one end with none", lines)
		}
	})
	row("the gap took a second run that failed", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: 77, app: testApp, status: "COMPLETED", conclusion: "FAILURE", at: mins(15)})
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}},
			gitHubRun{id: 78, suite: 77, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{79, "completed", 1}}, conclusion: "failure"})
		rig.endsGap(gapEnd)
		if read := rig.readsAt(gapEnd + 2); len(read) != len(threeLists) {
			t.Fatalf("the pass read %v, want the three lists of the commit\n%s", read, rig.logs)
		}
		rig.want("after the whole read alone", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows it", sha, false, 0)
	})
	for _, attempt := range []struct {
		name, status string
		minute       int
	}{
		{"attempt 2 ended", "completed", 25},
		{"attempt 2 runs", "in_progress", 25},
		{"attempt 2 runs, and its suite has the time of attempt 1", "in_progress", 15},
	} {
		row(attempt.name, func(t *testing.T, rig *proofRig) {
			sha := rig.head(2001)
			run := gitHubRun{id: 501, suite: 500, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{502, "completed", 1}}}
			rig.holdsCommit(sha, run)
			rig.moved(sha)
			run.attempt, run.status, run.checks = 2, attempt.status, append(run.checks, gitHubCheck{503, attempt.status, 2})
			rig.showsCommit(sha, run)
			suite := gitHubSuite{id: 500, app: testApp, status: strings.ToUpper(attempt.status), at: mins(attempt.minute)}
			if attempt.status == "completed" {
				suite.conclusion = "SUCCESS"
			}
			rig.suites[sha] = []gitHubSuite{suite}
			rig.endsGap(gapEnd)
			rig.readsTheLists(gapEnd + 2)
			rig.want("after the first question", sha, true, 1)
			rig.wantAsked(gapEnd+3, sha)
			rig.want("after the second question", sha, false, 0)
			if whole := readHead(t, rig.pool, testRepo, sha).Whole(); whole != (attempt.status == "completed") {
				t.Errorf("after the read of attempt 2, which GitHub calls %s, the record is whole %t", attempt.status, whole)
			}
		})
	}
	runs := func(rig *proofRig, sha string) {
		rig.openRun(80, 77, sha, testApp, mins(10))
		rig.attempt(attemptSeed{run: 78, attempt: 1, suite: 77, sha: sha, status: "in_progress", startedAt: new(mins(10)), updatedAt: mins(10),
			firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(10))})
		rig.suite(suiteSeed{id: 77, sha: sha, status: "in_progress", updatedAt: mins(10), firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(10))})
	}
	for _, lost := range []struct {
		name  string
		holds func(rig *proofRig, sha string)
		state gitHubSuite
		shows gitHubRun
	}{
		{"the gap took the run of another App's suite that was queued", func(rig *proofRig, sha string) {
			rig.suite(suiteSeed{id: 77, app: otherApp, sha: sha, status: "queued", updatedAt: mins(5), firstStored: mins(5), firstDelivery: new(mins(5)), lastDeliv: new(mins(5))})
		}, gitHubSuite{id: 77, app: otherApp, status: "COMPLETED", conclusion: "FAILURE", at: mins(15)},
			gitHubRun{suite: 77, app: otherApp, status: "completed", checks: []gitHubCheck{{79, "completed", 1}}}},
		{"the gap took the failed end of a second suite", runs, gitHubSuite{id: 77, app: testApp, status: "COMPLETED", conclusion: "FAILURE", at: mins(15)},
			gitHubRun{id: 78, suite: 77, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{79, "completed", 1}, {80, "completed", 1}}}},
		{"the gap took a failed job of a second suite that still runs", runs, gitHubSuite{id: 77, app: testApp, status: "IN_PROGRESS", at: mins(15)},
			gitHubRun{id: 78, suite: 77, app: testApp, attempt: 1, status: "in_progress", checks: []gitHubCheck{{80, "in_progress", 1}, {79, "completed", 1}}}},
		{"the gap took a failed run of a queued suite whose App the repair read at an earlier commit", func(rig *proofRig, _ string) {
			rig.doneRun(95, 94, headSHA(2002), otherApp, mins(1))
			rig.exec(`update ci_check_runs set repository_id = 0 where check_run_id = 95`)
		}, gitHubSuite{id: 77, app: otherApp, status: "QUEUED", at: mins(15)},
			gitHubRun{suite: 77, app: otherApp, status: "queued", checks: []gitHubCheck{{79, "completed", 1}, {80, "queued", 1}}}},
		{"the gap took a failed run of a queued suite whose App reported under the repository's old name", func(rig *proofRig, _ string) {
			rig.doneRun(95, 94, headSHA(2002), otherApp, mins(1))
			rig.exec(`update ci_check_runs set repo = 'octo-org/old-name' where check_run_id = 95`)
		}, gitHubSuite{id: 77, app: otherApp, status: "QUEUED", at: mins(15)},
			gitHubRun{suite: 77, app: otherApp, status: "queued", checks: []gitHubCheck{{79, "completed", 1}, {80, "queued", 1}}}},
	} {
		row(lost.name, func(t *testing.T, rig *proofRig) {
			sha := rig.whole(2001)
			rig.exec(`update ci_check_runs set name = 'build' where head_sha = $1`, sha)
			lost.holds(rig, sha)
			rig.moved(sha)
			rig.suites[sha] = append(rig.suites[sha], lost.state)
			lost.shows.conclusion, lost.shows.checkName = "failure", "build"
			rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}, checkName: "build"}, lost.shows)
			rig.endsGap(gapEnd)
			rig.readsTheLists(gapEnd + 2)
			rig.want("after the first question", sha, true, 1)
			if !slices.ContainsFunc(readHead(t, rig.pool, testRepo, sha).Runs, func(run cievidence.CheckRun) bool {
				return run.ID == 79 && run.Name == "build" && run.Conclusion == cievidence.ConclusionFailure
			}) {
				t.Errorf("after the read the record does not hold the failed run\n%s", rig.logs)
			}
			rig.wantAsked(gapEnd+3, sha)
			rig.want("after the question that follows the read", sha, false, 0)
		})
	}
	row("a run that the record holds open and GitHub calls ended", func(t *testing.T, rig *proofRig) {
		sha := rig.running(2001)
		rig.ends(2001, sha, mins(15))
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows the read", sha, false, 0)
		if head := readHead(t, rig.pool, testRepo, sha); !head.Whole() {
			t.Errorf("after the read the record still lacks %s", gapText(head))
		}
	})
	row("a run goes on and nothing was lost", func(t *testing.T, rig *proofRig) {
		sha := rig.running(2001)
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows the read", sha, false, 0)
		if readHead(t, rig.pool, testRepo, sha).Whole() {
			t.Error("the record is whole while GitHub calls a run of the commit running")
		}
	})
	row("a run ends while its read waits for a place", func(t *testing.T, rig *proofRig) {
		numbers := map[string]int{}
		for n := range CIRepairReadsPerPass/leastWholeRequests + 1 {
			numbers[rig.running(2001+n)] = 2001 + n
		}
		rig.endsGap(gapEnd)
		read := strings.Join(rig.readsAt(gapEnd+2), " ")
		var left []string
		for sha := range numbers {
			if !strings.Contains(read, sha) {
				left = append(left, sha)
			}
		}
		if len(left) == 0 || len(left) == len(numbers) {
			t.Fatalf("the pass left %d of %d commits unread, want some\n%s", len(left), len(numbers), rig.logs)
		}
		for _, sha := range left {
			rig.ends(numbers[sha], sha, mins(gapEnd+3))
			for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_workflow_runs"} {
				rig.exec(`update `+table+` set status = 'completed', conclusion = 'success', last_delivery_at = $2, last_message_at = $2 where head_sha = $1`, sha, mins(gapEnd+3))
			}
			rig.exec(`update ci_check_suites set updated_at = $2, completed_attempt = 1 where head_sha = $1`, sha, mins(gapEnd+3))
			rig.moved(sha)
		}
		rig.want("before the next question", left[0], true, int64(len(numbers)))
		rig.pass(gapEnd + 14)
		rig.want("after ten minutes of silence", left[0], false, 0)
	})
	for _, answers := range []struct {
		name                           string
		recorded, applied, twice, lost bool
	}{
		{name: "applied, and none follows", recorded: true, applied: true},
		{name: "delivered twice", recorded: true, twice: true},
		{name: "delivered and not yet applied"},
		{name: "in no durable of the hub", recorded: true, lost: true},
	} {
		row("a further message after the read, its last answers "+answers.name, func(t *testing.T, rig *proofRig) {
			addAnswersDurable(t, rig.js)
			sha := rig.running(2001)
			rig.endsGap(gapEnd)
			rig.recordsFetch(mins(gapEnd))
			if read := rig.passAt(mins(gapEnd+2), time.Minute); len(read) != len(threeLists) {
				t.Fatalf("the pass read %v, want the three lists\n%s", read, rig.logs)
			}
			delivered := fetchOpen(t, rig.js, testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
			if answers.recorded {
				rig.recordsFetch(mins(gapEnd + 2).Add(-time.Second))
			}
			if answers.applied {
				rig.apply()
				settle(t, delivered, (*natsgo.Msg).AckSync)
			}
			if answers.lost {
				if err := rig.js.DeleteConsumer(testnatsstream.NotificationsStream, cievidence.NotificationsDurable); err != nil {
					t.Fatal(err)
				}
			}
			rig.exec(`update ci_check_runs set last_delivery_at = $2, last_message_at = $2 where head_sha = $1`, sha, mins(gapEnd+3))
			rig.moved(sha)
			rig.wantAsked(gapEnd+14, sha)
			if answers.applied {
				rig.want("after the question of the new row", sha, false, 0)
				return
			}
			rig.want("before the answers of the read are applied", sha, true, 1)
			if answers.lost {
				return
			}
			if answers.twice {
				settle(t, delivered, (*natsgo.Msg).Nak)
				delivered = fetchOpen(t, rig.js, testnatsstream.NotificationsStream, cievidence.NotificationsDurable)
			}
			rig.recordsFetch(mins(gapEnd + 2).Add(-time.Second))
			rig.apply()
			settle(t, delivered, (*natsgo.Msg).AckSync)
			rig.wantAsked(gapEnd+15, sha)
			rig.want("after them", sha, false, 0)
		})
	}
	row("GitHub's lists leave out a run that the record holds open", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.openRun(20019, 20010, sha, testApp, mins(1))
		rig.moved(sha)
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}})
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows the read", sha, false, 0)
		if !slices.ContainsFunc(readHead(t, rig.pool, testRepo, sha).Runs, func(run cievidence.CheckRun) bool {
			return run.ID == 20019 && run.Status == cievidence.RunInProgress
		}) {
			t.Error("the record no longer holds the run that GitHub's lists leave out")
		}
	})
	row("the suite ended once more in the same second, with another result", func(_ *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		again := rig.passed(2001, 0)
		again.conclusion = "FAILURE"
		rig.suites[sha] = []gitHubSuite{again}
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}, conclusion: "failure"})
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
	})
	row("a queued suite of another App of which the record holds a run", func(_ *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.doneRun(95, 94, sha, otherApp, mins(1))
		rig.moved(sha)
		rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: 94, app: otherApp, status: "QUEUED", at: mins(15)})
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}},
			gitHubRun{suite: 94, app: otherApp, status: "queued", checks: []gitHubCheck{{95, "completed", 1}}})
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows the read", sha, false, 0)
	})
	row("a queued suite without a run whose App reported at an earlier commit", func(_ *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.doneRun(95, 94, headSHA(2002), otherApp, mins(1))
		rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: 77, app: otherApp, status: "QUEUED", at: mins(15)})
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}},
			gitHubRun{suite: 77, app: otherApp, status: "queued"})
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.want("after the first question", sha, true, 1)
		rig.wantAsked(gapEnd+3, sha)
		rig.want("after the question that follows the read", sha, false, 0)
	})
	row("new ends of the suites of Dispatch's two Apps", func(_ *testing.T, rig *proofRig) {
		rig.step.VerdictAppID = "4343"
		sha := rig.whole(2001)
		rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: 92, app: ownApp, status: "COMPLETED", conclusion: "SUCCESS", at: mins(29)},
			gitHubSuite{id: 93, app: 4343, status: "COMPLETED", conclusion: "SUCCESS", at: mins(29)})
		rig.endsGap(gapEnd)
		rig.wantAsked(gapEnd+2, sha)
		rig.want("after the first question", sha, false, 0)
	})
	row("a second gap ends after the read began", func(_ *testing.T, rig *proofRig) {
		sha := rig.running(2001)
		rig.endsGap(gapEnd)
		rig.readsTheLists(gapEnd + 2)
		rig.endsGap(gapEnd + 3)
		rig.readsTheLists(gapEnd + 5)
		rig.want("after the question that follows the first read", sha, true, 1)
		rig.wantAsked(gapEnd+6, sha)
		rig.want("after the question that follows the second read", sha, false, 0)
	})
	row("suites that prove nothing and lack nothing", func(t *testing.T, rig *proofRig) {
		first, second := rig.whole(2001), rig.whole(2002)
		rig.suites[first] = append(rig.suites[first], gitHubSuite{id: 91, app: otherApp, status: "QUEUED", at: mins(29)})
		rig.suites[second] = append(rig.suites[second], gitHubSuite{id: 93, app: otherApp, status: "COMPLETED", conclusion: "SUCCESS", at: mins(20)})
		rig.showsCommit(second, gitHubRun{id: 20022, suite: 20020, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20021, "completed", 1}}},
			gitHubRun{suite: 93, app: otherApp, status: "completed", checks: []gitHubCheck{{94, "completed", 1}}})
		rig.endsGap(gapEnd)
		read := rig.readsAt(gapEnd + 2)
		if len(read) != len(threeLists) || slices.ContainsFunc(read, func(key string) bool { return !strings.Contains(key, second) }) {
			t.Errorf("the pass read %v, want the lists of the commit with a finished suite of another App alone", read)
		}
		if rig.unproved(first) || !rig.unproved(second) {
			t.Errorf("the commits wait for their comparison: %t, %t, want false, true\n%s", rig.unproved(first), rig.unproved(second), rig.logs)
		}
	})
	row("the time of the first fact decides", func(t *testing.T, rig *proofRig) {
		after, before := rig.head(2001), rig.head(2002)
		for n, sha := range map[int]string{2001: after, 2002: before} {
			rig.ended(n, sha, "", mins(40))
			rig.suites[sha] = []gitHubSuite{rig.passed(n, 40)}
		}
		rig.exec(`update ci_check_suites set created_at = $1 where head_sha = $2`, mins(gapEnd+6), after)
		rig.exec(`update ci_check_suites set created_at = $1 where head_sha = $2`, mins(gapEnd-1), before)
		rig.exec(`update ci_check_runs set check_suite_created_at = $1`, mins(gapEnd+6))
		rig.endsGap(gapEnd)
		rig.want("a commit pushed 6 minutes after the gap", after, false, 1)
		rig.want("a commit pushed before the gap", before, true, 1)
		rig.exec(`update ci_check_runs set check_suite_created_at = null where head_sha = $1`, after)
		rig.want("of which a check run was read without its suite's time", after, false, 1)
		rig.exec(`update ci_check_suites set stub = true, status = '', conclusion = '', created_at = $2 where head_sha = $1`, before, mins(gapEnd+6))
		rig.exec(`update ci_check_runs set check_suite_created_at = $1 where head_sha = $2`, mins(gapEnd-1), before)
		rig.exec(`delete from ci_workflow_runs where head_sha = $1`, before)
		rig.want("of which only a check run arrived", before, true, 1)
		rig.exec(`update ci_check_runs set check_suite_created_at = null where head_sha = $1`, before)
		rig.want("of which only a check run without its suite's time arrived", before, true, 1)
	})
	row("a commit known only from a status, and one that is not known", func(_ *testing.T, rig *proofRig) {
		before, after, unknown := rig.head(2001), rig.head(2002), rig.head(2003)
		rig.deliver(before, "ci/old", mins(gapEnd-1), mins(gapEnd-1))
		rig.deliver(after, "ci/old", mins(gapEnd+6), mins(gapEnd+6))
		rig.endsGap(gapEnd)
		rig.want("a commit whose status was made before the gap's end", before, true, 1)
		rig.want("a commit whose status was made 6 minutes after it", after, false, 1)
		rig.want("a commit of which Dispatch knows nothing", unknown, false, 1)
	})
	row("the gap is open, then its receipts are matched", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.gap(rig.epoch, mins(gapEnd), false)
		rig.intakeAt(mins(gapEnd), mins(gapEnd))
		rig.wantAsked(gapEnd + 5)
		rig.want("while the gap is open", sha, true, 1)
		rig.intakeAt(mins(gapEnd+1), mins(gapEnd+1))
		rig.exec(`insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			values ($1, 1, 1, 1, $2, $2, 'waiting')`, rig.epoch, mins(gapEnd))
		rig.wantAsked(gapEnd + 10)
		rig.want("while its range waits for the receipts", sha, true, 1)
		rig.exec(`update ci_loss_recovery set phase = 'finished'`)
		rig.wantAsked(gapEnd+15, sha)
		rig.want("after the answer", sha, false, 0)
	})
	row("a second gap ends before the answer is stored", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.endsGap(gapEnd)
		rig.refuse = func([]string) bool {
			rig.refuse = func([]string) bool { return false }
			rig.endsGap(gapEnd + 3)
			return false
		}
		rig.wantAsked(gapEnd+2, sha)
		rig.want("after the answer to a question from before the second gap", sha, true, 1)
		rig.wantAsked(gapEnd+5, sha)
		rig.want("after the next answer", sha, false, 0)
	})
	row("GitHub refuses each answer for a day", func(t *testing.T, rig *proofRig) {
		sha, closed := rig.whole(2001), rig.whole(2002)
		rig.openHead(uninstalledRepo, 3001, headSHA(3001))
		rig.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, latest_check_runs_count, lists_pull_request,
				updated_at, completed_attempt, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select 30010, 77, $1, $2, app_id, app_slug, status, conclusion, 0, true, updated_at, 1, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, 1, 1, 's'
			from ci_check_suites where head_sha = $3`, uninstalledRepo, headSHA(3001), sha)
		rig.refuse = func([]string) bool { return true }
		rig.endsGap(gapEnd)
		rig.want("before the first pass", sha, true, 3)
		rig.pass(gapEnd + 2)
		rig.want("after a pass that found no installation for one repository", sha, true, 2)
		rig.exec(`update pull_request_heads set state = 'closed' where head_sha = $1`, closed)
		rig.want("after one pull request was closed", sha, true, 1)
		for minute := gapEnd + 32; minute < gapEnd+1440; minute += 30 {
			rig.pass(minute)
		}
		rig.want("before the day is over", sha, true, 1)
		if after, err := UnprovedAfterReads(t.Context(), rig.pool, testRepo, sha); err != nil || after {
			t.Errorf("before the last line a full backfill reads the commit: %t, %v, want false", after, err)
		}
		asked := len(rig.questions)
		rig.pass(gapEnd + 1445)
		rig.want("after the day", sha, true, 0)
		rig.pass(gapEnd + 1450)
		if rig.named(sha) != 1 || rig.named(closed) != 0 || len(rig.questions) != asked {
			t.Errorf("the log names the commit %d times and the closed one %d times, and %d questions came after the day, want 1, 0 and 0\n%s",
				rig.named(sha), rig.named(closed), len(rig.questions)-asked, rig.logs)
		}
		if lines := rig.gapLines(); !slices.Equal(lines, []string{"INFO started 3", "ERROR ended 1"}) {
			t.Errorf("the passes logged %q, want an end that is an ERROR with one head", lines)
		}
		if after, err := UnprovedAfterReads(t.Context(), rig.pool, testRepo, sha); err != nil || !after {
			t.Errorf("after the last line a full backfill reads the commit: %t, %v, want true", after, err)
		}
		rig.exec(`insert into ci_lane_controls (generation, id, op, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
			select coalesce(max(generation), 0) + 1, 'proof', 'activate', 'd', $1, $2, 1, 'proof', '{}' from ci_lane_controls`, mins(0), int64(testEpoch))
		var activation int64
		if err := rig.pool.QueryRow(t.Context(), `select max(generation) from ci_lane_controls`).Scan(&activation); err != nil {
			t.Fatal(err)
		}
		if _, err := applyCover(t, rig.pool, coverOf(t, sha, activation, testEpoch, 5, true, nil, 900)); err != nil {
			t.Fatal(err)
		}
		rig.want("after a full backfill's cover", sha, false, 0)
	})
	row("a pull request that is closed and opened again", func(t *testing.T, rig *proofRig) {
		often, late := rig.whole(2001), rig.whole(2002)
		state := func(sha, state string) {
			rig.exec(`update pull_request_heads set state = $1 where head_sha = $2`, state, sha)
		}
		state(late, "closed")
		rig.refuse = func(shas []string) bool { return slices.Contains(shas, often) }
		rig.endsGap(gapEnd)
		for hour := 0; hour <= 24; hour += 2 {
			if state(often, "open"); hour%10 == 8 {
				state(often, "closed")
			}
			rig.pass(gapEnd + 3 + hour*60)
		}
		state(often, "open")
		rig.pass(gapEnd + 5 + 24*60)
		rig.want("a day after its first question", often, true, 0)
		if rig.named(often) != 1 {
			t.Errorf("the log names the commit %d times a day after its first question, want once\n%s", rig.named(often), rig.logs)
		}
		state(late, "open")
		rig.want("once the other is open again", late, true, 1)
		rig.pass(gapEnd + 30*60)
		rig.want("30 hours after the gap", late, false, 0)
	})
	row("a status and a lost run at one commit", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		rig.deliver(sha, "ci/old", testStart, mins(10))
		rig.set(statusRead(sha, "ci/old"), githubFailure("ci/old"))
		rig.refuse = func([]string) bool { return true }
		rig.endsGap(gapEnd)
		if read := rig.readsAt(gapEnd + 2); !slices.Equal(read, []string{statusRead(sha, "ci/old")}) || rig.heldByGap(sha, "ci/old") {
			t.Fatalf("the pass read %v and the status is held %t, want its read and no hold", read, rig.heldByGap(sha, "ci/old"))
		}
		rig.want("after the read of the status", sha, true, 1)
		rig.refuse = func([]string) bool { return false }
		rig.wantAsked(gapEnd+12, sha)
		rig.want("after the question", sha, false, 0)
	})
	row("a merge group's head whose statuses the gap left unproved", func(t *testing.T, rig *proofRig) {
		sha := headSHA(2001)
		rig.ended(2001, sha, "merge_group", mins(0))
		rig.suites[sha] = []gitHubSuite{rig.passed(2001, 0)}
		rig.deliver(sha, "ci/required", mins(1), mins(1))
		rig.deliver(sha, "ci/changed", mins(1), mins(1))
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}})
		rig.showsStatuses(sha, map[string]string{"ci/changed": "failure"})
		rig.endsGap(gapEnd)
		if !rig.heldByGap(sha, "ci/required") || !rig.heldByGap(sha, "ci/changed") {
			t.Fatal("before the read the gap does not hold both statuses")
		}
		if plans, err := rig.step.planWhole(t.Context(), []HeadRef{{Repo: testRepo, SHA: sha}}); err != nil || !slices.Equal(plans, []wholePlan{{requests: 4, statuses: true}}) {
			t.Errorf("the whole read is planned as %+v (%v), want 4 requests with the statuses", plans, err)
		}
		want := append(threeListReads(sha), listRead(lanerepair.Statuses(), sha, 1))
		if read := rig.readsAt(gapEnd + 2); !slices.Equal(read, want) {
			t.Fatalf("the pass read %v, want %v\n%s", read, want, rig.logs)
		}
		if rig.heldByGap(sha, "ci/required") || rig.heldByGap(sha, "ci/changed") {
			t.Error("after the read the gap still holds a status")
		}
		if got := statusesOf(readHead(t, rig.pool, testRepo, sha), "ci/changed"); len(got) != 1 || got[0].State != "failure" {
			t.Errorf("after the read the record serves %+v, want the failure that the gap took", got)
		}
		rig.wantAsked(gapEnd + 12)
	})
	row("the order of the questions", func(t *testing.T, rig *proofRig) {
		const heads, approved, silent = 900, 60, 500
		exec := func(sql string, args ...any) { t.Helper(); rig.exec(sql, args...) }
		exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at)
			select $1, g, lpad(to_hex(167772160 + g), 40, '0'), 'open', $2::timestamptz - g * interval '1 second' from generate_series(1, $3::int) g`, testRepo, mins(0), heads)
		exec(`insert into pull_request_window_facts (repo, number, head_sha, review_decision, review_decision_head)
			select repo, number, head_sha, 'APPROVED', head_sha from pull_request_heads where number > $1`, heads-approved)
		exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, latest_check_runs_count, lists_pull_request,
				updated_at, completed_attempt, first_stored_at, first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select g, $1, $2, lpad(to_hex(167772160 + g), 40, '0'), $3, 'app', 'completed', 'success', 0, true, $4, 1, $4, $4, $4, $4, g, 1, 's' || g from generate_series(1, $5::int) g`,
			testRepoID, testRepo, testApp, mins(0), heads)
		exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, run_started_at, updated_at, first_stored_at, first_delivery_at,
				last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select g, 1, g, $1, lpad(to_hex(167772160 + g), 40, '0'), '.github/workflows/ci.yaml', 'merge_group', 'in_progress', $2, $2, $2, $2, $2, $2, g, 1, 'r' || g
			from generate_series(5001, 5000 + $3::int) g`, testRepo, mins(0), silent)
		exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion, run_started_at, updated_at, first_stored_at,
				first_delivery_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
			select 10000 + g, 1, g, $1, lpad(to_hex(167772160 + g), 40, '0'), '.github/workflows/ci.yaml', 'pull_request', 'completed', 'success', $2, $2, $2, $2, $2, $2, g, 1, 'e' || g
			from generate_series(1, $3::int) g`, testRepo, mins(0), heads)
		exec(`insert into ci_head_evidence (repo, head_sha, generation) select $1, lpad(to_hex(167772160 + g), 40, '0'), 1
			from generate_series(1, 5000 + $2::int) g where g <= $3 or g > 5000`, testRepo, silent, heads)
		for n := 1; n <= heads; n++ {
			rig.suites[headSHA(n)] = []gitHubSuite{{id: int64(n), app: testApp, status: "COMPLETED", conclusion: "SUCCESS", at: mins(0)}}
		}
		rig.endsGap(gapEnd)
		kind := func(sha string) string {
			switch {
			case sha > headSHA(5000):
				return "silent"
			case sha > headSHA(heads-approved):
				return "approved"
			}
			return "open"
		}
		questions := rig.pass(gapEnd + 2)
		counts := map[string]int{}
		for i, question := range questions {
			for _, sha := range question {
				counts[kind(sha)]++
				if of := kind(sha); of == "approved" && i > 1 || of == "open" && i < len(questions)-2 {
					t.Errorf("question %d of %d asks about a commit that is %s", i+1, len(questions), of)
				}
			}
		}
		if len(questions) != QuestionsPerPass || counts["approved"] != approved || counts["open"] != commitsPerQuestion ||
			counts["silent"] != (QuestionsPerPass-1)*commitsPerQuestion-approved {
			t.Errorf("%d questions ask about %v, want 8 with all approved heads, one query of other heads, and silent commits in the rest", len(questions), counts)
		}
		next := headSHA(700)
		if !rig.unproved(next) {
			t.Fatal("the pass asked about the commit that is to be approved")
		}
		rig.approve(700, next)
		if questions := rig.pass(gapEnd + 7); len(questions) == 0 || questions[0][0] != next {
			t.Errorf("the next pass asks first about %v, want the commit that was approved", questions[:min(len(questions), 1)])
		}
	})
	row("silent commits whose queries fail leave the last query to another open head", func(t *testing.T, rig *proofRig) {
		sha := rig.whole(2001)
		var silent []string
		for n := range 60 {
			queued := headSHA(6000 + n)
			rig.goesOn(6000+n, queued, "merge_group", mins(0))
			silent = append(silent, queued)
		}
		rig.refuse = func(shas []string) bool {
			return slices.ContainsFunc(shas, func(s string) bool { return slices.Contains(silent, s) })
		}
		rig.endsGap(gapEnd)
		if questions := rig.pass(gapEnd + 2); len(questions) != QuestionsPerPass || !slices.Contains(questions[len(questions)-1], sha) {
			t.Errorf("the pass sends %d questions, the last about %v, want 8 and the open head in the last", len(questions), questions[len(questions)-1])
		}
	})
	row("the other commits of the day before the gap", func(t *testing.T, rig *proofRig) {
		sha, queued := rig.whole(2001), headSHA(7001)
		rig.ended(7001, queued, "merge_group", mins(20))
		rig.suites[queued] = []gitHubSuite{rig.passed(7001, 20)}
		rig.endsGap(gapEnd)
		if questions := slices.Concat(rig.pass(gapEnd + 2)...); !slices.Equal(questions, []string{sha, queued}) {
			t.Errorf("the pass asks about %v, want the open head and then the merge group's head", questions)
		}
		if rig.unproved(queued) || rig.serveCounts() != 0 {
			t.Error("the merge group's head still waits, or it holds serve back")
		}
	})
}

func TestServeRefusesWhileAComparisonAfterAGapIsOwed(t *testing.T) {
	t.Parallel()
	rig := newProofRig(t)
	rig.whole(2001)
	serve := func() error {
		tx, err := rig.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		return comparisonRefusal(t.Context(), tx)
	}
	if err := serve(); err != nil {
		t.Fatalf("before the gap serve refuses: %v", err)
	}
	rig.gap(rig.epoch, mins(gapEnd), false)
	if err := serve(); err == nil || !strings.Contains(err.Error(), "still open") {
		t.Errorf("while the gap is open serve says %v", err)
	}
	rig.exec(`update ci_event_gaps set closed_at = gap_to`)
	if err := serve(); err == nil || !strings.Contains(err.Error(), "1 heads of open pull requests") {
		t.Errorf("before the comparison serve says %v", err)
	}
	rig.pass(gapEnd + 2)
	if err := serve(); err != nil {
		t.Errorf("after the comparison serve refuses: %v\n%s", err, rig.logs)
	}
}
