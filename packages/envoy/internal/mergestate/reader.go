package mergestate

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// PassInterval is how old a listing of the records may be, and the longest wait between passes.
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
)

// RepositoryResolver answers the repositories that a topic's name can stand for.
type RepositoryResolver func(context.Context, PullRequest) ([]PullRequest, error)

// Reader asks GitHub for the pull requests whose records owe a read. One process calls Pass at a
// time (Run), or two would each ask at the full pace. What the unexported fields remember may be
// lost: the records are the only queue.
//
// Installation answers the App installation that covers a repository, and ErrNoInstalledRepository
// where none does. A nil one takes one installation for each owner.
type Reader struct {
	Bucket       func() (Bucket, error)
	GitHub       GitHub
	Now          func() time.Time
	Log          *slog.Logger
	NewResolver  func() RepositoryResolver
	Installation func(ctx context.Context, owner, repo string) (int64, error)

	start  time.Time
	until  func() time.Time
	recs   []Record
	listed time.Time
	of     map[repository]string
	rest   map[string]time.Time
	streak map[string]int
	tried  map[PullRequest]try
	broken int
	counts readTally
}

type try struct {
	at    time.Time
	most  int
	alone int
}

// Pass sends at most one query, and answers when to call it again.
func (r *Reader) Pass(ctx context.Context) time.Time {
	now := r.now()
	soon := now.Add(PassInterval)
	if r.tried == nil {
		r.tried, r.rest, r.streak = map[PullRequest]try{}, map[string]time.Time{}, map[string]int{}
	}
	b, err := r.Bucket()
	if err != nil {
		r.broken++
		r.log().Info("merge state pass skipped: the bucket is not bound", slog.String("error", err.Error()))
		return soon
	}
	pulls, rested := r.pick(now)
	if len(pulls) == 0 && rested.IsZero() || now.Sub(r.listed) >= PassInterval {
		recs, err := records(ctx, b, AllKeys, r.log())
		if err != nil {
			r.broken++
			r.log().Warn("merge state pass could not list the records", slog.String("error", err.Error()))
			return soon
		}
		if tried, err := r.resolveTopics(ctx, b, recs); tried {
			r.recs, r.listed = nil, time.Time{}
			if err != nil {
				r.broken++
				r.log().Warn("merge state topic not written", slog.String("error", err.Error()))
				return soon
			}
			return r.now()
		}
		r.recs, r.listed = recs, now
		r.forget()
		r.sort()
		r.findInstallations(ctx, b, now)
		pulls, rested = r.pick(now)
	}
	if len(pulls) == 0 {
		if rested.IsZero() || rested.After(soon) {
			return soon
		}
		return rested
	}
	if r.until != nil && r.now().Add(readTimeout).After(r.until()) {
		return r.now().Add(time.Second)
	}
	r.recs = slices.DeleteFunc(r.recs, func(rec Record) bool { return slices.Contains(pulls, rec.PullRequest) })
	if claimed, err := r.read(ctx, b, pulls); err != nil {
		r.log().Warn("merge state read failed", slog.String("owner", pulls[0].Owner), slog.Int("pulls", len(pulls)), slog.String("error", err.Error()))
		if !claimed {
			r.broken++
			r.recs, r.listed = nil, time.Time{}
			return soon
		}
	}
	return r.now()
}

func (r *Reader) pick(now time.Time) (pulls []PullRequest, rested time.Time) {
	installation, first := "", -1
	var firstRested time.Time
	for i := range r.recs {
		in := r.of[r.recs[i].repository()]
		if in == "" || !readable(&r.recs[i], now) {
			continue
		}
		rest := later(r.rest[in], r.start)
		if now.Before(rest) {
			if rested.IsZero() || rest.Before(rested) {
				rested = rest
			}
			continue
		}
		if first < 0 || rest.Before(firstRested) {
			installation, first, firstRested = in, i, rest
		}
	}
	if first < 0 {
		return nil, rested
	}
	most := r.tried[r.recs[first].PullRequest].most
	size := cmp.Or(most, QueryChunk)
	if r.streak[installation] >= probeAfter {
		size = 1
	}
	for i := first; i < len(r.recs) && len(pulls) < size; i++ {
		rec := &r.recs[i]
		if r.of[rec.repository()] == installation && r.tried[rec.PullRequest].most == most && readable(rec, now) {
			pulls = append(pulls, rec.PullRequest)
		}
	}
	return pulls, time.Time{}
}

func readable(rec *Record, now time.Time) bool {
	return validNumber(rec.Number) && !rec.TopicOnly && rec.Due(now)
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
		rec       *Record
		computing bool
		asked     time.Time
	}
	places := make([]place, len(r.recs))
	for i := range r.recs {
		rec := &r.recs[i]
		last := r.tried[rec.PullRequest]
		failedSince := last.most > 0 || last.alone > 0
		computing := rec.Unknown > 0 && unknownWait(rec.Unknown) < LadderWait && !failedSince
		places[i] = place{rec, computing, last.at}
	}
	slices.SortFunc(places, func(a, b place) int {
		if a.computing != b.computing {
			if a.computing {
				return -1
			}
			return 1
		}
		return cmp.Or(a.asked.Compare(b.asked), strings.Compare(a.rec.Owner, b.rec.Owner), strings.Compare(a.rec.Repo, b.rec.Repo),
			cmp.Compare(len(a.rec.Number), len(b.rec.Number)), strings.Compare(a.rec.Number, b.rec.Number))
	})
	sorted := make([]Record, len(places))
	for i := range places {
		sorted[i] = *places[i].rec
	}
	r.recs = sorted
}

func (r *Reader) findInstallations(ctx context.Context, b Bucket, now time.Time) {
	r.of = map[repository]string{}
	began := r.now()
	broken := false
	for i := range r.recs {
		rec := &r.recs[i]
		if _, known := r.of[rec.repository()]; known || !readable(rec, now) {
			continue
		}
		if ctx.Err() != nil || r.now().Sub(began) >= lookupTimeout {
			break
		}
		if r.Installation == nil {
			r.of[rec.repository()] = strings.ToLower(rec.Owner)
			continue
		}
		id, err := r.Installation(ctx, rec.Owner, rec.Repo)
		if err == nil {
			r.of[rec.repository()] = strconv.FormatInt(id, 10)
			continue
		}
		r.of[rec.repository()] = ""
		r.log().Warn("merge state installation lookup failed", slog.String("repo", rec.Owner+"/"+rec.Repo), slog.String("error", err.Error()))
		var held *HeldError
		broken = broken || !errors.Is(err, ErrNoInstalledRepository) && !errors.As(err, &held)
		if err := r.failLookup(b, r.recs[i:], rec.repository(), err, now); err != nil {
			broken = true
			r.log().Warn("merge state lookup failure not written", slog.String("repo", rec.Owner+"/"+rec.Repo), slog.String("error", err.Error()))
		}
	}
	if broken {
		r.broken++
	}
}

func (r *Reader) failLookup(b Bucket, recs []Record, of repository, cause error, now time.Time) error {
	wait := LadderWait
	if errors.Is(cause, ErrNoInstalledRepository) {
		wait = UnresolvedWait
	}
	for i := range recs {
		p := recs[i].PullRequest
		if recs[i].repository() != of || !readable(&recs[i], now) {
			continue
		}
		last := r.tried[p]
		last.at = r.now()
		r.tried[p] = last
		_, _, err := update(b, p, false, func(rec *Record) error {
			if !rec.Due(now) {
				return ErrUnchanged
			}
			rec.Fail(r.now(), wait)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Reader) read(ctx context.Context, b Bucket, pulls []PullRequest) (claimed bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	began := r.now()
	claims := make(map[PullRequest]Claim, len(pulls))
	asked := make([]PullRequest, 0, len(pulls))
	for _, p := range pulls {
		if len(asked) > 0 && (ctx.Err() != nil || r.now().Sub(began) >= claimTimeout) {
			break
		}
		claim, ok, err := take(b, p, r.now())
		if err != nil {
			return false, err
		}
		if ok {
			claims[p] = claim
			asked = append(asked, p)
		}
	}
	if len(asked) == 0 {
		return true, nil
	}
	installation := r.of[asked[0].repository()]
	q := query{pulls: asked, claims: claims, began: began, probe: r.streak[installation] >= probeAfter}
	q.read, q.err = r.GitHub.MergeStates(ctx, asked)
	q.ended, q.result = r.now(), resultOf(q.read, q.err)
	r.settle(installation, q)
	r.counts.add(r.log(), q)

	var unanswered, lost error
	written := 0
	for _, p := range asked {
		change, err := r.outcome(p, q)
		unanswered = cmp.Or(unanswered, err)
		if lost != nil {
			continue
		}
		if lost = settleClaim(b, p, claims[p], change); lost == nil {
			written++
		}
	}
	if lost != nil {
		lost = fmt.Errorf("%d of %d records not written: %w", len(asked)-written, len(asked), lost)
	}
	return true, errors.Join(q.err, unanswered, lost)
}

type query struct {
	pulls        []PullRequest
	claims       map[PullRequest]Claim
	began, ended time.Time
	probe        bool
	read         Read
	err          error
	result       result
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

func (r *Reader) settle(installation string, q query) {
	rest := later(q.ended.Add(QuerySpacing-q.read.Took), q.ended.Add(q.read.Took))
	switch q.result {
	case answered:
		r.streak[installation], r.broken = 0, 0
	case held:
		var limited *HeldError
		errors.As(q.err, &limited)
		rest = later(rest, q.ended.Add(limited.Wait))
	case notSent:
		r.broken++
		rest = q.ended.Add(LadderWait)
	case failed:
		r.broken++
		r.streak[installation]++
	}
	r.rest[installation] = rest
}

func (r *Reader) outcome(p PullRequest, q query) (change func(*Record), unanswered error) {
	last := r.tried[p]
	last.at = q.began
	change = func(rec *Record) { rec.GiveBack(q.claims[p], time.Time{}) }
	switch {
	case q.result == answered:
		last.most, last.alone = 0, 0
		answer, ok := q.read.Answers[p]
		if ok && answer.Err == nil {
			answer.Seq = q.claims[p].Seq
			change = func(rec *Record) { rec.Apply(answer, q.ended) }
			break
		}
		unanswered = answer.Err
		change = func(rec *Record) { rec.Fail(q.ended, LadderWait) }
	case q.result == notInstalled && p.repository() == q.pulls[0].repository():
		last.most, last.alone = 0, 0
		change = func(rec *Record) { rec.Fail(q.ended, UnresolvedWait) }
	case q.result == failed && len(q.pulls) > 1:
		last.most = (len(q.pulls) + 1) / 2
	case q.result == failed:
		next := q.ended.Add(LadderWait << min(last.alone, aloneDoubles))
		change = func(rec *Record) { rec.GiveBack(q.claims[p], next) }
		last.alone++
		if !q.probe {
			last.most = 1
		}
	}
	r.tried[p] = last
	return change, unanswered
}

func (r *Reader) resolveTopics(ctx context.Context, b Bucket, recs []Record) (tried bool, lost error) {
	var resolve RepositoryResolver
	for _, rec := range recs {
		if !validNumber(rec.Number) || !rec.TopicOnly || r.NewResolver == nil || !rec.Due(r.now()) {
			continue
		}
		tried = true
		if resolve == nil {
			resolve = r.NewResolver()
		}
		err := resolveTopic(ctx, b, rec, resolve)
		if err == nil {
			continue
		}
		r.log().Warn("merge state repository resolution failed", "repo", rec.Owner+"/"+rec.Repo, "error", err)
		wait := LadderWait
		if errors.Is(err, ErrNoInstalledRepository) {
			wait = UnresolvedWait
		}
		_, _, err = update(b, rec.PullRequest, false, func(current *Record) error {
			if current.OwedSeq != rec.OwedSeq || current.Resolved {
				return ErrUnchanged
			}
			current.NextReadAt = ms(r.now().Add(wait))
			return nil
		})
		if err != nil {
			return true, err
		}
	}
	return tried, nil
}

func resolveTopic(ctx context.Context, b Bucket, topic Record, resolve RepositoryResolver) error {
	canonicals, err := resolve(ctx, topic.PullRequest)
	if err != nil {
		return err
	}
	if len(canonicals) == 0 {
		return fmt.Errorf("%w: merge-state topic resolves to no canonical repositories", ErrNoInstalledRepository)
	}
	for _, canonical := range canonicals {
		canonical.TopicOnly = false
		_, _, err := update(b, canonical, true, func(current *Record) error {
			// An existing record's sessions and lease belong to the listener's scans, which owe the
			// reads its sessions need: discovery changes neither, so a session it saw that no scan
			// wrote to the record yet is still new to the next scan, which owes its read. A topic
			// record can also still hold sessions that left. Discovery initializes both on a record
			// it creates, and owes that record its read.
			if current.Merged || current.OwedSeq != 0 {
				return ErrUnchanged
			}
			current.Observed = slices.Clone(topic.Observed)
			current.InterestUntil = topic.InterestUntil
			current.Owe("")
			return nil
		})
		if err != nil {
			return err
		}
	}
	_, _, err = update(b, topic.PullRequest, false, func(current *Record) error {
		if current.OwedSeq == topic.OwedSeq {
			current.Resolved = true
		}
		return nil
	})
	return err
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

func settleClaim(b Bucket, p PullRequest, claim Claim, change func(*Record)) error {
	_, _, err := update(b, p, false, func(r *Record) error {
		if r.Claim == nil || *r.Claim != claim {
			return ErrUnchanged
		}
		change(r)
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
