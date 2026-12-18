package mergewindowreplay

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// now is the moment each record here is judged at.
var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// approvalCheck is the approval check the records' repository requires, by App 7: the repository
// is in check mode, where approval is a recorded run of that check rather than a proven review.
const approvalCheck = "acme-approval"

func head(n int) string { return fmt.Sprintf("h%d", n) }

// record is acme/widgets as a read that completed a minute before now found it, its merge queue
// read with it and holding queue, front first: its rules require ci-ok and the approval check, and
// ACME-1 to ACME-4 are at priorities 1 to 4.
func record(queue []int, prs ...SnapshotPullRequest) SnapshotInput {
	read := now.Add(-time.Minute)
	in := SnapshotInput{
		Repo: "acme/widgets", ReadAt: &read, DefaultBranch: "main", BaseSHA: "base",
		RequiredChecks: []string{"ci-ok", approvalCheck}, ApprovalCheck: ApprovalCheck{Name: approvalCheck, AppID: 7},
		QueueReadAt: &read, PullRequests: prs, Issues: map[string]IssueFacts{},
	}
	for k, n := range queue {
		in.Queue = append(in.Queue, QueueEntry{Number: n, Head: head(n), Position: k + 1})
	}
	for p := 1; p <= 4; p++ {
		in.Issues[fmt.Sprintf("ACME-%d", p)] = IssueFacts{
			Project: "ACME", Rank: "M", Priority: new(p), CreatedAt: now.Add(-time.Duration(5-p) * time.Hour),
			Status: "in_progress", BlockedBy: []string{}, Private: new(false),
		}
	}
	return in
}

// opened is pull request #n of ACME-n at head h<n> on branch b<n>, based on main in no stack, its
// state read at its head.
func opened(n int) SnapshotPullRequest {
	return SnapshotPullRequest{
		PullRequest: PullRequest{Number: n, Head: head(n), FactsHead: head(n), HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main", StackKnown: true},
		IssueKey:    fmt.Sprintf("ACME-%d", n),
	}
}

// queued is #n in the merge queue at its head, as the queue's read found it.
func queued(n int) SnapshotPullRequest {
	p := opened(n)
	p.Queued, p.QueueHead = true, head(n)
	return p
}

// waiting is #n out of the queue and ready in check mode: the approval check passed at its head by
// App 7, and ci-ok passed there.
func waiting(n int) SnapshotPullRequest {
	p := opened(n)
	p.ApprovalCheck = &ApprovalCheckRun{Head: head(n), AppID: 7, ID: int64(n), Conclusion: "success", CompletedAt: now.Add(-10 * time.Minute)}
	p.ChecksHead, p.PassedChecks = head(n), []string{"ci-ok"}
	return p
}

func prepared(t *testing.T, in SnapshotInput, queueCap uint) *Prepared {
	t.Helper()
	p, err := Prepare(in, queueCap, now)
	if err != nil {
		t.Fatalf("Prepare refused the record: %v", err)
	}
	return p
}

// answerAll answers the proved window's questions under queueCap with verdict.
func answerAll(t *testing.T, in SnapshotInput, queueCap uint, verdict Verdict) Answers {
	t.Helper()
	answers := Answers{}
	for _, q := range prepared(t, in, queueCap).ProveCarry(CarryLookups{}).Questions() {
		answers[ConflictKey{Base: in.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = Answer{Question: q, Verdict: verdict}
	}
	return answers
}

// judged is Window.Judge's evaluation of in under queueCap with answers, failing the test where
// Prepare refuses it.
func judged(t *testing.T, in SnapshotInput, queueCap uint, answers Answers) Evaluation {
	t.Helper()
	return prepared(t, in, queueCap).ProveCarry(CarryLookups{}).Judge(answers)
}

// verdictOf is #n's verdict in e and the verdict of its head.
func verdictOf(t *testing.T, e Evaluation, n int) (HeadVerdict, PullRequestVerdict) {
	t.Helper()
	for _, h := range e.Heads {
		for _, v := range h.PullRequests {
			if v.Number == n && v.Kind != MergeGroup {
				return h, v
			}
		}
	}
	t.Fatalf("no verdict of #%d among %+v", n, e.Heads)
	return HeadVerdict{}, PullRequestVerdict{}
}

// requireVerdict fails the test unless #n's verdict in e is kind with the unread facts unread, and
// its head's title is title.
func requireVerdict(t *testing.T, e Evaluation, n int, kind VerdictKind, title string, unread ...string) {
	t.Helper()
	h, v := verdictOf(t, e, n)
	if v.Kind != kind || h.Title != title || !slices.Equal(v.Unread, unread) {
		t.Fatalf("#%d is %s, unread %q, under the title %q; want %s, unread %q, under %q\nsummary:\n%s",
			n, Name(v.Kind), v.Unread, h.Title, Name(kind), unread, title, h.Summary)
	}
}

// A queued pull request is Queued however much is unread of another, and a waiting one with every
// fact unread is Not judged, naming the first fact its readiness reads: its state at its head.
func TestJudgeKeepsTheQueuedAndNamesAWaitingPullRequestsUnreadState(t *testing.T) {
	t.Parallel()
	unread := waiting(2)
	unread.Unread = []string{UnreadState, UnreadReviews, UnreadChecks, UnreadStack, UnreadQueue, UnreadApprovalCheck}
	in := record([]int{1}, queued(1), unread)
	e := judged(t, in, 0, answerAll(t, in, 0, VerdictClean))
	requireVerdict(t, e, 1, Queued, "In the merge queue: #1 lands")
	requireVerdict(t, e, 2, NotJudged, "Not judged: the state of #2 at h2", "the state of #2 at h2")
}

// A record of a repository no complete read has reached (ReadAt nil) leaves a waiting pull
// request Not judged, "GitHub not read yet", and never gives way: no record says when the window
// began to watch the repository.
func TestJudgeLeavesAWaitingPullRequestNotJudgedBeforeTheFirstRead(t *testing.T) {
	t.Parallel()
	in := record(nil, waiting(2))
	in.ReadAt = nil
	e := judged(t, in, 0, answerAll(t, in, 0, VerdictClean))
	requireVerdict(t, e, 2, NotJudged, "Not judged: GitHub not read yet", "GitHub not read yet")
}

// Prepare refuses only a recorded rank, which BuildSnapshot derives, naming the first pull request
// and the field, and returning no prepared snapshot.
func TestJudgeRefusesARecordedRank(t *testing.T) {
	t.Parallel()
	second, third := waiting(2), waiting(3)
	second.Rank, third.Rank = DeliveryRank{Known: true}, DeliveryRank{Known: true}
	p, err := Prepare(record(nil, waiting(1), second, third), 0, now)
	var refusal *Refusal
	if !errors.As(err, &refusal) || *refusal != (Refusal{Number: 2, Field: "Rank"}) {
		t.Fatalf("Prepare answered the error %v, want the refusal of #2's Rank", err)
	}
	if p != nil {
		t.Fatalf("Prepare refused the record and returned %+v", p)
	}
	if !strings.Contains(err.Error(), "#2 sets Rank: ") {
		t.Fatalf("the refusal %q names no pull request and field", err)
	}
}

// An unread review remains unread, including for a lower-ranked pull request that conflicts with it.
func TestJudgeKeepsUnreadReviews(t *testing.T) {
	t.Parallel()
	in := record(nil, opened(1), opened(2))
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	for k := range in.PullRequests {
		in.PullRequests[k].Unread = []string{UnreadReviews}
	}
	e := judged(t, in, 0, answerAll(t, in, 0, VerdictConflict))
	requireVerdict(t, e, 1, NotJudged, "Not judged: the reviews of #1", "the reviews of #1")
	requireVerdict(t, e, 2, NotJudged, "Not judged: the reviews of #2", "the reviews of #2", "the state of #1")
}

// Recorded approval evidence is proved by the window, never by a Proof in the caller's record.
func TestJudgeDerivesApprovalCarry(t *testing.T) {
	t.Parallel()
	const source = "old123456"
	ready := mergewindow.Readiness{Ready: true}
	for _, row := range []struct {
		name                      string
		baseMerges, forwardMerges bool
		noLookups                 bool
		proof                     mergewindow.Readiness
		want                      mergewindow.Readiness
	}{
		{name: "base merges carry a resolution", baseMerges: true, want: ready},
		{name: "an older worker proves clean carry", forwardMerges: true, want: ready},
		{name: "zero lookups leave carry unread", noLookups: true, want: mergewindow.Readiness{Unread: "the approval carry of #2"}},
		{name: "caller ready proof cannot replace missing evidence", noLookups: true, proof: ready, want: mergewindow.Readiness{Unread: "the approval carry of #2"}},
		{name: "caller ready proof cannot carry an own commit", proof: ready},
		{name: "caller refusal cannot suppress base merge carry", baseMerges: true, proof: mergewindow.Readiness{Reason: "caller refusal"}, want: ready},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := waiting(2)
			p.Approvals = []Approval{{Reviewer: "reviewer-a", Commit: source, Proof: row.proof}}
			in := record(nil, p)
			in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
			carry := CarryLookups{}
			if !row.noLookups {
				carry.Answer = func(base string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
					if base != in.BaseSHA || pair != (ForwardMergePair{From: source, To: p.Head}) {
						t.Fatalf("unexpected carry question at %s: %+v", base, pair)
					}
					return ForwardMergeAnswer{Pair: pair, BaseMergesOnly: row.baseMerges, ForwardMergeOnly: row.forwardMerges}, true
				}
			}
			e := prepared(t, in, 0).ProveCarry(carry).Judge(nil)
			h, _ := verdictOf(t, e, 2)
			if row.want.Unread != "" {
				requireVerdict(t, e, 2, NotJudged, "Not judged: "+row.want.Unread, row.want.Unread)
			} else {
				requireVerdict(t, e, 2, Free, freeTitle(2))
				words := "; approved at old1234, carried across merges of main)"
				if !row.want.Ready {
					words = "; not ready)"
				}
				if !strings.Contains(h.Summary, words) {
					t.Fatalf("summary does not say %q:\n%s", words, h.Summary)
				}
			}
			if in.PullRequests[0].Approvals[0].Proof != row.proof {
				t.Fatal("ProveCarry mutated the recorded approval evidence")
			}
		})
	}
}

// Carry proof introduces a directional question. Planning lists it after proof,
// and leaving it unanswered still names the conflict rather than assuming clean.
func TestPreparedWindowPlansCarryDependentConflicts(t *testing.T) {
	t.Parallel()
	first, second := waiting(1), waiting(2)
	first.Approvals = []Approval{{Reviewer: "reviewer-a", Commit: "earlier"}}
	second.Approvals = []Approval{{Reviewer: "reviewer-b", Commit: second.Head}}
	in := record(nil, first, second)
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	w := prepared(t, in, 0).ProveCarry(CarryLookups{
		Answer: func(base string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
			if base != in.BaseSHA || pair != (ForwardMergePair{From: "earlier", To: first.Head}) {
				t.Fatalf("unexpected carry question at %s: %+v", base, pair)
			}
			return ForwardMergeAnswer{Pair: pair, BaseMergesOnly: true}, true
		},
	})
	if got, want := w.Questions(), ([]Question{{Head: second.Head, Protected: first.Head}}); !slices.Equal(got, want) {
		t.Fatalf("post-carry Window.Questions = %+v, want %+v", got, want)
	}
	e := w.Judge(Answers{})
	requireVerdict(t, e, 1, Free, freeTitle(1))
	requireVerdict(t, e, 2, NotJudged, "Not judged: the conflict of #2 with #1", "the conflict of #2 with #1")
	q := w.Questions()[0]
	key := ConflictKey{Base: in.BaseSHA, Head: q.Head, Protected: q.Protected}
	for _, row := range []struct {
		verdict Verdict
		kind    VerdictKind
		title   string
	}{
		{VerdictClean, Free, freeTitle(2)},
		{VerdictConflict, Held, "Held by #1"},
	} {
		e := w.Judge(Answers{key: {Question: q, Verdict: row.verdict}})
		requireVerdict(t, e, 2, row.kind, row.title)
	}
}

// A question Window.Questions lists and no answer answers leaves its pull request Not judged,
// and an answer gives the evaluator's own verdict: clean frees it, a conflict with the queued pull
// request holds it, and a conflict with the base leaves it to GitHub. An error is no answer.
func TestJudgeReadsTheAnswersOfTheConflictQuestions(t *testing.T) {
	t.Parallel()
	in := record([]int{1}, queued(1), waiting(2))
	questions := prepared(t, in, 0).ProveCarry(CarryLookups{}).Questions()
	if want := []Question{{Head: head(2), Protected: head(1)}}; !slices.Equal(questions, want) {
		t.Fatalf("Window.Questions = %+v, want %+v", questions, want)
	}
	key := ConflictKey{Base: in.BaseSHA, Head: head(2), Protected: head(1)}
	notRead := "the conflict of #2 with #1"
	for _, row := range []struct {
		name    string
		answer  *Answer
		kind    VerdictKind
		title   string
		unread  []string
		holders []Holder
	}{
		{"no answer", nil, NotJudged, "Not judged: " + notRead, []string{notRead}, nil},
		{"clean", &Answer{Verdict: VerdictClean}, Free, freeTitle(2), nil, nil},
		{"a conflict", &Answer{Verdict: VerdictConflict, Files: []string{"s.txt"}}, Held, "Held by #1", nil, []Holder{{Number: 1, Layer: 2, Files: []string{"s.txt"}}}},
		{"a conflict with the base", &Answer{Verdict: VerdictChangeConflictsBase}, ConflictsWithBase, "#2 conflicts with main: GitHub holds it until main is merged in", nil, nil},
		{"an error", &Answer{Verdict: VerdictError, Error: "git failed"}, NotJudged, "Not judged: " + notRead, []string{notRead}, nil},
		{"a stack not up to date", &Answer{Verdict: VerdictError, Error: StackNotUpToDatePrefix + " h2 lacks its layer below"}, NotJudged,
			"Not judged: the stack of #2, not up to date", []string{"the stack of #2, not up to date"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := Answers{}
			if row.answer != nil {
				answer := *row.answer
				answer.Question = questions[0]
				answers[key] = answer
			}
			e := judged(t, in, 0, answers)
			requireVerdict(t, e, 2, row.kind, row.title, row.unread...)
			if _, v := verdictOf(t, e, 2); !reflect.DeepEqual(v.Holders, row.holders) {
				t.Fatalf("#2 is held by %+v, want %+v", v.Holders, row.holders)
			}
		})
	}
}

func TestMovableQuestionsRetainAnUnreadSubjectsCarryProvenHolder(t *testing.T) {
	t.Parallel()
	holder, subject, uncertain := waiting(1), waiting(2), opened(3)
	holder.Approvals = []Approval{{Reviewer: "holder-reviewer", Commit: "older"}}
	subject.Unread = []string{UnreadReviews}
	uncertain.Unread, uncertain.QueueHead = []string{UnreadQueue}, "q3"
	in := record(nil, holder, subject, uncertain)
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	p := prepared(t, in, 0)
	carry := CarryQuestion{Base: in.BaseSHA, Pair: ForwardMergePair{From: "older", To: holder.Head}}
	if got := p.CarryQuestions(); !slices.Equal(got, []CarryQuestion{carry}) {
		t.Fatalf("carry selection=%+v; want %+v", got, carry)
	}
	unproved := p.ProveCarry(CarryLookups{})
	if complete, selected := unproved.Questions(), unproved.MovableQuestions(); len(complete) != 5 || len(selected) != 0 {
		t.Fatalf("before carry: complete=%+v, movable=%+v; want five complete questions and none movable", complete, selected)
	}
	_, unread := verdictOf(t, unproved.Judge(nil), 2)
	if unread.Kind != NotJudged || !slices.Contains(unread.Unread, "the reviews of #2") {
		t.Fatalf("missing carry or omitted questions freed the unread subject: %+v", unread)
	}
	w := p.ProveCarry(CarryLookups{
		Answer: func(base string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
			if (CarryQuestion{Base: base, Pair: pair}) != carry {
				t.Fatalf("unselected carry question at %s: %+v", base, pair)
			}
			return ForwardMergeAnswer{Pair: pair, BaseMergesOnly: true}, true
		},
	})
	want := []Question{
		{Head: holder.Head, Protected: uncertain.Head},
		{Head: holder.Head, Protected: uncertain.QueueHead},
		{Head: subject.Head, Protected: holder.Head},
	}
	selected := w.MovableQuestions()
	if complete := w.Questions(); len(complete) != 5 || !slices.Equal(selected, want) {
		t.Fatalf("after carry: complete=%+v, movable=%+v; want five complete questions and movable %+v", complete, selected, want)
	}
	answers := Answers{}
	for _, q := range selected {
		answers[ConflictKeyOf(in.BaseSHA, q)] = Answer{Question: q, Verdict: VerdictClean}
	}
	clean := w.Judge(answers)
	requireVerdict(t, clean, 1, Free, freeTitle(1))
	_, unread = verdictOf(t, clean, 2)
	if unread.Kind != NotJudged || !slices.Contains(unread.Unread, "the reviews of #2") || !slices.Contains(unread.Unread, "the state of #3") {
		t.Fatalf("omitted non-holder question became a clean answer: %+v", unread)
	}
	q := want[2]
	answers[ConflictKeyOf(in.BaseSHA, q)] = Answer{Question: q, Verdict: VerdictConflict, Files: []string{"shared.txt"}}
	_, held := verdictOf(t, w.Judge(answers), 2)
	if held.Kind != Held || !reflect.DeepEqual(held.Holders, []Holder{{Number: 1, Layer: 2, Files: []string{"shared.txt"}}}) {
		t.Fatalf("the unread subject lost its carry-proven holder: %+v", held)
	}
}

// Window.Questions lists the questions mergewindow.Needed asks of the snapshot under the queue
// cap, and only those: here each layer of #4's landing run, the layer #3 below it on its own and #4
// on top of #3, against the queued #1, and nothing of #3, which has no approval check and holds
// nothing.
func TestQuestionsAreTheQuestionsNeededAsks(t *testing.T) {
	t.Parallel()
	bottom, top := opened(3), waiting(4)
	top.BaseRef = bottom.HeadRef
	bottom.Stack = &StackPlace{Number: 9, Trunk: "main"}
	top.Stack = bottom.Stack
	in := record([]int{1}, queued(1), bottom, top)
	got := prepared(t, in, 2).ProveCarry(CarryLookups{}).Questions()
	want := []Question{{Head: head(3), Protected: head(1)}, {Below: head(3), Head: head(4), Protected: head(1)}}
	if !slices.Equal(got, want) {
		t.Fatalf("Window.Questions = %+v, want %+v", got, want)
	}
	production, err := productionInput(in)
	if err != nil {
		t.Fatal(err)
	}
	if needed := mergewindow.Needed(mergewindow.QueueCaps{in.Repo: 2}.Apply(mergewindow.BuildSnapshot(production, now))); !slices.Equal(got, needed) {
		t.Fatalf("Window.Questions = %+v, and Needed asks %+v", got, needed)
	}
}

// Under a required merge-window check and a configured cap of 1, two ready pull requests at
// separate heads have one place in an empty, read queue: the higher-ranked #1 takes it and #2
// waits. With no configured cap, or without that required check, both remain free.
func TestJudgeAppliesTheQueueCap(t *testing.T) {
	t.Parallel()
	in := record(nil, waiting(1), waiting(2))
	for _, row := range []struct {
		name           string
		queueCap       uint
		requiresWindow bool
		second         VerdictKind
		title          string
		wait           CapWait
	}{
		{"a cap of 1", 1, true, WaitsForCap, "Waiting for the queue cap: #2 waits for a place in a queue capped at 1", CapWait{Length: 0, Cap: 1, Above: 0, Given: 1, Needed: 1}},
		{"no cap", 0, true, Free, freeTitle(2), CapWait{}},
		{"window check not required", 1, false, Free, freeTitle(2), CapWait{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := in
			if row.requiresWindow {
				input.RequiredChecks = append(slices.Clone(in.RequiredChecks), mergewindow.CheckRunName)
			}
			e := judged(t, input, row.queueCap, answerAll(t, input, row.queueCap, VerdictClean))
			requireVerdict(t, e, 1, Free, freeTitle(1))
			requireVerdict(t, e, 2, row.second, row.title)
			if _, v := verdictOf(t, e, 2); !reflect.DeepEqual(v.Wait, row.wait) || v.LowerLayer != 0 || v.Holders != nil {
				t.Fatalf("#2 waits on %+v for layer #%d, held by %+v; want %+v, no layer and no holder", v.Wait, v.LowerLayer, v.Holders, row.wait)
			}
			admitted := map[int]VerdictKind{}
			for _, a := range e.Admissions {
				admitted[a.Number] = a.Kind
			}
			if want := map[int]VerdictKind{1: Free, 2: row.second}; !maps.Equal(admitted, want) {
				t.Fatalf("the admission list is %+v, want the kinds %v", e.Admissions, want)
			}
		})
	}
}

// freeTitle is the title of the head of #n where it is free.
func freeTitle(n int) string {
	return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
}

// Each verdict kind mergewindow declares is re-exported here and has a name of its own, so a kind
// added there fails this test until this package names it.
func TestEveryVerdictKindHasAName(t *testing.T) {
	t.Parallel()
	exported := map[string]VerdictKind{
		"Free": Free, "Queued": Queued, "ConflictsWithBase": ConflictsWithBase, "MergeGroup": MergeGroup, "Held": Held,
		"NotJudged": NotJudged, "GivesWay": GivesWay, "WaitsForCap": WaitsForCap, "WaitsForLayer": WaitsForLayer,
	}
	declared := verdictKindConstants(t)
	named := map[string]string{}
	for _, constant := range declared {
		kind, ok := exported[constant]
		if !ok {
			t.Errorf("mergewindow declares the verdict kind %s, which this package neither re-exports nor names", constant)
			continue
		}
		name := Name(kind)
		if name == "" {
			t.Errorf("the verdict kind %s has no name", constant)
		}
		if other, ok := named[name]; ok {
			t.Errorf("the verdict kinds %s and %s share the name %q", other, constant, name)
		}
		named[name] = constant
	}
	for constant := range exported {
		if !slices.Contains(declared, constant) {
			t.Errorf("this package re-exports the verdict kind %s, which mergewindow does not declare", constant)
		}
	}
	if name := Name(WaitsForLayer + 100); name != "" {
		t.Errorf("a value that is no verdict kind has the name %q", name)
	}
}

// verdictKindConstants is the name of each constant of type VerdictKind that mergewindow's non-test
// source declares, read from that source, so a constant added there is read too.
func verdictKindConstants(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join("..", "internal", "dispatch", "mergewindow")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	var constants []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			// A spec with neither a type nor a value repeats the type of the spec before it.
			var typ ast.Expr
			for _, spec := range group.Specs {
				value := spec.(*ast.ValueSpec)
				if value.Type != nil || len(value.Values) > 0 {
					typ = value.Type
				}
				if ident, ok := typ.(*ast.Ident); !ok || ident.Name != "VerdictKind" {
					continue
				}
				for _, name := range value.Names {
					constants = append(constants, name.Name)
				}
			}
		}
	}
	if len(constants) == 0 {
		t.Fatalf("no constant of type VerdictKind in %s", dir)
	}
	return constants
}

// How Prepare and ProveCarry take a field: as recorded, with derived approval proofs, or refused.
const (
	carried = "carried as recorded"
	proven  = "carried as recorded; Proof derived"
	derived = "derived"
	refused = "refused when set"
)

// census is every field of each type a record holds, with how Prepare and ProveCarry take it.
// A field added or removed in production fails TestTheCensusNamesEveryFieldOfARecord, so no new
// field reaches the window as a zero no one chose.
var census = []struct {
	of     reflect.Type
	fields map[string]string
}{
	{reflect.TypeFor[SnapshotInput](), map[string]string{
		"Repo": carried, "ReadAt": carried, "DefaultBranch": carried, "BaseSHA": carried, "RequiredChecks": carried,
		"ApprovalCheck": carried, "MergeGroups": carried, "Queue": carried, "QueueReadAt": carried,
		"PullRequests": carried, "Issues": carried,
	}},
	// PullRequest is the embedded PullRequest, whose fields have their own line.
	{reflect.TypeFor[SnapshotPullRequest](), map[string]string{
		"PullRequest": carried, "IssueKey": carried, "CheckedAt": carried, "LinkReadOwed": carried,
	}},
	{reflect.TypeFor[IssueFacts](), map[string]string{
		"Project": carried, "Rank": carried, "Priority": carried, "CreatedAt": carried, "Status": carried,
		"BlockedBy": carried, "Private": carried, "Unread": carried,
	}},
	// ProveCarry derives standing approval proofs; BuildSnapshot derives Rank (Prepare).
	{reflect.TypeFor[PullRequest](), map[string]string{
		"Number": carried, "Head": carried, "FactsHead": carried, "HeadRef": carried, "BaseRef": carried,
		"Draft": carried, "Queued": carried, "QueueHead": carried, "Approvals": proven,
		"ApprovalCheck": carried, "FailedChecks": carried, "PassedChecks": carried,
		"RunningChecks": carried, "ChecksHead": carried, "Stack": carried, "StackKnown": carried, "Rank": refused,
		"Unread": carried, "QueueStay": carried, "Conflicting": carried,
	}},
	{reflect.TypeFor[QueueEntry](), map[string]string{
		"Number": carried, "Position": carried, "Head": carried, "Group": carried, "State": carried, "AgainstHeld": carried,
	}},
	{reflect.TypeFor[StackPlace](), map[string]string{"Number": carried, "Trunk": carried}},
	{reflect.TypeFor[ApprovalCheck](), map[string]string{"Name": carried, "AppID": carried}},
	{reflect.TypeFor[ApprovalCheckRun](), map[string]string{
		"Head": carried, "AppID": carried, "ID": carried, "Conclusion": carried, "CompletedAt": carried,
	}},
	// Standing approval Proof is derived.
	{reflect.TypeFor[Approval](), map[string]string{
		"Reviewer": carried, "Commit": carried, "ReviewID": carried, "At": carried, "Proof": derived,
	}},
}

// The census names each field of each type a record holds, and no other. Prepare refuses a pull
// request that sets a field the census says is refused, naming it, and takes one that sets any
// other field of a pull request.
func TestTheCensusNamesEveryFieldOfARecord(t *testing.T) {
	t.Parallel()
	for _, c := range census {
		var fields []string
		for k := range c.of.NumField() {
			name := c.of.Field(k).Name
			fields = append(fields, name)
			if _, ok := c.fields[name]; !ok {
				t.Errorf("%s has the field %s, which the census does not name: say how Prepare and ProveCarry take it", c.of, name)
			}
		}
		for name := range c.fields {
			if !slices.Contains(fields, name) {
				t.Errorf("the census names %s.%s, which %s does not have", c.of, name, c.of)
			}
		}
		if c.of != reflect.TypeFor[PullRequest]() {
			continue
		}
		for field, treatment := range c.fields {
			in := record(nil, waiting(1))
			value := reflect.ValueOf(&in.PullRequests[0].PullRequest).Elem().FieldByName(field)
			value.Set(notZero(t, value.Type()))
			_, err := Prepare(in, 0, now)
			var refusal *Refusal
			switch {
			case treatment == refused && (!errors.As(err, &refusal) || refusal.Field != field):
				t.Errorf("with %s set, Prepare answered the error %v, want its refusal", field, err)
			case treatment != refused && err != nil:
				t.Errorf("with %s set, Prepare refused the record: %v", field, err)
			}
		}
	}
}

// notZero is a value of typ that is not its zero value.
func notZero(t *testing.T, typ reflect.Type) reflect.Value {
	t.Helper()
	v := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Slice:
		v.Set(reflect.MakeSlice(typ, 1, 1))
	case reflect.Pointer:
		v.Set(reflect.New(typ.Elem()))
	case reflect.Struct:
		v.Field(0).Set(notZero(t, typ.Field(0).Type))
	default:
		t.Fatalf("no value that is not zero of the kind %s", typ.Kind())
	}
	return v
}

func TestPrepareDerivesRawIssueRanks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*SnapshotInput)
		source string
		unread bool
	}{
		{"dependent without an open pull request lends", func(in *SnapshotInput) {}, "SECRET-1", false},
		{"finished dependent lends nothing", func(in *SnapshotInput) {
			issue := in.Issues["SECRET-1"]
			issue.Status = "done"
			in.Issues["SECRET-1"] = issue
		}, "ACME-1", false},
		{"finished prerequisite takes nothing", func(in *SnapshotInput) {
			issue := in.Issues["ACME-1"]
			issue.Status = "done"
			in.Issues["ACME-1"] = issue
		}, "ACME-1", false},
		{"unrecorded creation is not replaced", func(in *SnapshotInput) {
			issue := in.Issues["ACME-1"]
			issue.CreatedAt = time.Time{}
			in.Issues["ACME-1"] = issue
		}, "", true},
		{"unknown status is not unfinished", func(in *SnapshotInput) {
			issue := in.Issues["SECRET-1"]
			issue.Status = ""
			in.Issues["SECRET-1"] = issue
		}, "", true},
		{"unknown links can affect any unfinished issue", func(in *SnapshotInput) {
			issue := in.Issues["ACME-4"]
			issue.BlockedBy = nil
			in.Issues["ACME-4"] = issue
		}, "", true},
		{"missing referenced source is unknown", func(in *SnapshotInput) {
			issue := in.Issues["SECRET-1"]
			issue.BlockedBy = append(issue.BlockedBy, "UNRECORDED-1")
			in.Issues["SECRET-1"] = issue
		}, "", true},
		{"stored cycle is unread", func(in *SnapshotInput) {
			issue := in.Issues["ACME-1"]
			issue.BlockedBy = []string{"SECRET-1"}
			in.Issues["ACME-1"] = issue
		}, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			in := record(nil, waiting(1), waiting(2))
			own := in.Issues["ACME-1"]
			own.Rank = "Z"
			in.Issues["ACME-1"] = own
			in.Issues["SECRET-1"] = IssueFacts{
				Project: "SECRET", Rank: "A", CreatedAt: now.Add(-24 * time.Hour),
				Status: "in_progress", BlockedBy: []string{"ACME-1"},
			}
			row.change(&in)
			rank := prepared(t, in, 0).snapshot.PullRequests[0].Rank
			if rank.Known == row.unread {
				t.Fatalf("rank known=%t, unread=%q; want unread=%t", rank.Known, rank.Unread, row.unread)
			}
			if row.unread {
				if !strings.Contains(rank.Unread, "delivery rank") {
					t.Fatalf("an existing issue's rank lost its unread reason: %+v", rank)
				}
				return
			}
			if rank.Ranked.Effective.Issue != row.source {
				t.Fatalf("effective source=%q, want %q", rank.Ranked.Effective.Issue, row.source)
			}
			if row.source == "SECRET-1" && !rank.Ranked.Effective.Private {
				t.Fatal("unknown visibility became public")
			}
			e := judged(t, in, 0, answerAll(t, in, 0, VerdictConflict))
			for _, h := range e.Heads {
				if strings.Contains(h.Summary, "SECRET-1") || strings.Contains(h.Summary, "board rank A") {
					t.Fatalf("private rank details leaked: %s", h.Summary)
				}
			}
		})
	}
}

func TestPrepareKeepsMissingAndUnreadIssuesDistinct(t *testing.T) {
	t.Parallel()
	in := record(nil, waiting(1))
	delete(in.Issues, "ACME-1")
	missing := prepared(t, in, 0).snapshot.PullRequests[0].Rank
	in.Issues["ACME-1"] = IssueFacts{Project: "ACME"}
	unread := prepared(t, in, 0).snapshot.PullRequests[0].Rank
	if missing.Known || missing.Unread != "the Dispatch issue of #1" {
		t.Fatalf("missing issue became a named rank: %+v", missing)
	}
	if unread.Known || !strings.Contains(unread.Unread, "the delivery rank of the Dispatch issue of #1") {
		t.Fatalf("existing incomplete issue was omitted: %+v", unread)
	}
}

func TestPrepareKeepsQueuedProtectionWithUnreadCycle(t *testing.T) {
	t.Parallel()
	in := record([]int{1}, queued(1), waiting(2))
	for key, blocker := range map[string]string{"ACME-1": "ACME-2", "ACME-2": "ACME-1"} {
		issue := in.Issues[key]
		issue.BlockedBy = []string{blocker}
		in.Issues[key] = issue
	}
	p := prepared(t, in, 0)
	for _, pull := range p.snapshot.PullRequests {
		if pull.Rank.Known || !strings.Contains(pull.Rank.Unread, "cycle") {
			t.Fatalf("stored cycle supplied a rank: %+v", pull.Rank)
		}
	}
	e := p.ProveCarry(CarryLookups{}).Judge(answerAll(t, in, 0, VerdictConflict))
	_, queuedVerdict := verdictOf(t, e, 1)
	_, waitingVerdict := verdictOf(t, e, 2)
	if queuedVerdict.Kind != Queued || waitingVerdict.Kind != Held ||
		!slices.ContainsFunc(waitingVerdict.Holders, func(h Holder) bool { return h.Number == 1 }) {
		t.Fatalf("unread dependency cycle lost queued protection: queued=%+v waiting=%+v", queuedVerdict, waitingVerdict)
	}
}
