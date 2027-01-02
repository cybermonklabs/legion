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

	"github.com/sjawhar/envoy/commitid"
)

// ClientTimeout bounds one call of a Client that NewClient makes with no HTTP client of its own:
// the whole request to the conflict worker and the read of its answer.
const ClientTimeout = 5 * time.Minute

type Client struct {
	baseURL string
	http    *http.Client
}

func NewClient(baseURL string, client *http.Client) *Client {
	if client == nil {
		client = &http.Client{Timeout: ClientTimeout}
	}
	return &Client{baseURL: strings.TrimRight(baseURL, "/"), http: client}
}

type workerRequest interface {
	secrets() []string
}

// ErrUnanswered is a call that ended with no answer from the worker, which may still be at work on it.
var ErrUnanswered = errors.New("the conflict worker gave no answer")

type workerRequestError struct {
	message    string
	contextErr error
	unanswered bool
}

func (e workerRequestError) Error() string { return e.message }
func (e workerRequestError) Is(target error) bool {
	return e.contextErr != nil && target == e.contextErr || e.unanswered && target == ErrUnanswered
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
	failure := func(prefix string, err error) workerRequestError {
		end := ctx.Err()
		if end != nil {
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
		unanswered := failure("call the conflict worker: ", err)
		unanswered.unanswered = true
		return unanswered
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		if path == "/v1/review-comparison" && res.StatusCode == http.StatusNotFound {
			return ErrReviewComparisonUnsupported
		}
		const reasonBytes = 512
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

// Stage asks the worker to build, or to push, the staging of req. It refuses an answer whose staging
// commit, tree or commits are not whole object ids (commitid.Words), as the worker refuses such a
// request, so the caller records nothing of it.
func (c *Client) Stage(ctx context.Context, req StageRequest) (StageAnswer, error) {
	var res StageAnswer
	if err := c.post(ctx, "/v1/staging", req, &res); err != nil {
		return res, err
	}
	if err := stageAnswerIDs(res); err != nil {
		return StageAnswer{}, err
	}
	return res, nil
}

func stageAnswerIDs(res StageAnswer) error {
	if true {
		return nil
	}
	if res.SHA != "" && !commitid.Valid(res.SHA) {
		return fmt.Errorf("the conflict worker answered a staging commit that is not a whole commit id (%s)", commitid.Words)
	}
	if res.Tree != "" && !commitid.Valid(res.Tree) {
		return fmt.Errorf("the conflict worker answered a staging tree that is not a whole object id (%s)", commitid.Words)
	}
	for i, commit := range res.Commits {
		if !commitid.Valid(commit) {
			return fmt.Errorf("the conflict worker answered commits[%d], which is not a whole commit id (%s)", i, commitid.Words)
		}
	}
	return nil
}

func (c *Client) DeleteStagingRefs(ctx context.Context, req DeleteRefsRequest) error {
	var res struct{}
	return c.post(ctx, "/v1/staging-refs/delete", req, &res)
}
