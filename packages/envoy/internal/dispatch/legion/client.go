package legion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

const StatePath = "/legion/v1/state"

const RequestTimeout = 60 * time.Second

const stateView = "observed"

const ResponseLimit = 64 << 20

var ErrUnavailable = errors.New("the Legion daemon could not be read")

var ErrResponseTooLarge = fmt.Errorf("the answer is over the %d-byte cap", ResponseLimit)

type responseTooLarge struct {
	size     int64
	declared bool
}

func (e responseTooLarge) Error() string {
	if e.declared {
		return fmt.Sprintf("the answer of %d bytes is over the %d-byte cap", e.size, ResponseLimit)
	}
	return fmt.Sprintf("the answer is over the %d-byte cap: it declares no Content-Length, and the read stopped at %d bytes", ResponseLimit, e.size)
}

func (responseTooLarge) Unwrap() error { return ErrResponseTooLarge }

type Client struct {
	baseURL string
	http    *http.Client
	bearer  string
}

type Option func(*Client)

func WithBearer(token string) Option {
	return func(c *Client) { c.bearer = token }
}

func New(baseURL string, options ...Option) *Client {
	client := &Client{
		baseURL: strings.TrimSuffix(strings.TrimSpace(baseURL), "/"),
		http: &http.Client{
			Timeout:       RequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	for _, option := range options {
		option(client)
	}
	return client
}

func callFailure(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		err = opErr.Err
	}
	return err
}

func (c *Client) get(ctx context.Context, path, view string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: build GET %s: %v", ErrUnavailable, path, err)
	}
	if c.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	request.URL.RawQuery = url.Values{"view": {view}}.Encode()
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: GET %s: %v", ErrUnavailable, path, callFailure(err))
	}
	return response, nil
}

func (c *Client) State(ctx context.Context) (State, int64, error) {
	response, err := c.get(ctx, StatePath, stateView)
	if err != nil {
		return State{}, 0, err
	}
	defer response.Body.Close()
	body, read, err := readBounded(response.Body, response.ContentLength)
	if err != nil {
		return State{}, read, fmt.Errorf("%w: GET %s: %w", ErrUnavailable, StatePath, err)
	}
	if response.StatusCode != http.StatusOK {
		return State{}, read, fmt.Errorf("%w: GET %s answered %d", ErrUnavailable, StatePath, response.StatusCode)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil {
		return State{}, read, fmt.Errorf("%w: decode GET %s: %v", ErrUnavailable, StatePath, err)
	}
	return state, read, nil
}

type RetainedWait struct {
	ID         string    `json:"id"`
	Task       string    `json:"task"`
	Kind       string    `json:"kind"`
	Position   int       `json:"position"`
	Attempt    int64     `json:"attempt"`
	Claim      string    `json:"claim"`
	WaitingOn  string    `json:"waitingOn"`
	DeclaredAt time.Time `json:"declaredAt"`
	WakeAt     time.Time `json:"wakeAt"`
}

// TaskLaunchClaim is the claim the daemon names for one launch of a native task of the issue: the claim whose agent ran the
// launch that recorded the session.
type TaskLaunchClaim struct {
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Launch  uint64 `json:"launch"`
	Session string `json:"session"`
	Claim   string `json:"claim"`
}

// RetainedRead is the daemon's retained-waits view of an issue. TaskLaunchClaims is nil when the daemon names no launch
// claims, as a daemon before native-task-wait-read does not, and an empty list when the issue has no launch it holds.
type RetainedRead struct {
	Waits            []RetainedWait
	TaskLaunchClaims *[]TaskLaunchClaim
}

func (r StateReaders) RetainedWaits(ctx context.Context, setting Settings, issue string) (RetainedRead, error) {
	if err := boundTo(r.URLs, setting); err != nil {
		return RetainedRead{}, err
	}
	token, err := stateToken(r.TokenDir, setting.Project)
	if err != nil {
		return RetainedRead{}, err
	}
	if token == "" {
		return RetainedRead{}, ErrUnavailable
	}
	response, err := New(setting.StateURL, WithBearer(token)).get(ctx,
		"/legion/v1/issues/"+url.PathEscape(issue)+"/record", report.RetainedWaitsView)
	if err != nil {
		return RetainedRead{}, err
	}
	defer response.Body.Close()
	if response.Header.Get(report.StateViewHeader) != report.RetainedWaitsView {
		return RetainedRead{}, ErrUnavailable
	}
	switch response.StatusCode {
	case http.StatusNotFound:
		return RetainedRead{Waits: []RetainedWait{}}, nil
	case http.StatusOK:
	default:
		return RetainedRead{}, ErrUnavailable
	}
	body, _, err := readBounded(response.Body, response.ContentLength)
	if err != nil {
		return RetainedRead{}, err
	}
	answer := struct {
		Key              string             `json:"key"`
		Waits            []RetainedWait     `json:"waits"`
		TaskLaunchClaims *[]TaskLaunchClaim `json:"taskLaunchClaims"`
	}{Waits: []RetainedWait{}}
	if err := json.Unmarshal(body, &answer); err != nil {
		return RetainedRead{}, fmt.Errorf("%w: decode retained waits: %v", ErrUnavailable, err)
	}
	if answer.Key != issue || answer.Waits == nil {
		return RetainedRead{}, ErrUnavailable
	}
	return RetainedRead{Waits: answer.Waits, TaskLaunchClaims: answer.TaskLaunchClaims}, nil
}

func readBounded(body io.Reader, length int64) ([]byte, int64, error) {
	if length > ResponseLimit {
		return nil, length, responseTooLarge{size: length, declared: true}
	}
	read, err := io.ReadAll(io.LimitReader(body, ResponseLimit+1))
	size := int64(len(read))
	if size > ResponseLimit {
		return nil, size, responseTooLarge{size: size}
	}
	if err != nil {
		return nil, size, fmt.Errorf("read the answer: %v", err)
	}
	return read, size, nil
}
