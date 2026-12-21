package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Client is the bot's side of one runner's API.
type Client interface {
	Start(context.Context, Request) (string, error)
	Result(context.Context, string) (Result, error)
	Cancel(context.Context, string) error
	Health(context.Context) (Health, error)
}

// NewHTTPClient is a Client of the runner at baseURL. Each request carries the token tokenFile
// holds as its bearer credential, read again for each request, since the kubelet rewrites a
// projected token before it expires; a token file that cannot be read fails the call.
func NewHTTPClient(baseURL, tokenFile string, hc *http.Client) Client {
	return &httpClient{base: strings.TrimRight(baseURL, "/"), tokenFile: tokenFile, hc: hc}
}

type httpClient struct {
	base      string
	tokenFile string
	hc        *http.Client
}

func (c *httpClient) Start(ctx context.Context, req Request) (string, error) {
	var result Result
	if err := c.call(ctx, http.MethodPost, "/v1/runs", req, &result, http.StatusAccepted, http.StatusOK); err != nil {
		return "", err
	}
	return result.Run, nil
}

func (c *httpClient) Result(ctx context.Context, run string) (Result, error) {
	var result Result
	err := c.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(run), nil, &result, http.StatusOK)
	return result, err
}

func (c *httpClient) Cancel(ctx context.Context, run string) error {
	return c.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/cancel", nil, &Result{}, http.StatusOK)
}

func (c *httpClient) Health(ctx context.Context) (Health, error) {
	var health Health
	err := c.call(ctx, http.MethodGet, "/v1/health", nil, &health, http.StatusOK)
	return health, err
}

func (c *httpClient) call(ctx context.Context, method, path string, body, out any, want ...int) error {
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return fmt.Errorf("merge bot runner: the token file cannot be read: %w", err)
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	for _, status := range want {
		if resp.StatusCode == status {
			return json.Unmarshal(data, out)
		}
	}
	refusal := &APIError{Status: resp.StatusCode}
	if json.Unmarshal(data, refusal) != nil || refusal.Code == "" {
		refusal.Code, refusal.Message = "unexpected_status", resp.Status
	}
	return refusal
}
