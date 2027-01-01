package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func issueTellingRig(t *testing.T, key string) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	for _, sql := range []string{
		`insert into projects(key,name,default_assignee) values('TEST','Test','alice')`,
		`insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-1','TEST',1,'A change','todo','{"kind":"user","id":"alice"}','U')`,
	} {
		if _, err := r.p.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	startIssueTeller(t, r)
	r.group.Members[1].Head = strings.Repeat("b", 40)
	r.group.Members[1].Rank = mergewindow.DeliveryRank{Known: true, HasIssue: key != "", IssueKey: key}
	r.recordGroup(t)
	r.readiness.Snapshot.PullRequests[1].Rank = r.group.Members[1].Rank
	r.b.Results = func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
		return acceptedIssueResults(), nil
	}
	r.g.jobs[100] = redStagingJobs()
	r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(stagingFile(t, "staging-failed-targets.json"))}
	return r
}

func startIssueTeller(t *testing.T, r *stagingRig) {
	t.Helper()
	database := &store.Store{Pool: r.p}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	r.b.Teller = delivery.NewMergeBotTeller(core.Deps{Store: database, Docs: documents, Events: broker})
}

func issueCommentBodies(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.p.Query(t.Context(), `select body from comments where issue_key='TEST-1' order by created_at,id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bodies []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return bodies
}

func TestMergeBotTellsTheEvaluatedIssueWhenReadinessEndsAStaging(t *testing.T) {
	for _, phase := range []string{"staging", "landing", "held", "draft"} {
		for _, tc := range []struct {
			name, issue string
			reason      mergebot.LeftOutReason
		}{
			{"relinked", "NEXT-1", mergebot.LeftOutIssueAcceptanceNotPassed},
			{"cleared", "", mergebot.LeftOutNotApproved},
		} {
			t.Run(phase+"_"+tc.name, func(t *testing.T) {
				r := newStagingRig(t)
				const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				r.group.Members = r.group.Members[:1]
				r.group.Size = 1
				r.group.Members[0].Head = head
				r.group.Members[0].Rank = mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "GATE-1"}
				r.recordGroup(t)
				linkGate(t, r, gateCase{"open", true, true, new(true)}, 1)
				pr := &r.readiness.Snapshot.PullRequests[0]
				startIssueTeller(t, r)
				if phase == "landing" {
					startLandingRig(t, r)
				} else {
					r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
					r.step(t)
					if phase == "staging" {
						r.g.jobs[100] = greenStagingJobs()
					}
				}
				staging := r.first(t)
				if !staging.EndedAt.IsZero() || len(staging.Members) != 1 || staging.Members[0].Head != head ||
					staging.Members[0].Rank.IssueKey != "GATE-1" || len(staging.Pushes) != 1 || staging.Pushes[0].SentAt.IsZero() ||
					(phase == "landing") != (staging.Tester == mergebot.TesterBuild && staging.Pushes[0].Run == 0) {
					t.Fatalf("want an in-flight staging of the original claim: %+v", staging)
				}

				reason := tc.reason
				switch phase {
				case "held":
					reason = mergebot.LeftOutHeld
				case "draft":
					reason = mergebot.LeftOutDraft
				}
				early := phase == "held" || phase == "draft"
				r.group.Members = nil
				if early {
					r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Head: head, Rank: pr.Rank, Reason: reason}}
					r.recordGroup(t)
				}
				pr.Rank.HasIssue, pr.Rank.IssueKey = tc.issue != "", tc.issue
				if tc.issue == "" {
					pr.GitHubReadiness.Review = "REVIEW_REQUIRED"
				} else {
					publishOpenGate(t, r, tc.issue)
					r.b.Results = func(_ context.Context, issue, _, _, _ string, _ int) (mergebot.IssueResults, error) {
						if issue == "NEXT-1" {
							return mergebot.IssueResults{Read: true, AcceptanceRequired: true}, nil
						}
						return acceptedIssueResults(), nil
					}
				}
				r.readiness.Evaluation.InputFingerprint = "changed-claim"
				r.group.LeftOut = []mergebot.LeftOut{{Number: 1, Head: head, Rank: pr.Rank, Reason: reason}}
				if early {
					if _, err := r.s.RecordGroup(t.Context(), r.nextGroup(t)); err != nil {
						t.Fatal(err)
					}
				} else {
					r.recordGroup(t)
				}
				r.step(t)
				r.step(t)

				got := departures(t, r, staging.ID)
				d := got[1]
				if len(got) != 1 || d.reason != mergebot.LeftNotReady || !strings.Contains(d.test, string(reason)) || !d.told {
					t.Fatalf("departures = %+v; want one told departure for %s; logs: %s", got, reason, r.logs.String())
				}
				if d.issue != tc.issue {
					t.Fatalf("departure issue = %q; want %q", d.issue, tc.issue)
				}
				requireDepartureComment(t, r, staging.ID, 1, head, tc.issue)
			})
		}
	}
}

const stagedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func stagedClaimRig(t *testing.T, number int, issue string) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	m := &r.group.Members[number-1]
	m.Head = stagedHead
	m.Rank = mergewindow.DeliveryRank{Known: true, HasIssue: issue != "", IssueKey: issue}
	r.recordGroup(t)
	if issue != "" {
		linkGate(t, r, gateCase{"open", true, true, new(true)}, number)
	}
	startIssueTeller(t, r)
	return r
}

func relinkAt(t *testing.T, r *stagingRig, number int, head string) {
	t.Helper()
	publishOpenGate(t, r, "NEXT-1")
	pr := &r.readiness.Snapshot.PullRequests[number-1]
	pr.Head, pr.GitHubReadiness.Head = head, head
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "NEXT-1"
}

func requireStagedIssueDeparture(t *testing.T, r *stagingRig, staging uuid.UUID, number int, issue, fact string) {
	t.Helper()
	r.readiness.Evaluation.InputFingerprint = "changed-head"
	r.group.Members = nil
	r.recordGroup(t)
	r.step(t)
	r.step(t)
	got := departures(t, r, staging)
	d := got[number]
	if len(got) != 1 || d.reason != mergebot.LeftNotReady || !strings.Contains(d.test, fact) || !d.told {
		t.Fatalf("departures = %+v; want one told departure for %q; logs: %s", got, fact, r.logs.String())
	}
	if d.issue != issue {
		t.Fatalf("departure issue = %q; want %q", d.issue, issue)
	}
	requireDepartureComment(t, r, staging, number, stagedHead, issue)
}

// pullRequestNotices is GitHub's side of the comments that the teller writes on pull requests with no
// issue.
type pullRequestNotices struct {
	mu   sync.Mutex
	sent []string
}

func (p *pullRequestNotices) RepositoryPullRequestsToken(context.Context, string, string) (string, time.Time, error) {
	return "token", time.Time{}, nil
}

func (p *pullRequestNotices) AppIdentity(context.Context) (int64, string, error) {
	return 41, "dispatch-test", nil
}

func (p *pullRequestNotices) ListIssueCommentsSince(context.Context, string, string, string, int, time.Time) ([]githubapp.IssueComment, error) {
	return nil, nil
}

func (p *pullRequestNotices) CreateIssueComment(_ context.Context, _, owner, repo string, number int, body string) (githubapp.IssueComment, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, fmt.Sprintf("%s/%s#%d: %s", owner, repo, number, body))
	return githubapp.IssueComment{ID: int64(len(p.sent)), CreatedAt: time.Now()}, nil
}

func (p *pullRequestNotices) comments() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

// A landing member with no issue is told on its pull request, with the reason it left (R8; plan
// t-landing-wait (7)), and a member with an issue is told there alone.
func TestMergeBotTellsTheStagedIssueWhenALandingHeadMoves(t *testing.T) {
	const moved = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, tc := range []struct {
		name, issue, fact string
		number            int
		mergedOutside     bool
	}{
		{"later_landing_head_moved", "GATE-1", "head changed", 2, false},
		{"unclaimed_current_landing_head_moved", "", "head, state or base changed", 1, false},
		{"unclaimed_replacement_merged", "", "merged outside the landing", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := stagedClaimRig(t, tc.number, tc.issue)
			pulls := &pullRequestNotices{}
			r.b.Teller = r.b.Teller.(*delivery.MergeBotTeller).OnPullRequests(pulls)
			_, g := startLandingRig(t, r)
			staging := r.first(t)
			relinkAt(t, r, tc.number, moved)
			g.pulls[tc.number].head = moved
			if tc.mergedOutside {
				g.mergeOutside(tc.number)
			}
			requireStagedIssueDeparture(t, r, staging.ID, tc.number, tc.issue, tc.fact)
			want := 0
			if tc.issue == "" {
				want = 1
			}
			sent := slices.DeleteFunc(pulls.comments(), func(c string) bool { return !strings.HasPrefix(c, fmt.Sprintf("%s#%d: ", stagingRepo, tc.number)) })
			// The comment lists each part of the reason that a comma ends on a line of its own.
			listed := strings.ReplaceAll(tc.fact, ", ", "\n")
			if len(sent) != want || want == 1 && (!strings.Contains(sent[0], "\nReason: it was not ready when the merge bot read it again.\n") || !strings.Contains(sent[0], listed)) {
				t.Fatalf("comments on #%d = %q; want %d, with the reason it left", tc.number, sent, want)
			}
		})
	}
}

// slowPullRequests is a GitHub that takes its full time limit on each read of a pull request's
// comments, the first call of each comment that the teller writes.
type slowPullRequests struct {
	pullRequestNotices
	lists atomic.Int32
}

func (p *slowPullRequests) ListIssueCommentsSince(ctx context.Context, _, _, _ string, _ int, _ time.Time) ([]githubapp.IssueComment, error) {
	p.lists.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// The notice work of a stage step shares one time budget, so a slow GitHub delays no landing: the
// notices that do not fit wait for the next step, and the landing step runs in the same stage step.
// The test's budget is far shorter than the limit of one read of GitHub, so the one budget of both
// finishStagings calls of the step ends in the read of the first notice: GitHub is asked for that
// notice alone, and all of the notices stay owed.
func TestMergeBotStageStepFitsItsNoticesInOneBudget(t *testing.T) {
	t.Parallel()
	const budget, owed = 500 * time.Millisecond, 8
	r, g := newLandingRig(t)
	mergebot.NoticeBudgetForTest(r.b, budget)
	startIssueTeller(t, r)
	slow := &slowPullRequests{}
	r.b.Teller = r.b.Teller.(*delivery.MergeBotTeller).OnPullRequests(slow)
	for n := range owed {
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,named_pull_requests)
			values($1,$2,$3,$4,'',$5,0,'','{}')`, stagingRepo, r.group.ID, 100+n, fmt.Sprintf("%040d", 100+n), mergebot.LeftFromFork); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	r.step(t)
	took := time.Since(start)
	if len(g.merges()) == 0 || len(g.posts()) == 0 {
		t.Fatalf("the step merged %v and posted %v; want the landing step to run; logs=%s", g.merges(), g.posts(), r.logs.String())
	}
	if lists := slow.lists.Load(); took > budget+30*time.Second || lists != 1 {
		t.Fatalf("the step took %s and asked GitHub for %d of the %d notices; want the notices cut at the budget, %s, in the first of them", took, lists, owed, budget)
	}
	if left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100); err != nil || len(left) != owed {
		t.Fatalf("owed after the step: %d notices (%v); want all %d to wait for the next step", len(left), err, owed)
	}
}

func TestMergeBotTellsTheStagedIssueWhenTheConclusionDoesNotReadTheHead(t *testing.T) {
	for _, tc := range []struct {
		name, fact, mode string
		read             func(t *testing.T, r *stagingRig)
	}{
		{"staging_head_unread", "head not read", mergebot.ModeStage, func(t *testing.T, r *stagingRig) { relinkAt(t, r, 1, "") }},
		{"member_absent_from_window", "absent from the merge window's read", mergebot.ModeLand, func(_ *testing.T, r *stagingRig) {
			r.readiness.Snapshot.PullRequests = slices.DeleteFunc(r.readiness.Snapshot.PullRequests,
				func(pr mergewindow.PullRequest) bool { return pr.Number == 1 })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := stagedClaimRig(t, 1, "GATE-1")
			r.b.Modes[stagingRepo] = tc.mode
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			r.g.jobs[100] = greenStagingJobs()
			staging := r.first(t)
			tc.read(t, r)
			requireStagedIssueDeparture(t, r, staging.ID, 1, "GATE-1", tc.fact)
		})
	}
}

func TestMergeBotTellsTheIssueRecordedBeforeAStagingStarts(t *testing.T) {
	for _, tc := range []struct{ name, issue string }{
		{"relinked_before_staging", "NEXT-1"},
		{"cleared_before_staging", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := issueTellingRig(t, "TEST-1")
			if tc.issue != "" {
				publishOpenGate(t, r, tc.issue)
			}
			m := &r.group.Members[1]
			m.Rank.HasIssue, m.Rank.IssueKey = tc.issue != "", tc.issue
			r.readiness.Snapshot.PullRequests[1].Rank = m.Rank
			if _, err := r.s.RecordGroup(t.Context(), r.nextGroup(t)); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			s := r.first(t)
			if issue := s.Members[1].Rank.IssueKey; issue != tc.issue {
				t.Fatalf("staged claim = %q; want %q", issue, tc.issue)
			}
			d := departures(t, r, s.ID)[m.Number]
			if d.reason != mergebot.LeftOwnFailure || !d.told {
				t.Fatalf("departure = %+v; want a told own-test failure; logs: %s", d, r.logs.String())
			}
			if d.issue != tc.issue {
				t.Fatalf("departure issue = %q; want %q", d.issue, tc.issue)
			}
			requireDepartureComment(t, r, s.ID, m.Number, m.Head, tc.issue)
		})
	}
}

func stallStagingRun(t *testing.T, r *stagingRig, s mergebot.Staging) {
	t.Helper()
	r.b.StagingGitHub = &unreadableCompletedJobs{StagingReads: r.g}
	r.step(t)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes
		set completed_at=now()-interval '31 minutes' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
}

func TestMergeBotTellsTheEvaluatedIssueAfterStagingRuns(t *testing.T) {
	for _, ending := range []struct {
		verdict   mergebot.StagingVerdict
		concluded bool
		arrange   func(t *testing.T, r *stagingRig, s mergebot.Staging)
	}{
		{mergebot.StagingLeaves, true, func(*testing.T, *stagingRig, mergebot.Staging) {}},
		{mergebot.StagingUnknown, true, func(_ *testing.T, r *stagingRig, _ mergebot.Staging) { delete(r.g.failures, 100) }},
		{mergebot.StagingStalled, false, stallStagingRun},
	} {
		for _, tc := range []struct {
			name, claim, want string
			moved, unread     bool
		}{
			{"relinked", "NEXT-1", "NEXT-1", false, false},
			{"cleared", "", "", false, false},
			{"moved", "NEXT-1", "TEST-1", true, false},
			{"unread_claim", "NEXT-1", "TEST-1", false, true},
		} {
			if tc.unread && ending.concluded {
				continue
			}
			t.Run(string(ending.verdict)+"_"+tc.name, func(t *testing.T) {
				r := issueTellingRig(t, "TEST-1")
				m := r.group.Members[1]
				r.group.Members = []mergebot.Member{m}
				r.recordGroup(t)
				r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
				r.step(t)
				s := r.first(t)
				if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
					t.Fatalf("want a running CI run: %+v", s)
				}
				publishOpenGate(t, r, "NEXT-1")
				pr := &r.readiness.Snapshot.PullRequests[1]
				if tc.moved {
					pr.Head = "replacement-head"
				}
				pr.GitHubReadiness.Head = pr.Head
				pr.Rank.Known, pr.Rank.HasIssue, pr.Rank.IssueKey = !tc.unread, tc.claim != "", tc.claim
				r.readiness.Evaluation.InputFingerprint = "claim-at-ending"
				r.group.Members = nil
				r.recordGroup(t)

				teller := r.b.Teller
				r.b.Teller = nil
				r.g.jobs[100] = redStagingJobs()
				ending.arrange(t, r, s)
				r.step(t)
				if got := r.first(t); got.Verdict != ending.verdict {
					t.Fatalf("staging verdict = %q; want %q; logs: %s", got.Verdict, ending.verdict, r.logs.String())
				}

				pr.Head, pr.GitHubReadiness.Head = m.Head, m.Head
				pr.Rank = m.Rank
				r.readiness.Evaluation.InputFingerprint = "claim-after-ending"
				if _, err := r.s.RecordGroup(t.Context(), r.nextGroup(t)); err != nil {
					t.Fatal(err)
				}
				r.b.Teller = teller
				r.step(t)
				requireDepartureComment(t, r, s.ID, m.Number, m.Head, tc.want)
			})
		}
	}
}

func TestMergeBotHalfStartsWithTheIssueFromABeyondSizeJudgement(t *testing.T) {
	for _, tc := range []struct{ name, issue string }{
		{"relinked", "NEXT-1"},
		{"cleared", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := issueTellingRig(t, "TEST-1")
			m := r.group.Members[1]
			seedStagingSplit(t, r, [][]int{{2}, {1, 3, 4}})
			r.group.Members = r.group.Members[:1]
			r.group.LeftOut = []mergebot.LeftOut{{Number: m.Number, Head: m.Head, Rank: m.Rank, Reason: mergebot.LeftOutBeyondSize}}
			r.recordGroup(t)
			r.group.LeftOut[0].Rank.HasIssue, r.group.LeftOut[0].Rank.IssueKey = tc.issue != "", tc.issue
			if _, err := r.s.RecordGroup(t.Context(), r.nextGroup(t)); err != nil {
				t.Fatal(err)
			}
			r.g.pull[m.Number] = mergebot.PullRequestState{Head: m.Head}
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.step(t)
			s := stagingForTimeout(t, r)
			if len(s.Members) != 1 || s.Members[0].Number != m.Number {
				t.Fatalf("want a new staging of half #%d: %+v", m.Number, s)
			}
			if got := s.Members[0].Rank.IssueKey; got != tc.issue {
				t.Fatalf("staged claim = %q; want %q", got, tc.issue)
			}
		})
	}
}

func TestMergeBotTellsTheIssueTheReasonTheRunAndTheTest(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	r.step(t)
	bodies := issueCommentBodies(t, r)
	if len(bodies) != 1 {
		t.Fatalf("comments = %q; want exactly one; logs %s", bodies, r.logs.String())
	}
	for _, text := range []string{"#2 at bbbbbbbbbbbb left merge bot staging " + r.first(t).ID.String() + " on acme/widgets.", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/100", "Failed test:\n```\n//pkg:x_test\n```", "The merge bot is in stage mode: it merges nothing, and this staging tested the bot."} {
		if !strings.Contains(bodies[0], text) {
			t.Errorf("comment does not contain %q:\n%s", text, bodies[0])
		}
	}
	var commentID, author string
	if err := r.p.QueryRow(t.Context(), `select t.comment_id,c.author->>'id' from merge_bot_tells t join comments c on c.id::text=t.comment_id`).Scan(&commentID, &author); err != nil || commentID == "" || author != "merge-bot" {
		t.Fatalf("tell comment = %q by %q: %v", commentID, author, err)
	}
}

func TestMergeBotTellsTheIssueOncePerHeadAndGroup(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	teller := r.b.Teller
	r.b.Teller = nil
	r.step(t)
	r.b.Teller = teller
	second := &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: teller}
	var wg sync.WaitGroup
	for _, bot := range []*mergebot.Bot{r.b, second} {
		wg.Add(1)
		go func() { defer wg.Done(); mergebot.StagingStepForTest(t.Context(), bot, stagingRepo) }()
	}
	wg.Wait()
	r.step(t)
	if bodies := issueCommentBodies(t, r); len(bodies) != 1 {
		t.Fatalf("comments = %q; want one", bodies)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsTheIssueAgainForANewGroup(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	r.step(t)
	r.group.BaseSHA = "new-base"
	r.recordGroup(t)
	next := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members}
	if ok, err := r.s.StartStaging(t.Context(), next, nil); err != nil || !ok {
		t.Fatalf("start next = %t %v", ok, err)
	}
	left := mergebot.StagingLeft{Repo: stagingRepo, Staging: next.ID, Number: 2, Head: r.group.Members[1].Head, IssueKey: "TEST-1", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, next.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end next = %t %v", ok, err)
	}
	if told, err := r.b.Teller.Tell(t.Context(), left); !told || err != nil {
		t.Fatalf("tell next = %t %v", told, err)
	}
	if bodies := issueCommentBodies(t, r); len(bodies) != 2 || bodies[0] == bodies[1] {
		t.Fatalf("new staging comments = %q; want two distinct staging comments", bodies)
	}
}

func TestMergeBotTellsTheIssueNothingForAPullRequestWithNoIssue(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "")
	r.step(t)
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where comment_id is null`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("unlinked tell rows = %d: %v", n, err)
	}
	if bodies := issueCommentBodies(t, r); len(bodies) != 0 {
		t.Fatalf("unexpected comments %q", bodies)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsTheIssueRollsBackTheRowWhenTheCommentFails(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-999")
	r.step(t)
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed comment left %d tell rows: %v", n, err)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 1 || left[0].IssueKey != "TEST-999" {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}
