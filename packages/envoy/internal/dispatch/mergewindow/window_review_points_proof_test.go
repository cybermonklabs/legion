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
	runWindowReviewProofReReviewCases(t)
	const (
		results      = "the Dispatch results of the issue of #2"
		mergeability = "GitHub's conflict result for #2"
		queue3       = "the queue of #3"
		queue4       = "the queue of #4"
		unaskedUpper = "A_unasked_upper"
		queueCauses  = "B_queue_causes"
		unreadRank   = "C_unread_rank"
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
		{name: unaskedUpper, bottom: 3, middle: 4, bothOlder: true},
		{name: queueCauses, bottom: 3, middle: 4, bothOlder: true},
		{name: unreadRank, bottom: 3, middle: 4, bothOlder: true},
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
					middleRankUnread := row.name == unreadRank && !control
					r.issue(issue(row.middle), "ACME", 1, middleRank)
					if middleRankUnread {
						r.issue(issue(5), "ACME", 1, "ZZ")
						h.BlockedBy(issue(row.middle), issue(5))
						h.BlockedBy(issue(5), issue(row.middle))
					}
					middleConflicts := row.highMiddle || row.name == unreadRank
					subjectFiles := []string{"s.txt"}
					if middleConflicts {
						subjectFiles = append(subjectFiles, "t.txt")
					}
					subject := r.open(1, issue(1), true, subjectFiles...)
					bottomOld := h.Commit(r.base, "old bottom", map[string]string{"bottom.txt": "old bottom\n"})
					bottom := h.Commit(bottomOld, "bottom", map[string]string{"bottom.txt": "bottom\n"})
					middleOld := h.Commit(bottom, "old middle", map[string]string{"middle.txt": "old middle\n"})
					middleFiles := map[string]string{"middle.txt": "middle\n"}
					if middleConflicts {
						middleFiles["t.txt"] = "middle conflicts\n"
					}
					middle := h.Commit(middleOld, "middle", middleFiles)
					upperParent := middle
					if row.name == unaskedUpper {
						upperParent = h.Commit(middle, "old upper", map[string]string{"s.txt": "old upper conflicts\n"})
					}
					upper := h.Commit(upperParent, "upper", map[string]string{"s.txt": "upper conflicts\n"})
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
					if row.name == unaskedUpper && control {
						r.results.reject(issue(2))
					}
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
					if row.name == queueCauses && !control {
						h.GitHub.FailQueueReads(1)
						if err := h.TryReconcile(); err == nil || !strings.Contains(err.Error(), "Something went wrong while executing your query.") {
							t.Fatalf("expected a refused merge queue read, got %v", err)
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

					assertWindowReviewProofConflicts(t, r, subject, upper, middle, bottom, middleConflicts)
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
						if row.name == unaskedUpper && !control {
							tag := h.Exec(`update pull_request_window_facts
								set github_readiness=jsonb_set(github_readiness, '{head_checks,commit}', to_jsonb($4::text), false)
								where repo=$1 and number=$2 and head_sha=$3 and github_readiness#>>'{head_checks,commit}'=$3`,
								mergewindowtest.Repo, 2, upper, upperParent)
							if tag.RowsAffected() != 1 {
								t.Fatalf("stale checks fixture changed %d rows for #2", tag.RowsAffected())
							}
						}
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
					if row.name == unaskedUpper || row.name == queueCauses || row.name == unreadRank {
						verdict, judged := r.verdict(t, 1)
						if !judged {
							t.Fatal("no verdict for #1")
						}
						assertNewWindowReviewProof(t, row.name, control, run, line, verdict, s.Bot, p1, p2, pb, pm, upperParent)
						return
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
	runWindowReviewProofQueueCases(t)
	t.Error("proof output requested: deliberately print the remote Bazel test log")
}

type windowReviewProofPlace uint8

const (
	proofOutside windowReviewProofPlace = iota
	proofUnread
	proofCurrent
	proofOlder
)

type windowReviewProofQueueCase struct {
	scenario, mode        string
	upper, bottom, middle windowReviewProofPlace
	declined, failedRead  int
	refusedUpper          bool
	draft, unreadDraft    bool
	backlog               bool
	unreadRank            bool
	heldBy                int
	possible              string
	places                []int
}

func runWindowReviewProofQueueCases(t *testing.T) {
	t.Helper()
	for _, row := range []windowReviewProofQueueCase{
		{scenario: "D", mode: "middle_outside", bottom: proofOlder, declined: 3},
		{scenario: "D", mode: "middle_at_head", bottom: proofOlder, middle: proofCurrent, declined: 3, heldBy: 3},
		{scenario: "D", mode: "scenario", bottom: proofOlder, middle: proofUnread, declined: 3, possible: "#3", places: []int{3}},
		{scenario: "E", mode: "bottom_outside", middle: proofCurrent, declined: 3, possible: "#5", places: []int{5}},
		{scenario: "E", mode: "both_at_head", bottom: proofCurrent, middle: proofCurrent, declined: 3, heldBy: 2},
		{scenario: "E", mode: "bottom_unread", bottom: proofUnread, middle: proofCurrent, declined: 3, possible: "#2 or #5", places: []int{3, 5}},
		{scenario: "E", mode: "scenario", bottom: proofUnread, middle: proofOlder, declined: 3, possible: "#2 or #5", places: []int{3, 4, 5}},
		{scenario: "F", mode: "upper_at_head", upper: proofCurrent, bottom: proofUnread, middle: proofOlder, declined: 3, failedRead: 4, heldBy: 2},
		{scenario: "F", mode: "upper_outside", bottom: proofUnread, middle: proofOlder, declined: 3, failedRead: 4, possible: "#2", places: []int{3, 4}},
		{scenario: "F", mode: "upper_refused_outside", upper: proofOlder, bottom: proofUnread, middle: proofOlder, declined: 3, failedRead: 4, refusedUpper: true, possible: "#2", places: []int{2}},
		{scenario: "F", mode: "scenario", upper: proofOlder, bottom: proofUnread, middle: proofOlder, declined: 3, failedRead: 4, possible: "#2", places: []int{2, 3, 4}},
		{scenario: "G", mode: "no_cause", bottom: proofCurrent, middle: proofOlder, possible: "#2", places: []int{4}},
		{scenario: "G", mode: "scenario", bottom: proofCurrent, middle: proofOlder, failedRead: 4, possible: "#2", places: []int{4}},
	} {
		t.Run(row.scenario+"/"+row.mode, func(t *testing.T) {
			runWindowReviewProofQueueCase(t, row)
		})
	}
}

func runWindowReviewProofReReviewCases(t *testing.T) {
	t.Helper()
	t.Run("re-review", func(t *testing.T) {
		for _, row := range []windowReviewProofQueueCase{
			{scenario: "H", mode: "middle_outside", bottom: proofOlder, declined: 3},
			{scenario: "H", mode: "middle_at_head", bottom: proofOlder, middle: proofCurrent, declined: 3, heldBy: 3},
			{scenario: "H", mode: "scenario", bottom: proofOlder, middle: proofUnread, declined: 3, possible: "#3", places: []int{3}},
			{scenario: "I", mode: "upper_ready", bottom: proofOlder, middle: proofOlder, possible: "#2 or #5", places: []int{3, 4, 5}},
			{scenario: "I", mode: "upper_draft", bottom: proofOlder, middle: proofOlder, draft: true, possible: "#5", places: []int{5}},
			{scenario: "I", mode: "scenario", bottom: proofOlder, middle: proofOlder, draft: true, unreadDraft: true, possible: "#2 or #5", places: []int{3, 4, 5}},
			{scenario: "J", mode: "scenario", upper: proofOlder, bottom: proofUnread, middle: proofOlder, declined: 3, failedRead: 4, backlog: true, possible: "#2", places: []int{2}},
			{scenario: "K", mode: "outside_backlog", upper: proofOlder, bottom: proofOlder, unreadRank: true, possible: "#2", places: []int{2, 3}},
			{scenario: "K", mode: "rank_read", upper: proofOlder, bottom: proofOlder, backlog: true, possible: "#2", places: []int{2}},
			{scenario: "K", mode: "scenario", upper: proofOlder, bottom: proofOlder, backlog: true, unreadRank: true, possible: "#2", places: []int{2}},
		} {
			t.Run(row.scenario+"/"+row.mode, func(t *testing.T) {
				t.Parallel()
				runWindowReviewProofQueueCase(t, row)
			})
		}
	})
}

func runWindowReviewProofQueueCase(t *testing.T, row windowReviewProofQueueCase) {
	t.Helper()
	r := factWaitRig(t)
	h := r.h
	h.ReadOnClock()
	issue := func(n int) string { return fmt.Sprintf("ACME-%d", n) }
	branch := func(n int) string { return fmt.Sprintf("b%d", n) }
	bottom, middle := 3, 4
	twoLayers := row.scenario == "K"
	middleConflicts := row.scenario == "D" || row.scenario == "H"
	if middleConflicts {
		bottom, middle = 4, 3
	}
	r.issue(issue(1), "ACME", 1, "M")
	r.issue(issue(2), "ACME", 1, "A")
	r.issue(issue(bottom), "ACME", 1, "Y")
	middleRank := "Z"
	subjectFiles := []string{"s.txt"}
	middleFiles := map[string]string{"middle.txt": "middle\n"}
	if middleConflicts {
		middleRank = "F"
		subjectFiles = append(subjectFiles, "t.txt")
		middleFiles["t.txt"] = "middle conflicts\n"
	}
	if !twoLayers {
		r.issue(issue(middle), "ACME", 1, middleRank)
	}
	subject := r.open(1, issue(1), true, subjectFiles...)
	heads := map[int]string{1: subject}
	old := make(map[int]string)
	old[bottom] = h.Commit(r.base, "old bottom", map[string]string{"bottom.txt": "old bottom\n"})
	heads[bottom] = h.Commit(old[bottom], "bottom", map[string]string{"bottom.txt": "bottom\n"})
	type stackLayer struct {
		number int
		base   string
	}
	layers := []stackLayer{{bottom, "main"}}
	upperBase := bottom
	if !twoLayers {
		old[middle] = h.Commit(heads[bottom], "old middle", map[string]string{"middle.txt": "old middle\n"})
		heads[middle] = h.Commit(old[middle], "middle", middleFiles)
		layers = append(layers, stackLayer{middle, branch(bottom)})
		upperBase = middle
	}
	old[2] = h.Commit(heads[upperBase], "old upper", map[string]string{"s.txt": "old upper conflicts\n"})
	heads[2] = h.Commit(old[2], "upper", map[string]string{"s.txt": "upper conflicts\n"})
	layers = append(layers, stackLayer{2, branch(upperBase)})
	for _, layer := range layers {
		n := layer.number
		h.OpenLinked(n, issue(n), heads[n], branch(n), layer.base)
		h.Stack(n, 7, "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	places := map[int]windowReviewProofPlace{2: row.upper, bottom: row.bottom, middle: row.middle}
	numbers := []int{2, 3, 4}
	var excluded []int
	switch row.scenario {
	case "D", "H", "K":
		excluded = []int{bottom}
		if twoLayers {
			numbers = []int{2, bottom}
		}
	case "E", "I":
		r.issue(issue(5), "ACME", 1, "H")
		old[5] = h.Commit(r.base, "old peer", map[string]string{"s.txt": "old peer conflicts\n"})
		heads[5] = h.Commit(old[5], "peer", map[string]string{"s.txt": "peer conflicts\n"})
		h.OpenLinked(5, issue(5), heads[5], branch(5), "main")
		h.Approve(5, heads[5])
		h.Settle(5, heads[5])
		places[5] = proofOlder
		numbers = append(numbers, 5)
		excluded = []int{middle, 5}
		if row.scenario == "I" {
			excluded = append(excluded, bottom)
		}
	case "F", "J":
		excluded = []int{middle}
	}
	if row.refusedUpper {
		h.RequestChanges(2, "alice", heads[2])
	}
	if row.scenario == "H" {
		h.RequestChanges(1, "alice", subject)
	}
	if row.draft {
		h.Draft(2, true)
	}
	if row.backlog {
		tag := h.Exec(`update issues set status='backlog' where key=$1 and status='todo'`, issue(2))
		if tag.RowsAffected() != 1 {
			t.Fatalf("mark #2's issue as backlog: changed %d rows", tag.RowsAffected())
		}
	}
	if row.unreadRank {
		r.issue(issue(4), "ACME", 1, "ZZ")
		h.BlockedBy(issue(2), issue(4))
		h.BlockedBy(issue(4), issue(2))
	}
	h.Reconcile()
	if row.unreadDraft {
		windowReviewProofReadBotAsReady(h, r.base, heads[middle])
	}
	if row.declined != 0 {
		r.results.reject(issue(row.declined))
		if places[row.declined] == proofUnread {
			h.Evaluator.Bot = windowReviewProofDeclinesBottom{BotView: h.Evaluator.Bot, number: row.declined}
		}
	}

	const staging = "11111111-1111-4111-8111-111111111111"
	if len(excluded) > 0 {
		h.Exec(`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) values ($1,$2,$2,$3,'[]','[]','leaves',now())`, mergewindowtest.Repo, staging, r.base)
		for _, n := range excluded {
			h.Exec(`insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values ($1,$2,$3,$4,$5,'own_failure',1,'//pkg:test')`, mergewindowtest.Repo, staging, n, heads[n], issue(n))
		}
	}

	seedQueue := func(number int, head string) {
		tag := h.Exec(`update pull_request_window_facts set queued=true, queue_head=$3 where repo=$1 and number=$2`,
			mergewindowtest.Repo, number, head)
		if tag.RowsAffected() != 1 {
			t.Fatalf("queue fixture changed %d rows for #%d", tag.RowsAffected(), number)
		}
	}
	if row.failedRead != 0 {
		seedQueue(row.failedRead, old[row.failedRead])
		h.GitHub.FailQueueReads(1)
		if err := h.TryReconcile(); err == nil || !strings.Contains(err.Error(), "Something went wrong while executing your query.") {
			t.Fatalf("expected a refused merge queue read, got %v", err)
		}
	}
	entries := []windowReviewProofQueuePlace{}
	for _, n := range numbers {
		switch places[n] {
		case proofUnread:
			h.MoveUnread(n, true)
		case proofCurrent, proofOlder:
			head := heads[n]
			if places[n] == proofOlder {
				head = old[n]
			}
			entries = append(entries, windowReviewProofQueuePlace{Number: n, Head: head, Position: len(entries) + 1, State: "QUEUED"})
			seedQueue(n, head)
		}
	}
	assertWindowReviewProofConflicts(t, r, subject, heads[2], heads[middle], heads[bottom], middleConflicts)
	if peer := heads[5]; peer != "" {
		ans, err := h.Evaluator.Worker.Conflicts(t.Context(), conflicts.Request{Repo: mergewindowtest.Repo, Base: r.base,
			Questions: []conflicts.Question{{Head: subject, Protected: peer}}})
		if err != nil || len(ans.Answers) != 1 || ans.Answers[0].Verdict != conflicts.VerdictConflict {
			t.Fatalf("the conflict worker must report a conflict with #5: %+v, %v", ans, err)
		}
	}

	var lastQueueRead time.Time
	if err := h.Store.Pool.QueryRow(t.Context(),
		`select greatest($2::timestamptz, max(read_at)) from merge_bot_queue_reads where repo=$1`,
		mergewindowtest.Repo, h.Clock.Now()).Scan(&lastQueueRead); err != nil {
		t.Fatalf("read the last recorded queue observation: %v", err)
	}
	h.Clock.Set(lastQueueRead.Add(time.Microsecond))
	pass := func() {
		now := h.Clock.Now()
		h.Exec(`update merge_window_repositories set read_at=$2 where repo=$1`, mergewindowtest.Repo, now)
		h.Exec(`insert into merge_bot_queue_reads (repo,read_at,groups,entries) values ($1,$2,'[]',$3) on conflict (repo,read_at) do update set entries=excluded.entries`,
			mergewindowtest.Repo, now, entries)
		h.ReadGitHubSweep()
		if row.unreadDraft {
			tag := h.Exec(`update pull_request_window_facts set unread=array_append(array_remove(unread,$2::text),$2::text)
				where repo=$1 and number=2 and draft`, mergewindowtest.Repo, mergewindow.UnreadState)
			if tag.RowsAffected() != 1 {
				t.Fatalf("mark the last known draft's state unread: changed %d rows", tag.RowsAffected())
			}
		}
		h.Pass()
	}
	pass()
	h.Clock.Advance(mergewindow.GitHubReadBound + time.Second)
	pass()

	run, posted := h.GitHub.LatestCheckRun(subject)
	var line string
	for _, text := range strings.Split(run.Summary, "\n") {
		if strings.HasPrefix(text, "#1 (") {
			line = text
			break
		}
	}
	t.Logf("POSTED scenario=%s mode=%s found=%t id=%d conclusion=%q title=%q line=%q", row.scenario, row.mode, posted, run.ID, run.Conclusion, run.Title, line)
	if !posted || run.Name != "merge-window" || run.Head != subject || line == "" {
		t.Fatalf("expected the subject's posted merge-window check and summary line, got %+v", run)
	}
	_, snapshot := r.last(t)
	if snapshot.Bot == nil || snapshot.Unread != "" || snapshot.GiveWay || snapshot.QueueUnread != "" || len(snapshot.Queue) != len(entries) {
		t.Fatalf("unexpected repository inputs: unread=%q giveWay=%t queueUnread=%q queue=%+v bot=%+v",
			snapshot.Unread, snapshot.GiveWay, snapshot.QueueUnread, snapshot.Queue, snapshot.Bot)
	}
	pulls := make(map[int]mergewindow.PullRequest)
	for _, p := range snapshot.PullRequests {
		pulls[p.Number] = p
	}
	queueFact := func(n int) string { return fmt.Sprintf("the queue of #%d", n) }
	const rankFact = "the delivery rank of the Dispatch issue of #2 (the delivery rank dependency closure contains a cycle)"
	var cause string
	if row.scenario == "H" {
		p := pulls[1]
		_, asked := snapshot.Bot.Takes[1]
		if p.GitHubReadiness == nil || p.GitHubReadiness.Review != "CHANGES_REQUESTED" || asked {
			t.Fatalf("#1 must have changes requested and no bot answer: readiness=%+v asked=%t", p.GitHubReadiness, asked)
		}
		t.Logf("INPUTS scenario=%s mode=%s subject_review=%q asked_subject=%t", row.scenario, row.mode, p.GitHubReadiness.Review, asked)
	}
	if row.scenario == "I" || row.scenario == "J" || row.scenario == "K" {
		p := pulls[2]
		marked := slices.Contains(p.Unread, mergewindow.UnreadState)
		if p.Draft != row.draft || marked != row.unreadDraft || p.IssueBacklog != row.backlog {
			t.Fatalf("#2 has wrong draft, unread state or issue backlog: draft=%t unread=%t backlog=%t", p.Draft, marked, p.IssueBacklog)
		}
		t.Logf("INPUTS scenario=%s mode=%s draft=%t unread_state=%t backlog=%t", row.scenario, row.mode, p.Draft, marked, p.IssueBacklog)
	}
	if twoLayers {
		subjectTake, asked := snapshot.Bot.Takes[1]
		if !pulls[1].Rank.Known || !asked || !subjectTake.Take {
			t.Fatalf("#1 needs a known rank and a real bot take: rank=%+v take=%+v asked=%t", pulls[1].Rank, subjectTake, asked)
		}
		p := pulls[2]
		t.Logf("INPUTS scenario=%s mode=%s rank_known=%t rank_unread=%q subject_take=%t", row.scenario, row.mode, p.Rank.Known, p.Rank.Unread, subjectTake.Take)
	}
	for _, n := range numbers {
		p := pulls[n]
		place := places[n]
		at := ""
		if place == proofCurrent {
			at = heads[n]
		} else if place == proofOlder {
			at = old[n]
		}
		marked := slices.Contains(p.Unread, mergewindow.UnreadQueue)
		unread := mergewindow.QueuePlaceUnread(p)
		isExcluded := slices.Contains(snapshot.Bot.Excluded, mergewindow.HeadRef{Number: n, Head: p.Head})
		recorded := slices.ContainsFunc(snapshot.Queue, func(q mergewindow.QueueEntry) bool { return q.Number == n && q.Head == at })
		take, asked := snapshot.Bot.Takes[n]
		storedCause := p.UnreadCauses[mergewindow.UnreadQueue]
		t.Logf("INPUTS scenario=%s mode=%s pull=%d queued=%t older_commit=%t unread=%t unread_mark=%t excluded=%t asked=%t take=%t bot_unread=%q cause=%q",
			row.scenario, row.mode, n, p.Queued, at != "" && at != p.Head, unread, marked, isExcluded, asked, take.Take, take.Unread, storedCause)
		above := mergewindow.CompareRank(p.Rank, pulls[1].Rank) == mergewindow.Above
		rankMatches := p.Rank.Known && above == (n == 2 || n == 5 || n == middle && middleConflicts)
		if n == 2 && row.unreadRank {
			rankMatches = !p.Rank.Known && p.Rank.Unread == rankFact
		}
		if p.Head != heads[n] || p.Queued != (at != "") || p.QueueHead != at || recorded != (at != "") ||
			unread != (place == proofUnread || place == proofOlder) || isExcluded != slices.Contains(excluded, n) ||
			!rankMatches {
			t.Fatalf("#%d: wrong head, queue place, exclusion or rank: pull=%+v queue=%+v bot=%+v", n, p, snapshot.Queue, snapshot.Bot)
		}
		if n == row.failedRead {
			if !strings.HasPrefix(storedCause, "the read of the merge queue failed: ") {
				t.Fatalf("#%d: the loader did not attach the recorded read failure", n)
			}
			cause = storedCause
		} else if storedCause != "" {
			t.Fatalf("#%d: unexpected queue read cause %q", n, storedCause)
		}
		switch {
		case n == row.declined && place != proofCurrent:
			if !asked || take.Take || take.Running || take.Unread != "" {
				t.Fatalf("#%d: expected the bot to decline it, got %+v (asked %t)", n, take, asked)
			}
		case n == 2 && row.refusedUpper:
			if p.GitHubReadiness == nil || p.GitHubReadiness.Review != "CHANGES_REQUESTED" {
				t.Fatalf("#2: GitHub must refuse its review outside the queue, got %+v", p.GitHubReadiness)
			}
		case n == 2 && row.unreadRank:
			if !asked || take.Take || take.Running || take.Unread != rankFact {
				t.Fatalf("#2: expected the real bot to wait on its delivery rank, got %+v (asked %t)", take, asked)
			}
		case n == 2 && place == proofOlder, row.scenario == "G" && n == middle:
			if !asked || take.Take || take.Running || take.Unread != queueFact(n) {
				t.Fatalf("#%d: expected the real bot to wait on its own queue place, got %+v (asked %t)", n, take, asked)
			}
		case n == 2 && row.draft && !row.unreadDraft:
			if asked {
				t.Fatalf("#2: must not ask the bot about a known draft, got %+v", take)
			}
		case n == 2 && place == proofOutside:
			if !asked || !take.Take || take.Running || take.Unread != "" {
				t.Fatalf("#2: expected the real bot to take it, got %+v (asked %t)", take, asked)
			}
		}
	}
	p, b := pulls[2], pulls[bottom]
	if p.BaseRef != branch(upperBase) || b.BaseRef != "main" ||
		p.Stack == nil || b.Stack == nil || p.Stack.Number != 7 || b.Stack.Number != 7 {
		t.Fatalf("wrong stack: upper=%+v bottom=%+v", p, b)
	}
	if !twoLayers {
		m := pulls[middle]
		if p.BaseRef != m.HeadRef || m.BaseRef != b.HeadRef || m.Stack == nil || m.Stack.Number != 7 {
			t.Fatalf("wrong middle layer: upper=%+v middle=%+v bottom=%+v", p, m, b)
		}
	} else if p.BaseRef != b.HeadRef || len(pulls) != 3 {
		t.Fatalf("expected #2 directly on #3: upper=%+v bottom=%+v pulls=%d", p, b, len(pulls))
	}

	var matches bool
	switch {
	case len(row.places) > 0:
		facts := make([]string, 0, len(row.places))
		for _, n := range row.places {
			fact := queueFact(n)
			if n == row.failedRead {
				fact += " (" + cause + ")"
			}
			facts = append(facts, fact)
		}
		_, missing, found := strings.Cut(line, ". Not read: ")
		missing, _, _ = strings.Cut(missing, " As information only: ")
		if row.unreadDraft {
			facts = append(facts, "the GitHub facts of #2 at its current head and base")
		}
		if row.unreadRank {
			facts = append(facts, rankFact)
		}
		factList := missing == strings.Join(facts, "; ")+"."
		if (row.unreadDraft || row.unreadRank) && strings.HasSuffix(missing, ".") {
			got := strings.Split(strings.TrimSuffix(missing, "."), "; ")
			slices.Sort(got)
			slices.Sort(facts)
			factList = slices.Equal(got, facts)
		}
		matches = run.Conclusion == "action_required" && strings.HasPrefix(run.Title, "Not judged:") &&
			strings.Contains(line, "the window cannot tell whether "+row.possible+" holds it.") &&
			found && factList
		if row.scenario == "H" || row.scenario == "I" || row.scenario == "J" || row.scenario == "K" {
			verdict, judged := r.verdict(t, 1)
			t.Logf("ASKED scenario=%s mode=%s facts=%v", row.scenario, row.mode, verdict.Asked)
			matches = matches && judged && len(verdict.Unread) == len(facts)
			for _, n := range row.places {
				holder := 2
				if row.scenario == "H" || n == 5 {
					holder = n
				}
				matches = matches && verdict.Asked[queueFact(n)] == holder
			}
			if row.unreadRank {
				matches = matches && verdict.Asked[rankFact] == 2
			}
		}
	case row.heldBy != 0:
		title := fmt.Sprintf("Held by #%d", row.heldBy)
		matches = run.Conclusion == "failure" && run.Title == title &&
			strings.Contains(line, fmt.Sprintf("#%d merges first:", row.heldBy)) && !strings.Contains(line, "Not read")
	default:
		matches = run.Conclusion == "success" && run.Title == freeTitle(1) &&
			strings.Contains(line, "no ready pull request of higher delivery rank conflicts with it.") && !strings.Contains(line, "Not read")
	}
	if row.mode == "scenario" {
		t.Logf("CLAIM scenario=%s supported=%t", row.scenario, matches)
	} else {
		t.Logf("CONTROL scenario=%s mode=%s rejected_claim=%t", row.scenario, row.mode, matches)
	}
	if !matches {
		t.Error("posted check did not show the expected outcome for the verified inputs")
	}
}

func windowReviewProofReadBotAsReady(h *mergewindowtest.Harness, trunk, upperBase string) {
	load, bot := h.Evaluator.Load, h.Evaluator.Bot
	h.Evaluator.Bot = nil
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		s, err := load(ctx, repo, now)
		if err != nil {
			return s, err
		}
		s.Bot, err = bot.Facts(ctx, s)
		if err != nil {
			return s, err
		}
		s.Bot.Takes = make(map[int]mergewindow.BotTake)
		for _, p := range s.PullRequests {
			switch p.Number {
			case 1:
				s.Bot.Takes[1] = bot.WouldTake(ctx, s, p, trunk)
			case 2:
				p.Draft = false
				p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(fact string) bool { return fact == mergewindow.UnreadState })
				s.Bot.Takes[2] = bot.WouldTake(ctx, s, p, upperBase)
			}
		}
		return s, nil
	}
}

func assertNewWindowReviewProof(t *testing.T, scenario string, control bool, run mergewindowtest.PostedCheckRun, line string,
	verdict mergewindow.PullRequestVerdict, bot *mergewindow.BotFacts, subject, upper, bottom, middle mergewindow.PullRequest, upperParent string,
) {
	t.Helper()
	const (
		checks      = "the required checks of #2"
		queue3      = "the queue of #3"
		queue4      = "the queue of #4"
		onlyUpper   = "the window cannot tell whether #2 holds it"
		bothHolders = "the window cannot tell whether #2 or #4 holds it"
	)
	mode := "scenario"
	if control {
		mode = "control"
	}
	take, asked := bot.Takes[2]
	var checksCommit string
	if upper.GitHubReadiness != nil && upper.GitHubReadiness.HeadChecks != nil {
		checksCommit = upper.GitHubReadiness.HeadChecks.Commit
	}
	cause3, cause4 := bottom.UnreadCauses[mergewindow.UnreadQueue], middle.UnreadCauses[mergewindow.UnreadQueue]
	t.Logf("INPUTS scenario=%s mode=%s upper_head=%s upper_checks_commit=%s asked2=%t take2=%t unread2=%q rank4_known=%t rank4_unread=%q cause3=%q cause4=%q asked_by_fact=%v",
		scenario, mode, upper.Head, checksCommit, asked, take.Take, take.Unread, middle.Rank.Known, middle.Rank.Unread, cause3, cause4, verdict.Asked)
	if scenario == "A_unasked_upper" && !control {
		if checksCommit != upperParent || checksCommit == upper.Head || asked {
			t.Fatal("fixture: #2 must have a stale GitHub checks observation and no bot answer")
		}
	} else if checksCommit != upper.Head || !asked || take.Take != (scenario != "A_unasked_upper") || take.Running || take.Unread != "" {
		t.Fatal("fixture: #2 must have current checks and a definitive bot answer")
	}

	contains := func(part string) bool { return strings.Contains(line, part) }
	notJudged := run.Conclusion == "action_required" && strings.HasPrefix(run.Title, "Not judged:")
	ownedBy := func(fact string, number int) bool { return verdict.Asked[fact] == number }
	var matches bool
	switch scenario {
	case "A_unasked_upper":
		if control {
			matches = run.Conclusion == "success" && run.Title == freeTitle(1) &&
				!contains(checks) && !contains(queue3) && !contains(queue4)
		} else {
			matches = notJudged && contains(onlyUpper) && contains(checks) && contains(queue3) && contains(queue4) &&
				ownedBy(checks, 2) && ownedBy(queue3, 2) && ownedBy(queue4, 2)
		}
	case "B_queue_causes":
		if control {
			if cause3 != "" || cause4 != "" {
				t.Fatal("fixture: neither lower queue place may have a recorded cause")
			}
			matches = notJudged && contains(onlyUpper) && (contains(queue3) || contains(queue4)) &&
				!contains(queue3+" (") && !contains(queue4+" (")
		} else {
			const failed = "the read of the merge queue failed: "
			if !strings.HasPrefix(cause3, failed) || !strings.HasPrefix(cause4, failed) {
				t.Fatal("fixture: both lower queue places must carry the stored read failure")
			}
			matches = notJudged && contains(onlyUpper) && contains(queue3+" ("+cause3+")") && contains(queue4+" ("+cause4+")")
		}
	case "C_unread_rank":
		if control {
			if !middle.Rank.Known || mergewindow.CompareRank(middle.Rank, subject.Rank) != mergewindow.Below {
				t.Fatal("fixture: #4 must have a known delivery rank below #1")
			}
			matches = notJudged && contains(onlyUpper) && (contains(queue3) || contains(queue4)) && !ownedBy(queue4, 4)
		} else {
			if middle.Rank.Known || !strings.Contains(middle.Rank.Unread, "delivery rank dependency closure contains a cycle") {
				t.Fatal("fixture: the real delivery rank loader must leave #4's rank unread")
			}
			matches = notJudged && contains(bothHolders) && contains(queue3) && contains(queue4) &&
				ownedBy(queue3, 2) && ownedBy(queue4, 4)
		}
	}
	if control {
		t.Logf("CONTROL scenario=%s rejected_claim=%t", scenario, matches)
	} else {
		t.Logf("CLAIM scenario=%s supported=%t", scenario, matches)
	}
	if !matches {
		t.Errorf("%s %s: posted check did not show the expected behavior", scenario, mode)
	}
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
		if row.head == "" {
			continue
		}
		ans, err := r.h.Evaluator.Worker.Conflicts(t.Context(), conflicts.Request{Repo: mergewindowtest.Repo, Base: r.base, Questions: []conflicts.Question{{Head: subject, Protected: row.head}}})
		if err != nil || len(ans.Answers) != 1 || (ans.Answers[0].Verdict == conflicts.VerdictConflict) != row.wantConflict || ans.Answers[0].Verdict == conflicts.VerdictError {
			t.Fatalf("conflict fixture at %s against %s (want conflict %t): %+v, %v", subject, row.head, row.wantConflict, ans, err)
		}
	}
}
