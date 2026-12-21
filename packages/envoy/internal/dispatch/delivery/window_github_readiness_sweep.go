package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	windowReadinessSweepLease    = "merge-window-github-readiness-sweep"
	windowReadinessSweepInterval = 5 * time.Minute
	// 578 candidates took an estimated 95 GitHub seconds. At 18 seconds per minute
	// that is 5m17s before storage; two complete 6m30s attempts fit the 15-minute limit.
	windowReadinessSweepTimeout = 6*time.Minute + 30*time.Second
	windowReadinessSweepShare   = 18 * time.Second
	windowReadinessEventShare   = 6 * time.Second // a measured 2.2s batch becomes 22s after pacing
	windowReadinessCheckBatch   = 20
)

const windowReadinessIdentity = `number state headRefOid baseRefName isDraft mergeable reviewDecision stack{number baseRefName}`

const windowReadinessSubjectSelection = windowReadinessIdentity +
	` baseRef{target{oid}} potentialMergeCommit{oid parents(first:3){nodes{oid}}}`

func (r *WindowReconcile) runGitHubReadinessSweep(ctx context.Context, leases duty.Leases, first time.Time) {
	duty.RunWoken(ctx, duty.WokenLoop{Clock: r.clock, MinGap: windowReadinessSweepInterval,
		Pass: func(ctx context.Context) time.Time {
			if now := r.clock.Now(); now.Before(first) {
				return first
			}
			next := r.clock.Now().Add(windowReadinessSweepInterval)
			duty.Exclusive(ctx, r.logger, leases, windowReadinessSweepLease, r.clock.Now(), windowReadinessSweepInterval, func(ctx context.Context) {
				if err := r.sweepGitHubReadiness(ctx); err != nil && ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window readiness sweep", "error", err)
				}
			})
			return next
		},
	})
}

// The readiness deadline and pacing share do not consume the ordinary census's deadline or
// share. The bounded event reader can take its own lease while a sweep is in flight.
func (r *WindowReconcile) sweepGitHubReadiness(ctx context.Context) error {
	var errs []error
	for _, full := range r.readiness {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var cost windowPassCost
		cost.queryShare = windowReadinessSweepShare
		readCtx, cancel := r.clock.WithTimeout(cost.requests.Observe(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), full), windowReadinessSweepTimeout)
		err = r.sweepGitHubReadinessRepository(readCtx, repo, &cost)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", full, err))
		}
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) sweepGitHubReadinessRepository(ctx context.Context, repo windowRepo, cost *windowPassCost) error {
	queue, err := r.readWindowQueue(ctx, repo, cost, false)
	if err != nil {
		return err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return err
	}
	var cursor *string
	seen := map[int]bool{}
	candidates := make([]int, 0, windowReadinessCheckBatch)
	population := -1
	for {
		var data struct {
			Repository *struct {
				Name  string `json:"nameWithOwner"`
				Pulls *struct {
					Total *int               `json:"totalCount"`
					Page  *windowPage        `json:"pageInfo"`
					Nodes []windowGitHubPull `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){
		  repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){
		  totalCount pageInfo{hasNextPage endCursor} nodes{`+windowReadinessSubjectSelection+`}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return err
		}
		if data.Repository == nil || !strings.EqualFold(data.Repository.Name, repo.gitHubName()) {
			return errors.New("the readiness census did not answer its repository")
		}
		page := data.Repository.Pulls
		if page == nil || page.Page == nil || page.Total == nil || page.Nodes == nil || *page.Total < 0 || (population >= 0 && population != *page.Total) {
			return errors.New("the readiness census did not answer a complete page of a stable population")
		}
		population = *page.Total
		observations := make([]windowReadinessSubject, 0, len(page.Nodes))
		for _, p := range page.Nodes {
			if p.Number <= 0 || p.State != "OPEN" || seen[p.Number] {
				return fmt.Errorf("readiness census: invalid or repeated pull request #%d", p.Number)
			}
			seen[p.Number] = true
			if windowReadinessCandidate(p) {
				candidates = append(candidates, p.Number)
				if len(candidates) == cap(candidates) {
					if err := r.readReadinessBatch(ctx, repo, candidates, cost); err != nil {
						return err
					}
					candidates = candidates[:0]
				}
				continue
			}
			observations = append(observations, windowReadinessSubject{pull: p, started: started})
		}
		if err := r.storeReadinessSubjects(ctx, repo, observations, cost); err != nil {
			return err
		}
		if !page.Page.HasNextPage {
			if len(seen) != population {
				return fmt.Errorf("readiness census: saw %d of %d open pull requests", len(seen), population)
			}
			break
		}
		if cursor, err = nextWindowCursor(cursor, *page.Page); err != nil {
			return err
		}
	}
	if len(candidates) != 0 {
		if err := r.readReadinessBatch(ctx, repo, candidates, cost); err != nil {
			return err
		}
	}
	// The queue and clock are written together only after every subject answers. This does
	// not update the ordinary census or its queue, either of which may have run beside us.
	_, err = r.pool.Exec(ctx, `update merge_window_repositories set github_readiness_complete_at = $2,
		github_readiness_queue = $3 where repo = $1 and (github_readiness_complete_at is null or github_readiness_complete_at < $2)`,
		repo.full, queue.started, queue.entries)
	return err
}

func windowReadinessCandidate(p windowGitHubPull) bool {
	review := windowReadinessReview(p.ReviewDecision)
	return p.State == "OPEN" && !p.Draft && p.Mergeable != "CONFLICTING" && (review == "APPROVED" || review == "NONE")
}

type windowReadinessSubject struct {
	pull    windowGitHubPull
	started time.Time
}

func (r *WindowReconcile) readReadinessBatch(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, number := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, windowReadinessIdentity+windowReadinessSelection)
		vars["n"+strconv.Itoa(i)] = number
	}
	var data windowDirectRead
	started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
	if err != nil {
		return err
	}
	if data.Repository == nil || !strings.EqualFold(data.Repository.NameWithOwner, repo.gitHubName()) {
		return errors.New("the readiness batch did not answer its repository")
	}
	observations := make([]windowReadinessSubject, 0, len(numbers))
	for i, number := range numbers {
		p := data.Repository.Pulls["p"+strconv.Itoa(i)]
		if p == nil || p.Number != number || p.Refused != "" {
			return fmt.Errorf("the readiness batch did not answer #%d", number)
		}
		observations = append(observations, windowReadinessSubject{pull: *p, started: started})
	}
	return r.storeReadinessSubjects(ctx, repo, observations, cost)
}

func (r *WindowReconcile) storeReadinessSubjects(ctx context.Context, repo windowRepo, subjects []windowReadinessSubject, cost *windowPassCost) error {
	var incomplete error
	for _, subject := range subjects {
		p := subject.pull
		var observation *mergewindow.GitHubReadiness
		if p.State == "OPEN" {
			observation = r.githubReadiness(ctx, repo, p, subject.started, cost)
		}
		covered, err := r.storeReadinessSubject(ctx, repo, p, subject.started, observation)
		if err != nil {
			return err
		}
		if !covered {
			if observation == nil {
				incomplete = fmt.Errorf("#%d has no readiness observation for its head and target base", p.Number)
			} else {
				incomplete = fmt.Errorf("readiness evidence of #%d is incomplete (review %q, conflict %q, rules %t, head checks %t, merge checks %t)",
					p.Number, observation.Review, observation.Conflict, observation.Rules != nil, observation.HeadChecks != nil, observation.MergeChecks != nil)
			}
		}
	}
	return incomplete
}

func readinessSubjectCovered(p windowGitHubPull, o *mergewindow.GitHubReadiness) bool {
	if p.State != "OPEN" {
		return p.State == "CLOSED" || p.State == "MERGED"
	}
	switch p.Mergeable {
	case "MERGEABLE", "CONFLICTING", "UNKNOWN":
	default:
		return false
	}
	if o == nil || o.Review == "" || o.Rules == nil {
		return false
	}
	if p.Draft || o.Review == "CHANGES_REQUESTED" || o.Review == "REVIEW_REQUIRED" || o.Conflict == "CONFLICTING" {
		return true
	}
	return o.HeadChecks != nil && (p.Mergeable != "MERGEABLE" || o.MergeChecks != nil)
}

func (r *WindowReconcile) storeReadinessSubject(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, o *mergewindow.GitHubReadiness) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)
		on conflict do nothing`, repo.full, p.Number, p.Head); err != nil {
		return false, err
	}
	var held *mergewindow.GitHubReadiness
	if err := tx.QueryRow(ctx, `select github_readiness from pull_request_window_facts
		where repo = $1 and number = $2 for update`, repo.full, p.Number).Scan(&held); err != nil {
		return false, err
	}
	if held != nil && held.ReadAt.After(started) {
		return o != nil && held.Head == o.Head && held.BaseRef == o.BaseRef && held.Base == o.Base && readinessSubjectCovered(p, held), nil
	}
	wrote, err := writeGitHubReadiness(ctx, tx, repo.full, p.Number, o)
	if err != nil || !wrote {
		return false, err
	}
	return readinessSubjectCovered(p, o), tx.Commit(ctx)
}
