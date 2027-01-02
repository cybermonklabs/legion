package mergewindow_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestWindowReviewPointsPostedProof(t *testing.T) {
	const (
		results      = "the Dispatch results of the issue of #2"
		mergeability = "GitHub's conflict result for #2"
		queue3       = "the queue of #3"
		queue4       = "the queue of #4"
	)
	for _, row := range []struct {
		name                           string
		bottom, middle                 int
		bothOlder, highMiddle, running bool
		upperFact                      string
	}{
		{name: "1_two_queue_places", bottom: 3, middle: 4},
		{name: "2_issue_results", bottom: 3, middle: 4, bothOlder: true, upperFact: results},
		{name: "3_github_conflict", bottom: 3, middle: 4, bothOlder: true, upperFact: mergeability},
		{name: "4_possible_holder_4", bottom: 3, middle: 4, highMiddle: true},
		{name: "4b_possible_holder_3", bottom: 4, middle: 3, highMiddle: true},
		{name: "5_running_without_a_limit", bottom: 3, middle: 4, bothOlder: true, running: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			modes := []string{"control", "scenario"}
			if row.highMiddle {
				modes = append(modes, "upper_conflict_unanswered", "middle_out", "middle_in", "middle_out_not_excluded")
			}
			for _, mode := range modes {
				control := mode == "control"
				t.Run(mode, func(t *testing.T) {
					r := factWaitRig(t)
					h := r.h
					h.ReadOnClock()
					issue := func(n int) string { return fmt.Sprintf("ACME-%d", n) }
					branch := func(n int) string { return fmt.Sprintf("b%d", n) }
					middleRank := "Z"
					if row.highMiddle && !control {
						middleRank = "F"
					}
					r.issue(issue(1), "ACME", 1, "M")
					r.issue(issue(2), "ACME", 1, "A")
					r.issue(issue(row.bottom), "ACME", 1, "Y")
					r.issue(issue(row.middle), "ACME", 1, middleRank)
					subjectFiles := []string{"s.txt"}
					if row.highMiddle {
						subjectFiles = append(subjectFiles, "t.txt")
					}
					subject := r.open(1, issue(1), true, subjectFiles...)
					bottomOld := h.Commit(r.base, "old bottom", map[string]string{"bottom.txt": "old bottom\n"})
					bottom := h.Commit(bottomOld, "bottom", map[string]string{"bottom.txt": "bottom\n"})
					middleOld := h.Commit(bottom, "old middle", map[string]string{"middle.txt": "old middle\n"})
					middleFiles := map[string]string{"middle.txt": "middle\n"}
					if row.highMiddle {
						middleFiles["t.txt"] = "middle conflicts\n"
					}
					middle := h.Commit(middleOld, "middle", middleFiles)
					upper := h.Commit(middle, "upper", map[string]string{"s.txt": "upper conflicts\n"})
					for _, p := range []struct {
						number     int
						head, base string
					}{
						{row.bottom, bottom, "main"}, {row.middle, middle, branch(row.bottom)}, {2, upper, branch(row.middle)},
					} {
						h.OpenLinked(p.number, issue(p.number), p.head, branch(p.number), p.base)
						h.Stack(p.number, 7, "main")
						h.Approve(p.number, p.head)
						h.Settle(p.number, p.head)
						h.GitHub.Edit(p.number, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
					}
					if row.running {
						h.CI.Running(upper, "proof-ci")
						h.SettleAsRecorded(2, upper)
						view := h.Evaluator.Bot.(mergebot.View)
						readResults := view.Bot.Results
						view.Bot.Results = func(ctx context.Context, key, head, repo, base string, number int) (mergebot.IssueResults, error) {
							result, err := readResults(ctx, key, head, repo, base, number)
							if number == 2 {
								result.Failing = []string{"proof-ci"}
								result.NotCompleted = []string{"proof-ci"}
								result.NotCompletedRuns = []string{"proof-ci"}
							}
							return result, err
						}
						if control {
							h.Evaluator.RunningHolderLimits = mergewindow.RunningHolderLimits{mergewindowtest.Repo: 90 * time.Minute}
						}
					}
					h.Reconcile()
					if !control {
						switch row.upperFact {
						case results:
							r.results.unreadable(issue(2))
						case mergeability:
							h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableUnknown })
						}
					}

					older := []windowReviewProofQueuePlace{{Number: row.middle, Head: middleOld, Position: 1, State: "QUEUED"}}
					if row.bothOlder {
						older = append(older, windowReviewProofQueuePlace{Number: row.bottom, Head: bottomOld, Position: 2, State: "QUEUED"})
					}
					left := older
					switch mode {
					case "middle_out":
						older = []windowReviewProofQueuePlace{}
					case "middle_in":
						older = []windowReviewProofQueuePlace{{Number: row.middle, Head: middle, Position: 1, State: "QUEUED"}}
						left = nil
					case "middle_out_not_excluded":
						older, left = []windowReviewProofQueuePlace{}, nil
					}
					for _, entry := range older {
						tag := h.Exec(`update pull_request_window_facts set queued=true, queue_head=$3 where repo=$1 and number=$2`, mergewindowtest.Repo, entry.Number, entry.Head)
						if tag.RowsAffected() != 1 {
							t.Fatalf("queue fixture changed %d rows for #%d", tag.RowsAffected(), entry.Number)
						}
					}
					const staging = "11111111-1111-4111-8111-111111111111"
					h.Exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) values ($1,$2,$2,$3,'[]','[]','leaves',now())`, mergewindowtest.Repo, staging, r.base)
					for _, entry := range left {
						head := middle
						if entry.Number == row.bottom {
							head = bottom
						}
						h.Exec(`insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values ($1,$2,$3,$4,$5,'own_failure',1,'//pkg:test')`, mergewindowtest.Repo, staging, entry.Number, head, issue(entry.Number))
					}
					bottomUnread := !row.bothOlder && (!control || row.highMiddle)
					if !row.bothOlder {
						h.Evaluator.Bot = windowReviewProofDeclinesBottom{BotView: h.Evaluator.Bot, number: row.bottom}
						if bottomUnread {
							h.MoveUnread(row.bottom, true)
						}
					}

					assertWindowReviewProofConflicts(t, r, subject, upper, middle, bottom, row.highMiddle)
					if mode == "upper_conflict_unanswered" {
						h.Evaluator.Worker = workerWithoutAnswersOn(t, h.Evaluator.Worker, upper)
					}
					var lastQueueRead time.Time
					if err := h.Store.Pool.QueryRow(t.Context(),
						`select greatest($2::timestamptz, max(read_at)) from merge_bot_queue_reads where repo=$1`,
						mergewindowtest.Repo, h.Clock.Now()).Scan(&lastQueueRead); err != nil {
						t.Fatalf("read the last recorded queue observation: %v", err)
					}
					h.Clock.Set(lastQueueRead.Add(time.Microsecond))
					refresh := func() {
						now := h.Clock.Now()
						h.Exec(`update merge_window_repositories set read_at=$2 where repo=$1`, mergewindowtest.Repo, now)
						h.Exec(`insert into merge_bot_queue_reads (repo,read_at,groups,entries) values ($1,$2,'[]',$3) on conflict (repo,read_at) do update set entries=excluded.entries`, mergewindowtest.Repo, now, older)
						h.ReadGitHubSweep()
					}
					refresh()
					h.Pass()
					h.Clock.Advance(mergewindow.GitHubReadBound + time.Second)
					refresh()
					h.Pass()
					run, posted := h.GitHub.LatestCheckRun(subject)
					var line string
					for _, text := range strings.Split(run.Summary, "\n") {
						if strings.HasPrefix(text, "#1 (") {
							line = text
							break
						}
					}
					t.Logf("POSTED scenario=%s mode=%s found=%t id=%d conclusion=%q title=%q line=%q", row.name, mode, posted, run.ID, run.Conclusion, run.Title, line)
					if !posted || run.Name != "merge-window" || run.Head != subject || line == "" {
						t.Fatalf("expected the posted check and subject line; got %q at %q, summary %q", run.Name, run.Head, run.Summary)
					}
					if strings.HasPrefix(mode, "middle_") {
						_, s := r.last(t)
						var pm, pb mergewindow.PullRequest
						for _, p := range s.PullRequests {
							switch p.Number {
							case row.middle:
								pm = p
							case row.bottom:
								pb = p
							}
						}
						excluded := s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: pm.Number, Head: pm.Head})
						t.Logf("INPUTS scenario=%s mode=%s middle_queued=%t middle_at_head=%t middle_place_unread=%t middle_excluded=%t bottom_place_unread=%t",
							row.name, mode, pm.Queued, pm.QueueHead == pm.Head, mergewindow.QueuePlaceUnread(pm), excluded, mergewindow.QueuePlaceUnread(pb))
						bottomQueue := fmt.Sprintf("the queue of #%d", row.bottom)
						switch mode {
						case "middle_out":
							if pm.Queued || mergewindow.QueuePlaceUnread(pm) || !excluded || !mergewindow.QueuePlaceUnread(pb) {
								t.Fatal("fixture: the middle layer must be read outside the queue and excluded, the bottom place unread")
							}
							if run.Conclusion != "success" || run.Title != freeTitle(1) {
								t.Errorf("middle layer read outside the queue: got %s %q, want success %q with no second read", run.Conclusion, run.Title, freeTitle(1))
							}
						case "middle_in":
							if !pm.Queued || pm.QueueHead != pm.Head || mergewindow.QueuePlaceUnread(pm) || excluded || !mergewindow.QueuePlaceUnread(pb) {
								t.Fatal("fixture: the middle layer must be queued at its head and not excluded, the bottom place unread")
							}
							if want := fmt.Sprintf("Held by #%d", row.middle); run.Conclusion != "failure" || run.Title != want {
								t.Errorf("middle layer queued at its head: got %s %q, want failure %q", run.Conclusion, run.Title, want)
							}
						case "middle_out_not_excluded":
							if pm.Queued || mergewindow.QueuePlaceUnread(pm) || excluded || !mergewindow.QueuePlaceUnread(pb) {
								t.Fatal("fixture: the middle layer must be read outside the queue and not excluded, the bottom place unread")
							}
							fires := run.Conclusion == "action_required" && strings.Contains(run.Title+line, bottomQueue)
							t.Logf("CONTROL scenario=%s mode=%s names_the_bottom_place=%t", row.name, mode, fires)
							if !fires {
								t.Errorf("control: with the middle layer free to be taken, the check must name %q", bottomQueue)
							}
						}
						return
					}
					_, s := r.last(t)
					pulls := make(map[int]mergewindow.PullRequest)
					for _, p := range s.PullRequests {
						pulls[p.Number] = p
					}
					p1, p2, pb, pm := pulls[1], pulls[2], pulls[row.bottom], pulls[row.middle]
					if p1.Head != subject || p2.Head != upper || pm.Head != middle || pb.Head != bottom ||
						p2.BaseRef != pm.HeadRef || pm.BaseRef != pb.HeadRef || pb.BaseRef != "main" ||
						p2.Stack == nil || pm.Stack == nil || pb.Stack == nil || p2.Stack.Number != 7 || pm.Stack.Number != 7 || pb.Stack.Number != 7 ||
						mergewindow.CompareRank(p2.Rank, p1.Rank) != mergewindow.Above || (mergewindow.CompareRank(pm.Rank, p1.Rank) == mergewindow.Above) != (row.highMiddle && !control) {
						t.Fatalf("wrong subject, stack or ranks: #1=%+v #2=%+v bottom=%+v middle=%+v", p1, p2, pb, pm)
					}
					if s.Bot == nil || s.Unread != "" || s.GiveWay || s.QueueUnread != "" || len(s.Queue) != len(older) {
						t.Fatalf("unexpected repository inputs: unread=%q giveWay=%t queueUnread=%q queue=%+v bot=%+v", s.Unread, s.GiveWay, s.QueueUnread, s.Queue, s.Bot)
					}
					for _, entry := range older {
						p := pulls[entry.Number]
						if !p.Queued || p.QueueHead != entry.Head || p.QueueHead == p.Head || !mergewindow.QueuePlaceUnread(p) ||
							!slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: p.Number, Head: p.Head}) ||
							!slices.ContainsFunc(s.Queue, func(q mergewindow.QueueEntry) bool { return q.Number == p.Number && q.Head == entry.Head }) {
							t.Fatalf("#%d does not have the expected stale queue entry and exclusion: pull=%+v queue=%+v bot=%+v", p.Number, p, s.Queue, s.Bot)
						}
					}
					if lowerTake, asked := s.Bot.Takes[pb.Number]; !row.bothOlder && (!asked || pb.Queued || mergewindow.QueuePlaceUnread(pb) != bottomUnread || lowerTake.Take || lowerTake.Running || lowerTake.Unread != "") {
						t.Fatalf("bottom queue or decline differs: asked=%t queued=%t unread=%t take=%+v", asked, pb.Queued, mergewindow.QueuePlaceUnread(pb), lowerTake)
					}
					wantUnknown := !control && row.upperFact == mergeability
					take, asked := s.Bot.Takes[2]
					if p2.GitHubReadiness == nil {
						t.Fatal("#2 has no GitHub readiness observation")
					}
					t.Logf("INPUTS scenario=%s mode=%s judgement=%d take2=%t running2=%t bot_unread2=%q results_unread2=%t mergeable2=%q running_limit=%s", row.name, mode, r.judgements(), take.Take, take.Running, take.Unread, take.ResultsUnread, p2.GitHubReadiness.Conflict, s.RunningHolderLimit)
					if !asked || (p2.GitHubReadiness.Conflict == mergewindow.MergeableUnknown) != wantUnknown || take.Running != row.running ||
						row.running && (take.Take || !slices.Contains(take.Checks, "proof-ci") || p2.RequiredCheckStart.IsZero()) ||
						(take.Unread != "") != (!control && row.upperFact != "") || (!take.Running && take.Unread == "" && !take.Take) ||
						take.ResultsUnread != (!control && row.upperFact == results) || (s.RunningHolderLimit > 0) != (row.running && control) {
						t.Fatalf("wrong #2 inputs: take=%+v asked=%t readiness=%+v limit=%v", take, asked, p2.GitHubReadiness, s.RunningHolderLimit)
					}

					contains := func(part string) bool { return strings.Contains(line, part) }
					possible := fmt.Sprintf("whether #2 or #%d holds it", row.middle)
					if control {
						var rejected bool
						switch {
						case row.running:
							rejected = run.Conclusion == "action_required" && (contains(queue3) || contains(queue4))
						case row.highMiddle:
							rejected = run.Conclusion == "action_required" && !strings.Contains(line, possible) && strings.Contains(line, "whether #2 holds it")
						case row.upperFact != "":
							rejected = run.Conclusion == "action_required" && !strings.Contains(line, row.upperFact) && !strings.Contains(run.Title, row.upperFact) && (contains(queue3) || contains(queue4))
						default:
							rejected = !strings.Contains(line, queue3) && !strings.Contains(run.Title, queue3) && (run.Conclusion == "success" || contains(queue4))
						}
						t.Logf("CONTROL scenario=%s rejected_original=%t", row.name, rejected)
						if !rejected {
							t.Error("input control did not reject the original claim for the expected reason")
						}
						return
					}
					if row.running {
						if run.Conclusion != "success" || run.Title != freeTitle(1) || strings.Contains(run.Title+line, "the queue of #") {
							t.Error("expected Free with no mention of a lower queue place")
						}
						return
					}
					if run.Conclusion != "action_required" || !strings.Contains(line, "the window cannot tell whether") {
						t.Error("expected a Not judged check naming a possible holder")
					}
					for _, want := range []string{queue3, queue4, row.upperFact} {
						if want != "" && !contains(want) {
							t.Errorf("the posted summary line must contain %q", want)
						}
					}
					if !strings.HasPrefix(run.Title, "Not judged: #1 waits for whether #") ||
						!slices.ContainsFunc([]string{queue3, queue4, row.upperFact}, func(fact string) bool {
							return fact != "" && strings.Contains(run.Title, fact)
						}) {
						t.Error("the posted title must name a possible holder and one of its unread facts")
					}
					if row.highMiddle && !strings.Contains(line, possible) {
						t.Errorf("summary line does not say %q", possible)
					}
				})
			}
		})
	}
	t.Error("proof output requested: deliberately print the remote Bazel test log")
}

type windowReviewProofQueuePlace struct {
	Number   int    `json:"number"`
	Head     string `json:"head"`
	Position int    `json:"position"`
	State    string `json:"state"`
}

type windowReviewProofDeclinesBottom struct {
	mergewindow.BotView
	number int
}

func (v windowReviewProofDeclinesBottom) WouldTake(ctx context.Context, s mergewindow.Snapshot, p mergewindow.PullRequest, base string) mergewindow.BotTake {
	if p.Number == v.number {
		return mergewindow.BotTake{}
	}
	return v.BotView.WouldTake(ctx, s, p, base)
}

func assertWindowReviewProofConflicts(t *testing.T, r *verdictRig, subject, upper, middle, bottom string, middleConflicts bool) {
	t.Helper()
	for _, row := range []struct {
		head         string
		wantConflict bool
	}{{upper, true}, {middle, middleConflicts}, {bottom, false}} {
		ans, err := r.h.Evaluator.Worker.Conflicts(t.Context(), conflicts.Request{Repo: mergewindowtest.Repo, Base: r.base, Questions: []conflicts.Question{{Head: subject, Protected: row.head}}})
		if err != nil || len(ans.Answers) != 1 || (ans.Answers[0].Verdict == conflicts.VerdictConflict) != row.wantConflict || ans.Answers[0].Verdict == conflicts.VerdictError {
			t.Fatalf("conflict fixture at %s against %s (want conflict %t): %+v, %v", subject, row.head, row.wantConflict, ans, err)
		}
	}
}
