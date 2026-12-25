// Package legion keeps each Legion daemon's own state in Dispatch (dispatch://INFRA-1077,
// dispatch://INFRA-3931).
//
// A project's daemon is named by one row of legion_settings (store.go). The daemon publishes each
// change of what Dispatch observes as a state event on notifications.legion.<token>.state. The
// intake (intake.go, apply.go) takes those events from the held durable
// bus.DispatchLegionStateDurable and writes every value that moved into legion_current, one row per
// field, appending each to legion_observations' history for that history's last readers
// (appendHistory), with one legion_reads row for each transaction whose events it applies,
// which the transaction's last message writes (applyBatch). It reads the daemon's
// `GET /legion/v1/state` whole (Intake.readWhole, through this file's Client) only for the reasons
// the ReadReason constants name (whole_read.go), a gap among them, and a project's reads start at
// least ReadRetryAfter apart. No recurring timer reads a daemon. So the Legion board
// (api/legion_board.go) reads Dispatch's own tables rather than a daemon.
//
// Two bounds hold a read (the plan's D14, the spec's contract 6): RequestTimeout on the call and
// ResponseLimit, 64 MiB, on the body. The read asks for the route's observed view, which carries
// only the members Dispatch decodes (Client.State). An answer over the cap is a failed read that
// names the cap and what the read knows of the answer's size (readBounded) — the board's header
// says so and the last good observations stand — never a parse of the first 64 MiB.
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

func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.http.Timeout = timeout }
}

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

func (c *Client) State(ctx context.Context) (State, int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+StatePath, nil)
	if err != nil {
		return State{}, 0, fmt.Errorf("%w: build GET %s: %v", ErrUnavailable, StatePath, err)
	}
	if c.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	request.URL.RawQuery = url.Values{"view": {stateView}}.Encode()
	response, err := c.http.Do(request)
	if err != nil {
		return State{}, 0, fmt.Errorf("%w: GET %s: %v", ErrUnavailable, StatePath, callFailure(err))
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
