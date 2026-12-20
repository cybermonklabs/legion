// Package listenerclient is the load-test harness's client of the Envoy listener: the
// registrations and heartbeats of its sessions, their sends and publishes, their role claims, a
// session's unsubscribe and its delete, the stack check's read of the session list, and the raw
// /metrics reads of a planted fault. Every call the harness makes to the listener goes through it,
// each body a listenerwire type, so listenerwire's clients test reads this package whole; it
// cannot read the harness's main package, which also calls Dispatch, NATS and Cloud SQL with
// bodies of their own, and holds that package to naming no listener route.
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

// Send sends a message to one session (POST /v1/messages/send), reading nothing of the answer but
// its status. A direct message goes through it: the publish route refuses an agent topic.
func (c *Client) Send(ctx context.Context, message listenerwire.SendRequest) error {
	_, err := c.post(ctx, "/v1/messages/send", message)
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

// SetRole claims role for a session (POST /v1/roles/set), naming clientInstanceID as the process
// that holds it, the id the session's registrations carry, and reads nothing of the answer but its
// status. The claim is the listener's default, last claim wins.
func (c *Client) SetRole(ctx context.Context, sessionID, role, clientInstanceID string) error {
	_, err := c.post(ctx, "/v1/roles/set", listenerwire.LegacyRoleSetHTTPRequest{SessionID: sessionID, Role: role, ClientInstanceID: clientInstanceID})
	return err
}

// SessionsRoute is the listener's session-list route, which Sessions reads and the stack check's
// refusals name; a session's own route, which DeleteSession calls, is below it.
const SessionsRoute = "/v1/sessions"

// DeleteSession deletes a session's registration as a client's stop does
// (DELETE /v1/sessions/<session id>?client_instance_id=<instance>) and answers the outcome the
// listener names. The listener deletes only an entry its own cache holds whose recorded instance
// is clientInstanceID, and answers 200 whether it deleted one or kept it, with Deleted saying
// which. The answer is nil when a 2xx answer does not decode, as the empty 200 of a listener that
// judges no condition: the caller then knows no outcome, as from an answer whose Deleted is nil.
func (c *Client) DeleteSession(ctx context.Context, sessionID, clientInstanceID string) (*listenerwire.DeleteSessionResponse, error) {
	path := SessionsRoute + "/" + url.PathEscape(sessionID) + "?" + url.Values{"client_instance_id": {clientInstanceID}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	body, err := c.do(request, path)
	if err != nil {
		return nil, err
	}
	var answer listenerwire.DeleteSessionResponse
	if json.Unmarshal(body, &answer) != nil {
		return nil, nil
	}
	return &answer, nil
}

// Sessions reads GET /v1/sessions and answers its status and up to 1 MiB of its body, decoding
// nothing: the stack check asks only whether the listener answers its token and refuses another.
func (c *Client) Sessions(ctx context.Context) (int, []byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+SessionsRoute, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return response.StatusCode, body, err
}

// Metrics reads the listener's complete raw Prometheus text from GET /metrics.
// A complete answer outside 2xx is a Refusal.
// A failed body read returns its error and no bytes, even if the received prefix is valid text.
// Unlike the status-only calls through do, a counter observation requires the whole body.
func (c *Client) Metrics(ctx context.Context) ([]byte, error) {
	const path = "/metrics"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+path, nil)
	if err != nil {
		return nil, err
	}
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("%s: reading the %d answer: %w", c.URL+path, response.StatusCode, err)
	}
	if response.StatusCode/100 != 2 {
		return body, &Refusal{URL: c.URL + path, Status: response.StatusCode, Body: body}
	}
	return body, nil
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
	return c.do(request, path)
}

// do sends request, which calls path of the listener, with the client's bearer, and answers what
// the listener said; an answer outside 2xx is a Refusal naming path.
func (c *Client) do(request *http.Request, path string) ([]byte, error) {
	c.authorize(request)
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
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
