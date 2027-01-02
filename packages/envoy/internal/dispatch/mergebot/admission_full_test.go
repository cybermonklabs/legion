package mergebot_test

import (
	"context"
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
	refuse bool
	calls  int
}

func (s *refusingFullEnd) EndFullStaging(ctx context.Context, repo string, id uuid.UUID, n int, run int64, reason, mode string, issues map[int]string) (bool, error) {
	s.calls++
	if s.refuse {
		return false, nil
	}
	return s.StagingStore.EndFullStaging(ctx, repo, id, n, run, reason, mode, issues)
}

func fullServiceRig(t *testing.T) (*stagingRig, *mergebot.BuildTester, mergebot.Staging) {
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
// no second push, no member marked as failed, and the infrastructure wait of 30 minutes for each
// member, in which no staging starts again. The staging's reason and each member's comment say that
// the build service is full, and the bot logs mergebot.BuildServiceFullMessage at ERROR once. A Job
// admitted 61 minutes after its creation is as late, also where it then failed, and so is a part Job
// not admitted beside a part Job that failed, or after the plan Job was admitted, whose staging
// EndStalledStaging refuses to end (the control of that row). The push's result of none carries the
// mark and the reason. Where the store refuses the end, the next pass, in a new process, ends the
// staging from that result in the same way. The step's database time is 61 minutes after the Job's
// creation (laterStagings), as the journal is append-only. The controls: a Job that was admitted and
// then failed, and a Job lost for another reason, still run again, with no such line or word.
func TestAJobNotAdmittedWithinItsLimitEndsItsStagingAtOnce(t *testing.T) {
	t.Parallel()
	later := func(r *stagingRig) { r.b.Stagings = laterStagings{StagingStore: r.s, ahead: 61 * time.Minute} }
	notAdmitted := func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
		later(r)
		return mergebot.RestartBuildTesterForTest(t, tester)
	}
	for _, tc := range []struct {
		name  string
		lose  func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester
		full  bool
		retry bool
	}{
		{name: "not_admitted_within_60_minutes", lose: notAdmitted, full: true},
		{name: "admitted_61_minutes_after_its_creation", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			later(r)
			return mergebot.RestartBuildTesterForTest(t, tester)
		}},
		{name: "admitted_61_minutes_after_its_creation_then_failed", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.AdmitBuildPlanAfterForTest(t, tester, s, 61*time.Minute)
			mergebot.FailBuildPlanForTest(t, tester, s)
			later(r)
			return mergebot.RestartBuildTesterForTest(t, tester)
		}},
		{name: "part_not_admitted_beside_a_part_that_failed", full: true, lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			parts := mergebot.StartBuildPartsForTest(t, tester, s)
			if len(parts) < 2 {
				t.Fatalf("part Jobs %v; want two", parts)
			}
			mergebot.FailBuildJobForTest(t, tester, s, parts[0])
			later(r)
			return mergebot.RestartBuildTesterForTest(t, tester)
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
			later(r)
			return mergebot.RestartBuildTesterForTest(t, tester)
		}},
		{name: "end_refused_once_then_read_from_the_journal", lose: notAdmitted, full: true, retry: true},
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
		{name: "control_lost_for_another_reason", lose: func(t *testing.T, r *stagingRig, tester *mergebot.BuildTester, s mergebot.Staging) *mergebot.BuildTester {
			mergebot.RemoveBuildJobsForTest(t, tester)
			return mergebot.RestartBuildTesterForTest(t, tester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, tester, s := fullServiceRig(t)
			r.b.BuildTester = tc.lose(t, r, tester, s)
			if tc.retry {
				refusing := &refusingFullEnd{StagingStore: r.b.Stagings, refuse: true}
				r.b.Stagings = refusing
				r.step(t)
				if got, pages := r.first(t), strings.Count(r.logs.String(), mergebot.BuildServiceFullMessage); got.Verdict != "" || len(got.Pushes) != 1 || refusing.calls == 0 || pages != 0 {
					t.Fatalf("the refused end moved the staging: %+v after %d ends, %d ERROR lines; logs %s", got, refusing.calls, pages, r.logs.String())
				}
				refusing.refuse = false
				r.b.BuildTester = mergebot.RestartBuildTesterForTest(t, r.b.BuildTester)
			}
			r.step(t)
			r.b.Stagings = r.s
			pages := strings.Count(r.logs.String(), `level=ERROR msg="`+mergebot.BuildServiceFullMessage+`"`)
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
		})
	}
}
