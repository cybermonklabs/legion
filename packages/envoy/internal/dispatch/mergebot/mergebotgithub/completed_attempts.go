package mergebotgithub

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type attemptKey struct {
	repo    string
	run     int64
	attempt int
}

type completedAttempt struct {
	run  mergebot.GroupRun
	used time.Time
}

type completedAttempts struct {
	sync.Mutex
	runs    map[attemptKey]completedAttempt
	pruneAt time.Time
}

// MergeGroupRuns discovers new runs and attempts from the listing, but reads a
// completed historical attempt only once while the group remains observed.
// Incomplete attempts are refreshed. Periodic pruning removes entries unused
// longer than the recovery reach, so new groups do not retain old attempts forever.
func (r Reads) MergeGroupRuns(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return nil, err
	}
	ctx = githubrate.WithCaller(ctx, mergebot.GitHubCaller)
	r.attempts.Lock()
	defer r.attempts.Unlock()
	now := r.clock.Now()
	if !now.Before(r.attempts.pruneAt) {
		for key, entry := range r.attempts.runs {
			if now.Sub(entry.used) > mergebot.OutcomeReach {
				delete(r.attempts.runs, key)
			}
		}
		r.attempts.pruneAt = now.Add(mergebot.OutcomeReach)
	}
	fetched, err := delivery.ListMergeGroupRuns(ctx, r.clock, r.client, owner, name, sha)
	if err != nil {
		return nil, err
	}
	count := len(fetched)
	for _, f := range fetched {
		if f.RunAttempt != nil && *f.RunAttempt > 1 {
			count += *f.RunAttempt - 1
		}
	}
	runs := make([]mergebot.GroupRun, 0, count)
	for _, f := range fetched {
		run := groupRunOf(f)
		key := attemptKey{repo, run.ID, run.Attempt}
		if cached, held := r.attempts.runs[key]; held {
			run = cached.run
		}
		if run.Completed {
			r.attempts.runs[key] = completedAttempt{run: run, used: now}
		}
		runs = append(runs, run)
	}
	for _, f := range fetched {
		latest := groupRunOf(f)
		for attempt := 1; attempt < latest.Attempt; attempt++ {
			key := attemptKey{repo, latest.ID, attempt}
			entry, held := r.attempts.runs[key]
			if !held {
				earlier, err := delivery.FetchMergeGroupAttempt(ctx, r.clock, r.client, owner, name, latest.ID, attempt)
				if err != nil {
					return nil, err
				}
				if earlier.HeadSHA != sha {
					return nil, fmt.Errorf("merge-group run %d attempt %d is at another head", latest.ID, attempt)
				}
				entry.run = groupRunOf(earlier)
			}
			entry.used = now
			if entry.run.Completed {
				r.attempts.runs[key] = entry
			}
			runs = append(runs, entry.run)
		}
	}
	return runs, nil
}

func groupRunOf(f delivery.FetchedRun) mergebot.GroupRun {
	run := mergebot.GroupRun{ID: f.RunID, Attempt: 1, Completed: f.Status == "completed"}
	if f.RunAttempt != nil {
		run.Attempt = max(1, *f.RunAttempt)
	}
	if f.Conclusion != nil {
		run.Conclusion = *f.Conclusion
	}
	if f.CompletedAt != nil {
		run.CompletedAt = f.CompletedAt.UTC()
	}
	return run
}
