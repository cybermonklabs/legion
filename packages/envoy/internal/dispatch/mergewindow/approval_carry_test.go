package mergewindow

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
// written. A reviewer found the window writing them on 2026-12-29.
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
// holder. A reviewer found the window naming it on 2026-12-29. The same holds where the merge bot
// decides and has already refused #2 on every fact it reads (Take false, nothing unread), for a
// failed acceptance of its issue for instance: the carry read changes none of them. A reviewer
// found the window naming it on 2026-12-30. Where the bot takes #2, #2 is named.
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
			if head.Title != "Not judged: whether #2 holds it; the checks of #2 at top" {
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
