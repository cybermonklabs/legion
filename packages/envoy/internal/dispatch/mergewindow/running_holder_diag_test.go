package mergewindow_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestDiagRunningHolder logs what the running holder reads (diagnostic, not for merge).
func TestDiagRunningHolder(t *testing.T) {
	for _, name := range []string{"queued", "only_go_checks"} {
		t.Run(name, func(t *testing.T) {
			opts := holderOptions{}
			if name == "only_go_checks" {
				first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions),
					runningRun("go-checks", holderActions)}}
				opts.first = &first
			}
			r := newHolderRig(t, opts)
			if name == "only_go_checks" {
				r.readResultsInProduction()
			}
			r.pass(false)
			e, s := r.last(t)
			i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
			pr := s.PullRequests[i]
			base := mergewindow.BaseHeads(s)[pr.BaseRef]
			o, _ := json.Marshal(pr.GitHubReadiness)
			t.Logf("DIAG limit=%s admission=%d producer=%+v base=%s", s.RunningHolderLimit, s.Admission, s.Producer, base)
			t.Logf("DIAG #1 head=%s baseRef=%s start=%s ended=%t queued=%t unread=%v owed=%v draft=%t backlog=%t stack=%+v rank=%+v",
				pr.Head, pr.BaseRef, pr.RequiredCheckStart, pr.RunningHolderEnded, pr.Queued, pr.Unread, pr.ReadOwedSince, pr.Draft, pr.IssueBacklog, pr.Stack, pr.Rank)
			t.Logf("DIAG #1 readiness=%s", o)
			checks, ok := mergewindow.RunningHolder(pr, base, s.Producer, s.Admission)
			t.Logf("DIAG RunningHolder=%+v,%t admission=%+v", checks, ok, mergewindow.GitHubAdmission(pr, base, s.Producer, s.Admission))
			if s.Bot != nil {
				t.Logf("DIAG bot unread=%q takes=%+v", s.Bot.Unread, s.Bot.Takes)
			} else {
				t.Logf("DIAG bot nil")
			}
			t.Logf("DIAG wouldTake=%+v", r.wouldTake())
			for _, h := range e.Heads {
				for _, v := range h.PullRequests {
					t.Logf("DIAG verdict #%d kind=%d holders=%+v line=%s", v.Number, v.Kind, v.Holders, v.Line)
				}
			}
			t.Logf("DIAG admissions=%+v", e.Admissions)
			t.Fail()
		})
	}
}
