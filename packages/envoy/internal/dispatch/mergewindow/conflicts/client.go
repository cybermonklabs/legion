package conflicts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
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

// URL names the worker a client calls, so a compatibility warning identifies the older build.
func (c *Client) URL() string { return c.baseURL }

type workerRequest interface {
	fetchToken() string
}

func (c *Client) post(ctx context.Context, path string, request workerRequest, response any) error {
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode the conflict worker's request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("make the conflict worker's request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	fetchToken := request.fetchToken()
	scrub := func(text string) string {
		if fetchToken == "" {
			return text
		}
		return strings.ReplaceAll(text, fetchToken, "[redacted]")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call the conflict worker: %s", scrub(err.Error()))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		const reasonBytes = 512
		// Read past reasonBytes, so that a longer body reaches clip as one to cut and loses the
		// character the cut splits, and far enough to finish any token that starts in the first
		// reasonBytes raw bytes.
		reason, readErr := io.ReadAll(io.LimitReader(res.Body, reasonBytes+int64(max(len(fetchToken), 1))))
		status := scrub(res.Status)
		if readErr != nil {
			return fmt.Errorf("the conflict worker answered %s %s: its error body could not be read", req.URL.Path, status)
		}
		text := string(reason)
		end := min(len(text), reasonBytes)
		if fetchToken != "" && len(text) > reasonBytes {
			// Keep the raw prefix, extending it only to finish a token it contains. Redacting
			// earlier echoes must not pull a partial token from the read boundary into view.
			for start := 0; start < end; {
				at := strings.Index(text[start:], fetchToken)
				if at < 0 || start+at >= end {
					break
				}
				start += at + len(fetchToken)
				end = max(end, start)
			}
		}
		return fmt.Errorf("the conflict worker answered %s %s: %s", req.URL.Path, status, strings.TrimSpace(clip(scrub(clip(text, end)), reasonBytes)))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponseBytes)).Decode(response); err != nil {
		return fmt.Errorf("read the conflict worker's answer: %s", scrub(err.Error()))
	}
	return nil
}

// Conflicts asks the worker req's questions, at most 64 (the worker refuses more); the response
// holds one answer per question, in order, and a response of any other length is an error.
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

// ForwardMerges asks the worker, for each pair, whether To only merges Base into From and resolves
// no conflict doing so: From is an ancestor of To, and every commit From..To adds that Base lacks
// is a merge of two parents of which Base holds at least one, the first or the second, and whose
// tree is the tree a clean re-merge of its two parents writes (ForwardMergeAnswer). It also lists
// the conflict merges of each range, even when From is not an ancestor of To. The worker answers
// at most 64 pairs a request and refuses more, so ForwardMerges sends any number of pairs 64 at a
// time and joins the answers in the pairs' order. A failed request, or a response of the wrong
// length, fails the whole call.
func (c *Client) ForwardMerges(ctx context.Context, req ForwardMergeRequest) (ForwardMergeResponse, error) {
	res := ForwardMergeResponse{Answers: make([]ForwardMergeAnswer, 0, len(req.Pairs))}
	for pairs := range slices.Chunk(req.Pairs, maxQuestions) {
		part := req
		part.Pairs = pairs
		var got ForwardMergeResponse
		if err := c.post(ctx, "/v1/forward-merges", part, &got); err != nil {
			return ForwardMergeResponse{}, err
		}
		if len(got.Answers) != len(pairs) {
			return ForwardMergeResponse{}, fmt.Errorf("the conflict worker answered %d of %d forward-merge pairs", len(got.Answers), len(pairs))
		}
		res.Answers = append(res.Answers, got.Answers...)
	}
	return res, nil
}
