package mergestate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

const (
	// PassInterval is how old a listing of the records may be, and the longest wait between passes,
	// for a reader that no write wakes.
	PassInterval = 5 * time.Second
	// QuerySpacing is the least time between the starts of two queries of one installation: at most
	// 901 in any hour.
	QuerySpacing = 4 * time.Second
	// QueryTimeout bounds one request to GitHub, which ends each query itself after 10 seconds. With
	// a rest as long as the query, one installation's queries take at most 35 seconds of any 60.
	QueryTimeout = 10 * time.Second

	readTimeout   = ClaimWait - 5*time.Second
	claimTimeout  = readTimeout - 2*QueryTimeout
	lookupTimeout = 10 * time.Second
	probeAfter    = 3
	aloneDoubles  = 4
	failedTurn    = 30 * time.Second
)

// RepositoryResolver answers the repositories that a topic's name can stand for.
type RepositoryResolver func(context.Context, PullRequest) ([]PullRequest, error)

// Reader asks GitHub for the pull requests whose records owe a read. One process calls Pass at a
// time (Run), or two would each ask at the full pace. What the unexported fields remember may be
// lost: the records are the only queue. Those fields are Pass's alone, but for resolveLost, which is
// ResolveTopics's alone, so ResolveTopics can run beside it.
//
// Installation answers the App installation that covers a repository, and ErrNoInstalledRepository
// where none does.
//
// Wake answers a channel closed when the bucket has new work or a watch attaches. The reader
// also wakes at the next deadline in its records. A nil Wake keeps PassInterval for direct callers.
type Reader struct {
	Bucket       func() (Bucket, error)
	GitHub       GitHub
	Now          func() time.Time
	Log          *slog.Logger
	NewResolver  func() RepositoryResolver
	Installation func(ctx context.Context, owner, repo string) (int64, error)
	Wake         func() <-chan struct{}

	start    time.Time
	until    func() time.Time
	recs     []Record
	listed   time.Time
	of       map[repository]int64
	known    map[repository]int64
	rest     map[int64]time.Time
	streak   map[int64]int
	down     map[int64]int
	tried    map[PullRequest]try
	failures failures
	counts   readTally
	woke     bool

	resolveLost int
}

type try struct {
	at    time.Time
	next  time.Time
	most  int
	alone int
}

func (t try) failed() bool { return t.most > 0 || t.alone > 0 || !t.next.IsZero() }

// Pass sends at most one query and returns the next deadline, or the zero time if it awaits a write.
func (r *Reader) Pass(ctx context.Context) time.Time {
	next, found := r.pass(ctx)
	r.failures.count(found, r.now())
	return next
}

func (r *Reader) pass(ctx context.Context) (next time.Time, found health) {
	now := r.now()
	soon := now.Add(PassInterval)
	if r.tried == nil {
		r.tried, r.rest, r.streak = map[PullRequest]try{}, map[int64]time.Time{}, map[int64]int{}
		r.known, r.down = map[repository]int64{}, map[int64]int{}
	}
	b, err := r.Bucket()
	if err != nil {
		r.log().Info("merge state pass skipped: the bucket is not bound", slog.String("error", err.Error()))
		return soon, bucketLost
	}
	pulls, rested := r.pick(now)
	if len(pulls) == 0 && rested.IsZero() || now.Sub(r.listed) >= PassInterval {
		// arch: receives id=listener-dispatch-merge-state at="Dispatch server"
		recs, err := records(ctx, b, pullKeys, r.log())
		if err != nil {
			r.log().Warn("merge state pass could not list the records", slog.String("error", err.Error()))
			return soon, bucketLost
		}
		if r.Wake != nil && (r.listed.IsZero() || len(recs) == 0) {
			r.logEnumeration("pull requests", recs, now)
		}
		r.recs, r.listed = recs, now
		r.forget()
		r.sort()
		if !slices.ContainsFunc(r.recs, func(rec Record) bool { return readable(&rec, now) }) {
			idle := well
			if slices.ContainsFunc(r.recs, Record.parked) {
				idle = unclear
			}
			return r.idle(now, time.Time{}), idle
		}
		found = r.findInstallations(ctx, b, now)
		pulls, rested = r.pick(now)
	}
	if len(pulls) == 0 {
		return r.idle(now, rested), found
	}
	if r.until != nil && r.now().Add(readTimeout).After(r.until()) {
		return r.now().Add(time.Second), found
	}
	r.recs = slices.DeleteFunc(r.recs, func(rec Record) bool { return slices.Contains(pulls, rec.PullRequest) })
	reading, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	q, err := r.claim(reading, b, pulls)
	if err != nil {
		r.log().Warn("merge state claim not written", slog.String("error", err.Error()))
		r.recs, r.listed = nil, time.Time{}
		return soon, max(found, bucketLost)
	}
	if len(q.pulls) > 0 {
		if err := r.ask(reading, b, &q); err != nil {
			r.log().Warn("merge state read failed", slog.String("owner", pulls[0].Owner), slog.Int("pulls", len(q.pulls)), slog.String("error", err.Error()))
		}
		switch q.result {
		case answered:
			found = well
		case notSent, failed:
			found = gitHubLost
		}
		if q.recovered {
			r.wakeParked(ctx, b, r.of[q.pulls[0].repository()])
		}
	}
	return r.now(), found
}

func (r *Reader) idle(now, rested time.Time) time.Time {
	next := rested
	if r.Wake == nil {
		return earlierDeadline(next, now.Add(PassInterval))
	}
	for i := range r.recs {
		rec := &r.recs[i]
		at, ok := rec.dueAt(now)
		if !validNumber(rec.Number) || !ok {
			continue
		}
		at = later(at, r.tried[rec.PullRequest].next)
		if in := r.of[rec.repository()]; in != 0 {
			at = later(at, later(r.rest[in], r.start))
		} else if !at.After(now) {
			at = now.Add(PassInterval)
		}
		next = earlierDeadline(next, at)
	}
	return next
}

func earlierDeadline(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

func (r *Reader) logEnumeration(kind string, recs []Record, now time.Time) {
	due := 0
	for i := range recs {
		if readable(&recs[i], now) {
			due++
		}
	}
	result := "enumerated"
	if len(recs) == 0 {
		result = "UNKNOWN"
	}
	r.log().Info("merge state records enumerated", slog.String("kind", kind),
		slog.Int("records", len(recs)), slog.Int("due", due), slog.String("result", result))
}

func (r *Reader) pick(now time.Time) (pulls []PullRequest, rested time.Time) {
	var installation int64
	var firstRested time.Time
	for i := range r.recs {
		in := r.of[r.recs[i].repository()]
		if in == 0 || !r.askable(&r.recs[i], now) {
			continue
		}
		rest := later(r.rest[in], r.start)
		if now.Before(rest) {
			if rested.IsZero() || rest.Before(rested) {
				rested = rest
			}
			continue
		}
		if installation == 0 || rest.Before(firstRested) {
			installation, firstRested = in, rest
		}
	}
	if installation == 0 {
		return nil, rested
	}
	due := r.inTurn(installation, now)
	most := r.tried[due[0].PullRequest].most
	size := cmp.Or(most, QueryChunk)
	if r.streak[installation] >= probeAfter {
		size = 1
	}
	for _, rec := range due {
		if len(pulls) == size {
			break
		}
		if r.tried[rec.PullRequest].most == most {
			pulls = append(pulls, rec.PullRequest)
		}
	}
	return pulls, time.Time{}
}

func (r *Reader) inTurn(installation int64, now time.Time) []*Record {
	var due []*Record
	overdue := false
	for i := range r.recs {
		rec := &r.recs[i]
		if r.of[rec.repository()] != installation || !r.askable(rec, now) {
			continue
		}
		due = append(due, rec)
		last := r.tried[rec.PullRequest]
		overdue = overdue || last.failed() && !now.Before(later(last.at, last.next).Add(failedTurn))
	}
	if overdue && r.streak[installation] == 0 {
		return due
	}
	place := func(rec *Record) int {
		if rec.Unknown > 0 && settleStep(rec.Unknown) < LadderWait && !r.tried[rec.PullRequest].failed() {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(due, func(a, b *Record) int { return place(a) - place(b) })
	return due
}

func readable(rec *Record, now time.Time) bool {
	return validNumber(rec.Number) && rec.Due(now)
}

func (r *Reader) askable(rec *Record, now time.Time) bool {
	return readable(rec, now) && !now.Before(r.tried[rec.PullRequest].next)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (r *Reader) forget() {
	kept := make(map[PullRequest]try, len(r.tried))
	for i := range r.recs {
		if last, ok := r.tried[r.recs[i].PullRequest]; ok {
			kept[r.recs[i].PullRequest] = last
		}
	}
	r.tried = kept
}

func (r *Reader) sort() {
	type place struct {
		rec   *Record
		asked time.Time
	}
	places := make([]place, len(r.recs))
	for i := range r.recs {
		places[i] = place{&r.recs[i], r.tried[r.recs[i].PullRequest].at}
	}
	slices.SortFunc(places, func(a, b place) int {
		return cmp.Or(a.asked.Compare(b.asked), strings.Compare(a.rec.Owner, b.rec.Owner), strings.Compare(a.rec.Repo, b.rec.Repo),
			cmp.Compare(len(a.rec.Number), len(b.rec.Number)), strings.Compare(a.rec.Number, b.rec.Number))
	})
	sorted := make([]Record, len(places))
	for i := range places {
		sorted[i] = *places[i].rec
	}
	r.recs = sorted
}

func (r *Reader) findInstallations(ctx context.Context, b Bucket, now time.Time) (found health) {
	r.of = map[repository]int64{}
	began := r.now()
	for i := range r.recs {
		rec := &r.recs[i]
		if _, known := r.of[rec.repository()]; known || !r.askable(rec, now) {
			continue
		}
		if ctx.Err() != nil || r.now().Sub(began) >= lookupTimeout {
			break
		}
		id, err := r.Installation(ctx, rec.Owner, rec.Repo)
		if err == nil {
			r.of[rec.repository()], r.known[rec.repository()] = id, id
			continue
		}
		r.of[rec.repository()] = 0
		r.log().Warn("merge state installation lookup failed", slog.String("repo", rec.Owner+"/"+rec.Repo), slog.String("error", err.Error()))
		var held *HeldError
		if !errors.Is(err, ErrNoInstalledRepository) && !errors.As(err, &held) {
			found = gitHubLost
		}
		if err := r.failLookup(ctx, b, r.recs[i:], rec.repository(), err, now); err != nil {
			found = max(found, bucketLost)
			r.log().Warn("merge state lookup failure not written", slog.String("repo", rec.Owner+"/"+rec.Repo), slog.String("error", err.Error()))
		}
	}
	return found
}

func (r *Reader) failLookup(ctx context.Context, b Bucket, recs []Record, of repository, cause error, now time.Time) error {
	notInstalled := errors.Is(cause, ErrNoInstalledRepository)
	var held *HeldError
	missed := !notInstalled && !errors.As(cause, &held)
	for i := range recs {
		if ctx.Err() != nil {
			return nil
		}
		p := recs[i].PullRequest
		if recs[i].repository() != of || !r.askable(&recs[i], now) {
			continue
		}
		last := r.tried[p]
		last.at = r.now()
		if !notInstalled {
			last.next = last.at.Add(LadderWait)
		}
		r.tried[p] = last
		if !notInstalled && !missed {
			continue
		}
		t := r.now()
		kept, _, err := update(b, p, false, func(rec *Record) error {
			if !rec.Due(now) {
				return ErrUnchanged
			}
			if missed {
				rec.miss(t, rec.OwedSeq)
				rec.keepWake(now, t)
				return nil
			}
			rec.unresolved(t)
			return nil
		})
		if err != nil {
			return err
		}
		r.logPark(kept, t, cause)
	}
	return nil
}

func (r *Reader) claim(ctx context.Context, b Bucket, pulls []PullRequest) (query, error) {
	q := query{claims: make(map[PullRequest]Claim, len(pulls)), began: r.now()}
	for _, p := range pulls {
		if len(q.pulls) > 0 && (ctx.Err() != nil || r.now().Sub(q.began) >= claimTimeout) {
			break
		}
		claim, ok, err := take(b, p, r.now())
		if err != nil {
			return query{}, err
		}
		if ok {
			q.claims[p] = claim
			q.pulls = append(q.pulls, p)
		}
	}
	return q, nil
}

func (r *Reader) ask(ctx context.Context, b Bucket, q *query) error {
	installation := r.of[q.pulls[0].repository()]
	q.probe = r.streak[installation] >= probeAfter
	q.read, q.err = r.GitHub.MergeStates(ctx, installation, q.pulls)
	q.ended, q.result = r.now(), resultOf(q.read, q.err)
	r.settle(installation, q)
	r.counts.add(r.log(), q)

	var unanswered, lost error
	written := 0
	for _, p := range q.pulls {
		change, err := r.outcome(p, q)
		unanswered = cmp.Or(unanswered, err)
		if lost != nil {
			continue
		}
		kept, werr := settleClaim(b, p, q.claims[p], change)
		if werr != nil {
			lost = werr
			continue
		}
		written++
		r.logPark(kept, q.ended, cmp.Or(err, q.err))
		if kept.OwedSeq != q.claims[p].Seq {
			last := r.tried[p]
			last.next = time.Time{}
			r.tried[p] = last
		}
	}
	if lost != nil {
		lost = fmt.Errorf("%d of %d records not written: %w", len(q.pulls)-written, len(q.pulls), lost)
	}
	return errors.Join(q.err, unanswered, lost)
}

type query struct {
	pulls        []PullRequest
	claims       map[PullRequest]Claim
	began, ended time.Time
	probe        bool
	read         Read
	err          error
	result       result
	recovered    bool
}

type result int

const (
	answered result = iota
	held
	notInstalled
	notSent
	failed
)

func resultOf(read Read, err error) result {
	var limited *HeldError
	switch {
	case err == nil:
		return answered
	case errors.As(err, &limited):
		return held
	case errors.Is(err, ErrNoInstalledRepository):
		return notInstalled
	case !read.Sent:
		return notSent
	}
	return failed
}

func (r *Reader) settle(installation int64, q *query) {
	rest := later(q.ended.Add(QuerySpacing-q.read.Took), q.ended.Add(q.read.Took))
	switch q.result {
	case answered:
		q.recovered = r.down[installation] >= probeAfter
		r.streak[installation] = 0
		delete(r.down, installation)
	case held:
		var limited *HeldError
		errors.As(q.err, &limited)
		rest = later(rest, q.ended.Add(limited.Wait))
	case notSent:
		rest = q.ended.Add(LadderWait)
		r.down[installation]++
	case failed:
		r.streak[installation]++
		r.down[installation]++
	}
	r.rest[installation] = rest
}

func (r *Reader) outcome(p PullRequest, q *query) (change func(*Record), unanswered error) {
	last := r.tried[p]
	last.at, last.next = q.began, time.Time{}
	seq := q.claims[p].Seq
	change = (*Record).GiveBack
	missed := func(rec *Record) {
		rec.GiveBack()
		rec.miss(q.ended, seq)
		rec.keepWake(q.began, q.ended)
	}
	switch {
	case q.result == answered:
		last.most, last.alone = 0, 0
		answer, ok := q.read.Answers[p]
		if ok && answer.Err == nil {
			answer.Seq = seq
			change = func(rec *Record) {
				rec.Apply(answer, q.ended)
				rec.keepWake(q.began, q.ended)
			}
			break
		}
		unanswered = answer.Err
		change = func(rec *Record) {
			rec.Fail(q.ended, LadderWait)
			rec.miss(q.ended, seq)
			rec.keepWake(q.began, q.ended)
		}
	case q.result == notInstalled && p.repository() == q.pulls[0].repository():
		last.most, last.alone = 0, 0
		change = func(rec *Record) { rec.unresolved(q.ended) }
	case q.result == failed && len(q.pulls) > 1:
		last.most = (len(q.pulls) + 1) / 2
	case q.result == failed:
		last.next = q.ended.Add(LadderWait << min(last.alone, aloneDoubles))
		last.alone++
		if !q.probe {
			last.most = 1
		}
		change = missed
	case q.result == notSent:
		change = missed
	}
	r.tried[p] = last
	return change, unanswered
}

func take(b Bucket, p PullRequest, now time.Time) (Claim, bool, error) {
	var claim Claim
	_, taken, err := update(b, p, false, func(r *Record) error {
		if !r.Due(now) {
			return ErrUnchanged
		}
		claim = r.Take(now)
		return nil
	})
	return claim, taken, err
}

func settleClaim(b Bucket, p PullRequest, claim Claim, change func(*Record)) (Record, error) {
	kept, _, err := update(b, p, false, func(r *Record) error {
		if r.Claim == nil || *r.Claim != claim {
			return ErrUnchanged
		}
		change(r)
		return nil
	})
	return kept, err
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
