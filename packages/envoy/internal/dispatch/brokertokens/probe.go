package brokertokens

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/redact"
)

const gitHubAPI = "https://api.github.com"

const readTimeout = 30 * time.Second

func (c *Client) Probe(ctx context.Context, apiBase string, repos, profiles []string, counted *githubrate.Counter) map[string]error {
	if apiBase == "" {
		apiBase = gitHubAPI
	}
	apiBase = strings.TrimRight(apiBase, "/")
	failed := map[string]error{}
	base := c.HTTPClient()
	defer base.CloseIdleConnections()
	client := *base
	if counted != nil {
		client.Transport = counted.CountingTransport(apiBase, client.Transport)
	}
	for _, profile := range profiles {
		grant, err := c.Grant(ctx, profile)
		if err != nil {
			failed[profile] = err
			continue
		}
		for _, repo := range repos {
			if err := readRepository(WithGrant(ctx, grant), &client, apiBase, repo, grant.Placeholder); err != nil {
				failed[profile] = err
				break
			}
		}
	}
	return failed
}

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
