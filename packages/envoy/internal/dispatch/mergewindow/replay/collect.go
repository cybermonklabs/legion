package replay

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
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
		if err := sha(field+".Base", b.Base); err != nil {
			return err
		}
		if earlier, seen := bases[b.Base]; seen {
			return fmt.Errorf("needed %s.Base repeats the base of Bases[%d]", field, earlier)
		}
		bases[b.Base] = i
		for k, q := range b.Questions {
			qField := fmt.Sprintf("%s.Questions[%d]", field, k)
			if q.Below != "" {
				if err := sha(qField+".Below", q.Below); err != nil {
					return err
				}
			}
			if err := sha(qField+".Head", q.Head); err != nil {
				return err
			}
			if err := sha(qField+".Protected", q.Protected); err != nil {
				return err
			}
		}
		for k, p := range b.Pairs {
			pField := fmt.Sprintf("%s.Pairs[%d]", field, k)
			if err := sha(pField+".From", p.From); err != nil {
				return err
			}
			if err := sha(pField+".To", p.To); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadNeeded reads the Needed at path, gunzipping it where the name ends in .gz, and validates it.
func ReadNeeded(path string) (*Needed, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var reader io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		unzipped, err := gzip.NewReader(file)
		if err != nil {
			return nil, fmt.Errorf("read needed %s: %w", path, err)
		}
		defer unzipped.Close()
		reader = unzipped
	}
	n, err := DecodeNeeded(reader)
	if err != nil {
		return nil, fmt.Errorf("read needed %s: %w", path, err)
	}
	return n, nil
}

// DecodeNeeded decodes one Needed from r and validates it.
func DecodeNeeded(r io.Reader) (*Needed, error) {
	n := &Needed{}
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(n); err != nil {
		return nil, err
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return n, nil
}

// WriteNeeded writes n to path as JSON, gzipped where the name ends in .gz.
func WriteNeeded(path string, n *Needed) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if !strings.HasSuffix(path, ".gz") {
		return EncodeNeeded(file, n)
	}
	zipped := gzip.NewWriter(file)
	if err := EncodeNeeded(zipped, n); err != nil {
		return err
	}
	return zipped.Close()
}

// EncodeNeeded encodes n to w as JSON.
func EncodeNeeded(w io.Writer, n *Needed) error {
	return json.NewEncoder(w).Encode(n)
}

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
	cleanOf := func(q conflicts.Question) conflicts.Answer {
		return conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
	}
	miss := &workerMiss{
		conflict: func(base string, q conflicts.Question) conflicts.Answer {
			collector.question(base, q)
			return cleanOf(q)
		},
		forwardMerge: func(base string, pair conflicts.ForwardMergePair) conflicts.ForwardMergeAnswer {
			collector.pair(base, pair)
			return conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: false}
		},
		judgeConflict: func(_ string, q conflicts.Question) (conflicts.Answer, bool) {
			return cleanOf(q), true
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

func (b *neededBuilder) build(repo string) *Needed {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := &Needed{Repo: repo}
	for _, base := range b.order {
		set := b.bases[base]
		if len(set.questions) == 0 && len(set.pairs) == 0 {
			continue
		}
		out.Bases = append(out.Bases, NeededBase{
			Base:      base,
			Questions: slices.Clone(set.questions),
			Pairs:     slices.Clone(set.pairs),
		})
	}
	return out
}
