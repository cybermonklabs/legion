package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const windowOpinionsPerQuery = 100

// PullOpinions is GitHub's answer about one pull request: its head, and the latest opinion of each
// reviewer who can write to the repository.
type PullOpinions struct {
	Head     string
	Opinions []PullRequestReview
}

// ReadOpinions asks GitHub for the opinions of the pull requests numbers of repo, by the filter of the
// window's own reads (windowReviewArgs). A pull request that GitHub does not answer for whole is left out.
func ReadOpinions(ctx context.Context, github *githubapp.Client, repo string, numbers []int) (map[int]PullOpinions, error) {
	named, err := settingRepo(repo)
	if err != nil {
		return nil, err
	}
	token, err := github.RepositoryToken(ctx, named.owner, named.name)
	if err != nil {
		return nil, err
	}
	ask := func(query string, vars, dest any) error {
		body, status, header, err := github.GraphQL(ctx, token, query, vars)
		if err != nil {
			return err
		}
		if err := githubapp.CheckResponse(status, header, body); err != nil {
			return err
		}
		var answer struct {
			Data   json.RawMessage      `json:"data"`
			Errors []windowGraphQLError `json:"errors"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return err
		}
		if len(answer.Data) == 0 || string(answer.Data) == "null" {
			if len(answer.Errors) > 0 {
				return windowGraphQLRefusal(answer.Errors[0])
			}
			return errors.New("GitHub answered no data")
		}
		if err := json.Unmarshal(answer.Data, dest); err != nil {
			return err
		}
		return acceptWindowErrors(dest, answer.Errors)
	}
	answered := make(map[int]PullOpinions, len(numbers))
	for asked := range slices.Chunk(numbers, windowOpinionsPerQuery) {
		query, vars := windowPullsQuery(named, asked, func(int) string {
			return `number headRefOid latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReviewNodes + `}`
		})
		var data windowDirectRead
		if err := ask(query, vars, &data); err != nil {
			return nil, fmt.Errorf("read the reviews of %d pull requests of %s: %w", len(asked), repo, err)
		}
		if data.Repository == nil {
			return nil, fmt.Errorf("GitHub answered no repository %s", repo)
		}
		for i, number := range asked {
			pull := data.Repository.Pulls[fmt.Sprintf("p%d", i)]
			if pull == nil || pull.Number != number {
				continue
			}
			err := finishWindowReviews(pull, func(cursor string) (*windowGitHubPull, error) {
				var page windowReviewPageRead
				if err := ask(windowReviewPageQuery, windowReviewPageVariables{Owner: named.owner, Name: named.name, Number: number, Cursor: cursor}, &page); err != nil || page.Repository == nil {
					return nil, err
				}
				return page.Repository.Pull, nil
			})
			if err != nil {
				return nil, fmt.Errorf("read the reviews of %s#%d: %w", repo, number, err)
			}
			if pull.ReviewsUnread {
				continue
			}
			read := PullOpinions{Head: pull.Head}
			for _, v := range pull.Reviews.Nodes {
				if v.opinion() {
					read.Opinions = append(read.Opinions, PullRequestReview{Repo: named.full, Number: number, Reviewer: windowReviewer(v.Author.Login),
						ReviewID: v.DatabaseID, State: v.State, CommitSHA: v.Commit.OID, SubmittedAt: v.SubmittedAt})
				}
			}
			answered[number] = read
		}
	}
	return answered, nil
}
