package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

const PassInterval = 5 * time.Second

type RepositoryResolver func(context.Context, PullRequest) ([]PullRequest, error)

type Reader struct {
	Bucket      func() (Bucket, error)
	GitHub      GitHub
	Now         func() time.Time
	Log         *slog.Logger
	NewResolver func() RepositoryResolver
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
	var resolve RepositoryResolver
	for i, rec := range recs {
		if !validNumber(rec.Number) || !rec.TopicOnly || r.NewResolver == nil || !rec.Due(r.now()) {
			continue
		}
		if resolve == nil {
			resolve = r.NewResolver()
		}
		resolveCtx, fresh := withFreshToken(ctx, rec.FreshRead)
		canonicals, err := resolve(resolveCtx, rec.PullRequest)
		if fresh != nil && fresh.minted {
			spendFreshRead(b, rec.PullRequest, rec.OwedSeq)
		}
		if err == nil && len(canonicals) == 0 {
			err = fmt.Errorf("%w: merge-state topic resolves to no canonical repositories", ErrNoInstalledRepository)
		}
		if err == nil {
			for _, canonical := range canonicals {
				canonical.TopicOnly = false
				_, _, err = update(b, canonical, true, func(current *Record) error {
					if !current.Merged {
						if current.Standing == nil {
							current.Owe("")
						}
						current.InterestUntil = max(current.InterestUntil, rec.InterestUntil)
						current.InstallationRetries = max(current.InstallationRetries, rec.InstallationRetries)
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
			}
		}
		if err == nil {
			_, _, err = update(b, rec.PullRequest, false, func(current *Record) error {
				if current.OwedSeq == rec.OwedSeq {
					current.Resolved, current.InstallationRetries, current.AwaitsEvent, current.FreshRead = true, 0, "", false
				}
				return nil
			})
		}
		if err != nil {
			r.log().Warn("merge state repository resolution failed", "repo", rec.Owner+"/"+rec.Repo, "error", err)
			at := r.now()
			recs[i].retryAfter(at, err)
			_, _, _ = update(b, rec.PullRequest, false, func(current *Record) error {
				if current.OwedSeq != rec.OwedSeq || current.Resolved {
					return ErrUnchanged
				}
				current.retryAfter(at, err)
				return nil
			})
		}
	}
	for _, chunk := range dueChunks(recs, now) {
		if err := r.readChunk(ctx, b, chunk); err != nil {
			r.log().Warn("merge state read failed", slog.String("repo", chunk[0].Owner+"/"+chunk[0].Repo), slog.String("error", err.Error()))
		}
	}
	return next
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

func (r *Reader) readChunk(ctx context.Context, b Bucket, chunk []PullRequest) error {
	ctx, cancel := context.WithTimeout(ctx, ClaimWait-5*time.Second)
	defer cancel()
	claims := map[string]Claim{}
	var numbers []string
	fresh := false
	for _, p := range chunk {
		claim, claimFresh, ok, err := take(b, p, r.now())
		if err != nil {
			return err
		}
		if ok {
			claims[p.Number] = claim
			numbers = append(numbers, p.Number)
			fresh = fresh || claimFresh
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
	readCtx, minted := withFreshToken(ctx, fresh)
	answers, readErr := r.GitHub.MergeStates(readCtx, owner, repo, numbers)
	if minted != nil && minted.minted {
		for _, n := range numbers {
			spendFreshRead(b, PullRequest{Owner: owner, Repo: repo, Number: n}, claims[n].Seq)
		}
	}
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
			errs = append(errs, fail(b, p, claims[n], at, cause))
			continue
		}
		if _, err := apply(b, a, claims[n], at); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func take(b Bucket, p PullRequest, now time.Time) (Claim, bool, bool, error) {
	var claim Claim
	var fresh bool
	_, taken, err := update(b, p, false, func(r *Record) error {
		if !r.Due(now) {
			return ErrUnchanged
		}
		claim = r.Take(now)
		fresh = r.FreshRead
		return nil
	})
	return claim, fresh, taken, err
}

// spendFreshRead clears the record's one fresh read, once a call for it has minted and cached a
// token: until then the record keeps it, so the next try mints instead of reading with the token
// the wake was meant to replace. It clears it only while the record still owes the read the call
// was for (seq): an installation event that arrives during the call owes the record again and
// marks a fresh read for the token minted after it, which the call's token may predate.
func spendFreshRead(b Bucket, p PullRequest, seq uint64) {
	_, _, _ = update(b, p, false, func(current *Record) error {
		if !current.FreshRead || current.OwedSeq != seq {
			return ErrUnchanged
		}
		current.FreshRead = false
		return nil
	})
}

func apply(b Bucket, a Answer, claim Claim, now time.Time) (bool, error) {
	var decided bool
	a.Seq = claim.Seq
	_, _, err := update(b, a.PullRequest, false, func(r *Record) error {
		if r.Claim == nil || *r.Claim != claim {
			return ErrUnchanged
		}
		decided = r.Apply(a, now)
		return nil
	})
	return decided, err
}

func fail(b Bucket, p PullRequest, claim Claim, now time.Time, readErr error) error {
	_, _, err := update(b, p, false, func(r *Record) error {
		if r.Claim == nil || *r.Claim != claim {
			return ErrUnchanged
		}
		r.Fail(now, readErr)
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
