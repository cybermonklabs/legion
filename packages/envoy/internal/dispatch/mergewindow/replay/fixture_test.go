package replay

import (
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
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

// fixture is a small record of one hour of o/r over the real-git fixture
// (mergewindowtest.NewOrigin), whose conflict answers the real worker computed:
//
//   - #1 (RPL-1, P1, rank a) and #2 (RPL-2, P2, rank b) edit the same line of a.txt, so each would
//     add a conflict to the other; #3 (no Dispatch issue) edits c.txt and pushes once; #4 (RPL-3,
//     P2, rank c) edits b.txt, and its required check ci fails, then passes when run again.
//   - #1 is approved at 3m and is free; #2 is approved at 4m and is held by #1; #3 and #4 are
//     approved later and are free.
//   - #1 enters the merge queue at 20m and merges at 25m, which moves main to a commit with #1's
//     change, where #2's change conflicts with the base.
//   - RPL-3 becomes P1 at 30m, so #2 is asked about #4 at the new base.
//
// Every pull request's head is asked about every other pull request's head at both bases, through
// conflicts.NewHandler over the origin, and the forward merges of #3's two heads too.
func fixture(t *testing.T) *Record {
	t.Helper()
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	commit := func(parent, message string, files map[string]string) string {
		return origin.Commit(t, work, parent, message, files)
	}
	base := commit(origin.SHA("main"), "the replay's base", map[string]string{"a.txt": lines("a", nil), "b.txt": lines("b", nil), "c.txt": lines("c", nil)})
	one := commit(base, "#1 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 one"})})
	two := commit(base, "#2 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 two"})})
	threeA := commit(base, "#3 edits c5", map[string]string{"c.txt": lines("c", map[int]string{5: "c5 three"})})
	threeB := commit(threeA, "#3 edits c8", map[string]string{"c.txt": lines("c", map[int]string{5: "c5 three", 8: "c8 three"})})
	four := commit(base, "#4 edits b5", map[string]string{"b.txt": lines("b", map[int]string{5: "b5 four"})})
	landed := commit(base, "#1 lands", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 one"})})

	p1, p2 := 1, 2
	rec := &Record{
		Version: RecordVersion, Repo: mergewindowtest.Repo, From: at(0), To: at(time.Hour), ReadAt: at(2 * time.Hour),
		DefaultBranch: "main", RequiredChecks: []string{"ci"},
		Main:     []MainAt{{At: at(-2 * time.Hour), SHA: base}, {At: at(25 * time.Minute), SHA: landed}},
		Projects: []Project{{Key: "RPL"}},
		Issues: []Issue{
			{Key: "RPL-1", Project: "RPL", Number: 1, States: []IssueAt{{At: at(-24 * time.Hour), Priority: &p1, Rank: "a", Status: "in_progress"}}},
			{Key: "RPL-2", Project: "RPL", Number: 2, States: []IssueAt{{At: at(-24 * time.Hour), Priority: &p2, Rank: "b", Status: "in_progress"}}},
			{Key: "RPL-3", Project: "RPL", Number: 3, States: []IssueAt{
				{At: at(-24 * time.Hour), Priority: &p2, Rank: "c", Status: "in_progress"},
				{At: at(30 * time.Minute), Priority: &p1, Rank: "c", Status: "in_progress"},
			}},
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
		},
	}
	heads := map[int][]string{1: {one}, 2: {two}, 3: {threeA, threeB}, 4: {four}}
	recordAnswers(t, origin, rec, []string{base, landed}, heads)
	if err := rec.Validate(); err != nil {
		t.Fatalf("the fixture's record: %v", err)
	}
	return rec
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
	p.Bases = []BaseAt{{At: opened, Ref: "main"}}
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
	for i, base := range bases {
		entry := BaseAnswers{Base: index(base)}
		for batch := range slices.Chunk(questions, 64) {
			response, err := client.Conflicts(t.Context(), conflicts.Request{Repo: rec.Repo, FetchToken: "fixture", Base: base, Questions: batch})
			if err != nil {
				t.Fatalf("ask the conflict worker at %s: %v", base, err)
			}
			for _, a := range response.Answers {
				q := [3]int{0, index(a.Question.Head), index(a.Question.Protected)}
				if i == 0 {
					entry.Added = append(entry.Added, q)
				}
				switch a.Verdict {
				case conflicts.VerdictClean:
					continue
				case conflicts.VerdictError:
					t.Fatalf("the conflict worker could not judge %+v at %s: %s", a.Question, base, a.Error)
				}
				answer := Answer{Question: q, Verdict: string(a.Verdict), FileCount: a.FileCount}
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
}
