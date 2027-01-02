package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars any, dest any, cost *windowPassCost) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("installation token before POST /graphql: %w", err)
		}
		return time.Time{}, err
	}
	var started time.Time
	body, status, header, err := askGitHubGraphQLPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		at, err := r.windowClock(asked)
		if err != nil {
			started = time.Time{}
			return nil, 0, nil, githubapp.GraphQLTimes{}, err
		}
		started = at
		body, status, header, times, err := r.github.GraphQLTimed(asked, token, query, vars, cost.lane)
		if times.Sent {
			cost.queries++
		}
		cost.github += times.GitHub
		cost.wait += times.Wait
		if points, priced := githubrate.GraphQLCost(body); priced {
			cost.points += points
		}
		if err != nil {
			err = fmt.Errorf("POST /graphql: %w", err)
		}
		if err == nil && cost.queryShare > 0 {
			wait := githubapp.GraphQLWait(times.GitHub, cost.queryShare)
			cost.wait += wait
			if waitErr := r.clock.Sleep(asked, wait); waitErr != nil {
				err = fmt.Errorf("pacing after POST /graphql: %w", waitErr)
			}
		}
		return body, status, header, times, err
	})
	if err != nil {
		return started, err
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	var result struct {
		Data   json.RawMessage      `json:"data"`
		Errors []windowGraphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		if len(result.Errors) > 0 {
			return started, windowGraphQLRefusal(result.Errors[0])
		}
		return started, errors.New("window GraphQL returned no data")
	}
	if err := json.Unmarshal(result.Data, dest); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	return started, acceptWindowErrors(dest, result.Errors)
}

func windowGraphQLRefusal(e windowGraphQLError) error {
	return fmt.Errorf("window GraphQL %s: %s", e.Type, e.Message)
}

func (e windowGraphQLError) answer() string {
	return fmt.Sprintf("GitHub answered %s: %s", e.Type, e.Message)
}

const windowReviewArgs = `first:20,writersOnly:true`

const windowReviewPageInfo = `pageInfo{hasNextPage endCursor}`

const windowCorePullSelection = `number ` + windowReadinessPullIDs + ` state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft lastEditedAt mergeable reviewDecision stack{number baseRefName} labels(first:100){pageInfo{hasNextPage} nodes{name}}`

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowReview struct {
	DatabaseID  int64     `json:"databaseId"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	Author      *struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	} `json:"author"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

func (v windowReview) opinion() bool {
	switch v.State {
	case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
	default:
		return false
	}
	return v.Author != nil && v.Commit != nil && v.DatabaseID != 0 && !v.SubmittedAt.IsZero()
}

type windowReviews struct {
	PageInfo windowPage     `json:"pageInfo"`
	Nodes    []windowReview `json:"nodes"`
}

type windowStack struct {
	Number  int    `json:"number"`
	BaseRef string `json:"baseRefName"`
}

type windowGitHubPull struct {
	Number         int             `json:"number"`
	State          string          `json:"state"`
	UpdatedAt      *time.Time      `json:"updatedAt"`
	LastEditedAt   *time.Time      `json:"lastEditedAt"`
	Head           string          `json:"headRefOid"`
	HeadRef        string          `json:"headRefName"`
	BaseRef        string          `json:"baseRefName"`
	Cross          *bool           `json:"isCrossRepository"`
	Draft          bool            `json:"isDraft"`
	Mergeable      string          `json:"mergeable"`
	ReviewDecision json.RawMessage `json:"reviewDecision"`
	ReviewRequests *struct {
		TotalCount *int `json:"totalCount"`
	} `json:"reviewRequests"`
	PullDatabaseID json.Number `json:"fullDatabaseId"`
	Repository     struct {
		DatabaseID json.Number `json:"fullDatabaseId"`
	} `json:"repository"`
	ReadinessBase *struct {
		Target windowReadinessOID `json:"target"`
	} `json:"baseRef"`
	ReadinessBaseOID string                         `json:"baseRefOid"`
	ReadinessHead    json.RawMessage                `json:"readinessHead"`
	ReadinessMerge   windowReadinessMergeProjection `json:"potentialMergeCommit"`
	Stack            *windowStack                   `json:"stack"`
	StackUnread      bool                           `json:"-"`
	Reviews          windowReviews                  `json:"latestOpinionatedReviews"`
	ReviewsUnread    bool                           `json:"-"`
	Causes           map[string]string              `json:"-"`
	Refused          string                         `json:"-"`
	Labels           *windowLabels                  `json:"labels"`
}

func (p *windowGitHubPull) leave(fact, cause string) {
	if p.Causes == nil {
		p.Causes = map[string]string{}
	}
	p.Causes[fact] = cause
}

type windowOpenRead struct {
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
		DefaultBranch *struct {
			Name   string             `json:"name"`
			Target windowReadinessOID `json:"target"`
		} `json:"defaultBranchRef"`
		PullRequests *struct {
			PageInfo struct {
				HasNextPage *bool  `json:"hasNextPage"`
				EndCursor   string `json:"endCursor"`
			} `json:"pageInfo"`
			Nodes []windowGitHubPull `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

func (r *WindowReconcile) openListQuery(repositoryFields string) string {
	return `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner ` + repositoryFields + `pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + windowCorePullSelection + `}}}rateLimit{cost}}`
}

type censusOpenPage windowOpenRead

// CensusOpenInventory reads the complete open pull request list without recording window facts.
func (r *WindowReconcile) CensusOpenInventory(ctx context.Context, repo string) (OpenPullInventory, error) {
	target, err := settingRepo(repo)
	if err != nil {
		return OpenPullInventory{}, err
	}
	var base string
	inventory := OpenPullInventory{Repo: repo, Heads: make(map[int]string), DirectBase: &base}
	query := r.openListQuery("defaultBranchRef{target{oid}} ")
	var cost windowPassCost
	var cursor *string
	for {
		var data censusOpenPage
		started, err := r.query(ctx, target, query,
			map[string]any{"owner": target.owner, "name": target.name, "cursor": cursor}, &data, &cost)
		if err != nil {
			return OpenPullInventory{}, err
		}
		repository := data.Repository
		if repository == nil || repository.PullRequests == nil || !strings.EqualFold(repository.NameWithOwner, repo) {
			return OpenPullInventory{}, fmt.Errorf("the open pull request list did not answer for %s", repo)
		}
		if cursor == nil {
			inventory.PassAt = started
			if branch := repository.DefaultBranch; branch != nil {
				base = branch.Target.OID
			}
		}
		pulls := repository.PullRequests
		if pulls.PageInfo.HasNextPage == nil || pulls.Nodes == nil {
			return OpenPullInventory{}, errors.New("the open pull request list returned an incomplete page")
		}
		for _, pull := range pulls.Nodes {
			if pull.Number <= 0 || pull.State != "OPEN" || pull.Head == "" {
				return OpenPullInventory{}, fmt.Errorf("the open pull request list returned an incomplete open head for #%d", pull.Number)
			}
			if _, duplicate := inventory.Heads[pull.Number]; duplicate {
				return OpenPullInventory{}, fmt.Errorf("the open pull request list returned #%d more than once", pull.Number)
			}
			inventory.Heads[pull.Number] = pull.Head
		}
		if err := ctx.Err(); err != nil {
			return OpenPullInventory{}, err
		}
		if !*pulls.PageInfo.HasNextPage {
			return inventory, nil
		}
		if cursor == nil {
			query = r.openListQuery("")
		}
		if cursor, err = nextWindowCursor(cursor, windowPage{EndCursor: pulls.PageInfo.EndCursor}); err != nil {
			return OpenPullInventory{}, err
		}
	}
}

type windowDirectRead struct {
	Repository *windowDirectRepository `json:"repository"`
}

type windowDirectRepository struct {
	NameWithOwner string
	Pulls         map[string]*windowGitHubPull
	refusals      map[string]string
	failures      map[string]error
	stackFailures map[string]error
}

// UnmarshalJSON reads the repository's nameWithOwner and every other field as an aliased pull
// request.
func (d *windowDirectRepository) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	d.Pulls = make(map[string]*windowGitHubPull, len(fields))
	for key, field := range fields {
		if key == "nameWithOwner" {
			if err := json.Unmarshal(field, &d.NameWithOwner); err != nil {
				return err
			}
			continue
		}
		var pull *windowGitHubPull
		if err := json.Unmarshal(field, &pull); err != nil {
			return err
		}
		d.Pulls[key] = pull
	}
	return nil
}

func nextWindowCursor(cursor *string, page windowPage) (*string, error) {
	if page.EndCursor == "" || (cursor != nil && *cursor == page.EndCursor) {
		return nil, errors.New("a page cursor did not advance")
	}
	return new(page.EndCursor), nil
}

func acceptWindowErrors(dest any, errs []windowGraphQLError) error {
	for _, e := range errs {
		part := func(i int) string {
			if len(e.Path) > i {
				field, _ := e.Path[i].(string)
				return field
			}
			return ""
		}
		var pull *windowGitHubPull
		var refused string
		switch data := dest.(type) {
		case *windowOpenRead:
			if len(e.Path) >= 4 && e.Path[0] == "repository" && e.Path[1] == "pullRequests" && e.Path[2] == "nodes" &&
				data.Repository != nil && data.Repository.PullRequests != nil {
				if i, ok := e.Path[3].(float64); ok && i >= 0 && int(i) < len(data.Repository.PullRequests.Nodes) {
					pull, refused = &data.Repository.PullRequests.Nodes[int(i)], part(4)
				}
			}
			switch {
			case pull == nil:
				return windowGraphQLRefusal(e)
			case pull.Refused != "":
				continue
			case pull.Number <= 0 || refused != "stack":
				pull.Refused = e.answer()
				continue
			}
		case *windowDirectRead:
			alias, ok := "", len(e.Path) >= 2 && e.Path[0] == "repository" && data.Repository != nil
			if ok {
				alias, ok = e.Path[1].(string)
			}
			if !ok {
				return windowGraphQLRefusal(e)
			}
			var named bool
			pull, named = data.Repository.Pulls[alias]
			refused = part(2)
			switch {
			case data.Repository.failures[alias] != nil:
				continue
			case pull != nil && refused == "stack":
				if e.Type != "NOT_FOUND" {
					data.Repository.refuseStack(alias, windowGraphQLRefusal(e))
				}
			case len(e.Path) == 2 && pull == nil:
				var failure error
				if e.Type != "NOT_FOUND" {
					failure = windowGraphQLRefusal(e)
				}
				data.Repository.refuse(alias, e.answer(), failure)
				continue
			case named:
				data.Repository.refuse(alias, e.answer(), windowGraphQLRefusal(e))
				continue
			default:
				return windowGraphQLRefusal(e)
			}
		default:
			return windowGraphQLRefusal(e)
		}
		pull.StackUnread = true
		pull.leave(mergewindow.UnreadStack, e.answer())
	}
	return nil
}

func (d *windowDirectRepository) refuse(alias, answer string, failure error) {
	if d.refusals == nil {
		d.refusals = map[string]string{}
	}
	d.Pulls[alias], d.refusals[alias] = nil, answer
	if failure != nil {
		if d.failures == nil {
			d.failures = map[string]error{}
		}
		d.failures[alias] = failure
	}
}

func (d *windowDirectRepository) refuseStack(alias string, failure error) {
	if d.stackFailures == nil {
		d.stackFailures = map[string]error{}
	}
	d.stackFailures[alias] = failure
}
