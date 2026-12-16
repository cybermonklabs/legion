package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// RepositoryAuthority reads the repository's numeric id and visibility under as, without file
// data. A PRIVATE or INTERNAL answer under a user's token proves that user's read access.
// A PUBLIC answer proves only public visibility. Missing visibility proves nothing.
func (c *Client) RepositoryAuthority(ctx context.Context, as Credential, owner, repo string) (Repository, error) {
	body, status, _, err := c.graphQLAs(ctx, as,
		"query GitHubSnippetAuthority($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { databaseId visibility } }",
		map[string]any{"owner": owner, "name": repo}, responseLimit)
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
	return Repository{ID: answer.Data.Repository.ID, Visibility: answer.Data.Repository.Visibility}, nil
}

// RepositoryAuthorityREST reads the same evidence over REST. A user token uses UserScope,
// independently of the App's and other users' scopes. It is useful when GraphQL's points are spent.
// Only the explicit visibility field counts. The private flag never supplies omitted visibility.
func (c *Client) RepositoryAuthorityREST(ctx context.Context, as Credential, owner, repo string) (Repository, error) {
	if c == nil {
		return Repository{}, ErrNoAppKey
	}
	body, status, header, err := c.request(ctx, c.scopeOf(as), http.MethodGet,
		c.base+"/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo), c.authorization(as), mediaTypeJSON, "", nil, responseLimit)
	if err != nil {
		return Repository{}, err
	}
	if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
		return Repository{}, limited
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
	return Repository{ID: answer.ID, Visibility: strings.ToUpper(answer.Visibility)}, nil
}
