package brokertokens

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/redact"
)

const gitHubAPI = "https://api.github.com"

const readTimeout = 30 * time.Second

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

// ProbeEach asks for one grant of profile and reads each repository with it. It answers the
// grant's failure, or else the failure of each repository that did not pass: a read that no one
// answered ends the probe, and its error stands for that repository and every one after it; a
// refused read does not end it.
func (c *Client) ProbeEach(ctx context.Context, apiBase string, repos []string, profile string) (map[string]error, error) {
	if apiBase == "" {
		apiBase = gitHubAPI
	}
	apiBase = strings.TrimRight(apiBase, "/")
	client := c.HTTPClient()
	defer client.CloseIdleConnections()
	grant, err := c.Grant(ctx, profile)
	if err != nil {
		return nil, err
	}
	failed := map[string]error{}
	for i, repo := range repos {
		err := readRepository(WithGrant(ctx, grant), client, apiBase, repo, grant.Placeholder)
		if err == nil {
			continue
		}
		if Unanswered(err) || ctx.Err() != nil {
			for _, rest := range repos[i:] {
				failed[rest] = err
			}
			break
		}
		failed[repo] = err
	}
	return failed, nil
}

type readRefused struct {
	target string
	status int
}

func (e *readRefused) Error() string {
	return fmt.Sprintf("GET %s through the airlock proxy answered HTTP %d", redact.URL(e.target), e.status)
}

// Unanswered reports a Grant or a Probe that failed with no decision by the broker, the airlock
// proxy, Google's identity services or GitHub, so the same call can succeed later with nothing changed.
func Unanswered(err error) bool {
	var tunnel *TunnelRefused
	var read *readRefused
	switch {
	case errors.As(err, &tunnel):
		return httpoutage.Is(tunnel.Status)
	case errors.As(err, &read):
		return httpoutage.Is(read.status)
	}
	return cipherclient.Unanswered(err)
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
		return &readRefused{target: target, status: resp.StatusCode}
	}
	return nil
}
