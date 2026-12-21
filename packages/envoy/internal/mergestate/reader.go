package mergestate

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"
)

// PassInterval is how often Dispatch's reader looks for records whose read is due.
const PassInterval = 5 * time.Second

// RepositoryResolver resolves every canonical repository matching a subscription topic.
type RepositoryResolver func(context.Context, PullRequest) ([]PullRequest, error)

// Reader is Dispatch's half: it reads GitHub for each record whose read is due and writes the
// answer. Each read runs under a claim on its record (Record.Take), so two Dispatch processes never
// read one pull request at once, and a reader that stops mid-read holds no one off past ClaimWait.
type Reader struct {
	// Bucket binds the bucket for one pass, and fails while NATS is not connected.
	Bucket func() (Bucket, error)
	GitHub GitHub
	Now    func() time.Time
	Log    *slog.Logger
	// NewResolver starts an authoritative catalog snapshot shared by this pass's discoveries.
	NewResolver func() RepositoryResolver
}

// Pass reads every record whose read is due, QueryChunk pull requests of one repository to a
// query, and answers when the next pass is due.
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
			err = errors.New("merge-state topic resolves to no canonical repositories")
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
			// Every canonical read is durable before discovery is marked complete.
			_, _, err = update(b, rec.PullRequest, false, func(current *Record) error {
				if current.OwedSeq == rec.OwedSeq {
					current.Resolved = true
				}
				return nil
			})
		}
		if err != nil {
			r.log().Warn("merge state repository resolution failed", "repo", shownRepository(rec.PullRequest), "error", err)
			recs[i].NextReadAt = ms(r.now().Add(LadderWait))
			_, _, _ = update(b, rec.PullRequest, false, func(current *Record) error {
				if current.OwedSeq != rec.OwedSeq || current.Resolved {
					return ErrUnchanged
				}
				current.NextReadAt = recs[i].NextReadAt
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

// dueChunks groups the due records by repository, at most QueryChunk to a group, in key order.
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

// readChunk claims each pull request of chunk, reads the claimed ones in one query and writes each
// answer; a pull request GitHub did not answer waits LadderWait.
func (r *Reader) readChunk(ctx context.Context, b Bucket, chunk []PullRequest) error {
	ctx, cancel := context.WithTimeout(ctx, ClaimWait-5*time.Second)
	defer cancel()
	claims := map[string]Claim{}
	var numbers []string
	for _, p := range chunk {
		claim, ok, err := take(b, p, r.now())
		if err != nil {
			return err
		}
		if ok {
			claims[p.Number] = claim
			numbers = append(numbers, p.Number)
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
	answers, readErr := r.GitHub.MergeStates(ctx, owner, repo, numbers)
	var errs []error
	if readErr != nil {
		errs = append(errs, readErr)
	}
	at := r.now()
	for _, n := range numbers {
		p := PullRequest{Owner: owner, Repo: repo, Number: n}
		a, ok := answers[n]
		if readErr != nil || !ok {
			errs = append(errs, fail(b, p, claims[n], at))
			continue
		}
		if _, err := apply(b, a, claims[n], at); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// take claims p's record for a read at now, when its read is due, and answers the claim.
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

// apply writes answer a, read under claim, to its record at now, and reports whether it decided an
// event. A record whose claim is no longer claim (it expired, and another reader took the record)
// takes nothing from this read.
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

// fail ends a read under claim that GitHub did not answer.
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
