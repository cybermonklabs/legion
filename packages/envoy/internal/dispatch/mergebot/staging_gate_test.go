package mergebot_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestStagingConclusionRequiresAnOpenPublishedGate(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		published, openPresent, allow bool
		open                          *bool
		want                          mergebot.StagingVerdict
	}{
		{"open", true, true, false, new(true), mergebot.StagingPassed},
		{"closed", true, true, false, new(false), mergebot.StagingNotReady},
		{"unknown", true, true, false, nil, mergebot.StagingNotReady},
		{"absent-block", false, false, false, nil, mergebot.StagingNotReady},
		{"legacy-block", true, false, false, nil, mergebot.StagingNotReady},
		{"absent-allow", false, false, true, nil, mergebot.StagingPassed},
		{"legacy-allow", true, false, true, nil, mergebot.StagingPassed},
		{"unknown-allow", true, true, true, nil, mergebot.StagingNotReady},
		{"closed-allow", true, true, true, new(false), mergebot.StagingNotReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.GateAbsentAllow = tc.allow
			for _, query := range []string{
				`insert into projects(key,name,default_assignee,visibility,owner) values('GATE','Gate','alice','public','alice')`,
				`insert into issues(key,project_key,number,title,status,created_by,rank) values('GATE-1','GATE',1,'Gate','todo','{"kind":"user","id":"alice"}','U')`,
			} {
				if _, err := r.p.Exec(t.Context(), query); err != nil {
					t.Fatal(err)
				}
			}
			if tc.published {
				if _, err := r.p.Exec(t.Context(), `insert into design_gate_publications(issue,published_at,open,open_present) values('GATE-1',now(),$1,$2)`, tc.open, tc.openPresent); err != nil {
					t.Fatal(err)
				}
			}
			pr := &r.readiness.Snapshot.PullRequests[0]
			pr.Rank.HasIssue, pr.Rank.IssueKey = true, "GATE-1"
			r.b.Results = func(context.Context, string, string, string, string) (mergebot.IssueResults, error) {
				return mergebot.IssueResults{Read: true}, nil
			}
			r.step(t)
			if got := r.first(t).Verdict; got != tc.want {
				t.Fatalf("staging verdict = %s, want %s", got, tc.want)
			}
			if tc.allow && (!tc.published || !tc.openPresent) && !strings.Contains(r.logs.String(), "GATE-1") {
				t.Fatalf("admitted legacy or absent gate without issue in log: %s", r.logs.String())
			}
		})
	}
}
