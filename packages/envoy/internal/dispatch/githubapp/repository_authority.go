package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type repositoryVariables struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

func (c *Client) RepositoryAuthority(ctx context.Context, as Credential, owner, repo string) (Repository, error) {
	body, status, _, _, err := c.graphQLAs(ctx, as,
		"query GitHubSnippetAuthority($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { databaseId visibility } }",
		repositoryVariables{Name: repo, Owner: owner}, responseLimit, GraphQLTargeted)
	if err != nil {
		return Repository{}, err
	}
	if status != http.StatusOK {
		return Repository{}, fmt.Errorf("repository authority: %s", StatusText(status, body))
	}
	var answer struct {
		Data struct {
			Repository *struct {
				ID         int64  `json:"databaseId"`
				Visibility string `json:"visibility"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Repository{}, fmt.Errorf("decode repository authority: %w", ShownErr(err))
	}
	if answer.Data.Repository == nil {
		for _, entry := range answer.Errors {
			if entry.Type != "NOT_FOUND" {
				return Repository{}, fmt.Errorf("GitHub could not answer repository authority")
			}
		}
		return Repository{}, ErrRepositoryUnreadable
	}
	if len(answer.Errors) != 0 {
		return Repository{}, fmt.Errorf("GitHub could not answer repository authority")
	}
	if answer.Data.Repository.ID <= 0 {
		return Repository{}, fmt.Errorf("%w: GitHub answered no id of %s/%s", ErrRepositoryUnreadable, owner, repo)
	}
	return Repository{ID: answer.Data.Repository.ID, Visibility: answer.Data.Repository.Visibility}, nil
}

func (c *Client) RepositoryAuthorityREST(ctx context.Context, as Credential, owner, repo string) (Repository, error) {
	if c == nil {
		return Repository{}, ErrNoAppKey
	}
	body, status, _, err := c.readREST(ctx, http.MethodGet,
		c.base+"/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo), c.bearer(as), restOptions{scope: c.scopeOf(as)})
	if err != nil {
		return Repository{}, err
	}
	if status == http.StatusNotFound || status == http.StatusForbidden || status == http.StatusUnauthorized {
		return Repository{}, ErrRepositoryUnreadable
	}
	if status != http.StatusOK {
		return Repository{}, fmt.Errorf("repository authority: %s", StatusText(status, body))
	}
	var answer struct {
		ID         int64  `json:"id"`
		Visibility string `json:"visibility"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Repository{}, fmt.Errorf("decode repository authority: %w", ShownErr(err))
	}
	if answer.ID <= 0 {
		return Repository{}, fmt.Errorf("%w: GitHub answered no id of %s/%s", ErrRepositoryUnreadable, owner, repo)
	}
	return Repository{ID: answer.ID, Visibility: strings.ToUpper(answer.Visibility)}, nil
}
