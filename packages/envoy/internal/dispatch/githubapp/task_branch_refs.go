package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
)

// BranchesMatching returns live refs under a branch prefix, not commit-ish matches.
func (c *Client) BranchesMatching(ctx context.Context, token, owner, repo, prefix string) (map[string]string, error) {
	path := RepoPath(owner, repo) + "/git/matching-refs/heads/" + url.PathEscape(prefix)
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	if err := c.readBranchRecovery(ctx, token, path, &refs); err != nil {
		return nil, err
	}
	if refs == nil {
		return nil, fmt.Errorf("GitHub did not list matching refs for %s on %s/%s", prefix, owner, repo)
	}
	heads := make(map[string]string, len(refs))
	for _, item := range refs {
		branch, ok := strings.CutPrefix(item.Ref, "refs/heads/")
		if !ok || !strings.HasPrefix(branch, prefix) || item.Object.Type != "commit" ||
			!commitid.Valid(item.Object.SHA) || commitid.Zero(item.Object.SHA) {
			return nil, fmt.Errorf("GitHub returned an invalid branch ref %q for %s on %s/%s", item.Ref, prefix, owner, repo)
		}
		heads[branch] = item.Object.SHA
	}
	return heads, nil
}

func (c *Client) LatestBranchActivity(ctx context.Context, token, owner, repo, branch string) (cievidence.RefActivity, error) {
	query := url.Values{"ref": {"refs/heads/" + branch}, "per_page": {"1"}, "direction": {"desc"}}
	var activity []cievidence.RefActivity
	if err := c.readBranchRecovery(ctx, token, RepoPath(owner, repo)+"/activity?"+query.Encode(), &activity); err != nil {
		return cievidence.RefActivity{}, err
	}
	if len(activity) == 0 {
		return cievidence.RefActivity{}, nil
	}
	return activity[0], nil
}

func (c *Client) readBranchRecovery(ctx context.Context, token, path string, into any) error {
	target := c.base + path
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode %s: %w", ShownBody(target), ShownErr(err))
	}
	return nil
}
