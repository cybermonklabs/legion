// Package listenerclient is the load-test harness's client of the Envoy listener: the
// registrations and heartbeats of its sessions, a unit session's exit publish, a session's
// unsubscribe, and reads of the listener's sessions and interests. Every call the harness makes
// to the listener goes through it, each body a listenerwire type, so listenerwire's clients test
// reads this package whole; it cannot read the harness's main package, which also calls Dispatch,
// NATS and Cloud SQL with bodies of their own, and holds that package to naming no listener route.
package listenerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/listenerwire"
)

// Client is one listener: its base URL, the bearer a call sends when it is not empty, and the HTTP
// client whose timeout bounds each call.
type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
}

// Refusal is an answer outside 2xx: the URL of the route that refused, the status and what the
// listener said. Its Error names all three, the body cut to its first 300 bytes, so a log line that
// carries only a session id still says which listener and route refused.
type Refusal struct {
	URL    string
	Status int
	Body   []byte
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("%s: %d %s", r.URL, r.Status, truncate(r.Body))
}

// Subscribe sends a session's registration, or its heartbeat, which is the same body again
// (POST /v1/interests/subscribe). The answer is nil when a 2xx answer does not decode: the caller
// then knows nothing of the session's delivery, which is the same as an answer naming none.
func (c *Client) Subscribe(ctx context.Context, registration listenerwire.SubscribeRequest) (*listenerwire.SubscribeResponse, error) {
	body, err := c.post(ctx, "/v1/interests/subscribe", registration)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.SubscribeResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, nil
	}
	return &answer, nil
}

// Publish publishes a message on a topic (POST /v1/messages/publish), reading nothing of the
// answer but its status.
func (c *Client) Publish(ctx context.Context, message listenerwire.PublishRequest) error {
	_, err := c.post(ctx, "/v1/messages/publish", message)
	return err
}

// Unsubscribe hands a session's topics back (POST /v1/interests/unsubscribe) and answers the topics
// the listener says it removed.
func (c *Client) Unsubscribe(ctx context.Context, release listenerwire.UnsubscribeRequest) ([]string, error) {
	body, err := c.post(ctx, "/v1/interests/unsubscribe", release)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.UnsubscribeResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, fmt.Errorf("unreadable answer: %s", truncate(body))
	}
	return answer.Removed, nil
}

// SessionsRoute is the listener's session-list route, which Sessions reads and the stack check's
// refusals name.
const SessionsRoute = "/v1/sessions"

// EndSession removes the live registration without removing its interests. The listener's
// reaper decides when the interest row goes or becomes stopped.
func (c *Client) EndSession(ctx context.Context, id string) error {
	path := c.URL + SessionsRoute + "/" + url.PathEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	c.authorize(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &Refusal{URL: path, Status: resp.StatusCode, Body: body}
	}
	return nil
}

// Sessions reads GET /v1/sessions and answers its status and up to 1 MiB of its body, decoding
// nothing: the stack check asks only whether the listener answers its token and refuses another.
func (c *Client) Sessions(ctx context.Context) (int, []byte, error) {
	response, err := c.get(ctx, SessionsRoute)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, body, err
}

// SessionList reads all listed sessions, including unresponsive sessions.
func (c *Client) SessionList(ctx context.Context) ([]listenerwire.SessionInfo, error) {
	var rows []listenerwire.SessionInfo
	if err := c.readList(ctx, SessionsRoute+"?include=unresponsive", &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// InterestList reads all persisted interests, including stopped rows.
func (c *Client) InterestList(ctx context.Context) ([]listenerwire.InterestRow, error) {
	var rows []listenerwire.InterestRow
	if err := c.readList(ctx, "/v1/interests/", &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *Client) readList(ctx context.Context, path string, rows any) error {
	const bound = 16 << 20
	response, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		// A refusal body is unnecessary here and can echo credentials from a request.
		return fmt.Errorf("GET %s: HTTP %d", path, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, bound))
	if err != nil {
		return fmt.Errorf("read GET %s response: %w", path, err)
	}
	if len(body) == bound {
		return fmt.Errorf("GET %s response reached the 16 MiB limit", path)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		return fmt.Errorf("decode GET %s response: expected a JSON array", path)
	}
	if err := json.Unmarshal(body, rows); err != nil {
		return fmt.Errorf("decode GET %s response: %w", path, err)
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	c.authorize(request)
	return c.HTTP.Do(request)
}

// post sends body as JSON to path and answers what the listener said; an answer outside 2xx is a
// Refusal. Every caller hands it a listenerwire body.
func (c *Client) post(ctx context.Context, path string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode/100 != 2 {
		return answer, &Refusal{URL: c.URL + path, Status: response.StatusCode, Body: answer}
	}
	return answer, nil
}

// authorize sets the request's bearer when the client holds one, and no Authorization header when
// it holds none: every call of the client goes through it, so each route sends the same.
func (c *Client) authorize(request *http.Request) {
	if c.Token != "" {
		request.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

// truncate is b cut to its first 300 bytes, marked as cut, as the harness's log lines cut an
// answer.
func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
