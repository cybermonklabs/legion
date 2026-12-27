package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const PassInterval = 5 * time.Second

type RepositoryResolver func(context.Context, PullRequest) ([]PullRequest, error)

type Reader struct {
	Bucket      func() (Bucket, error)
	GitHub      GitHub
	Now         func() time.Time
	Log         *slog.Logger
	NewResolver func() RepositoryResolver
	tokens      processTokens
}

func (r *Reader) Pass(ctx context.Context) time.Time {
	now := r.now()
	next := now.Add(PassInterval)
	b, err := r.Bucket()
	if err != nil {
		r.log().Info("merge state pass skipped: the bucket is not bound", slog.String("error", err.Error()))
		return next
	}
	recs, err := records(ctx, b, AllKeys, r.log())
	if err != nil {
		r.log().Warn("merge state pass could not list the records", slog.String("error", err.Error()))
		return next
	}
	scope := r.tokens.begin(recs)
	if r.NewResolver != nil {
		var resolve RepositoryResolver
		for _, topic := range scope.freshFirst(recs) {
			if !topic.Due(r.now()) {
				continue
			}
			if resolve == nil {
				resolve = r.NewResolver()
			}
			r.resolveTopic(ctx, b, scope, resolve, topic)
		}
	}
	for _, chunk := range dueChunks(recs, now) {
		if err := r.readChunk(ctx, b, scope, chunk); err != nil {
			r.log().Warn("merge state read failed", slog.String("repo", chunk[0].Owner+"/"+chunk[0].Repo), slog.String("error", err.Error()))
		}
	}
	return next
}

// processTokens is what this process knows of its own installation tokens, which no other Dispatch
// process shares: the pass at which it first saw each record's InstallSeq, and the last pass in
// which a call of it minted an owner's token, or dropped it, after an installation event. A
// record's TokenSeq says that a call of some process held a token minted after the event, but a
// call reads with its own process's token, so this process also mints once after it first sees
// the event.
type processTokens struct {
	mu     sync.Mutex
	pass   uint64
	seen   map[string]seenInstall
	minted map[string]uint64
}

type seenInstall struct{ seq, pass uint64 }

// passScope is what one pass knows about installation tokens: the InstallSeq of each record when
// the pass read the records. A claim whose event the pass saw shares the token a call of the pass
// minted after that event; a claim whose event came later mints its own.
type passScope struct {
	tokens *processTokens
	pass   uint64
	seen   map[string]uint64
}

type claimed struct {
	key   string
	claim Claim
	need  bool
}

func (t *processTokens) begin(recs []Record) *passScope {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pass++
	if t.minted == nil {
		t.minted = map[string]uint64{}
	}
	seen := make(map[string]seenInstall, len(recs))
	scope := &passScope{tokens: t, pass: t.pass, seen: make(map[string]uint64, len(recs))}
	for _, rec := range recs {
		key := Key(rec.PullRequest)
		scope.seen[key] = rec.InstallSeq
		if first, ok := t.seen[key]; ok && first.seq == rec.InstallSeq {
			seen[key] = first
		} else {
			seen[key] = seenInstall{seq: rec.InstallSeq, pass: t.pass}
		}
	}
	t.seen = seen
	return scope
}

func ownerKey(owner string) string {
	return strings.ToLower(contracts.SanitizeSubjectSegment(owner))
}

// needs reports whether a call for a record must read with a token minted after its installation
// event: no call of any process held one (need), or this process has minted none since it first
// saw the event. The caller holds t.mu.
func (s *passScope) needs(key, owner string, installSeq uint64, need bool) bool {
	return need || installSeq > 0 && s.tokens.minted[ownerKey(owner)] < s.tokens.seen[key].pass
}

// call returns the context a GitHub call for claims on owner's installation runs under, and a
// function that, called once the call returns, reports whether the call held a token minted after
// each claim's installation event.
func (s *passScope) call(ctx context.Context, owner string, claims ...claimed) (context.Context, func() bool) {
	key := ownerKey(owner)
	t := s.tokens
	t.mu.Lock()
	mintedInPass := t.minted[key] == s.pass
	force, uncached := false, false
	for _, c := range claims {
		switch {
		case !s.needs(c.key, owner, c.claim.InstallSeq, c.need):
		case c.claim.InstallSeq > s.seen[c.key]:
			force, uncached = true, true
		case !mintedInPass:
			force = true
		}
	}
	t.mu.Unlock()
	if !force {
		return ctx, func() bool { return mintedInPass }
	}
	call, state := withFreshToken(ctx, uncached)
	return call, func() bool {
		if state.minted {
			t.mu.Lock()
			t.minted[key] = s.pass
			for _, c := range claims {
				if c.claim.InstallSeq > t.seen[c.key].seq {
					t.seen[c.key] = seenInstall{seq: c.claim.InstallSeq, pass: s.pass}
				}
			}
			t.mu.Unlock()
		}
		return state.minted
	}
}

// served records that a record written at installSeq by the resolution of topic, under that
// topic's claim, is served by the token the resolution's call held, as the topic is.
func (s *passScope) served(record, topic string, installSeq uint64) {
	t := s.tokens
	t.mu.Lock()
	defer t.mu.Unlock()
	first := t.seen[topic]
	if first.seq != installSeq {
		first = seenInstall{seq: installSeq, pass: s.pass}
	}
	t.seen[record] = first
}

func (s *passScope) freshFirst(recs []Record) []Record {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	var topics []Record
	var needs []bool
	for _, rec := range recs {
		if rec.TopicOnly && validNumber(rec.Number) {
			topics = append(topics, rec)
			needs = append(needs, s.needs(Key(rec.PullRequest), rec.Owner, rec.InstallSeq, rec.needsFreshToken()))
		}
	}
	var first, rest []Record
	for i, topic := range topics {
		if needs[i] {
			first = append(first, topic)
		} else {
			rest = append(rest, topic)
		}
	}
	return append(first, rest...)
}

func (r *Reader) resolveTopic(ctx context.Context, b Bucket, scope *passScope, resolve RepositoryResolver, rec Record) {
	ctx, cancel := context.WithTimeout(ctx, ClaimWait-5*time.Second)
	defer cancel()
	current, taken, err := takeRecord(b, rec.PullRequest, r.now())
	if err != nil {
		r.log().Warn("merge state could not claim a topic", "repo", rec.Owner+"/"+rec.Repo, "error", err)
	}
	if !taken {
		return
	}
	rec = current
	claim := *rec.Claim
	need := rec.needsFreshToken()
	call, done := scope.call(ctx, rec.Owner, claimed{key: Key(rec.PullRequest), claim: claim, need: need})
	canonicals, err := resolve(call, rec.PullRequest)
	held := done()
	if err == nil && len(canonicals) == 0 {
		err = fmt.Errorf("%w: merge-state topic resolves to no canonical repositories", ErrNoInstalledRepository)
	}
	if err == nil {
		for _, canonical := range canonicals {
			canonical.TopicOnly = false
			var written Record
			written, _, err = update(b, canonical, true, func(current *Record) error {
				if !current.Merged {
					if current.Standing == nil {
						current.Owe("")
					}
					current.InterestUntil = max(current.InterestUntil, rec.InterestUntil)
					current.InstallationRetries = max(current.InstallationRetries, rec.InstallationRetries)
					// The repositories the listing found may be the ones the topic's event added, so a
					// read of them needs a token minted after that event, as the topic's call did.
					current.InstallSeq = max(current.InstallSeq, claim.InstallSeq)
					if held || !need {
						current.heldFreshToken(claim)
					}
					for _, session := range rec.Observed {
						if !slices.Contains(current.Observed, session) {
							current.Observed = append(current.Observed, session)
						}
					}
				}
				return nil
			})
			if err != nil {
				break
			}
			if written.InstallSeq == claim.InstallSeq {
				scope.served(Key(written.PullRequest), Key(rec.PullRequest), claim.InstallSeq)
			}
		}
	}
	if err != nil {
		r.log().Warn("merge state repository resolution failed", "repo", rec.Owner+"/"+rec.Repo, "error", err)
	}
	if err := settleTopic(b, rec.PullRequest, claim, held, r.now(), err); err != nil {
		r.log().Warn("merge state could not record a topic's resolution", "repo", rec.Owner+"/"+rec.Repo, "error", err)
	}
}

func dueChunks(recs []Record, now time.Time) [][]PullRequest {
	byRepo := map[[2]string][]PullRequest{}
	var repos [][2]string
	for _, rec := range recs {
		if !validNumber(rec.Number) || rec.TopicOnly || !rec.Due(now) {
			continue
		}
		repo := [2]string{rec.Owner, rec.Repo}
		if _, seen := byRepo[repo]; !seen {
			repos = append(repos, repo)
		}
		byRepo[repo] = append(byRepo[repo], rec.PullRequest)
	}
	var chunks [][]PullRequest
	for _, repo := range repos {
		prs := byRepo[repo]
		slices.SortFunc(prs, func(a, b PullRequest) int { return compareNumbers(a.Number, b.Number) })
		for len(prs) > 0 {
			n := min(QueryChunk, len(prs))
			chunks = append(chunks, prs[:n])
			prs = prs[n:]
		}
	}
	return chunks
}

func compareNumbers(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (r *Reader) readChunk(ctx context.Context, b Bucket, scope *passScope, chunk []PullRequest) error {
	ctx, cancel := context.WithTimeout(ctx, ClaimWait-5*time.Second)
	defer cancel()
	claims := map[string]Claim{}
	var numbers []string
	var taken []claimed
	for _, p := range chunk {
		claim, need, ok, err := take(b, p, r.now())
		if err != nil {
			return err
		}
		if ok {
			claims[p.Number] = claim
			numbers = append(numbers, p.Number)
			taken = append(taken, claimed{key: Key(p), claim: claim, need: need})
		}
	}
	if len(numbers) == 0 {
		return nil
	}
	if err := CheckNumbers(numbers); err != nil {
		return err
	}
	owner, repo := chunk[0].Owner, chunk[0].Repo
	if err := ctx.Err(); err != nil {
		return err
	}
	readCtx, done := scope.call(ctx, owner, taken...)
	answers, readErr := r.GitHub.MergeStates(readCtx, owner, repo, numbers)
	held := done()
	var errs []error
	if readErr != nil {
		errs = append(errs, readErr)
	}
	at := r.now()
	for _, n := range numbers {
		p := PullRequest{Owner: owner, Repo: repo, Number: n}
		a, ok := answers[n]
		if readErr != nil || !ok || a.NotFound {
			cause := readErr
			if cause == nil && a.NotFound {
				cause = fmt.Errorf("%w: %s/%s#%s", ErrNoPullRequest, owner, repo, n)
			}
			errs = append(errs, fail(b, p, claims[n], held, at, cause))
			continue
		}
		if _, err := apply(b, a, claims[n], held, at); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func take(b Bucket, p PullRequest, now time.Time) (Claim, bool, bool, error) {
	current, taken, err := takeRecord(b, p, now)
	if !taken {
		return Claim{}, false, false, err
	}
	return *current.Claim, current.needsFreshToken(), true, err
}

// takeRecord claims p's record if it is due and returns the record as claimed.
func takeRecord(b Bucket, p PullRequest, now time.Time) (Record, bool, error) {
	return update(b, p, false, func(r *Record) error {
		if !r.Due(now) {
			return ErrUnchanged
		}
		r.Take(now)
		return nil
	})
}

func apply(b Bucket, a Answer, claim Claim, held bool, now time.Time) (bool, error) {
	var decided bool
	a.Seq = claim.Seq
	_, _, err := update(b, a.PullRequest, false, func(r *Record) error {
		if !r.holds(claim) {
			return ErrUnchanged
		}
		if held {
			r.heldFreshToken(claim)
		}
		decided = r.Apply(a, now)
		return nil
	})
	return decided, err
}

func fail(b Bucket, p PullRequest, claim Claim, held bool, now time.Time, readErr error) error {
	_, _, err := update(b, p, false, func(r *Record) error {
		if !r.holds(claim) {
			return ErrUnchanged
		}
		if held {
			r.heldFreshToken(claim)
		}
		r.Fail(now, readErr)
		return nil
	})
	return err
}

func settleTopic(b Bucket, p PullRequest, claim Claim, held bool, now time.Time, resolveErr error) error {
	_, _, err := update(b, p, false, func(r *Record) error {
		if !r.holds(claim) {
			return ErrUnchanged
		}
		if held {
			r.heldFreshToken(claim)
		}
		if resolveErr != nil {
			r.Fail(now, resolveErr)
			return nil
		}
		r.Claim = nil
		if claim.Seq == r.OwedSeq {
			r.Resolved, r.InstallationRetries, r.AwaitsEvent = true, 0, ""
		}
		return nil
	})
	return err
}

func (r *Reader) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func (r *Reader) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}
