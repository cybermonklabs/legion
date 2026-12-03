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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
// answered Clean (a pair: ForwardMergeOnly false) and listed in Needed under its base. After the
// run, any missing conflict question or forward-merge pair that leaves Judge or Merges unchecked
// (including R4's pairs at the base before each merge) is added to Needed too.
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
	collectJudge(rec, res, collector)
	collectMerges(rec, collector)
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

// collectJudge adds to add every conflict question or forward-merge pair the record lacks that
// leaves a check of Judge(rec, res) unchecked.
func collectJudge(rec *Record, res *Result, add *neededBuilder) {
	moments := map[time.Time]*moment{}
	momentAt := func(at time.Time) *moment {
		key := at.UTC()
		m, ok := moments[key]
		if !ok {
			m = newMoment(rec, at)
			moments[key] = m
		}
		return m
	}
	for k := range res.Posts {
		post := &res.Posts[k]
		if post.Verdict == nil {
			continue
		}
		m := momentAt(post.At)
		for _, line := range post.Verdict.PullRequests {
			if line.Kind != mergewindow.Held && line.Kind != mergewindow.Free {
				continue
			}
			p := m.pull(line.Number)
			if p == nil || !p.open || p.s.Head != post.Head || p.stack != "" || p.s.Base != rec.DefaultBranch {
				continue
			}
			if line.Kind == mergewindow.Free {
				collectFree(rec, m, p, add)
				continue
			}
			collectHeld(rec, m, p, line, add)
			collectTop(rec, m, p, add)
		}
	}
}

func collectHeld(rec *Record, m *moment, p *pullFacts, line mergewindow.PullRequestVerdict, add *neededBuilder) {
	ranks, unread := m.judgedAt(p)
	for _, h := range line.Holders {
		var c cond
		if unread != "" {
			c.open = append(c.open, unread)
		}
		q := m.pull(h.Number)
		if q == nil || !q.open {
			continue
		}
		onMain, trunkUnread := m.landsOnMain(q)
		c.need(onMain, trunkUnread, "trunk")
		if q.stack != "" && onMain {
			c.open = append(c.open, q.stack)
		}
		c.need(q.ready, q.readyUnread, "ready")
		if unread == "" {
			above, rankUnread := aboveAny(q, ranks)
			c.need(above, rankUnread, "rank")
		}
		conflict, _, answerUnread := m.conflict(p.s.Head, q.s.Head)
		c.need(conflict, answerUnread, "conflict")
		if len(c.failed) > 0 || len(c.open) == 0 {
			continue
		}
		if unread != "" {
			addSharedHeadForwards(rec, m, p, add)
		}
		if q.readyUnread != "" {
			addMissingForwards(rec, m, q, add)
		}
		question := conflicts.Question{Head: p.s.Head, Protected: q.s.Head}
		if _, ok := rec.AnswerAt(m.base, question); !ok {
			add.question(m.base, question)
		}
	}
}

func collectTop(rec *Record, m *moment, p *pullFacts, add *neededBuilder) {
	switch {
	case p.readyUnread != "":
		addMissingForwards(rec, m, p, add)
		return
	case !p.ready || !p.rank.Known:
		return
	}
	var candidates []*pullFacts
	for _, q := range m.open() {
		if q.n == p.n {
			continue
		}
		onMain, trunkUnread := m.landsOnMain(q)
		above, rankUnread := aboveAny(q, []*pullFacts{p})
		if onMain && q.ready && above {
			return
		}
		if (onMain || trunkUnread != "") && (q.ready || q.readyUnread != "") && (above || rankUnread != "") {
			candidates = append(candidates, q)
		}
	}
	for _, q := range candidates {
		if q.readyUnread != "" {
			addMissingForwards(rec, m, q, add)
		}
	}
}

func collectFree(rec *Record, m *moment, p *pullFacts, add *neededBuilder) {
	ranks, unread := m.judgedAt(p)
	if unread != "" {
		addSharedHeadForwards(rec, m, p, add)
		return
	}
	var openRanks []*pullFacts
	for _, r := range ranks {
		holder, open := m.holderOf(p, r)
		switch {
		case holder != "":
		case len(open) > 0:
			openRanks = append(openRanks, r)
		default:
			return
		}
	}
	for _, r := range openRanks {
		for _, q := range m.open() {
			if q.s.Head == p.s.Head {
				continue
			}
			onMain, trunkUnread := m.landsOnMain(q)
			if !onMain && trunkUnread == "" || !q.ready && q.readyUnread == "" {
				continue
			}
			above, rankUnread := aboveAny(q, []*pullFacts{r})
			if q.stack != "" {
				above, rankUnread = false, firstOf(rankUnread, q.stack)
			}
			if !above && rankUnread == "" {
				continue
			}
			conflict, _, answerUnread := m.conflict(p.s.Head, q.s.Head)
			if !conflict && answerUnread == "" {
				continue
			}
			if firstOf(trunkUnread, q.readyUnread, rankUnread, answerUnread) == "" {
				continue
			}
			if q.readyUnread != "" {
				addMissingForwards(rec, m, q, add)
			}
			question := conflicts.Question{Head: p.s.Head, Protected: q.s.Head}
			if _, ok := rec.AnswerAt(m.base, question); !ok {
				add.question(m.base, question)
			}
		}
	}
}

// collectMerges adds to add every conflict question or forward-merge pair the record lacks that
// leaves a pair of Merges(rec, res) unchecked, including R4's pairs at the base before each merge.
func collectMerges(rec *Record, add *neededBuilder) {
	for i := range rec.Pulls {
		p := &rec.Pulls[i]
		for _, state := range p.States {
			if state.State != "merged" || state.At.Before(rec.From) || !state.At.Before(rec.To) {
				continue
			}
			before := state.At.Add(-time.Nanosecond)
			m := newMoment(rec, before)
			merged := m.pull(p.Number)
			if merged == nil || !merged.open || merged.s.Base != rec.DefaultBranch {
				continue
			}
			entered := state.At
			for _, stay := range p.Queue {
				if stay.Entered.Before(state.At) {
					entered = stay.Entered
				}
			}
			for _, r := range m.open() {
				if r.n == merged.n || r.s.Base != rec.DefaultBranch {
					continue
				}
				var c cond
				c.need(r.ready, r.readyUnread, "ready")
				above, rankUnread := aboveAny(r, []*pullFacts{merged})
				c.need(above, rankUnread, "rank")
				conflict, _, answerUnread := m.conflict(merged.s.Head, r.s.Head)
				c.need(conflict, answerUnread, "conflict")
				if len(c.failed) > 0 {
					continue
				}
				since, sinceUnread := readySince(rec, r.n, before, entered)
				c.need(!since.IsZero() && !since.After(entered), sinceUnread, "since")
				if len(c.failed) > 0 || len(c.open) == 0 {
					continue
				}
				if r.readyUnread != "" {
					addMissingForwards(rec, m, r, add)
				}
				question := conflicts.Question{Head: merged.s.Head, Protected: r.s.Head}
				if _, ok := rec.AnswerAt(m.base, question); !ok {
					add.question(m.base, question)
				}
				if sinceUnread != "" {
					collectReadySinceForwards(rec, r.n, before, entered, add)
				}
			}
		}
	}
}

// collectReadySinceForwards walks readinessChanges(rec, n, before) back to entered and adds any
// missing forward-merge pairs that leave pull request n's readiness unread along the span.
func collectReadySinceForwards(rec *Record, n int, before, entered time.Time, add *neededBuilder) {
	var since time.Time
	for _, at := range readinessChanges(rec, n, before) {
		rm := newMoment(rec, at)
		f := rm.pull(n)
		switch {
		case f == nil || !f.open || !f.ready && f.readyUnread == "":
			return
		case f.readyUnread != "":
			if !since.IsZero() && !since.After(entered) {
				return
			}
			addMissingForwards(rec, rm, f, add)
		}
		since = at
	}
}

// addSharedHeadForwards adds missing forward-merge pairs for any subject sharing p's head at m.
func addSharedHeadForwards(rec *Record, m *moment, p *pullFacts, add *neededBuilder) {
	for _, q := range m.open() {
		onMain, trunkUnread := m.landsOnMain(q)
		if q.s.Head == p.s.Head && q.subject && (onMain || trunkUnread != "") && q.readyUnread != "" {
			addMissingForwards(rec, m, q, add)
		}
	}
}

// addMissingForwards adds any forward-merge pair that f's approvalReadiness at m lacked in rec.
func addMissingForwards(rec *Record, m *moment, f *pullFacts, add *neededBuilder) {
	if f == nil || !f.open || f.ready || f.readyUnread == "" || f.approved != "" || f.s.Draft {
		return
	}
	if f.s.Queued && f.queueUnread == "" {
		return
	}
	byPull := func(u Unread) bool { return u.Pull == f.n }
	if m.unreadOf(UnreadState, byPull) != "" || m.unreadOf(UnreadReviews, byPull) != "" {
		return
	}
	var approvals []string
	for _, v := range f.s.Reviews {
		if v.WriteAccess && v.State == "APPROVED" {
			approvals = append(approvals, v.Commit)
		}
	}
	if slices.Contains(approvals, f.s.Head) {
		return
	}
	for _, commit := range approvals {
		pair := conflicts.ForwardMergePair{From: commit, To: f.s.Head}
		if _, ok := rec.ForwardMergeAt(m.base, pair); !ok {
			add.pair(m.base, pair)
		}
	}
}
