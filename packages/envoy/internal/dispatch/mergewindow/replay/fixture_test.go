package replay

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// fixtureFrom is the start of the fixture's window.
var fixtureFrom = time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

// at is the fixture's time d after fixtureFrom.
func at(d time.Duration) time.Time { return fixtureFrom.Add(d) }

// atPtr is at(d), as a pointer.
func atPtr(d time.Duration) *time.Time { return new(at(d)) }

// lines is a nine-line file, prefix1 to prefix9, each line edits names replaced by its text: two
// edits with two unchanged lines between them merge cleanly.
func lines(prefix string, edits map[int]string) string {
	var b strings.Builder
	for i := 1; i <= 9; i++ {
		line, edited := edits[i]
		if !edited {
			line = fmt.Sprintf("%s%d", prefix, i)
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// fixtureRecord is the fixture's record, built once for every test of the package that reads it:
// its origin and the real worker's answers take most of a minute, and no test changes a record.
var fixtureRecord struct {
	sync.Mutex
	rec *Record
}

// fixture is buildFixture's record, built by the first test that asks for it; a build that
// fails that test leaves the next test to build it again.
func fixture(t *testing.T) *Record {
	t.Helper()
	fixtureRecord.Lock()
	defer fixtureRecord.Unlock()
	if fixtureRecord.rec == nil {
		fixtureRecord.rec = buildFixture(t)
	}
	return fixtureRecord.rec
}

// buildFixture is a small record of one hour of o/r over the real-git fixture
// (mergewindowtest.NewOrigin), whose conflict answers the real worker computed. Each pull request
// edits a file of its own but where two are paired on purpose:
//
//   - #1 (RPL-1, P1, rank a) and #2 (RPL-2, P2, rank b) edit the same line of a.txt, so each would
//     add a conflict to the other; #3 (no Dispatch issue) edits c.txt and pushes once; #4 (RPL-3,
//     P2, rank c) edits b.txt, and its required check ci fails, then passes when run again.
//   - #1 is approved at 3m and is free; #2 is approved at 4m and is held by #1; #3 and #4 are
//     approved later and are free.
//   - #1 enters the merge queue at 20m and merges at 25m, which moves main to a commit with #1's
//     change, where #2's change conflicts with the base.
//   - RPL-3 becomes P1 at 30m, so #2 is asked about #4 at the new base.
//   - #5 (RPL-4, P1, rank y) and #6 (RPL-5, P2, rank d) edit the same line of d.txt, where board
//     rank and priority disagree: #6 is held by #5 from 6m. #6 enters the merge queue at 30m all
//     the same and merges at 35m, which moves main again and breaks #5: the merge R4 lists.
//   - #7 (RPL-6, P2, rank e) and #8 (OTH-1, P2, rank a, another project) edit the same line of
//     e.txt and rank equal, so both are free.
//   - #9 (RPL-7, P3) and #10 (RPL-8, P1) edit the same line of f.txt: #9 is free when it enters
//     the merge queue at 15m, where it stays, and #10, approved at 21m, conflicts with it there.
//   - #11 (RPL-9) opens at 32m, Dispatch's attribution of it is unread from 33m to 45m, over its
//     approval at 36m, and no pull request conflicts with it.
//   - The reviews of #12 (RPL-10) are unread from 10m to 20m, and the checks at the head of #13
//     (RPL-11) from 15m to 25m; no pull request conflicts with either.
//   - #14 (RPL-12, P3, rank k) and #15 (RPL-13, P1, rank l, based on #14's head branch) are layers
//     of GitHub stack 1 on main, and #16 (RPL-14, P2, rank m) edits the same line of j.txt as #14.
//     #14 is approved at 11m, #15 at 11m30s, and #16 at 12m: #15 lends #14 its P1 rank (R7), so
//     #14 holds #16 and both #14 and #15 are free.
//
// Every pull request's head is asked about every other pull request's head at the three bases
// (and each stacked upper layer on top of its lower layer's head), through conflicts.NewHandler
// over the origin, and the forward merges of #3's two heads too.
func buildFixture(t *testing.T) *Record {
	t.Helper()
	rec, _ := buildFixtureWithClone(t)
	return rec
}

// buildFixtureWithClone builds the shared fixture record and returns the worktree clone holding
// every commit of its origin.
func buildFixtureWithClone(t *testing.T) (*Record, string) {
	t.Helper()
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	commit := func(parent, message string, files map[string]string) string {
		return origin.Commit(t, work, parent, message, files)
	}
	files := map[string]string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"} {
		files[name+".txt"] = lines(name, nil)
	}
	base := commit(origin.SHA("main"), "the replay's base", files)
	edit := func(n int, file string, line int) string {
		return commit(base, fmt.Sprintf("#%d edits %s%d", n, file, line), map[string]string{file + ".txt": lines(file, map[int]string{line: fmt.Sprintf("%s%d #%d", file, line, n)})})
	}
	one := commit(base, "#1 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 one"})})
	two := commit(base, "#2 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 two"})})
	threeA := commit(base, "#3 edits c5", map[string]string{"c.txt": lines("c", map[int]string{5: "c5 three"})})
	threeB := commit(threeA, "#3 edits c8", map[string]string{"c.txt": lines("c", map[int]string{5: "c5 three", 8: "c8 three"})})
	four := commit(base, "#4 edits b5", map[string]string{"b.txt": lines("b", map[int]string{5: "b5 four"})})
	landed := commit(base, "#1 lands", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 one"})})
	five, six := edit(5, "d", 3), edit(6, "d", 3)
	seven, eight := edit(7, "e", 3), edit(8, "e", 3)
	nine, ten := edit(9, "f", 3), edit(10, "f", 3)
	eleven, twelve, thirteen := edit(11, "g", 3), edit(12, "h", 3), edit(13, "i", 3)
	fourteen := edit(14, "j", 3)
	fifteen := commit(fourteen, "#15 edits k3", map[string]string{"k.txt": lines("k", map[int]string{3: "k3 #15"})})
	sixteen := edit(16, "j", 3)
	sixLanded := commit(landed, "#6 lands", map[string]string{"d.txt": lines("d", map[int]string{3: "d3 #6"})})
	stackOne := 1
	p1, p2, p3 := 1, 2, 3
	issue := func(key string, priority *int, rank string) Issue {
		project, number, _ := strings.Cut(key, "-")
		n, _ := strconv.Atoi(number)
		return Issue{Key: key, Project: project, Number: n, States: []IssueAt{{At: at(-24 * time.Hour), Priority: priority, Rank: rank, Status: "in_progress"}}}
	}
	rpl3 := issue("RPL-3", &p2, "c")
	rpl3.States = append(rpl3.States, IssueAt{At: at(30 * time.Minute), Priority: &p1, Rank: "c", Status: "in_progress"})
	rec := &Record{
		Version: RecordVersion, Repo: mergewindowtest.Repo, From: at(0), To: at(time.Hour), ReadAt: at(2 * time.Hour),
		DefaultBranch: "main", RequiredChecks: []string{"ci"},
		Main:     []MainAt{{At: at(-2 * time.Hour), SHA: base}, {At: at(25 * time.Minute), SHA: landed}, {At: at(35 * time.Minute), SHA: sixLanded}},
		Projects: []Project{{Key: "OTH"}, {Key: "RPL"}},
		Issues: []Issue{
			issue("RPL-1", &p1, "a"), issue("RPL-2", &p2, "b"), rpl3,
			issue("RPL-4", &p1, "y"), issue("RPL-5", &p2, "d"),
			issue("RPL-6", &p2, "e"), issue("OTH-1", &p2, "a"),
			issue("RPL-7", &p3, "f"), issue("RPL-8", &p1, "g"),
			issue("RPL-9", &p2, "h"), issue("RPL-10", &p2, "i"), issue("RPL-11", &p3, "j"),
			issue("RPL-12", &p3, "k"), issue("RPL-13", &p1, "l"), issue("RPL-14", &p2, "m"),
		},
		Pulls: []Pull{
			fixturePull(1, "one", "feat: one", at(-time.Hour), one, "RPL-1", Pull{
				States:  []StateAt{{At: at(-time.Hour), State: "open"}, {At: at(25 * time.Minute), State: "merged"}},
				Reviews: []Review{{ID: 101, Author: "alice", State: "APPROVED", Commit: one, SubmittedAt: at(3 * time.Minute), WriteAccess: true}},
				Queue:   []QueueStay{{Entered: at(20 * time.Minute), Left: atPtr(25 * time.Minute), Reason: "merged"}},
				Checks: []CheckRun{{Head: one, Name: "ci", ID: 1001, Status: "completed", Conclusion: "success",
					StartedAt: at(30 * time.Second), CompletedAt: atPtr(time.Minute)}},
				MergeCommit: landed,
			}),
			fixturePull(2, "two", "feat: two", at(-50*time.Minute), two, "RPL-2", Pull{
				Reviews: []Review{{ID: 102, Author: "alice", State: "APPROVED", Commit: two, SubmittedAt: at(4 * time.Minute), WriteAccess: true}},
				Checks: []CheckRun{{Head: two, Name: "ci", ID: 1002, Status: "completed", Conclusion: "success",
					StartedAt: at(90 * time.Second), CompletedAt: atPtr(2 * time.Minute)}},
			}),
			fixturePull(3, "three", "chore: three", at(6*time.Minute), threeA, "", Pull{
				Heads:   []HeadAt{{At: at(6 * time.Minute), SHA: threeA}, {At: at(7 * time.Minute), SHA: threeB}},
				Reviews: []Review{{ID: 103, Author: "bob", State: "APPROVED", Commit: threeB, SubmittedAt: at(8*time.Minute + 30*time.Second), WriteAccess: true}},
				Checks: []CheckRun{
					{Head: threeA, Name: "ci", ID: 1003, Status: "completed", Conclusion: "success", StartedAt: at(6*time.Minute + 10*time.Second), CompletedAt: atPtr(6*time.Minute + 40*time.Second)},
					{Head: threeB, Name: "ci", ID: 1004, Status: "completed", Conclusion: "success", StartedAt: at(7*time.Minute + 10*time.Second), CompletedAt: atPtr(8 * time.Minute)},
				},
			}),
			fixturePull(4, "four", "fix: four", at(10*time.Minute), four, "RPL-3", Pull{
				Reviews: []Review{{ID: 104, Author: "alice", State: "APPROVED", Commit: four, SubmittedAt: at(12 * time.Minute), WriteAccess: true}},
				Checks: []CheckRun{
					{Head: four, Name: "ci", ID: 1005, Status: "completed", Conclusion: "failure", StartedAt: at(10*time.Minute + 10*time.Second), CompletedAt: atPtr(11 * time.Minute)},
					{Head: four, Name: "ci", ID: 1006, Status: "completed", Conclusion: "success", StartedAt: at(13 * time.Minute), CompletedAt: atPtr(14 * time.Minute)},
				},
			}),
			fixturePull(5, "five", "feat: five", at(-40*time.Minute), five, "RPL-4", approvedAt(5, five, 20*time.Second, 5*time.Minute, Pull{})),
			fixturePull(6, "six", "feat: six", at(-35*time.Minute), six, "RPL-5", approvedAt(6, six, 25*time.Second, 6*time.Minute, Pull{
				States:      []StateAt{{At: at(-35 * time.Minute), State: "open"}, {At: at(35 * time.Minute), State: "merged"}},
				Queue:       []QueueStay{{Entered: at(30 * time.Minute), Left: atPtr(35 * time.Minute), Reason: "merged"}},
				MergeCommit: sixLanded,
			})),
			fixturePull(7, "seven", "feat: seven", at(-30*time.Minute), seven, "RPL-6", approvedAt(7, seven, 30*time.Second, 7*time.Minute, Pull{})),
			fixturePull(8, "eight", "feat: eight", at(-30*time.Minute), eight, "OTH-1", approvedAt(8, eight, 35*time.Second, 7*time.Minute+30*time.Second, Pull{})),
			fixturePull(9, "nine", "feat: nine", at(-30*time.Minute), nine, "RPL-7", approvedAt(9, nine, 40*time.Second, 9*time.Minute, Pull{
				Queue: []QueueStay{{Entered: at(15 * time.Minute)}},
			})),
			fixturePull(10, "ten", "feat: ten", at(-30*time.Minute), ten, "RPL-8", approvedAt(10, ten, 45*time.Second, 21*time.Minute, Pull{})),
			fixturePull(11, "eleven", "feat: eleven", at(32*time.Minute), eleven, "RPL-9", approvedAt(11, eleven, 32*time.Minute+30*time.Second, 36*time.Minute, Pull{})),
			fixturePull(12, "twelve", "feat: twelve", at(-30*time.Minute), twelve, "RPL-10", approvedAt(12, twelve, 50*time.Second, 2*time.Minute+30*time.Second, Pull{})),
			fixturePull(13, "thirteen", "feat: thirteen", at(-30*time.Minute), thirteen, "RPL-11", approvedAt(13, thirteen, 55*time.Second, 3*time.Minute+30*time.Second, Pull{})),
			fixturePull(14, "fourteen", "feat: fourteen", at(-30*time.Minute), fourteen, "RPL-12", approvedAt(14, fourteen, time.Minute+5*time.Second, 11*time.Minute, Pull{
				Stacks: []StackAt{{At: at(-30 * time.Minute), Number: &stackOne, Trunk: "main"}},
			})),
			fixturePull(15, "fifteen", "feat: fifteen", at(-30*time.Minute), fifteen, "RPL-13", approvedAt(15, fifteen, time.Minute+10*time.Second, 11*time.Minute+30*time.Second, Pull{
				Bases:  []BaseAt{{At: at(-30 * time.Minute), Ref: "fourteen"}},
				Stacks: []StackAt{{At: at(-30 * time.Minute), Number: &stackOne, Trunk: "main"}},
			})),
			fixturePull(16, "sixteen", "feat: sixteen", at(-30*time.Minute), sixteen, "RPL-14", approvedAt(16, sixteen, time.Minute+15*time.Second, 12*time.Minute, Pull{})),
		},
		Unread: []Unread{
			{Fact: "the reviews of #12", Pull: 12, Kind: UnreadReviews, From: at(10 * time.Minute), To: at(20 * time.Minute)},
			{Fact: "the checks of #13 at " + thirteen[:7], Pull: 13, Head: thirteen, Kind: UnreadChecks, From: at(15 * time.Minute), To: at(25 * time.Minute)},
			{Fact: "the Dispatch issue of #11", Pull: 11, Kind: UnreadAttribution, From: at(33 * time.Minute), To: at(45 * time.Minute)},
		},
	}
	heads := map[int][]string{1: {one}, 2: {two}, 3: {threeA, threeB}, 4: {four}, 5: {five}, 6: {six}, 7: {seven}, 8: {eight},
		9: {nine}, 10: {ten}, 11: {eleven}, 12: {twelve}, 13: {thirteen}, 14: {fourteen}, 15: {fifteen}, 16: {sixteen}}
	recordAnswers(t, origin, rec, []string{base, landed, sixLanded}, heads)
	if err := rec.Validate(); err != nil {
		t.Fatalf("the fixture's record: %v", err)
	}
	return rec, work
}

// approvedAt is more with pull request n's one run of ci at head, passing a minute after it
// starts at ci, and alice's approval of head at approved.
func approvedAt(n int, head string, ci, approved time.Duration, more Pull) Pull {
	more.Reviews = append(more.Reviews, Review{ID: int64(100 + n), Author: "alice", State: "APPROVED", Commit: head, SubmittedAt: at(approved), WriteAccess: true})
	more.Checks = append(more.Checks, CheckRun{Head: head, Name: "ci", ID: int64(1010 + n), Status: "completed", Conclusion: "success",
		StartedAt: at(ci), CompletedAt: atPtr(ci + time.Minute)})
	return more
}

// fixturePull is pull request n of the fixture, opened at opened on branch ref with head and
// title, into main, never a draft, attributed to issue ("" for none) from its opening, with the
// fields of more that are set: its states (open from opened else), heads (head from opened
// else), reviews, queue stays, checks and merge commit.
func fixturePull(n int, ref, title string, opened time.Time, head, issue string, more Pull) Pull {
	p := more
	p.Number, p.HeadRef, p.HeadRepo, p.URL, p.Opened = n, ref, mergewindowtest.Repo, fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, n), opened
	if p.States == nil {
		p.States = []StateAt{{At: opened, State: "open"}}
	}
	if p.Heads == nil {
		p.Heads = []HeadAt{{At: opened, SHA: head}}
	}
	if p.Bases == nil {
		p.Bases = []BaseAt{{At: opened, Ref: "main"}}
	}
	p.Drafts = []DraftAt{{At: opened}}
	p.Titles = []TextAt{{At: opened, Text: title}}
	p.Bodies = []TextAt{{At: opened, Text: "The replay's fixture."}}
	p.Attribution = []AttributionAt{{At: opened, Issue: issue}}
	return p
}

// recordAnswers asks the real conflict worker, over the origin, every question of one pull
// request's head landing against another's at each of bases, and whether each later head of a
// pull request only merges a base into an earlier one, and stores the answers in rec's per-base
// form. A question the worker could not judge fails the test.
func recordAnswers(t *testing.T, origin *mergewindowtest.Origin, rec *Record, bases []string, heads map[int][]string) {
	t.Helper()
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 2))
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	numbers := slices.Sorted(maps.Keys(heads))
	byRef := map[string]int{}
	for i := range rec.Pulls {
		byRef[rec.Pulls[i].HeadRef] = rec.Pulls[i].Number
	}
	belowOf := map[int][]string{}
	for i := range rec.Pulls {
		p := &rec.Pulls[i]
		for _, b := range p.Bases {
			if lower, ok := byRef[b.Ref]; ok && lower != p.Number {
				belowOf[p.Number] = append(belowOf[p.Number], heads[lower]...)
			}
		}
	}
	var questions []conflicts.Question
	var pairs []conflicts.ForwardMergePair
	for _, x := range numbers {
		for _, y := range numbers {
			if x == y {
				continue
			}
			for _, head := range heads[x] {
				for _, protected := range heads[y] {
					questions = append(questions, conflicts.Question{Head: head, Protected: protected})
					for _, below := range belowOf[x] {
						if below != protected {
							questions = append(questions, conflicts.Question{Below: below, Head: head, Protected: protected})
						}
					}
				}
			}
		}
		for k, from := range heads[x] {
			for _, to := range heads[x][k+1:] {
				pairs = append(pairs, conflicts.ForwardMergePair{From: from, To: to})
			}
		}
	}
	commits := map[string]int{}
	index := func(sha string) int {
		k, ok := commits[sha]
		if !ok {
			k = len(rec.Commits)
			commits[sha] = k
			rec.Commits = append(rec.Commits, sha)
		}
		return k
	}
	paths := map[string]int{}
	var setBases []int
	for i, base := range bases {
		baseIdx := index(base)
		setBases = append(setBases, baseIdx)
		entry := BaseAnswers{Base: baseIdx}
		for batch := range slices.Chunk(questions, 64) {
			response, err := client.Conflicts(t.Context(), conflicts.Request{Repo: rec.Repo, FetchToken: "fixture", Base: base, Questions: batch})
			if err != nil {
				t.Fatalf("ask the conflict worker at %s: %v", base, err)
			}
			for _, a := range response.Answers {
				belowIdx := 0
				if a.Question.Below != "" {
					belowIdx = index(a.Question.Below) + 1
				}
				q := [3]int{belowIdx, index(a.Question.Head), index(a.Question.Protected)}
				if i == 0 {
					entry.Added = append(entry.Added, q)
				}
				switch a.Verdict {
				case conflicts.VerdictClean:
					continue
				case conflicts.VerdictError:
					t.Fatalf("the conflict worker could not judge %+v at %s: %s", a.Question, base, a.Error)
				}
				answer := Answer{Question: q, Verdict: a.Verdict, FileCount: a.FileCount}
				for _, file := range a.Files {
					if _, ok := paths[file]; !ok {
						paths[file] = len(rec.Paths)
						rec.Paths = append(rec.Paths, file)
					}
					answer.Files = append(answer.Files, paths[file])
				}
				entry.Other = append(entry.Other, answer)
			}
		}
		rec.Answers = append(rec.Answers, entry)
		if len(pairs) == 0 {
			continue
		}
		response, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: rec.Repo, FetchToken: "fixture", Base: base, Pairs: pairs})
		if err != nil {
			t.Fatalf("ask the conflict worker about forward merges at %s: %v", base, err)
		}
		for _, a := range response.Answers {
			rec.ForwardMerges = append(rec.ForwardMerges, ForwardMerge{Base: base, From: a.Pair.From, To: a.Pair.To, Only: a.ForwardMergeOnly, Error: a.Error})
		}
	}
	slices.Sort(setBases)
	setBases = slices.Compact(setBases)
	rec.AnswerSets = append(rec.AnswerSets, AnswerSet{
		Commit: strings.Repeat("f", 40),
		Method: conflicts.MethodVersion,
		Bases:  setBases,
	})
}
