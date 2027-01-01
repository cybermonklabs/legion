package mergebot_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

const (
	tellAppID   int64 = 7341
	tellAppSlug       = "dispatch-merge-bot"
)

type pullRequestComments struct {
	mu       sync.Mutex
	posted   []postedComment
	loseNext bool
	dropNext bool
	unlisted int
	refuse   func(number int) error
	refused  map[int]int
}

type postedComment struct {
	number   int
	comment  githubapp.IssueComment
	unlisted int
}

func (c *pullRequestComments) AppIdentity(context.Context) (int64, string, error) {
	return tellAppID, tellAppSlug, nil
}

func (c *pullRequestComments) Comments(_ context.Context, _ string, number int) ([]githubapp.IssueComment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []githubapp.IssueComment
	for i := range c.posted {
		p := &c.posted[i]
		if p.number != number {
			continue
		}
		if p.unlisted > 0 {
			p.unlisted--
			continue
		}
		out = append(out, p.comment)
	}
	return out, nil
}

func (c *pullRequestComments) Comment(_ context.Context, _ string, number int, body string) (githubapp.IssueComment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropNext {
		c.dropNext = false
		return githubapp.IssueComment{}, errors.New("GitHub took no comment")
	}
	if c.refuse != nil {
		if err := c.refuse(number); err != nil {
			if c.refused == nil {
				c.refused = map[int]int{}
			}
			c.refused[number]++
			return githubapp.IssueComment{}, err
		}
	}
	comment := githubapp.IssueComment{ID: int64(len(c.posted) + 1), Body: body, UserLogin: tellAppSlug + "[bot]"}
	c.posted = append(c.posted, postedComment{number: number, comment: comment})
	if c.loseNext {
		c.loseNext = false
		c.posted[len(c.posted)-1].unlisted = c.unlisted
		return githubapp.IssueComment{}, errors.New("GitHub's answer to the comment was lost")
	}
	return comment, nil
}

func (c *pullRequestComments) add(number int, comment githubapp.IssueComment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	comment.ID = int64(len(c.posted) + 1)
	c.posted = append(c.posted, postedComment{number: number, comment: comment})
}

func (c *pullRequestComments) bodies(number int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var bodies []string
	for _, p := range c.posted {
		if p.number == number {
			bodies = append(bodies, p.comment.Body)
		}
	}
	return bodies
}

func (c *pullRequestComments) refusedWrites(number int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused[number]
}

func startIssueTeller(t *testing.T, r *stagingRig) *pullRequestComments {
	t.Helper()
	return startIssueTellerOn(t, r, nil)
}

func startIssueTellerOn(t *testing.T, r *stagingRig, now *clocktest.Fake) *pullRequestComments {
	t.Helper()
	database := &store.Store{Pool: r.p}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	comments := &pullRequestComments{}
	deps := core.Deps{Store: database, Docs: documents, Events: broker}
	if now != nil {
		deps.Clock = now
	}
	r.b.Teller = delivery.NewMergeBotTeller(deps).WithPullRequestComments(comments)
	return comments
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
					r.g.jobs[100] = greenStagingJobs()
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
					notReadyInWindow(r, 1, reason)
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
			_, g := startLandingRig(t, r)
			staging := r.first(t)
			relinkAt(t, r, tc.number, moved)
			g.pulls[tc.number].head = moved
			if tc.mergedOutside {
				g.mergeOutside(tc.number)
			}
			requireStagedIssueDeparture(t, r, staging.ID, tc.number, tc.issue, tc.fact)
		})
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

// jobsReadOnce reads the push run's jobs once; each later read fails, as a read that stays down.
type jobsReadOnce struct {
	mergebot.StagingReads
	read bool
}

func (g *jobsReadOnce) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	if g.read {
		return nil, errors.New("the push run's jobs are unavailable")
	}
	g.read = true
	return g.StagingReads.RunJobs(ctx, repo, run)
}

// stallStagingRun ends the run at a job's time limit, and the bot cannot read the run's jobs again
// after it stores the timeout: a stored timeout is the run's result, so the store takes no lost
// work for the push, and its verdict falls to the stall bound (StagingStallAfter).
func stallStagingRun(t *testing.T, r *stagingRig, s mergebot.Staging) {
	t.Helper()
	r.d.ended = map[int64]string{100: "cancelled"}
	r.g.jobs[100] = append(redStagingJobs(), mergebot.RunJob{Name: "slow test", Status: "completed", Conclusion: "timed_out"})
	r.b.StagingGitHub = &jobsReadOnce{StagingReads: r.g}
	r.step(t)
	if got := r.first(t); got.Verdict != "" || len(got.Pushes) != 1 || len(got.Pushes[0].TimedOut) != 1 {
		t.Fatalf("staging = %+v; want the timeout stored and the verdict unread", got)
	}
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
	for _, text := range []string{"#2 at bbbbbbbbbbbb left merge bot staging " + r.first(t).ID.String() + " on acme/widgets.", "Reason: the failed test reads a file that this pull request changes.", "Run: https://github.com/acme/widgets/actions/runs/100", "Failed test:\n```\n//pkg:x_test\n```", "The merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."} {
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

func TestMergeBotTellsThePullRequestWhenThereIsNoIssue(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "")
	comments := startIssueTeller(t, r)
	comments.loseNext, comments.unlisted = true, 1
	r.step(t)
	if posts := comments.bodies(2); len(posts) != 1 {
		t.Fatalf("#2's pull request comments after a lost answer = %q; want the one comment GitHub took", posts)
	}
	r.step(t)
	if posts := comments.bodies(2); len(posts) != 1 {
		t.Fatalf("#2's pull request comments after a list that does not show the comment GitHub took yet = %q; want that one comment", posts)
	}
	r.step(t)
	posts := comments.bodies(2)
	if len(posts) != 1 || !strings.HasPrefix(posts[0], "#2 at bbbbbbbbbbbb left merge bot staging ") || !strings.Contains(posts[0], "\nReason: ") {
		t.Fatalf("#2's pull request comments = %q; want one comment with the departure and its reason", posts)
	}
	if bodies := issueCommentBodies(t, r); len(bodies) != 0 {
		t.Fatalf("the issue got comments %q; want the pull request's comment alone", bodies)
	}
	requirePullRequestTell(t, r, "github:1")
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func requirePullRequestTell(t *testing.T, r *stagingRig, want string) {
	t.Helper()
	var commentID string
	if err := r.p.QueryRow(t.Context(), `select coalesce(comment_id,'') from merge_bot_tells where repo=$1 and number=2`, stagingRepo).Scan(&commentID); err != nil || commentID != want {
		t.Fatalf("#2's tell row holds comment %q (%v); want the pull request comment %s", commentID, err, want)
	}
}

func TestMergeBotTellsThePullRequestOnlyThroughItsOwnComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		others []githubapp.IssueComment
		posts  int
		want   string
	}{
		{"another_author", []githubapp.IssueComment{{UserLogin: "mallory"}, {UserLogin: "other-app[bot]", AppID: 99}}, 3, "github:3"},
		{"written_through_the_app", []githubapp.IssueComment{{UserLogin: "alice", AppID: tellAppID}}, 1, "github:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := issueTellingRig(t, "")
			comments := startIssueTeller(t, r)
			teller := r.b.Teller
			r.b.Teller = nil
			r.step(t)
			r.b.Teller = teller
			first := "#2 at bbbbbbbbbbbb left merge bot staging " + r.first(t).ID.String() + " on acme/widgets.\n"
			for _, c := range tc.others {
				c.Body = first + "Reason: a comment that another writer made.\n"
				comments.add(2, c)
			}
			r.step(t)
			posts := comments.bodies(2)
			if len(posts) != tc.posts || !strings.HasPrefix(posts[len(posts)-1], first) {
				t.Fatalf("#2's pull request comments = %q; want %d, the last one the departure", posts, tc.posts)
			}
			requirePullRequestTell(t, r, tc.want)
		})
	}
}

func TestMergeBotTellsThePullRequestAgainOnceAFailedWriteSettles(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*stagingRig, *pullRequestComments, *clocktest.Fake) {
		t.Helper()
		r := issueTellingRig(t, "")
		now := clocktest.New(time.Now())
		comments := startIssueTellerOn(t, r, now)
		comments.dropNext = true
		r.step(t)
		if posts := comments.bodies(2); len(posts) != 0 {
			t.Fatalf("#2's pull request comments after a write GitHub took none of = %q; want none", posts)
		}
		return r, comments, now
	}
	t.Run("waits_while_github_may_still_show_it", func(t *testing.T) {
		t.Parallel()
		r, comments, now := start(t)
		now.Advance(mergewindow.CheckCreateSettledAfter - time.Second)
		r.step(t)
		if posts := comments.bodies(2); len(posts) != 0 {
			t.Fatalf("#2's pull request comments %s after the first write = %q; want none before %s", mergewindow.CheckCreateSettledAfter-time.Second, posts, mergewindow.CheckCreateSettledAfter)
		}
		left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
		if err != nil || !slices.ContainsFunc(left, func(l mergebot.StagingLeft) bool { return l.Number == 2 }) {
			t.Fatalf("untold = %+v: %v; want #2's departure still to tell", left, err)
		}
	})
	t.Run("writes_once_after_the_wait", func(t *testing.T) {
		t.Parallel()
		r, comments, now := start(t)
		now.Advance(mergewindow.CheckCreateSettledAfter)
		r.step(t)
		r.step(t)
		if posts := comments.bodies(2); len(posts) != 1 || !strings.HasPrefix(posts[0], "#2 at bbbbbbbbbbbb left merge bot staging ") {
			t.Fatalf("#2's pull request comments %s after the first write = %q; want the departure once", mergewindow.CheckCreateSettledAfter, posts)
		}
		requirePullRequestTell(t, r, "github:1")
	})
}

func TestMergeBotTellsThePullRequestOnceFromTwoBots(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "")
	comments := startIssueTeller(t, r)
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
	if posts := comments.bodies(2); len(posts) != 1 {
		t.Fatalf("#2's pull request comments from two bots = %q; want one", posts)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 0 {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsAnUnknownUnitAsNoDepartureAndItsFailedRunAloneOnce(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-1")
	r.group.Members = r.group.Members[1:2]
	r.recordGroup(t)
	delete(r.g.failures, 100)
	r.g.everyRun(redStagingJobs())
	r.step(t)
	requireUnknownStaging(t, r, 1)
	r.step(t)
	requireFailedAloneStaging(t, r, 2)
	r.step(t)
	all := r.all(t)
	bodies := issueCommentBodies(t, r)
	notice := "#2 at bbbbbbbbbbbb stays with the merge bot after staging " + all[0].ID.String() + " on acme/widgets.\n"
	departure := "#2 at bbbbbbbbbbbb left merge bot staging " + all[1].ID.String() + " on acme/widgets.\nReason: its staging held only it"
	if len(bodies) != 2 || !strings.HasPrefix(bodies[0], notice) || !strings.HasPrefix(bodies[1], departure) {
		t.Fatalf("TEST-1 comments = %q; want the unknown notice %q, then the departure %q", bodies, notice, departure)
	}
	if strings.Contains(bodies[0], " left ") {
		t.Errorf("the unknown notice says the pull request left: %s", bodies[0])
	}
}

func TestMergeBotTellsTheIssueRollsBackTheRowWhenTheCommentFails(t *testing.T) {
	t.Parallel()
	r := issueTellingRig(t, "TEST-999")
	r.step(t)
	var n int
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where told_at is not null`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("failed comment left %d tell rows: %v", n, err)
	}
	left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
	if err != nil || len(left) != 1 || left[0].IssueKey != "TEST-999" {
		t.Fatalf("untold = %+v: %v", left, err)
	}
}

func TestMergeBotTellsANewDepartureAfterAHundredItCannotTell(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"refused", &githubapp.StatusError{Status: http.StatusForbidden, Body: `{"message":"Resource not accessible by integration"}`}, true},
		{"failing", &githubapp.StatusError{Status: http.StatusBadGateway, Body: `{"message":"Server Error"}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := issueTellingRig(t, "")
			comments := startIssueTeller(t, r)
			teller := r.b.Teller
			r.b.Teller = nil
			r.step(t)
			r.b.Teller = teller
			older := uuid.MustParse("00000000-0000-7000-8000-000000000001")
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,started_at,ended_at)
				values($1,$2,$3,'base','[]','[]','leaves',now()-interval '1 day',now()-interval '1 day')`, stagingRepo, older, r.group.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test)
				select $1,$2,n,repeat('c',40),'','own_failure',1,'//pkg:x_test' from generate_series(1001,1101) n`, stagingRepo, older); err != nil {
				t.Fatal(err)
			}
			comments.refuse = func(number int) error {
				if number > 1000 {
					return tc.err
				}
				return nil
			}
			r.step(t)
			r.step(t)
			if posts := comments.bodies(2); len(posts) != 1 || !strings.HasPrefix(posts[0], "#2 at bbbbbbbbbbbb left merge bot staging ") {
				t.Fatalf("#2's pull request comments behind 101 departures GitHub answers %v = %q; want its departure once", tc.err, posts)
			}
			var commentID string
			if err := r.p.QueryRow(t.Context(), `select coalesce(comment_id,'') from merge_bot_tells where repo=$1 and number=2`, stagingRepo).Scan(&commentID); err != nil || !strings.HasPrefix(commentID, "github:") {
				t.Fatalf("#2's tell row holds comment %q (%v); want the pull request comment", commentID, err)
			}
			r.step(t)
			left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 1000)
			if err != nil {
				t.Fatal(err)
			}
			pending := 0
			for _, l := range left {
				if l.Number > 1000 {
					pending++
				}
			}
			if !tc.refused {
				if pending != 101 {
					t.Fatalf("%d of the 101 departures whose writes failed are still to tell; want each, to try again", pending)
				}
				return
			}
			if pending != 0 {
				t.Fatalf("%d of the departures GitHub refused are still to tell; want none", pending)
			}
			for number := 1001; number <= 1101; number++ {
				if writes := comments.refusedWrites(number); writes != 1 {
					t.Fatalf("#%d's comment was written %d times; want one write, which GitHub refused", number, writes)
				}
			}
			var told int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where repo=$1 and staging=$2 and number between 1001 and 1101 and comment_id is null and told_at is not null`,
				stagingRepo, older).Scan(&told); err != nil || told != 101 {
				t.Fatalf("%d of the 101 departures GitHub refused are recorded as told with no comment (%v); want each", told, err)
			}
		})
	}
}
