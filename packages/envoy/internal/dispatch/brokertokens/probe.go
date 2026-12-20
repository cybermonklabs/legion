package brokertokens

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redact"
)

// gitHubAPI is GitHub's REST API, which a probe reads where its caller names no other.
const gitHubAPI = "https://api.github.com"

// readTimeout bounds one repository read through the airlock proxy.
const readTimeout = 30 * time.Second

// Probe asks once for each profile's grant and reads each of repos through it: GET
// /repos/{owner}/{name} at apiBase, GitHub's API where it is empty, through the airlock proxy with
// the grant's placeholder as its token. It answers why each profile that failed did; a profile it
// does not name was granted and read every repository.
func (c *Client) Probe(ctx context.Context, apiBase string, repos, profiles []string) map[string]error {
	if apiBase == "" {
		apiBase = gitHubAPI
	}
	apiBase = strings.TrimRight(apiBase, "/")
	failed := map[string]error{}
	client := c.HTTPClient()
	defer client.CloseIdleConnections()
	for _, profile := range profiles {
		grant, err := c.Grant(ctx, profile)
		if err != nil {
			failed[profile] = err
			continue
		}
		for _, repo := range repos {
			if err := readRepository(WithGrant(ctx, grant), client, apiBase, repo, grant.Placeholder); err != nil {
				failed[profile] = err
				break
			}
		}
	}
	return failed
}

// readRepository is one GET /repos/{repo} with token, which must answer 200.
func readRepository(ctx context.Context, client *http.Client, apiBase, repo, token string) error {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	target := apiBase + "/repos/" + repo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("GET %s: %w", redact.URL(target), err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s through the airlock proxy: %w", redact.URL(target), redact.Cause(err, apiBase))
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s through the airlock proxy answered HTTP %d", redact.URL(target), resp.StatusCode)
	}
	return nil
}
