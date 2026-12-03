package replay

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// smallRecord is a record of one pull request with no git behind it: SHAs of its own, one base
// and one recorded conflict.
func smallRecord() *Record {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	return &Record{
		Version: RecordVersion, Repo: "o/r", From: at(0), To: at(time.Hour), DefaultBranch: "main",
		Main: []MainAt{{At: at(0), SHA: sha('a')}},
		Pulls: []Pull{{Number: 1, HeadRef: "one", Opened: at(-time.Minute),
			States: []StateAt{{At: at(-time.Minute), State: "open"}},
			Heads:  []HeadAt{{At: at(-time.Minute), SHA: sha('b')}, {At: at(time.Minute), SHA: sha('c')}},
			Bases:  []BaseAt{{At: at(-time.Minute), Ref: "main"}}}},
		Commits: []string{sha('a'), sha('b'), sha('c')},
		Paths:   []string{"a.txt"},
		Answers: []BaseAnswers{{Base: 0, Added: [][3]int{{0, 1, 2}, {0, 2, 1}},
			Other: []Answer{{Question: [3]int{0, 1, 2}, Verdict: string(conflicts.VerdictConflict), Files: []int{0}, FileCount: 1}}}},
		AnswerSets: []AnswerSet{{Commit: sha('f'), Method: conflicts.MethodVersion, Bases: []int{0}}},
	}
}

// A record refuses each malformation with a sentence naming the field at fault, and reads back
// what it wrote, gzipped by its name.
func TestRecordRefusesAMalformedRecord(t *testing.T) {
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	for _, row := range []struct {
		name, field string
		spoil       func(*Record)
	}{
		{"another version", "Version", func(r *Record) { r.Version = 2 }},
		{"unsorted heads", "Pulls[0].Heads is not sorted by time", func(r *Record) { r.Pulls[0].Heads[1].At = at(-time.Hour) }},
		{"an answer index outside Commits", "Answers[0].Added[1] protected is 3, an index outside Commits", func(r *Record) { r.Answers[0].Added[1][2] = 3 }},
		{"an answer set with malformed Commit", "AnswerSets[0].Commit", func(r *Record) { r.AnswerSets[0].Commit = "not-a-sha" }},
		{"an answer set with non-positive Method", "AnswerSets[0].Method", func(r *Record) { r.AnswerSets[0].Method = 0 }},
		{"an answer set with malformed Shard", "AnswerSets[0].Shard", func(r *Record) { r.AnswerSets[0].Shard = "2/2" }},
		{"an answer set base index outside Commits", "AnswerSets[0].Bases[0]", func(r *Record) { r.AnswerSets[0].Bases = []int{3} }},
		{"an answer set with duplicate Bases", "AnswerSets[0].Bases is not strictly ascending", func(r *Record) { r.AnswerSets[0].Bases = []int{0, 0} }},
		{"an answer set with descending Bases", "AnswerSets[0].Bases is not strictly ascending", func(r *Record) { r.AnswerSets[0].Bases = []int{1, 0} }},
		{"answers at a base no AnswerSet lists", "Answers[0].Base", func(r *Record) { r.AnswerSets = nil }},
		{"forward merges at a base no AnswerSet lists", "ForwardMerges[0].Base", func(r *Record) {
			r.ForwardMerges = []ForwardMerge{{Base: sha('b'), From: sha('b'), To: sha('c'), Only: true}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rec := smallRecord()
			if err := rec.Validate(); err != nil {
				t.Fatalf("the small record itself: %v", err)
			}
			row.spoil(rec)
			if err := rec.Validate(); err == nil || !strings.Contains(err.Error(), row.field) {
				t.Fatalf("Validate answered %v, want an error naming %q", err, row.field)
			}
		})
	}

	path := filepath.Join(t.TempDir(), "record.json.gz")
	if err := WriteRecord(path, smallRecord()); err != nil {
		t.Fatal(err)
	}
	rec, err := ReadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	answer, ok := rec.AnswerAt(rec.Commits[0], conflicts.Question{Head: rec.Commits[1], Protected: rec.Commits[2]})
	if !ok || answer.Verdict != conflicts.VerdictConflict || len(answer.Files) != 1 || answer.Files[0] != "a.txt" {
		t.Errorf("the conflict read back is %+v (%v)", answer, ok)
	}
	if answer, ok := rec.AnswerAt(rec.Commits[0], conflicts.Question{Head: rec.Commits[2], Protected: rec.Commits[1]}); !ok || answer.Verdict != conflicts.VerdictClean {
		t.Errorf("the clean answer read back is %+v (%v)", answer, ok)
	}
	if s, ok := rec.PullAt(1, at(2*time.Minute)); !ok || s.Head != rec.Commits[2] {
		t.Errorf("#1 at 2m is %+v (%v), want its second head", s, ok)
	}

	// A record with no answers and no AnswerSets stays valid.
	unanswered := smallRecord()
	unanswered.Commits, unanswered.Paths, unanswered.Answers, unanswered.AnswerSets, unanswered.ForwardMerges = nil, nil, nil, nil, nil
	if err := unanswered.Validate(); err != nil {
		t.Errorf("unanswered record without AnswerSets: %v", err)
	}
}
