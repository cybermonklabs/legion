package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowReviewPages = 10

func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost, repairs *windowRepairBatch, inventory *OpenPullInventory) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + windowCorePullSelection + `}}}rateLimit{cost}}`
	seen = map[int]bool{}
	every := slices.Contains(r.every, repo.full)
	var failed []error
	defer func() {
		if len(failed) > 0 {
			err = errors.Join(append(failed, err)...)
		}
	}()
	var cursor *string
	for {
		var data windowOpenRead
		started, err := r.query(ctx, repo, query,
			windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
		if err != nil {
			return nil, err
		}
		cost.openPages++
		if data.Repository == nil || data.Repository.PullRequests == nil {
			return nil, errors.New("the open pull request list answered no repository")
		}
		answered, err := repo.spelledAs(data.Repository.NameWithOwner)
		if err != nil {
			return nil, err
		}
		pulls := data.Repository.PullRequests
		if pulls.PageInfo.HasNextPage == nil || pulls.Nodes == nil {
			inventory.Heads = nil
		}
		var passOver map[int]bool
		if !every {
			if passOver, err = r.passOverOwed(ctx, answered, pulls.Nodes, repairs); err != nil {
				failed = append(failed, err)
			}
		}
		for _, pull := range pulls.Nodes {
			if pull.Refused != "" {
				if pull.Number <= 0 {
					failed = append(failed, fmt.Errorf("the list's read of a pull request: %s", pull.Refused))
					continue
				}
				failed = append(failed, fmt.Errorf("the list's read of #%d: %s", pull.Number, pull.Refused))
				seen[pull.Number] = true
				marked, err := r.markUnread(ctx, answered, pull.Number, started, pull.Refused, mergewindow.UnreadState)
				if err != nil {
					failed = append(failed, err)
				} else if marked {
					cost.leftUnread(answered.full, pull.Number, pull.Refused, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number <= 0 {
				return nil, errors.New("the open pull request list returned a node that is no pull request")
			}
			if !every && windowListPassesOver(pull) {
				if _, owed := repairs.owed[pull.Number]; !owed || passOver[pull.Number] {
					continue
				}
			}
			if inventory.Heads != nil {
				if _, duplicate := inventory.Heads[pull.Number]; duplicate || pull.State != "OPEN" || pull.Head == "" {
					inventory.Heads = nil
				} else {
					inventory.Heads[pull.Number] = pull.Head
				}
			}
			wrote, err := r.readPull(ctx, answered, pull, started, cost)
			if !wrote && err == nil {
				continue
			}
			seen[pull.Number] = true
			if err == nil {
				if wrote {
					repairs.record(answered, pull, started)
				}
				continue
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return seen, err
			}
			failed = append(failed, err)
		}
		r.markReviewsSeen(ctx, answered.full, pulls.Nodes)
		if pulls.PageInfo.HasNextPage == nil || !*pulls.PageInfo.HasNextPage {
			return seen, nil
		}
		if cursor, err = nextWindowCursor(cursor, windowPage{EndCursor: pulls.PageInfo.EndCursor}); err != nil {
			return nil, err
		}
	}
}

func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, cost *windowPassCost, repairs *windowRepairBatch, beforeList ...int) error {
	retained, err := r.retainedPullRequests(ctx, repo, beforeList)
	if err != nil {
		return err
	}
	return r.readDirectWithRepairs(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost, repairs)
}

func (r *WindowReconcile) retainedPullRequests(ctx context.Context, repo windowRepo, beforeList []int) ([]int, error) {
	rows, err := r.pool.Query(ctx, r.windowRetained(repo), repo.full, mergewindow.UnreadQueue, beforeList)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

func (r *WindowReconcile) windowRetained(repo windowRepo) string {
	statement := `select number from pull_request_window_facts where repo=$1 and
		(queued or $2 = any(unread) or
			(closed_head is distinct from head_sha and github_readiness->>'review' in ('APPROVED','NONE')))`
	if slices.Contains(r.every, repo.full) {
		statement += windowRetainedOpenArm
	}
	return statement + windowRetainedTail
}

func windowListPassesOver(pull windowGitHubPull) bool {
	review := windowReviewDecision(pull.ReviewDecision)
	return review == "CHANGES_REQUESTED" || review == "REVIEW_REQUIRED"
}

// markReviewsSeen records, for each of pulls whose read shows an approving, change-requesting or
// dismissed review, that Dispatch has seen a review of it, on the facts row of each spelling the
// timeline reads. A read of an approval that leaves the decision at REVIEW_REQUIRED and holds no
// single opinions shows nothing. Only the timeline reads the mark, so a failure to write it is
// logged and fails nothing of the pass.
func (r *WindowReconcile) markReviewsSeen(ctx context.Context, repo string, pulls []windowGitHubPull) {
	var numbers []int
	for i := range pulls {
		p := &pulls[i]
		if p.Refused != "" || p.Number <= 0 {
			continue
		}
		switch windowReviewDecision(p.ReviewDecision) {
		case "APPROVED", "CHANGES_REQUESTED":
			numbers = append(numbers, p.Number)
			continue
		}
		if slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool {
			return v.State == "APPROVED" || v.State == "CHANGES_REQUESTED" || v.State == "DISMISSED"
		}) {
			numbers = append(numbers, p.Number)
		}
	}
	if len(numbers) == 0 {
		return
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set review_seen = true
		where repo = any(array[$1, lower($1)]) and number = any($2::int[]) and not review_seen`, repo, numbers); err != nil {
		r.logger.Warn("dispatch: merge window: mark the reviews the read shows", "repo", repo, "numbers", numbers, "error", err)
	}
}

func (r *WindowReconcile) passOverOwed(ctx context.Context, repo windowRepo, nodes []windowGitHubPull, repairs *windowRepairBatch) (map[int]bool, error) {
	var numbers []int
	updated := map[int]*time.Time{}
	for _, pull := range nodes {
		if _, owed := repairs.owed[pull.Number]; owed && pull.Refused == "" && pull.Number > 0 && windowListPassesOver(pull) {
			numbers, updated[pull.Number] = append(numbers, pull.Number), pull.UpdatedAt
		}
	}
	if len(numbers) == 0 {
		return nil, nil
	}
	passOver := map[int]bool{}
	var number int
	var retained bool
	var eventAt *time.Time
	rows, err := r.pool.Query(ctx, `
		with retained as (`+r.windowRetained(repo)+`)
		select n.number, n.number in (select number from retained), f.event_at
		from unnest($4::integer[]) n(number)
		left join pull_request_window_facts f on f.repo = $1 and f.number = n.number`,
		repo.full, mergewindow.UnreadQueue, []int(nil), numbers)
	if err == nil {
		_, err = pgx.ForEachRow(rows, []any{&number, &retained, &eventAt}, func() error {
			at := updated[number]
			passOver[number] = retained || eventAt != nil && (at == nil || eventAt.After(*at))
			return nil
		})
	}
	if err != nil {
		for _, n := range numbers {
			passOver[n] = true
		}
		return passOver, fmt.Errorf("read which owed pull requests of the list this pass reads directly or holds a later event of: %w", err)
	}
	return passOver, nil
}

const windowRetainedTail = `
		union select unnest($3::int[])
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`

const windowRetainedOpenArm = `
		union select number from pull_request_heads where lower(repo) = lower($1) and state = 'open'`

func (r *WindowReconcile) readDirectWithRepairs(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost, repairs *windowRepairBatch) error {
	const perQuery = 20
	var failed []error
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		vars := windowPullVariables{Owner: repo.owner, Name: repo.name, Numbers: batch}
		var declared, fields strings.Builder
		for i := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, windowCorePullSelection)
		}
		var data windowDirectRead
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
		var answered windowRepo
		switch {
		case err != nil:
			if ctx.Err() != nil {
				err = fmt.Errorf("read pull requests %v: %w", batch, err)
			}
		case data.Repository == nil:
			err = errors.New("the direct read answered no repository")
		default:
			answered, err = repo.spelledAs(data.Repository.NameWithOwner)
		}
		if err != nil {
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return errors.Join(append(failed, err)...)
			}
			failed = append(failed, err)
			continue
		}
		read := make([]windowGitHubPull, 0, len(batch))
		for i, number := range batch {
			alias := "p" + strconv.Itoa(i)
			pull := data.Repository.Pulls[alias]
			if pull == nil {
				if failure := data.Repository.failures[alias]; failure != nil {
					failed = append(failed, fmt.Errorf("the direct read of #%d: %w", number, failure))
				}
				if data.Repository.refusals[alias] == "" {
					cost.missingPullAliases++
				}
				cause := cmp.Or(data.Repository.refusals[alias], "GitHub answered no pull request")
				marked, err := r.markUnread(ctx, repo, number, started, cause, mergewindow.UnreadState)
				if err != nil {
					return errors.Join(append(failed, err)...)
				}
				if marked {
					cost.leftUnread(repo.full, number, cause, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number != number {
				err := fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
				return errors.Join(append(failed, err)...)
			}
			read = append(read, *pull)
			if wrote, err := r.readPull(ctx, answered, *pull, started, cost); err != nil {
				failed = append(failed, err)
				if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
					return errors.Join(failed...)
				}
			} else if wrote {
				repairs.record(answered, *pull, started)
			}
		}
		r.markReviewsSeen(ctx, answered.full, read)
	}
	return errors.Join(failed...)
}

func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
		p.leave(mergewindow.UnreadStack, "GitHub answered a stack with no number or trunk")
	}
	wrote, err := r.writePull(ctx, repo, p, open, started)
	if open && wrote {
		for fact, cause := range p.Causes {
			cost.leftUnread(repo.full, p.Number, cause, fact)
		}
	}
	if err != nil {
		cost.readWhole(repo.full, p.Number, false)
		return wrote, err
	}
	settled, err := r.headRow(ctx, repo, p, open, wrote, cost)
	whole := wrote && settled && err == nil
	review := windowReviewDecision(p.ReviewDecision)
	if err == nil && open && wrote && (review == "APPROVED" || review == "NONE") {
		var answered bool
		answered, err = r.readChecks(ctx, repo, p.Number, p.Head, cost)
		whole = whole && answered && err == nil
	}
	cost.readWhole(repo.full, p.Number, whole)
	return wrote, r.oweWindowReadAgain(ctx, repo, p.Number, wrote, err)
}

func (r *WindowReconcile) oweWindowReadAgain(ctx context.Context, repo windowRepo, number int, wrote bool, readErr error) error {
	if readErr == nil || !wrote {
		return readErr
	}
	ctx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := duty.ExecFenced(ctx, r.pool, windowRepairOwed, repo.full, number, windowRepairReadFailed)
	return errors.Join(readErr, err)
}

func (r *WindowReconcile) finishWindowReviews(ctx context.Context, repo windowRepo, p *windowGitHubPull, head string, cost *windowPassCost) error {
	var cursor *string
	var failed error
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered more than %d pages of its reviews, the most one read takes", windowReviewPages))
			break
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.Reviews.PageInfo); err != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered page %d of its reviews: %v", page, err))
			break
		}
		var next *windowGitHubPull
		next, failed = r.nextWindowReviewPage(ctx, repo, p.Number, *cursor, head, cost)
		if failed != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("the read of page %d of its reviews failed: %v", page+1, failed))
			break
		}
		if next == nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered no pull request for page %d of its reviews", page+1))
			break
		}
		p.Reviews.Nodes = append(p.Reviews.Nodes, next.Reviews.Nodes...)
		p.Reviews.PageInfo = next.Reviews.PageInfo
	}
	return failed
}

func (r *WindowReconcile) nextWindowReviewPage(ctx context.Context, repo windowRepo, number int, cursor, head string, cost *windowPassCost) (*windowGitHubPull, error) {
	if head == "" {
		return nil, errors.New("GitHub answered no head for the review read")
	}
	var data struct {
		Repository *struct {
			Pull *windowGitHubPull `json:"pullRequest"`
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){headRefOid latestOpinionatedReviews(`+windowReviewArgs+`,after:$cursor){`+windowReadinessReviewNodes+`}}}rateLimit{cost}}`,
		windowReviewPageVariables{Owner: repo.owner, Name: repo.name, Number: number, Cursor: cursor}, &data, cost); err != nil {
		if ctx.Err() != nil {
			return nil, windowReadFailure{fmt.Errorf("read reviews of #%d: %w", number, err)}
		}
		return nil, windowReadFailure{err}
	}
	if data.Repository == nil {
		return nil, nil
	}
	if p := data.Repository.Pull; p != nil {
		if p.Head != head {
			return nil, fmt.Errorf("GitHub answered reviews at head %q, not %q", p.Head, head)
		}
		if p.Reviews.Nodes == nil {
			return nil, errors.New("GitHub answered no review nodes")
		}
	}
	return data.Repository.Pull, nil
}
