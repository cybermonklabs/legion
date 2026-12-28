package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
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
	// Installation answers the App installation that covers a repository, and ErrNoInstalledRepository
	// where none does. Nil takes one installation for each owner.
	Installation func(ctx context.Context, owner, repo string) (int64, error)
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
		canonicals, err := resolve(ctx, rec.PullRequest)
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
					current.Resolved = true
				}
				return nil
			})
		}
		if err != nil {
			r.log().Warn("merge state repository resolution failed", "repo", rec.Owner+"/"+rec.Repo, "error", err)
			wait := LadderWait
			if errors.Is(err, ErrNoInstalledRepository) {
				wait = UnresolvedWait
			}
			recs[i].NextReadAt = ms(r.now().Add(wait))
			_, _, _ = update(b, rec.PullRequest, false, func(current *Record) error {
				if current.OwedSeq != rec.OwedSeq || current.Resolved {
					return ErrUnchanged
				}
				current.NextReadAt = recs[i].NextReadAt
				return nil
			})
		}
	}
	for _, chunk := range r.dueChunks(ctx, b, recs, now) {
		if err := r.readChunk(ctx, b, chunk); err != nil {
			r.log().Warn("merge state read failed", slog.String("repo", chunk[0].Owner+"/"+chunk[0].Repo), slog.String("error", err.Error()))
		}
	}
	return next
}

func (r *Reader) dueChunks(ctx context.Context, b Bucket, recs []Record, now time.Time) [][]PullRequest {
	of := map[repository]string{}
	due := map[string][]PullRequest{}
	var installations []string
	for _, rec := range recs {
		if !validNumber(rec.Number) || rec.TopicOnly || !rec.Due(now) {
			continue
		}
		installation, known := of[rec.repository()]
		if !known {
			var err error
			if installation, err = r.installation(ctx, rec.Owner, rec.Repo); err != nil {
				r.log().Warn("merge state installation lookup failed", "repo", rec.Owner+"/"+rec.Repo, "error", err)
				for _, same := range recs {
					if same.repository() == rec.repository() && !same.TopicOnly {
						r.failLookup(b, same.PullRequest, err, now)
					}
				}
			}
			of[rec.repository()] = installation
		}
		if installation == "" {
			continue
		}
		if _, seen := due[installation]; !seen {
			installations = append(installations, installation)
		}
		due[installation] = append(due[installation], rec.PullRequest)
	}
	var chunks [][]PullRequest
	for _, installation := range installations {
		chunks = slices.AppendSeq(chunks, slices.Chunk(due[installation], QueryChunk))
	}
	return chunks
}

func (r *Reader) installation(ctx context.Context, owner, repo string) (string, error) {
	if r.Installation == nil {
		return strings.ToLower(owner), nil
	}
	id, err := r.Installation(ctx, owner, repo)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
}

func (r *Reader) failLookup(b Bucket, p PullRequest, cause error, now time.Time) {
	wait := LadderWait
	if errors.Is(cause, ErrNoInstalledRepository) {
		wait = UnresolvedWait
	}
	_, _, err := update(b, p, false, func(rec *Record) error {
		if !rec.Due(now) {
			return ErrUnchanged
		}
		rec.Fail(now)
		rec.NextReadAt = ms(now.Add(wait))
		return nil
	})
	if err != nil {
		r.log().Warn("merge state failure not written", "repo", p.Owner+"/"+p.Repo, "error", err)
	}
}

func (r *Reader) readChunk(ctx context.Context, b Bucket, chunk []PullRequest) error {
	ctx, cancel := context.WithTimeout(ctx, ClaimWait-5*time.Second)
	defer cancel()
	claims := map[PullRequest]Claim{}
	var asked []PullRequest
	for _, p := range chunk {
		claim, ok, err := take(b, p, r.now())
		if err != nil {
			return err
		}
		if ok {
			claims[p] = claim
			asked = append(asked, p)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	read, readErr := r.GitHub.MergeStates(ctx, asked)
	errs := []error{readErr}
	at := r.now()
	for _, p := range asked {
		a, ok := read.Answers[p]
		if readErr != nil || !ok || a.Err != nil {
			errs = append(errs, a.Err, fail(b, p, claims[p], at))
			continue
		}
		if _, err := apply(b, a, claims[p], at); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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

func fail(b Bucket, p PullRequest, claim Claim, now time.Time) error {
	_, _, err := update(b, p, false, func(r *Record) error {
		if r.Claim == nil || *r.Claim != claim {
			return ErrUnchanged
		}
		r.Fail(now)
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
