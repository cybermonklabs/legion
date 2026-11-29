package conflicts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client calls a conflict worker's API.
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient calls the worker at baseURL through client, or through a client with a 5-minute
// timeout when client is nil.
func NewClient(baseURL string, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: client}
}

func (c *Client) post(ctx context.Context, path string, request, response any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode the conflict worker's request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("make the conflict worker's request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call the conflict worker: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		reason, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("the conflict worker answered %s %s: %s", req.URL.Path, res.Status, strings.TrimSpace(string(reason)))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponseBytes)).Decode(response); err != nil {
		return fmt.Errorf("read the conflict worker's answer: %w", err)
	}
	return nil
}

// Conflicts asks the worker req's questions; the response holds one answer per question, in
// order, and a response of any other length is an error.
func (c *Client) Conflicts(ctx context.Context, req Request) (Response, error) {
	var res Response
	if err := c.post(ctx, "/v1/conflicts", req, &res); err != nil {
		return Response{}, err
	}
	if len(res.Answers) != len(req.Questions) {
		return Response{}, fmt.Errorf("the conflict worker answered %d of %d questions", len(res.Answers), len(req.Questions))
	}
	return res, nil
}

// ForwardMerges asks the worker whether each pair's To is its From plus merges alone; the
// response holds one answer per pair, in order, and a response of any other length is an error.
func (c *Client) ForwardMerges(ctx context.Context, req ForwardMergeRequest) (ForwardMergeResponse, error) {
	var res ForwardMergeResponse
	if err := c.post(ctx, "/v1/forward-merges", req, &res); err != nil {
		return ForwardMergeResponse{}, err
	}
	if len(res.Answers) != len(req.Pairs) {
		return ForwardMergeResponse{}, fmt.Errorf("the conflict worker answered %d of %d forward-merge pairs", len(res.Answers), len(req.Pairs))
	}
	return res, nil
}
