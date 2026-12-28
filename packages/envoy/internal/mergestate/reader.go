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

// Reader is Dispatch's merge-state reader: each Pass claims the due records and reads them from
// GitHub. A call reads with an installation token minted after the record's last installation event
// while no call for the record has held one (Record.TokenSeq below Record.InstallSeq), and also
// while this process has not minted that installation's token since it first saw the event, since
// each Dispatch process holds its own token. A topic is such an event the first time a process sees
// it: its resolution decides that no installation holds the repository, and a repository added
// before the subscription woke no record. A resolution is in turn an event of each pull request
// record it writes, which the resolving process's listing token covers. The claims whose event a
// pass saw when it listed the records share the first token a call of the pass minted for the
// installation; a claim whose event came later mints its own.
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

type processTokens struct {
	mu     sync.Mutex
	pass   uint64
	seen   map[string]seenInstall
	minted map[string]uint64
}

type seenInstall struct{ seq, pass uint64 }

type passScope struct {
	tokens *processTokens
	pass   uint64
	seen   map[string]uint64
	// resolved is the InstallSeq this pass's own topic resolutions wrote to each record, which a
	// later topic of the pass that resolves to the same record does not take for a newer event.
	resolved map[string]uint64
}

type claimed struct {
	key   string
	claim Claim
	need  bool
	topic bool
}

func (t *processTokens) begin(recs []Record) *passScope {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pass++
	if t.minted == nil {
		t.minted = map[string]uint64{}
	}
	seen := make(map[string]seenInstall, len(recs))
	scope := &passScope{tokens: t, pass: t.pass, seen: make(map[string]uint64, len(recs)), resolved: map[string]uint64{}}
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

// needs reports whether claim c's call must read with a token this process minted after the event the
// claim saw. The process covers the event only when it has known that very InstallSeq since a pass in
// which or after which it minted: an InstallSeq it has not known may have come after every token it
// holds.
func (s *passScope) needs(c claimed, owner string) bool {
	if c.need {
		return true
	}
	if !c.topic && c.claim.InstallSeq == 0 {
		return false
	}
	first, ok := s.tokens.seen[c.key]
	return !ok || first.seq != c.claim.InstallSeq || s.tokens.minted[ownerKey(owner)] < first.pass
}

// covers reports whether this process's token may read the record at key at InstallSeq seq: the
// process minted it after it first saw that InstallSeq (the opposite of needs for such a claim).
func (s *passScope) covers(key, owner string, seq uint64) bool {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	return !s.needs(claimed{key: key, claim: Claim{InstallSeq: seq}}, owner)
}

func (s *passScope) call(ctx context.Context, owner string, claims ...claimed) (context.Context, func() bool) {
	key := ownerKey(owner)
	t := s.tokens
	t.mu.Lock()
	mintedInPass := t.minted[key] == s.pass
	force, uncached := false, false
	for _, c := range claims {
		switch {
		case !s.needs(c, owner):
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

// served records that this process's token covers the generation recordSeq that its resolution of a
// topic at topicSeq wrote into a pull request's record: the process listed with a token minted since
// it first saw the topic's event, so a read of that record needs no other.
func (s *passScope) served(record, topic string, topicSeq, recordSeq uint64) {
	t := s.tokens
	t.mu.Lock()
	defer t.mu.Unlock()
	pass := s.pass
	if first := t.seen[topic]; first.seq == topicSeq {
		pass = first.pass
	}
	t.seen[record] = seenInstall{seq: recordSeq, pass: pass}
}

func (s *passScope) freshFirst(recs []Record) []Record {
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	var first, rest []Record
	for _, rec := range recs {
		if !rec.TopicOnly || !validNumber(rec.Number) {
			continue
		}
		if s.needs(claimed{key: Key(rec.PullRequest), claim: Claim{InstallSeq: rec.InstallSeq}, need: rec.needsFreshToken(), topic: true}, rec.Owner) {
			first = append(first, rec)
		} else {
			rest = append(rest, rec)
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
	call, done := scope.call(ctx, rec.Owner, claimed{key: Key(rec.PullRequest), claim: claim, need: need, topic: true})
	name := rec.PullRequest
	if rec.ResolveAs != nil {
		name = *rec.ResolveAs
		name.TopicOnly = true
	}
	canonicals, err := resolve(call, name)
	held := done()
	if err == nil && len(canonicals) == 0 {
		err = fmt.Errorf("%w: merge-state topic resolves to no canonical repositories", ErrNoInstalledRepository)
	}
	if err == nil {
		for _, canonical := range canonicals {
			canonical.TopicOnly = false
			canonical = Canonical(canonical, nil)
			listed := scope.seen[Key(canonical)]
			var written Record
			var served, changed bool
			written, changed, err = update(b, canonical, true, func(current *Record) error {
				served = false
				// An installation event or a wake that reached the record after this pass listed
				// it may be newer than this listing: the event owes the topic again and the wake
				// owes the record its read, so this listing leaves the record's newer state, such
				// as a wait another worker stored, as it is.
				if current.InstallSeq != listed && current.InstallSeq != scope.resolved[Key(canonical)] {
					return ErrUnchanged
				}
				if !current.Merged {
					if current.Standing == nil {
						current.Owe("")
					}
					current.InterestUntil = max(current.InterestUntil, rec.InterestUntil)
					current.InstallationRetries = max(current.InstallationRetries, rec.InstallationRetries)
					// The listing's token sees the repository, so it covers the resolution. It
					// covers the record's earlier events when this pass minted it after listing
					// them, or when calls with tokens minted after them (TokenSeq) and this
					// process (covers) already have. An event since this pass listed the records
					// may have come after the mint, so the record keeps owing a newer token.
					covered := current.InstallSeq <= current.TokenSeq
					served = (held && current.InstallSeq == listed) || (covered && scope.covers(Key(canonical), canonical.Owner, current.InstallSeq))
					credited := served || covered
					// The record counts its own installation events, so the topic's count says
					// nothing about it. A token another process cached before the repository was
					// added may not see it, so the resolution is a new event of the record's own.
					current.InstallSeq = max(current.InstallSeq, current.TokenSeq) + 1
					if credited {
						current.TokenSeq = current.InstallSeq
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
			if changed {
				scope.resolved[Key(canonical)] = written.InstallSeq
			}
			if served && !written.Merged {
				scope.served(Key(written.PullRequest), Key(rec.PullRequest), claim.InstallSeq, written.InstallSeq)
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
