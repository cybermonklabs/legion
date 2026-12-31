package mergewindow

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func carryStack() Snapshot {
	pull := func(number int, head, branch, base, rank, approved string) PullRequest {
		place := deliveryrank.Base{Board: rank}
		return PullRequest{
			Number: number, Head: head, HeadRef: branch, BaseRef: base, FactsHead: head, ChecksHead: head,
			Rank:      DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}},
			Approvals: []Approval{{Reviewer: "alice", Commit: approved}}, StackKnown: true,
		}
	}
	bottom := pull(1, "bottom", "one", "main", "90", "bottom")
	top := pull(2, "top", "two", "one", "10", "older")
	bottom.Stack, top.Stack = &StackPlace{Number: 7, Trunk: "main"}, &StackPlace{Number: 7, Trunk: "main"}
	middle := pull(3, "middle", "three", "main", "30", "middle")
	return Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{bottom, top, middle}}
}

func TestUnreadCarryOfStackLenderCannotFreeAConflictingHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		carry rankEligibility
		want  VerdictKind
	}{
		{"carried", rankEligible, Held},
		{"not carried", rankExcluded, Free},
		{"unread", rankCarryUnread, NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := carryStack()
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{{From: "older", To: "top"}: row.carry}
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				verdict := conflicts.VerdictClean
				if q.Head == "middle" && q.Protected == "bottom" {
					verdict = conflicts.VerdictConflict
				}
				answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict}
			}
			for _, head := range w.evaluate(answers).Heads {
				if head.Head != "middle" {
					continue
				}
				if len(head.PullRequests) != 1 || head.PullRequests[0].Kind != row.want {
					t.Fatalf("middle's verdict = %+v, want %v", head, row.want)
				}
				if row.carry == rankCarryUnread && !strings.Contains(head.Title, "the approval of #2") {
					t.Fatalf("middle's check does not name the unread lender: %q", head.Title)
				}
				return
			}
			t.Fatal("no verdict for the middle-ranked head")
		})
	}
}

// TestANotJudgedCheckNamesNoDraftAsAPossibleHolder: #3 cannot be judged because the approval of
// the pull request its change conflicts with may or may not carry to that pull request's head.
// Where that pull request is an ordinary one, the check says the window cannot tell whether it
// holds #3. Where it is a draft the queue does not hold, it can never land, so it can hold
// nothing: the fact stays unread and stays named, and the words that say it may hold #3 are not
// written.
func TestANotJudgedCheckNamesNoDraftAsAPossibleHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*PullRequest)
		named  bool
	}{
		{"an open pull request it conflicts with", func(*PullRequest) {}, true},
		{"a draft the queue does not hold", func(p *PullRequest) { p.Draft = true }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := carryStack()
			s.PullRequests[0].Approvals = []Approval{{Reviewer: "alice", Commit: "oldbottom"}}
			row.change(&s.PullRequests[0])
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{
				{From: "older", To: "top"}:        rankEligible,
				{From: "oldbottom", To: "bottom"}: rankCarryUnread,
			}
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				verdict := conflicts.VerdictClean
				if q.Head == "middle" && q.Protected == "bottom" {
					verdict = conflicts.VerdictConflict
				}
				answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: verdict}
			}
			for _, head := range w.evaluate(answers).Heads {
				if head.Head != "middle" {
					continue
				}
				if head.PullRequests[0].Kind != NotJudged || !strings.Contains(head.Title, "the approval of #1") {
					t.Fatalf("middle = kind %v, title %q; want Not judged on the unread carry of #1", head.PullRequests[0].Kind, head.Title)
				}
				if named := strings.Contains(head.Title, "whether #1 holds it"); named != row.named {
					t.Fatalf("middle's title = %q, names #1 as a possible holder = %v, want %v", head.Title, named, row.named)
				}
				if named := strings.Contains(head.PullRequests[0].Line, "cannot tell whether #1 holds it"); named != row.named {
					t.Fatalf("middle's line = %q, names #1 as a possible holder = %v, want %v", head.PullRequests[0].Line, named, row.named)
				}
				return
			}
			t.Fatal("no verdict for the middle-ranked head")
		})
	}
}

// TestANotJudgedCheckNamesNoPullRequestAlreadyRuledOut: #2 and #3 are at one commit with one older
// approval, so the read of whether that approval carries, which #3's readiness asks for, decides
// #2's rank as well. While the read is owed, #1 cannot be judged. Where #2 is otherwise ready, the
// check says the window cannot tell whether #2 holds #1, since the read can make it a holder.
// Where a reviewer has already asked #2 for changes, no outcome of that read makes #2 ready, so it
// can hold nothing: the fact stays unread and stays named, and #2 is not named as a possible
// holder. The same holds where the merge bot
// decides and has already refused #2 on every fact it reads (Take false, nothing unread), for a
// failed acceptance of its issue for instance: the carry read changes none of them. Where the bot
// takes #2, #2 is named.
func TestANotJudgedCheckNamesNoPullRequestAlreadyRuledOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*PullRequest)
		takes  map[int]BotTake
		named  bool
	}{
		{"ready but for the carry", func(*PullRequest) {}, nil, true},
		{"a reviewer has asked it for changes", func(p *PullRequest) { p.ChangesRequested = []string{"bob"} }, nil, false},
		{"the merge bot takes it", func(*PullRequest) {}, map[int]BotTake{2: {Take: true}}, true},
		{"the merge bot refused it on facts it read", func(*PullRequest) {}, map[int]BotTake{2: {}}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pull := func(number int, head, branch, rank, approved string) PullRequest {
				place := deliveryrank.Base{Board: rank}
				return PullRequest{
					Number: number, Head: head, HeadRef: branch, BaseRef: "main", FactsHead: head, ChecksHead: head,
					Rank:      DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}},
					Approvals: []Approval{{Reviewer: "alice", Commit: approved}}, StackKnown: true,
				}
			}
			s := Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{
				pull(1, "subject", "subject", "30", "subject"),
				pull(2, "shared", "first", "10", "older"),
				pull(3, "shared", "second", "50", "older"),
			}}
			row.change(&s.PullRequests[1])
			if row.takes != nil {
				s.Bot = &BotFacts{Takes: row.takes}
			}
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{{From: "older", To: "shared"}: rankCarryUnread}
			for _, h := range Evaluate(s, nil).Heads {
				if h.Head != "subject" {
					continue
				}
				if h.PullRequests[0].Kind != NotJudged || !strings.Contains(h.Title, "the approval of #2 carries") {
					t.Fatalf("#1 = kind %v, title %q; want Not judged on the unread carry of #2", h.PullRequests[0].Kind, h.Title)
				}
				if named := strings.Contains(h.Title, "whether #2 holds it"); named != row.named {
					t.Fatalf("#1's title = %q, names #2 as a possible holder = %v, want %v", h.Title, named, row.named)
				}
				if named := strings.Contains(h.PullRequests[0].Line, "cannot tell whether #2 holds it"); named != row.named {
					t.Fatalf("#1's line = %q, names #2 as a possible holder = %v, want %v", h.PullRequests[0].Line, named, row.named)
				}
				return
			}
			t.Fatal("no verdict for #1's head")
		})
	}
}

func TestCarryReadsOmittedBaseMergeVerdictAsUnknown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, fields string
		want         rankEligibility
	}{
		{"older worker with conflict inventory", `"forward_merge_only":false,"conflict_merges":["resolution"]`, rankCarryUnread},
		{"older worker proves clean merge", `"forward_merge_only":true,"conflict_merges":[]`, rankEligible},
		{"explicit false", `"base_merges_only":false,"forward_merge_only":false,"conflict_merges":["resolution"]`, rankExcluded},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.ForwardMergeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Pairs) != 1 {
					t.Errorf("worker received %v: %v", req.Pairs, err)
					http.Error(w, "invalid test request", http.StatusBadRequest)
					return
				}
				pair, _ := json.Marshal(req.Pairs[0])
				_, _ = w.Write([]byte(`{"answers":[{"pair":` + string(pair) + `,` + row.fields + `}]}`))
			}))
			defer server.Close()
			e := Evaluator{Worker: conflicts.NewClient(server.URL, server.Client())}
			s := carryStack()
			pair := conflicts.ForwardMergePair{From: "older", To: "top"}
			got, complete := e.readApprovalCarry(t.Context(), s.Repo, "test contents token", newWindow(s))
			if verdict, ok := got[pair]; !ok || verdict != row.want || complete != (row.want != rankCarryUnread) {
				t.Fatalf("read verdict = %v (present %t), complete %t; want %v", verdict, ok, complete, row.want)
			}
		})
	}
}

func TestUnreadCurrentChecksDoNotSettleOlderApproval(t *testing.T) {
	t.Parallel()
	s := carryStack()
	s.PullRequests = s.PullRequests[1:]
	top := &s.PullRequests[0]
	top.BaseRef, top.Stack, top.ChecksHead = "main", nil, ""
	answer := conflicts.Answer{Verdict: conflicts.VerdictConflict}
	got := Evaluate(s, Answers{{Base: s.BaseSHA, Head: "middle", Protected: "top"}: answer}).Heads
	for _, head := range got {
		if head.Head == "middle" {
			if head.Title != "Not judged: #3 waits for whether #2 holds it; the checks of #2 at top" {
				t.Fatalf("middle's check = %q, want an unread current-check verdict", head.Title)
			}
			return
		}
	}
	t.Fatal("no verdict for the middle-ranked head")
}

func TestVerifiedReviewCompletesCarryDespiteAnotherUnreadPair(t *testing.T) {
	t.Parallel()
	s := carryStack()
	s.PullRequests[1].Approvals = append(s.PullRequests[1].Approvals, Approval{Reviewer: "bob", Commit: "reviewed"})
	known := conflicts.ForwardMergePair{From: "reviewed", To: "top"}
	requests := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid test request", http.StatusBadRequest)
			return
		}
		var answers []map[string]any
		for _, pair := range req.Pairs {
			answers = append(answers, map[string]any{
				"pair": pair, "forward_merge_only": pair == known, "conflict_merges": []string{},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer server.Close()
	e := Evaluator{Worker: conflicts.NewClient(server.URL, server.Client())}
	for range 2 {
		answers, complete := e.readApprovalCarry(t.Context(), s.Repo, "test contents token", newWindow(s))
		if !complete || answers[known] != rankEligible {
			t.Errorf("verified carry = %v, complete %t; want eligible and complete", answers[known], complete)
		}
	}
	if got := len(requests); got != 1 {
		t.Errorf("worker requests = %d, want one: the second pass does not need the unread pair", got)
	}
}

// A pull request on a known trunk other than the default branch holds nothing there while
// whether its older approval carries to its head is unread: #1 targets release and has the head
// and approval of #3, which targets main, so the unread carry of #3 is #1's too.
func TestAnUnreadCarryOnAnotherTrunkHoldsNothingOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	pull := func(number int, head, branch, base, rank, approved string) PullRequest {
		place := deliveryrank.Base{Board: rank}
		return PullRequest{
			Number: number, Head: head, HeadRef: branch, BaseRef: base, FactsHead: head, ChecksHead: head,
			Rank:      DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}},
			Approvals: []Approval{{Reviewer: "alice", Commit: approved}}, StackKnown: true,
		}
	}
	for _, row := range []struct {
		name  string
		known bool
		want  VerdictKind
	}{
		{"known trunk", true, Free},
		{"unknown trunk", false, NotJudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			other := pull(1, "shared", "fix", "release", "10", "older")
			other.StackKnown = row.known
			subject := pull(2, "subject", "two", "main", "30", "subject")
			twin := pull(3, "shared", "fix", "main", "50", "older")
			s := Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{other, subject, twin}}
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{{From: "older", To: "shared"}: rankCarryUnread}
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				answers[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict}
			}
			for _, head := range w.evaluate(answers).Heads {
				if head.Head != "subject" {
					continue
				}
				if len(head.PullRequests) != 1 || head.PullRequests[0].Kind != row.want {
					t.Fatalf("#2's verdict = %+v, want %v", head.PullRequests, row.want)
				}
				if row.want == NotJudged && !strings.Contains(head.Title, "#1") {
					t.Fatalf("#2's check does not name #1: %q", head.Title)
				}
				return
			}
			t.Fatal("no verdict for #2")
		})
	}
}

// The window names a possible holder under the unread carry of a lender's approval only where that
// lender's rank can lift the holder above the subject. #1's rank is unread, #2 has an issue and
// conflicts with #1, and #3, the upper layer of #2, has an approval that may not carry to its head.
// The worker has not answered whether #1 conflicts with #4, so the replay does not run. Where #3
// has no issue, its rank can at best tie with #1's and cannot lift #2, so #1 does not wait for
// #3's carry at all; where #3's issue ranks below #2's, #2 keeps its own rank whatever #3 lends;
// and where #5, a ready layer above #3, already lends #2 a rank above #3's, #3's carry changes
// nothing. In each, #3's carry is not a fact that decides whether #2 holds #1. The control is #3
// with an issue above #2 and no layer above it.
func TestACarryFactNamesAHolderOnlyWhereItsLenderCanLiftIt(t *testing.T) {
	t.Parallel()
	issue := func(board string) DeliveryRank {
		place := deliveryrank.Base{Board: board}
		return DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}}
	}
	pull := func(number int, head, branch, base string, rank DeliveryRank, approved string) PullRequest {
		return PullRequest{
			Number: number, Head: head, HeadRef: branch, BaseRef: base, FactsHead: head, ChecksHead: head,
			Rank: rank, Approvals: []Approval{{Reviewer: "alice", Commit: approved}}, StackKnown: true,
		}
	}
	const fact = "whether the approval of #3 carries to its head"
	for _, row := range []struct {
		name   string
		rank   DeliveryRank
		top    bool
		listed bool
		named  bool
	}{
		{"a lender with an issue above the holder", issue("05"), false, true, true},
		{"a lender with no issue", DeliveryRank{Known: true}, false, false, false},
		{"a lender with an issue below the holder", issue("40"), false, true, false},
		{"a lender below a ready layer that lends a higher rank", issue("05"), true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, lender := pull(2, "holder", "two", "main", issue("20"), "holder"), pull(3, "lender", "three", "two", row.rank, "older")
			holder.Stack, lender.Stack = &StackPlace{Number: 7, Trunk: "main"}, &StackPlace{Number: 7, Trunk: "main"}
			s := Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{
				pull(1, "subject", "one", "main", DeliveryRank{Unread: "the Dispatch issue of #1"}, "subject"),
				holder, lender,
				pull(4, "pending", "four", "main", issue("30"), "pending"),
			}}
			if row.top {
				top := pull(5, "top", "five", "three", issue("01"), "top")
				top.Stack = &StackPlace{Number: 7, Trunk: "main"}
				s.PullRequests = append(s.PullRequests, top)
			}
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{{From: "older", To: "lender"}: rankCarryUnread}
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
				switch {
				case q.Head == "subject" && q.Protected == "pending":
				case q.Head == "subject" && q.Protected == "holder":
					answers[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict}
				default:
					answers[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean}
				}
			}
			for _, head := range w.evaluate(answers).Heads {
				for _, v := range head.PullRequests {
					if v.Number != 1 {
						continue
					}
					if v.Kind != NotJudged || slices.Contains(v.Unread, fact) != row.listed {
						t.Fatalf("#1 = kind %v on %q; want Not judged, with %s listed %t", v.Kind, v.Unread, fact, row.listed)
					}
					if got := v.Asked[fact] == 2; got != row.named {
						t.Fatalf("#1 records %v and its line is %q; want %s asked about #2 %t", v.Asked, v.Line, fact, row.named)
					}
					return
				}
			}
			t.Fatal("no verdict for #1")
		})
	}
}

// A queued pull request holds by its queue place whatever its approval says, so the replay asks
// nothing about the carry of its approval where only the queue can make it hold. #1 conflicts with
// #2, a fork that ranks above #1, whose queue place is unread and whose approval may not carry to
// its head. The bot never takes a fork, so #1 is not judged for the queue of #2 alone, and its
// line names #2 for that fact and not for the carry of #2's approval. The control is #2 of this
// repository, which the bot takes: there the carry decides whether #2 holds #1 outside the queue,
// so #1's line names #2 for it.
func TestAQueuedOutcomeDoesNotWaitForAnApprovalCarry(t *testing.T) {
	t.Parallel()
	issue := func(board string) DeliveryRank {
		place := deliveryrank.Base{Board: board}
		return DeliveryRank{Known: true, HasIssue: true, Ranked: deliveryrank.Ranked{Own: place, Effective: place}}
	}
	const carry, queue = "whether the approval of #2 carries to its head", "the queue of #2"
	for _, row := range []struct {
		name  string
		fork  bool
		carry bool
	}{
		{"a fork", true, false},
		{"a control of this repository", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := Snapshot{Repo: "o/r", DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{
				{Number: 1, Head: "subject", HeadRef: "one", BaseRef: "main", FactsHead: "subject", ChecksHead: "subject",
					Rank: issue("30"), Approvals: []Approval{{Reviewer: "alice", Commit: "subject"}}, StackKnown: true},
				{Number: 2, Head: "peer", HeadRef: "two", BaseRef: "main", FactsHead: "peer", ChecksHead: "peer",
					Rank: issue("10"), Approvals: []Approval{{Reviewer: "alice", Commit: "older"}}, StackKnown: true,
					Unread: []string{UnreadQueue}, CrossRepository: row.fork},
			}}
			s.Bot = &BotFacts{Takes: map[int]BotTake{1: {Take: true}}}
			if !row.fork {
				s.Bot.Takes[2] = BotTake{Take: true}
			}
			s.approvalCarry = map[conflicts.ForwardMergePair]rankEligibility{{From: "older", To: "peer"}: rankCarryUnread}
			w := newWindow(s)
			answers := Answers{}
			for _, q := range w.needed() {
				key := ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}
				answers[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean}
				if q.Head == "subject" && q.Protected == "peer" {
					answers[key] = conflicts.Answer{Question: q, Verdict: conflicts.VerdictConflict}
				}
			}
			for _, head := range w.evaluate(answers).Heads {
				for _, v := range head.PullRequests {
					if v.Number != 1 {
						continue
					}
					if v.Kind != NotJudged || v.Asked[queue] != 2 {
						t.Fatalf("#1 = kind %v on %q, names %v; want Not judged, naming #2 for %s", v.Kind, v.Unread, v.Asked, queue)
					}
					if got := v.Asked[carry] == 2; got != row.carry {
						t.Fatalf("#1 names %v and its line is %q; want %s asked about #2 %t", v.Asked, v.Line, carry, row.carry)
					}
					return
				}
			}
			t.Fatal("no verdict for #1")
		})
	}
}

// An outcome of the replay that puts a layer in the queue takes a place of the default branch's
// queue only where its stack puts it on the default branch, since the queue read covers that queue
// alone. #2, a layer based on #1's branch b1, has its stack and queue place unread. In the outcome
// that queues #2 in no stack, its trunk is b1 and the window's queue holds no entry for it.
// Control: the outcome that queues #2 in a stack on main holds its entry. Without the check, the
// queue holds #2 in both outcomes, so it takes a place of main's queue for work that lands on b1.
func TestAQueuedOutcomeOffTheDefaultBranchTakesNoQueuePlace(t *testing.T) {
	t.Parallel()
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", QueueCap: 1, PullRequests: []PullRequest{
		{Number: 1, Head: "h1", HeadRef: "b1", BaseRef: "main", StackKnown: true, Stack: &StackPlace{Number: 7, Trunk: "main"}},
		{Number: 2, Head: "h2", HeadRef: "b2", BaseRef: "b1", Unread: []string{UnreadStack, UnreadQueue}},
	}}
	w := newWindow(s)
	facts := []replayFact{
		{key: replayKey{kind: replayQueue, name: "the queue of #2"}, pull: 2, members: []int{1}},
		{key: replayKey{kind: replayStack, name: "the stack of #2"}, pull: 2, members: []int{1}},
	}
	for _, row := range []struct {
		name   string
		stack  int
		trunk  string
		queued bool
	}{
		{"in no stack", 0, "b1", false},
		{"control: in a stack on main", 1, "main", true},
	} {
		v, _ := w.world(facts, []int{1, row.stack}, nil, nil, [][]StackPlace{nil, {{Number: 7, Trunk: "main"}}}, nil)
		if !v.prs[1].Queued || v.trunk[1] != row.trunk {
			t.Fatalf("%s: #2 queued %t on trunk %q; want queued on %q", row.name, v.prs[1].Queued, v.trunk[1], row.trunk)
		}
		if got := v.recorded(2); got != row.queued {
			t.Errorf("%s: the queue holds #2 %t (%v); want %t", row.name, got, v.s.Queue, row.queued)
		}
		if w.recorded(2) {
			t.Fatalf("%s: the replay changed the window's own queue to %v", row.name, w.s.Queue)
		}
	}
}
