package conflicts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

// workerRequest is a request to the worker, with every credential it carries: its fetch token, and
// its proxy's password where it names a proxy. No error of the call prints either.
type workerRequest interface {
	secrets() []string
}

// workerRequestError keeps the scrubbed diagnostic and only a standard context sentinel.
// It retains neither the source error nor a caller-supplied context cause.
type workerRequestError struct {
	message    string
	contextErr error
}

func (e workerRequestError) Error() string { return e.message }

// Is matches the context sentinel the error keeps. It names each sentinel ctx.Err() answers, so the
// capability census can read which errors it matches (program.Matches).
func (e workerRequestError) Is(target error) bool {
	return target == context.Canceled && e.contextErr == context.Canceled ||
		target == context.DeadlineExceeded && e.contextErr == context.DeadlineExceeded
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
	secrets := slices.DeleteFunc(request.secrets(), func(secret string) bool { return secret == "" })
	longest := 1
	for _, secret := range secrets {
		longest = max(longest, len(secret))
	}
	scrub := func(text string) string {
		for _, secret := range secrets {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
		return text
	}
	failure := func(prefix string, err error) error {
		end := ctx.Err()
		if end != nil {
			// A custom cause may contain secrets unrelated to the fetch token. Compare it only;
			// never retain or print it. Standard context ends keep the scrubbed diagnostic.
			if context.Cause(ctx) != end {
				err = end
			}
		} else if errors.Is(err, context.Canceled) {
			end = context.Canceled
		} else if errors.Is(err, context.DeadlineExceeded) {
			end = context.DeadlineExceeded
		}
		return workerRequestError{message: prefix + scrub(err.Error()), contextErr: end}
	}
	res, err := c.http.Do(req)
	if err != nil {
		return failure("call the conflict worker: ", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		const reasonBytes = 512
		// Read past reasonBytes, so that a longer body reaches clip as one to cut and loses the
		// character the cut splits, and far enough to finish any secret that starts in the first
		// reasonBytes raw bytes.
		reason, readErr := io.ReadAll(io.LimitReader(res.Body, reasonBytes+int64(longest)))
		status := scrub(res.Status)
		if readErr != nil {
			return fmt.Errorf("the conflict worker answered %s %s: its error body could not be read", req.URL.Path, status)
		}
		if path == "/v1/staging" && res.StatusCode == http.StatusConflict {
			var refusal stagingRefusal
			if json.Unmarshal(reason, &refusal) == nil && refusal.Code == staleStackCode && refusal.Number > 0 {
				return &StaleStackError{Number: refusal.Number}
			}
		}
		text := string(reason)
		end := min(len(text), reasonBytes)
		if len(text) > reasonBytes {
			// Keep the raw prefix, extending it only to finish a secret it contains. Redacting
			// earlier echoes must not pull a partial secret from the read boundary into view; one
			// secret's extension can reach into another's, so it extends until neither does.
			for extended := true; extended; {
				extended = false
				for _, secret := range secrets {
					for start := 0; start < end; {
						at := strings.Index(text[start:], secret)
						if at < 0 || start+at >= end {
							break
						}
						start += at + len(secret)
						if start > end {
							end, extended = start, true
						}
					}
				}
			}
		}
		return fmt.Errorf("the conflict worker answered %s %s: %s", req.URL.Path, status, strings.TrimSpace(clip(scrub(clip(text, end)), reasonBytes)))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxResponseBytes)).Decode(response); err != nil {
		return failure("read the conflict worker's answer: ", err)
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

// ForwardMerges asks the worker, for each pair, for both rules in ForwardMergeAnswer:
// ForwardMergeOnly accepts only clean base merges whose re-merge writes the recorded tree;
// BaseMergesOnly accepts every base merge whatever tree it records, one whose re-merge conflicts
// or writes another tree among them. Both require From to be an ancestor of To and each commit
// From..To adds that Base lacks to have two parents, at least one held by Base in either
// position. A commit beside a Base commit its other parent already holds counts for either rule
// only where it records that other parent's tree. It also lists the conflict merges of each range,
// even when From is not an ancestor of To. The worker answers at most 64 pairs a request and
// refuses more, so ForwardMerges sends any number of pairs 64 at a time, one request after
// another, each under ctx and, where ctx has a deadline, carrying it as the request's Deadline,
// by which the worker answers what it has.
// The response holds one answer per pair, in the pairs' order: the answers of each request that
// completed, and, for each pair of a request that failed or answered the wrong number of pairs,
// or that was never sent because ctx had ended, an error answer saying which. A request that
// fails does not stop the ones after it, unless ctx has ended. The error joins the error of each
// request whose pairs have those answers (errors.Join), and is nil where every request completed.
func (c *Client) ForwardMerges(ctx context.Context, req ForwardMergeRequest) (ForwardMergeResponse, error) {
	if deadline, ok := ctx.Deadline(); ok {
		req.Deadline = deadline
	}
	res := ForwardMergeResponse{Answers: make([]ForwardMergeAnswer, 0, len(req.Pairs))}
	var errs []error
	unanswered := func(pairs []ForwardMergePair, err error) {
		errs = append(errs, err)
		for _, pair := range pairs {
			res.Answers = append(res.Answers, forwardErrorAnswer(pair, err))
		}
	}
	for pairs := range slices.Chunk(req.Pairs, maxQuestions) {
		if err := ctx.Err(); err != nil {
			rest := req.Pairs[len(res.Answers):]
			unanswered(rest, fmt.Errorf("sent no request for the last %d forward-merge pairs, since the call's context had ended: %w", len(rest), err))
			break
		}
		part := req
		part.Pairs = pairs
		var got ForwardMergeResponse
		if err := c.post(ctx, "/v1/forward-merges", part, &got); err != nil {
			unanswered(pairs, err)
			continue
		}
		if len(got.Answers) != len(pairs) {
			unanswered(pairs, fmt.Errorf("the conflict worker answered %d of %d forward-merge pairs", len(got.Answers), len(pairs)))
			continue
		}
		res.Answers = append(res.Answers, got.Answers...)
	}
	return res, errors.Join(errs...)
}

// Stage asks the worker to build a staging chain and, with Push, push its ref.
func (c *Client) Stage(ctx context.Context, req StageRequest) (StageAnswer, error) {
	var res StageAnswer
	err := c.post(ctx, "/v1/staging", req, &res)
	return res, err
}

// DeleteStagingRefs asks the worker to delete only the staging refs in req.
func (c *Client) DeleteStagingRefs(ctx context.Context, req DeleteRefsRequest) error {
	var res struct{}
	return c.post(ctx, "/v1/staging-refs/delete", req, &res)
}
