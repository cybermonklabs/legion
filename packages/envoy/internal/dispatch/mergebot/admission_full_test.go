package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const buildServiceFull = "the build service is full"

type laterStagings struct {
	mergebot.StagingStore
	ahead time.Duration
}

func (s laterStagings) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	staging, dbNow, ok, err := s.StagingStore.InFlightStaging(ctx, repo)
	return staging, dbNow.Add(s.ahead), ok, err
}

type refusingFullEnd struct {
	mergebot.StagingStore
	refuse    bool
	lostReply bool
	calls     int
}

func (s *refusingFullEnd) EndFullStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, reason, mode string, issues map[int]string) (bool, error) {
	s.calls++
	if s.refuse {
		return false, nil
	}
	ended, err := s.StagingStore.EndFullStaging(ctx, repo, id, n, run, reason, mode, issues)
	if s.lostReply {
		return false, errors.Join(errors.New("the end's reply was lost after its commit"), err)
	}
	return ended, err
}

func fullServiceRig(t *testing.T, edit func(*mergebot.BuildTester)) (*stagingRig, *mergebot.BuildTester, mergebot.Staging) {
	t.Helper()
	r := newStagingRig(t)
	if _, err := r.p.Exec(t.Context(), `insert into projects(key,name,default_assignee) values('TEST','Test','alice')`); err != nil {
		t.Fatal(err)
	}
	for i := range r.group.Members {
		key := fmt.Sprintf("TEST-%d", i+1)
		if _, err := r.p.Exec(t.Context(), `insert into issues(key,project_key,number,title,status,created_by,rank)
			values($1,'TEST',$2,'A change','todo','{"kind":"user","id":"alice"}',$3)`, key, i+1, string(rune('U'+i))); err != nil {
			t.Fatal(err)
		}
		r.group.Members[i].Rank = mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: key}
	}
	r.recordGroup(t)
	for _, m := range r.group.Members {
		for i := range r.readiness.Snapshot.PullRequests {
			if r.readiness.Snapshot.PullRequests[i].Number == m.Number {
				r.readiness.Snapshot.PullRequests[i].Rank = m.Rank
			}
		}
	}
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		return acceptedIssueResults(), nil
	}
	startIssueTeller(t, r)
	tester, _ := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	if edit != nil {
		tester = mergebot.RestartBuildTesterWithForTest(t, tester, edit)
	}
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	s := r.first(t)
	if s.Tester != mergebot.TesterBuild || len(s.Members) != len(r.group.Members) || len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Verdict != "" {
		t.Fatalf("the build staging of every member was not sent: %+v; logs %s", s, r.logs.String())
	}
	return r, tester, s
}

func stagingReason(t *testing.T, r *stagingRig, id uuid.UUID) string {
	t.Helper()
	var reason string
	if err := r.p.QueryRow(t.Context(), `select coalesce(unknown_reason,'') from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, id).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

// fullPages counts the ERROR lines mergebot.BuildServiceFullMessage in the bot's log, each of which
// names the repository, the staging, its push 1 and a reason that says that the build service is
// full, as the merge bot's alert reads them.
func fullPages(t *testing.T, r *stagingRig, s mergebot.Staging) int {
	t.Helper()
	pages := 0
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if !strings.Contains(line, `level=ERROR msg="`+mergebot.BuildServiceFullMessage+`"`) {
			continue
		}
		pages++
		for _, want := range []string{" repo=" + stagingRepo + " ", " staging=" + s.ID.String() + " ", " push=1 ", ` reason="` + buildServiceFull + ": "} {
			if !strings.Contains(line, want) {
				t.Fatalf("the ERROR line %q does not hold %q", line, want)
			}
		}
	}
	return pages
}

type memberComment struct{ issue, body string }

func memberComments(t *testing.T, r *stagingRig, id uuid.UUID) map[int]memberComment {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select t.number,coalesce(c.issue_key,''),coalesce(c.body,'') from merge_bot_tells t
		left join comments c on c.id::text=t.comment_id where t.repo=$1 and t.staging=$2`, stagingRepo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	comments := map[int]memberComment{}
	for rows.Next() {
		var number int
		var c memberComment
		if err := rows.Scan(&number, &c.issue, &c.body); err != nil {
			t.Fatal(err)
		}
		comments[number] = c
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return comments
}

// A build Job that the build service does not admit within 60 minutes of its creation finds the
// service full, and a second try meets the same queue. So its staging ends at once: stalled, with
// no further push, no member marked as failed, and the infrastructure wait of 30 minutes for each
// member, in which no staging starts again. The staging's reason and each member's comment say that
// the build service is full, and the bot logs mergebot.BuildServiceFullMessage at ERROR once, in the
// pass that ends the staging, and not again at the pass after it. The end does not wait for the
// delete of the Job: a delete that the manager refuses ends it too. A Job admitted 61 minutes after
// its creation is as late, also where it then failed or was marked for deletion, and so is a part
// Job not admitted beside a part Job that failed, or after the plan Job was admitted, whose staging
// EndStalledStaging refuses to end (the control of that row). The push's result of none carries the
// mark and the reason. Where the store refuses the end, the next pass, in a new process, ends the
// staging from that result in the same way; where the store ends it and its reply is lost, the next
// pass, in a new process, logs the ERROR line once. The limit counts from the Job's creation on the
// manager (BuildJob.CreatedAt), not from the pass that created it: a Job created 45 seconds after the
// pass's time and admitted 59 minutes 30 seconds after its creation is in time. The limit is the one
// that the Job's intent recorded (BuildEvent.Limits), not the tester's: at 40 minutes a Job created
// under 60 minutes waits on a tester of 30, and one created under 30 ends on a tester of 60. The
// step's database time is after the Job's creation (laterStagings), as the journal is append-only.
// The controls: a Job that was admitted and then failed, a Job that failed before the bot read its
// admission and whose Workload read fails, and a Job lost for another reason, still run again, with
// no such line or word.
func TestAJobNotAdmittedWithinItsLimitEndsItsStagingAtOnce(t *testing.T) {
	t.Parallel()
	ahead := func(r *stagingRig, d time.Duration) { r.b.Stagings = laterStagings{StagingStore: r.s, ahead: d} }
	later := func(r *stagingRig) { ahead(r, 61*time.Minute) }
	notAdmitted := func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
		later(r)
		return mergebot.RestartBuildTesterForTest(t, tester)
	}
	withAdmitLimit := func(limit time.Duration) func(*mergebot.BuildTester) {
		return func(tester *mergebot.BuildTester) { tester.Settings.AdmitLimit = limit }
	}
	for _, tc := range []struct {
		name      string
		edit      func(*mergebot.BuildTester)
		lose      func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester
		full      bool
		pending   bool
		retry     bool
		lostReply bool
	}{
		{name: "not_admitted_within_60_minutes", lose: notAdmitted, full: true},
		{name: "not_admitted_within_60_minutes_and_its_delete_refused", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.RefuseBuildDeletesForTest(t, tester, errors.New("the manager refused the delete"))
			return notAdmitted(t, r, tester, s)
		}},
		{name: "admitted_61_minutes_after_its_creation", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			return notAdmitted(t, r, tester, s)
		}},
		{name: "admitted_61_minutes_after_its_creation_then_failed", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			mergebot.FailBuildPlanForTest(t, tester, s)
			return notAdmitted(t, r, tester, s)
		}},
		{name: "admitted_61_minutes_after_its_creation_then_marked_for_deletion", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			mergebot.MarkBuildPlanDeletedForTest(t, tester, s)
			return notAdmitted(t, r, tester, s)
		}},
		{name: "part_not_admitted_beside_a_part_that_failed", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			parts := mergebot.StartBuildPartsForTest(t, tester, s)
			if len(parts) < 2 {
				t.Fatalf("part Jobs %v; want two", parts)
			}
			mergebot.FailBuildJobForTest(t, tester, s, parts[0])
			return notAdmitted(t, r, tester, s)
		}},
		{name: "part_not_admitted_after_the_plan_was_admitted", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.StartBuildPartsForTest(t, tester, s)
			if !slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobAdmitted }) {
				t.Fatal("the plan Job's admission was not recorded")
			}
			got := r.first(t)
			if ended, err := r.s.EndStalledStaging(t.Context(), stagingRepo, got.ID, got.Progress(), "a stalled end", mergebot.ModeStage, nil); ended || err != nil {
				t.Fatalf("control: EndStalledStaging = %t, %v for a push whose plan Job started; want a refusal", ended, err)
			}
			return notAdmitted(t, r, tester, s)
		}},
		{name: "admitted_59_minutes_30_after_a_creation_45_seconds_after_its_pass", pending: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.CreateBuildPlanAfterForTest(t, tester, s, 45*time.Second)
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 45*time.Second+59*time.Minute+30*time.Second)
			return notAdmitted(t, r, tester, s)
		}},
		{name: "not_admitted_at_40_minutes_under_the_60_its_intent_recorded_on_a_tester_of_30", pending: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			ahead(r, 40*time.Minute)
			return mergebot.RestartBuildTesterWithForTest(t, tester, withAdmitLimit(30*time.Minute))
		}},
		{name: "not_admitted_at_40_minutes_under_the_30_its_intent_recorded_on_a_tester_of_60", edit: withAdmitLimit(30 * time.Minute), full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			ahead(r, 40*time.Minute)
			return mergebot.RestartBuildTesterWithForTest(t, tester, withAdmitLimit(time.Hour))
		}},
		{name: "end_refused_once_then_read_from_the_journal", lose: notAdmitted, full: true, retry: true},
		{name: "end_committed_and_its_reply_lost", lose: notAdmitted, full: true, lostReply: true},
		{name: "control_admitted_then_failed", lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanForTest(t, tester, s)
			r.b.BuildTester = mergebot.RestartBuildTesterForTest(t, tester)
			r.step(t)
			if !slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool { return e.Kind == mergebot.BuildJobAdmitted }) {
				t.Fatalf("control: the plan Job's admission was not recorded; logs %s", r.logs.String())
			}
			mergebot.FailBuildPlanForTest(t, r.b.BuildTester, s)
			return mergebot.RestartBuildTesterForTest(t, r.b.BuildTester)
		}},
		{name: "control_failed_before_its_admission_was_read_and_its_workload_read_fails", lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			mergebot.FailBuildPlanForTest(t, tester, s)
			mergebot.FailNextBuildWorkloadReadForTest(t, tester, errors.New("the manager gave no answer to the Workload read"))
			return notAdmitted(t, r, tester, s)
		}},
		{name: "control_lost_for_another_reason", lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.RemoveBuildJobsForTest(t, tester)
			return mergebot.RestartBuildTesterForTest(t, tester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, tester, s := fullServiceRig(t, tc.edit)
			r.b.BuildTester = tc.lose(t, r, tester, s)
			if tc.retry || tc.lostReply {
				inner := r.b.Stagings
				wrapped := &refusingFullEnd{StagingStore: inner, refuse: tc.retry, lostReply: tc.lostReply}
				r.b.Stagings = wrapped
				r.step(t)
				got, pages := r.first(t), fullPages(t, r, s)
				switch {
				case wrapped.calls == 0 || len(got.Pushes) != 1:
					t.Fatalf("the first pass did not try the end of the staging at its first push: %+v after %d ends; logs %s", got, wrapped.calls, r.logs.String())
				case tc.retry && (got.Verdict != "" || pages != 0):
					t.Fatalf("the refused end moved the staging: %+v, %d ERROR lines; logs %s", got, pages, r.logs.String())
				case tc.lostReply && (got.Verdict != mergebot.StagingStalled || got.EndedAt.IsZero()):
					t.Fatalf("the end whose reply was lost did not commit: %+v; logs %s", got, r.logs.String())
				}
				r.b.Stagings = inner
				r.b.BuildTester = mergebot.RestartBuildTesterForTest(t, r.b.BuildTester)
			}
			r.step(t)
			r.b.Stagings = r.s
			pages := fullPages(t, r, s)
			if tc.pending {
				wantWaiting(t, r, "before the Job's admission limit")
				full := slices.ContainsFunc(buildEventsOf(t, r, s, 1), func(e mergebot.BuildEvent) bool { return e.ServiceFull })
				if reason := stagingReason(t, r, s.ID); pages != 0 || full || strings.Contains(reason, buildServiceFull) {
					t.Fatalf("a Job within its admission limit logged %d ERROR lines, marked the journal full %t and gave the reason %q; want none of these", pages, full, reason)
				}
				return
			}
			if !tc.full {
				wantRanAgain(t, r, mergebot.BuildServiceWork, mergebot.PushRunsAgain)
				if reason := stagingReason(t, r, s.ID); pages != 0 || strings.Contains(reason, buildServiceFull) {
					t.Fatalf("a run again logged %d ERROR lines and gave the reason %q; want neither to say that the build service is full", pages, reason)
				}
				return
			}
			got := r.first(t)
			if got.Verdict != mergebot.StagingStalled || got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Cancels) != 0 || len(r.builder.sent) != 1 {
				t.Fatalf("the staging = %+v with %d pushes sent; want it ended stalled at its first push, with no run again; logs %s", got, len(r.builder.sent), r.logs.String())
			}
			if reason := stagingReason(t, r, s.ID); !strings.HasPrefix(reason, buildServiceFull+": ") || !strings.Contains(reason, "admitted") {
				t.Fatalf("the staging's reason is %q; want it to say that the build service is full and that the Job was not admitted in time", reason)
			}
			var results []mergebot.BuildEvent
			for _, e := range buildEventsOf(t, r, s, 1) {
				if e.Kind == mergebot.BuildResult {
					results = append(results, e)
				}
			}
			if len(results) != 1 || results[0].Result != "none" || !results[0].ServiceFull || !strings.HasPrefix(results[0].Reason, buildServiceFull+": ") {
				t.Fatalf("the push's results %+v; want one of none, marked service_full, whose reason says that the build service is full", results)
			}
			if pages != 1 {
				t.Fatalf("%d ERROR lines %q; want one at the end; logs %s", pages, mergebot.BuildServiceFullMessage, r.logs.String())
			}
			if left := departures(t, r, s.ID); len(left) != 0 {
				t.Fatalf("departures %+v; want no member marked as failed or left", left)
			}
			cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), stagingRepo, got.Members)
			if err != nil || len(cooldowns) != len(got.Members) {
				t.Fatalf("cooldowns %+v, %v; want one for each member", cooldowns, err)
			}
			for number, cooldown := range cooldowns {
				if !cooldown.Active || cooldown.Until.Sub(got.EndedAt) != 30*time.Minute {
					t.Fatalf("#%d waits %+v; want the infrastructure wait of 30 minutes from the end at %s", number, cooldown, got.EndedAt)
				}
			}
			comments := memberComments(t, r, s.ID)
			for i, m := range got.Members {
				c, told := comments[m.Number]
				if want := fmt.Sprintf("TEST-%d", i+1); !told || c.issue != want || !strings.Contains(c.body, buildServiceFull) {
					t.Fatalf("#%d's comment = %+v (told %t); want a comment on %s that says that the build service is full", m.Number, c, told, want)
				}
			}
			r.step(t)
			if n := stagingCount(t, r); n != 1 || len(r.builder.sent) != 1 {
				t.Fatalf("%d stagings and %d pushes sent after the end; want no staging in the members' wait", n, len(r.builder.sent))
			}
			if again := fullPages(t, r, s); again != 1 {
				t.Fatalf("%d ERROR lines after the pass that follows the end; want the one of the end alone; logs %s", again, r.logs.String())
			}
		})
	}
}

func planJobOf(t *testing.T, r *stagingRig, s mergebot.Staging) string {
	t.Helper()
	for _, e := range buildEventsOf(t, r, s, 1) {
		if e.Kind == mergebot.BuildJobIntent && e.Role == mergebot.BuildRolePlan {
			return e.Job
		}
	}
	t.Fatal("the push has no plan Job intent")
	return ""
}

// A result of none that says that the build service was full (BuildEvent.ServiceFull), which a bot
// with a build tester wrote and whose staging it did not end, ends its staging full on a bot with no
// build tester too, at that bot's next pass: stalled with the result's reason, with no further push
// and no lost work, and the ERROR line mergebot.BuildServiceFullMessage once. So it does a minute
// after the result, and 9 hours 31 minutes after the push's send and 31 minutes after the result,
// where a result of none of another cause is lost at the test limit and its push runs again
// (TestStagingStartedBuildWhoseResultTheJournalHoldsIsLostOnlyOnceNoBotActsOnIt).
func TestAFullResultEndsItsStagingFullOnABotWithNoBuildTester(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, recorded string
		atTheLimit     bool
	}{
		{"a_minute_after_the_result", "1 minute", false},
		{"at_the_test_limit_31_minutes_after_the_result", "31 minutes", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var r *stagingRig
			var s mergebot.Staging
			if row.atTheLimit {
				r, s = startedLongAgoBuildRig(t, nil, noBuildTester, "9 hours 30 minutes")
			} else {
				r, _, _, s = sentBuildRig(t)
				r.b.BuildTester = nil
			}
			reason := fmt.Sprintf("%s: job %s is lost: the Job was not admitted within 1h0m0s of its creation", buildServiceFull, planJobOf(t, r, s))
			r.appendAgedBuildEvent(t, mergebot.BuildEvent{Repo: stagingRepo, Staging: s.ID, Push: 1,
				Kind: mergebot.BuildResult, Result: "none", ServiceFull: true, Reason: reason}, row.recorded)
			if row.atTheLimit {
				r.ageSend(t, s, 1, "9 hours 31 minutes")
			}
			r.step(t)
			got := r.first(t)
			if got.Verdict != mergebot.StagingStalled || got.EndedAt.IsZero() || len(got.Pushes) != 1 || len(got.Pushes[0].Cancelled) != 0 || len(got.Cancels) != 0 {
				t.Fatalf("the staging = %+v; want it ended stalled at its first push, with no lost work; logs %s", got, r.logs.String())
			}
			if got := stagingReason(t, r, s.ID); got != reason {
				t.Fatalf("the staging's reason is %q; want the full result's %q", got, reason)
			}
			if pages := fullPages(t, r, s); pages != 1 {
				t.Fatalf("%d ERROR lines %q; want one; logs %s", pages, mergebot.BuildServiceFullMessage, r.logs.String())
			}
		})
	}
}
