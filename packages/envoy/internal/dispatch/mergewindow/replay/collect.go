package replay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Needed is the conflict questions and forward-merge pairs a replay of Repo needs from the
// conflict worker, grouped by base in the order the run met the bases. An empty Needed means the
// record answers every question a replay of it asks, and leaves neither Judge nor Merges unchecked
// for a missing answer.
type Needed struct {
	Repo  string
	Bases []NeededBase
}

// NeededBase is the questions and forward-merge pairs needed at one base commit.
type NeededBase struct {
	Base      string
	Questions []conflicts.Question
	Pairs     []conflicts.ForwardMergePair
}

// Empty is whether n needs no conflict question and no forward-merge pair at any base.
func (n *Needed) Empty() bool {
	if n == nil {
		return true
	}
	for _, b := range n.Bases {
		if len(b.Questions) > 0 || len(b.Pairs) > 0 {
			return false
		}
	}
	return true
}

// Validate refuses a malformed Needed with a sentence naming the field at fault.
func (n *Needed) Validate() error {
	if n == nil {
		return errors.New("needed is nil")
	}
	if err := conflicts.CheckRepo(n.Repo); err != nil {
		return fmt.Errorf("needed Repo %q: %w", n.Repo, err)
	}
	bases := map[string]int{}
	for i, b := range n.Bases {
		field := fmt.Sprintf("Bases[%d]", i)
		if err := sha("needed", field+".Base", b.Base); err != nil {
			return err
		}
		if earlier, seen := bases[b.Base]; seen {
			return fmt.Errorf("needed %s.Base repeats the base of Bases[%d]", field, earlier)
		}
		bases[b.Base] = i
		for k, q := range b.Questions {
			if err := checkQuestion("needed", fmt.Sprintf("%s.Questions[%d]", field, k), q); err != nil {
				return err
			}
		}
		for k, p := range b.Pairs {
			if err := checkPair("needed", fmt.Sprintf("%s.Pairs[%d]", field, k), p); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadNeeded reads the Needed at path, gunzipping it where the name ends in .gz, and validates it.
func ReadNeeded(path string) (*Needed, error) { return readDocument[Needed](path, "needed") }

// WriteNeeded writes n to path as JSON, gzipped where the name ends in .gz.
func WriteNeeded(path string, n *Needed) error { return writeDocument(path, n) }

// Collect replays rec with the record's conflict worker replaced by a collecting one: a question
// or forward-merge pair the record answers is answered from it; one the record does not answer is
// answered Clean (a pair: ForwardMergeOnly false) and listed in Needed under its base. Its Result
// counts those misses in Unanswered and lists no question texts in UnansweredQuestions (Needed
// holds the questions themselves). After the run, Judge and Merges check res against rec, and
// each conflict question or forward-merge pair they look up that the record does not answer
// (including R4's pairs at the base before each merge) is added to Needed too: every one that
// leaves them unchecked, and any whose check another fact already decides.
//
// A record's questions are found in rounds. A Collect over a record that holds no answers answers
// each question Clean, so it lists only the questions the evaluator and the judge reach on clean
// answers; once the real answers are folded in, they reach further questions. Repeat Collect,
// answer and fold until Collect lists no conflict question and no forward-merge pair (an Empty
// Needed). Measured on cybermonklabs/legion's day 2026-11-28: round 1 listed 437,184 conflict
// questions, round 2 listed 20,640.
func Collect(ctx context.Context, st *store.Store, rec *Record, opt Options) (*Needed, *Result, error) {
	collector := newNeededBuilder()
	miss := &workerMiss{
		conflict: func(base string, q conflicts.Question) conflicts.Answer {
			collector.question(base, q)
			return cleanAnswer(q)
		},
		forwardMerge: func(base string, pair conflicts.ForwardMergePair) conflicts.ForwardMergeAnswer {
			collector.pair(base, pair)
			return conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: false}
		},
		judgeConflict: func(_ string, q conflicts.Question) (conflicts.Answer, bool) {
			return cleanAnswer(q), true
		},
		judgeForward: func(_ string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
			return conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: false}, true
		},
	}
	res, err := run(ctx, st, rec, opt, miss)
	if err != nil {
		return collector.build(rec.Repo), res, err
	}
	judge(rec, res, collector)
	merges(rec, res, collector)
	return collector.build(rec.Repo), res, nil
}

// neededBuilder accumulates deduplicated questions and pairs per base, preserving first-seen order.
type neededBuilder struct {
	mu    sync.Mutex
	order []string
	bases map[string]*neededBaseSet
}

type neededBaseSet struct {
	questions []conflicts.Question
	seenQ     map[conflicts.Question]bool
	pairs     []conflicts.ForwardMergePair
	seenP     map[conflicts.ForwardMergePair]bool
}

func newNeededBuilder() *neededBuilder {
	return &neededBuilder{bases: map[string]*neededBaseSet{}}
}

func (b *neededBuilder) base(sha string) *neededBaseSet {
	set, ok := b.bases[sha]
	if !ok {
		set = &neededBaseSet{seenQ: map[conflicts.Question]bool{}, seenP: map[conflicts.ForwardMergePair]bool{}}
		b.bases[sha] = set
		b.order = append(b.order, sha)
	}
	return set
}

func (b *neededBuilder) question(base string, q conflicts.Question) {
	b.mu.Lock()
	defer b.mu.Unlock()
	set := b.base(base)
	if !set.seenQ[q] {
		set.seenQ[q] = true
		set.questions = append(set.questions, q)
	}
}

func (b *neededBuilder) pair(base string, pair conflicts.ForwardMergePair) {
	b.mu.Lock()
	defer b.mu.Unlock()
	set := b.base(base)
	if !set.seenP[pair] {
		set.seenP[pair] = true
		set.pairs = append(set.pairs, pair)
	}
}

// build is the Needed of repo: each base in first-seen order with its questions and pairs. Every
// base holds at least one, since only question and pair add a base.
func (b *neededBuilder) build(repo string) *Needed {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := &Needed{Repo: repo}
	for _, base := range b.order {
		set := b.bases[base]
		out.Bases = append(out.Bases, NeededBase{
			Base:      base,
			Questions: slices.Clone(set.questions),
			Pairs:     slices.Clone(set.pairs),
		})
	}
	return out
}
