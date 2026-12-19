package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type gateCase struct {
	name                   string
	published, openPresent bool
	open                   *bool
}

var gateCases = []struct {
	gateCase
	ready bool
}{
	{gateCase{"open", true, true, new(true)}, true},
	{gateCase{"closed", true, true, new(false)}, false},
	{gateCase{"unknown", true, true, nil}, false},
	{gateCase{"absent", false, false, nil}, false},
	{gateCase{"legacy", true, false, nil}, false},
}

func gatedLandingRig(t *testing.T, gc gateCase, number int) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	linkGate(t, r, gc, number)
	return r
}

func linkGate(t *testing.T, r *stagingRig, gc gateCase, number int) {
	t.Helper()
	for _, query := range []string{
		`insert into projects(key,name,default_assignee,visibility,owner) values('GATE','Gate','alice','public','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('GATE-1','GATE',1,'Gate','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	if gc.published {
		if _, err := r.p.Exec(t.Context(), `insert into design_gate_publications(issue,published_at,open,open_present) values('GATE-1',now(),$1,$2)`, gc.open, gc.openPresent); err != nil {
			t.Fatal(err)
		}
	}
	index := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == number })
	pr := &r.readiness.Snapshot.PullRequests[index]
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "GATE-1"
	r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		return mergebot.IssueResults{Read: true}, nil
	}
}

func publishOpenGate(t *testing.T, r *stagingRig, key string) {
	t.Helper()
	project, _, _ := strings.Cut(key, "-")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects(key,name,default_assignee,visibility,owner) values($1,$1,'alice','public','alice') on conflict do nothing`, []any{project}},
		{`insert into issues(key,project_key,number,title,status,created_by,rank) values($1,$2,1,$1,'todo','{"kind":"user","id":"alice"}','U')`, []any{key, project}},
		{`insert into design_gate_publications(issue,published_at,open,open_present) values($1,now(),true,true)`, []any{key}},
	} {
		if _, err := r.p.Exec(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func requireLegionVerification(r *stagingRig) {
	r.readiness.Snapshot.RequiredChecks = append(slices.Clone(r.readiness.Snapshot.RequiredChecks), mergebot.LegionVerificationCheck)
	for i := range r.readiness.Snapshot.PullRequests {
		pr := &r.readiness.Snapshot.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), mergebot.LegionVerificationCheck)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), mergebot.LegionVerificationCheck)
	}
}

func TestMergeBotReadyRequiresAnOpenPublishedGateAtTheStagingsEnd(t *testing.T) {
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.gateCase, 1)
			r.step(t)
			want := mergebot.StagingNotReady
			if tc.ready {
				want = mergebot.StagingPassed
			}
			if got := r.first(t).Verdict; got != want {
				t.Fatalf("staging verdict = %s, want %s", got, want)
			}
		})
	}
}

func TestMergeBotReadyLeavesOutAMemberWhoseDesignGateIsNotOpen(t *testing.T) {
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r := gatedLandingRig(t, tc.gateCase, 2)
			recheckGroup(t, r)
			group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
			if err != nil || !found {
				t.Fatalf("last group = %v %v", found, err)
			}
			held := slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool {
				return l.Number == 2 && l.Reason == mergebot.LeftOutDesignGateNotOpen
			})
			if member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }); member != tc.ready || held == tc.ready {
				t.Fatalf("group = %+v; want #2 a member %t, left out for its design gate %t", group, tc.ready, !tc.ready)
			}
		})
	}
}

func TestMergeBotReadyDoesNotRestageAMemberItsDesignGateHolds(t *testing.T) {
	r := gatedLandingRig(t, gateCase{"closed", true, true, new(false)}, 2)
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingNotReady || len(got.Members) != 4 {
		t.Fatalf("first staging = %+v, want the recorded four-member group ended not_ready", got)
	}
	recheckGroup(t, r)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || slices.ContainsFunc(all[1].Members, func(m mergebot.Member) bool { return m.Number == 2 }) || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("stagings = %+v, want a second staging without #2 that passed", all)
	}
}

// Once the base's ruleset requires Legion verification, that check carries the design gate, and
// the bot reads no gate row: a closed or absent publication holds no head when the group is built
// or when a staging concludes. Without the requirement the same publication holds the head (the
// control, beside the cases above).
func TestMergeBotReadyReadsNoDesignGateOnceTheRulesetRequiresLegionVerification(t *testing.T) {
	for _, gc := range []gateCase{{"closed", true, true, new(false)}, {"absent", false, false, nil}} {
		for _, required := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/required=%t/group", gc.name, required), func(t *testing.T) {
				r := gatedLandingRig(t, gc, 2)
				if required {
					requireLegionVerification(r)
				}
				recheckGroup(t, r)
				group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
				if err != nil || !found {
					t.Fatalf("last group = %v %v", found, err)
				}
				if member := slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }); member != required {
					t.Fatalf("group = %+v; want #2 a member %t", group, required)
				}
			})
			t.Run(fmt.Sprintf("%s/required=%t/conclusion", gc.name, required), func(t *testing.T) {
				r := gatedLandingRig(t, gc, 1)
				if required {
					requireLegionVerification(r)
				}
				r.step(t)
				want := map[bool]mergebot.StagingVerdict{false: mergebot.StagingNotReady, true: mergebot.StagingPassed}[required]
				if got := r.first(t).Verdict; got != want {
					t.Fatalf("staging verdict = %s, want %s", got, want)
				}
			})
		}
	}
}

// The landing reads the design gate again just before it merges a member: a gate that closed after
// the staging passed leaves every member unmerged, and an unreadable one does too, until the
// ruleset requires Legion verification, which carries the gate in its place.
func TestMergeBotReadyRereadsTheDesignGateBeforeTheMerge(t *testing.T) {
	for _, row := range []struct {
		gc       gateCase
		required bool
		merged   bool
	}{
		{gateCase{"open", true, true, new(true)}, false, true},
		{gateCase{"closed", true, true, new(false)}, false, false},
		{gateCase{"absent", false, false, nil}, false, false},
		{gateCase{"closed", true, true, new(false)}, true, true},
	} {
		t.Run(fmt.Sprintf("%s/required=%t", row.gc.name, row.required), func(t *testing.T) {
			r, g := newLandingRig(t)
			linkGate(t, r, row.gc, 2)
			if row.required {
				requireLegionVerification(r)
			}
			r.step(t)
			merged := len(g.merges()) == len(r.group.Members)
			if merged != row.merged || !row.merged && (g.check("head-2") == "success" || r.first(t).Verdict != mergebot.StagingNotReady) {
				t.Fatalf("merges=%v staging=%+v; want the group merged %t", g.merges(), r.first(t), row.merged)
			}
		})
	}
}

// The landing reads each member's issue facts again just before the merge. A read that fails with
// GitHub's text, as the acceptance carry's token mint and forward-merge read can, ends the landing
// before any merge and records the member's departure. In each form the text takes, the
// departure's test, the landing's failure and the staging's discard store it with each lone
// carriage return a line feed.
func TestMergeBotReadyStoresTheTextOfAFailedRereadWithLineFeeds(t *testing.T) {
	for _, text := range gitHubTexts(http.StatusForbidden) {
		t.Run(text.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			linkGate(t, r, gateCase{"open", true, true, new(true)}, 2)
			r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
				return mergebot.IssueResults{}, errors.New(text.text)
			}
			r.step(t)
			staging := r.first(t)
			if staging.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 {
				t.Fatalf("staging = %+v merges = %v, want the landing ended before any merge", staging, g.merges())
			}
			got := departures(t, r, staging.ID)
			two, left := got[2]
			if !left || len(got) != 1 || two.reason != mergebot.LeftNotReady {
				t.Fatalf("departures = %+v, want #2 alone, not_ready", got)
			}
			reason := "member #2 issue facts are unreadable: " + text.stored
			if two.test != reason {
				t.Errorf("merge_bot_staging_left.test = %q, want %q", two.test, reason)
			}
			if failure := landingFailure(t, r); failure != reason {
				t.Errorf("landing_failure = %q, want %q", failure, reason)
			}
			if discard := discardReason(t, r); discard != reason {
				t.Errorf("discard_reason = %q, want %q", discard, reason)
			}
		})
	}
}

func recheckGroup(t *testing.T, r *stagingRig) {
	t.Helper()
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = r.group.Judgement, r.group.PassAt
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("recording the group failed: %s", r.logs.String())
	}
}
