package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cireports"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotReadsGroupProofAtSend(t *testing.T) {
	const first, later = "//pkg:proved", "//pkg:later-selected"
	checks := []mergebot.GroupTargetCheck{{Block: "proved", Target: first}, {Block: "late-target", Target: later}}
	for _, fault := range []string{"failing_report", "selection_changed", "overflow", "unchanged"} {
		for _, after := range []bool{false, true} {
			boundary := "before_success"
			if after {
				boundary = "after_success"
			}
			t.Run(fault+"/"+boundary, func(t *testing.T) {
				r, g := newLandingRigWithSize(t, 1)
				ctx := t.Context()
				const issue, project = "ACME-1", "ACME"
				publishOpenGate(t, r, issue)
				pr := &r.readiness.Snapshot.PullRequests[0]
				pr.Rank.HasIssue, pr.Rank.IssueKey = true, issue
				r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
					out := acceptedIssueResults()
					out.GroupChecks = checks
					return out, nil
				}
				st := r.first(t)
				push := st.Pushes[len(st.Pushes)-1]
				member := st.Members[0]
				header := citarget.Header{Repository: stagingRepo, Commit: st.SHA, EventName: "push", Ref: "refs/heads/" + push.Ref,
					RunID: push.Run, RunAttempt: 1, CheckRunID: 9001, Job: "selection-report",
					Members: []citarget.GroupMember{{Number: member.Number, Head: member.Head}}}
				appendSelection := func(header citarget.Header, target string) {
					t.Helper()
					if _, err := cireports.AppendSelection(ctx, r.p, project, header, st.BaseSHA,
						[]citarget.SelectedTarget{{Label: target, Selected: true, Tags: []string{}}}); err != nil {
						t.Fatal(err)
					}
				}
				appendTarget := func(checkRun int64, status string) {
					t.Helper()
					h := header
					h.Job, h.Unit, h.Invocation, h.CheckRunID = "tests", "tests-1", "test", checkRun
					if _, err := cireports.AppendTarget(ctx, r.p, project, citarget.Report{
						Header: h,
						Records: []citarget.Record{{ID: citarget.ResultID{Label: first, Configuration: citarget.ConfigurationID{ID: "cfg"}, Run: 1, Shard: 1, Attempt: 1},
							Status: status, Execution: "executed"}},
						Summaries: []citarget.Summary{{Label: first, Configuration: "cfg", Status: status, Runs: 1, Shards: 1, Total: 1}},
					}); err != nil {
						t.Fatal(err)
					}
				}
				appendSelection(header, first)
				appendTarget(9002, "PASSED")
				assertProof := func(wantComplete bool, wantFailures ...string) {
					t.Helper()
					failed, complete, err := r.s.GroupTargetFailures(ctx, stagingRepo, st.SHA, push.Run, member, checks)
					if err != nil || complete != wantComplete || !slices.Equal(failed, wantFailures) {
						t.Fatalf("current staging proof: complete=%t failed=%v error=%v; want %t %v", complete, failed, err, wantComplete, wantFailures)
					}
				}
				assertProof(true)
				if fault == "unchanged" {
					read := false
					r.b.Writes = &gateChangePublisher{landingGitHub: g, after: after, change: func() {
						assertProof(true)
						read = true
					}}
					r.step(t)
					if !read || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) || g.check(member.Head) != "success" {
						t.Fatalf("unchanged evidence did not permit success and merge: %v", g.calls)
					}
					return
				}
				assertLandingWaitsAtPublisher(t, r, g, after, func() {
					switch fault {
					case "failing_report":
						appendTarget(9003, "FAILED")
						assertProof(true, "proved")
					case "selection_changed":
						h := header
						h.CheckRunID = 9003
						appendSelection(h, later)
						assertProof(true, "late-target")
					case "overflow":
						tag, err := r.p.Exec(ctx, `insert into ci_report_overflow (kind,repository,commit_sha,target) values ('selection',$1,$2,'')`, stagingRepo, st.SHA)
						if err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("write the selection overflow mark: %d rows, %v", tag.RowsAffected(), err)
						}
						assertProof(false)
					}
				})
			})
		}
	}
}
