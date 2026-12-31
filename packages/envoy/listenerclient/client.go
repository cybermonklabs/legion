// Package listenerclient calls the listener's HTTP API. The bodies that it sends and reads are
// listenerwire's.
package listenerclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
)

// Doer sends one request, as *http.Client does. A caller that finds its token anew for each call,
// bounds a call or redacts its errors does so in a Doer of its own. A Doer that sends the request
// more than once takes each body from GetBody.
type Doer interface {
	Do(request *http.Request) (*http.Response, error)
}

// Client calls the listener's HTTP API. URL is the listener's address with no slash at its end,
// and HTTP sends each request. Token goes as the bearer when it is not empty. AnswerLimit is the
// most bytes of one answer the client reads; 0 is no limit.
//
// A call fails with one of four errors: a *Refusal, for a status outside 2xx; an *UnreadError, for
// a 2xx whose answer cannot be read; the Doer's own error, unchanged; or, before anything is sent,
// an error that names the route alone, since a URL and its parser's error can hold a password.
type Client struct {
	URL         string
	Token       string
	HTTP        Doer
	AnswerLimit int64
}

// Refusal is an answer whose status is not 2xx. Route is the method and the path with no query,
// and Body is what could be read of the answer's, so a refusal cut short is still a refusal.
type Refusal struct {
	Route  string
	Status int
	Header http.Header
	Body   []byte
}

const refusalTextLimit = 300

// Error names the route, the status and the first 300 bytes of the body.
func (r *Refusal) Error() string {
	text := fmt.Sprintf("%s returned %d", r.Route, r.Status)
	switch {
	case len(r.Body) == 0:
		return text
	case len(r.Body) > refusalTextLimit:
		return fmt.Sprintf("%s: %s…", text, r.Body[:refusalTextLimit])
	}
	return fmt.Sprintf("%s: %s", text, r.Body)
}

// UnreadError is a 2xx answer that broke off, passed the client's AnswerLimit or did not decode:
// the listener did what the call asked, and only its answer is lost. Route is as in Refusal.
type UnreadError struct {
	Route string
	Err   error
}

// Error names the route and why its answer cannot be read.
func (e *UnreadError) Error() string {
	return fmt.Sprintf("unreadable answer to %s: %v", e.Route, e.Err)
}

// Unwrap returns why the answer cannot be read.
func (e *UnreadError) Unwrap() error { return e.Err }

// Call sends body as JSON, or no body for nil, to path, which carries its own query, and decodes
// the answer into answer, unless that is nil. It returns the answer's status, with a *Refusal or an
// *UnreadError too, and 0 when no answer came.
func (c *Client) Call(ctx context.Context, method, path string, body, answer any) (int, error) {
	return c.call(ctx, method, path, body, func(read []byte) error {
		if answer == nil {
			return nil
		}
		return decodeFirst(read, answer)
	})
}

func (c *Client) call(ctx context.Context, method, path string, body any, decode func([]byte) error) (int, error) {
	route := routeOf(method, path)
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return 0, fmt.Errorf("encode %s body: %w", route, err)
		}
	}
	request, err := c.newRequest(ctx, method, path, encoded)
	if err != nil {
		return 0, err
	}
	got, err := c.exchange(request)
	if err != nil {
		return 0, err
	}
	if got.status/100 != 2 {
		return got.status, &Refusal{Route: route, Status: got.status, Header: got.header, Body: got.body}
	}
	err = got.unread
	if err == nil {
		err = decode(got.body)
	}
	if err != nil {
		return got.status, &UnreadError{Route: route, Err: err}
	}
	return got.status, nil
}

func routeOf(method, path string) string {
	bare, _, _ := strings.Cut(path, "?")
	return method + " " + bare
}

func (c *Client) newRequest(ctx context.Context, method, path string, encoded []byte) (*http.Request, error) {
	var sent io.Reader
	if encoded != nil {
		sent = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.URL+path, sent)
	if err != nil {
		return nil, fmt.Errorf("build %s request: the listener's URL cannot be used", routeOf(method, path))
	}
	if encoded != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		request.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return request, nil
}

type reply struct {
	status int
	header http.Header
	body   []byte
	unread error
}

func (c *Client) exchange(request *http.Request) (reply, error) {
	response, err := c.HTTP.Do(request)
	if err != nil {
		return reply{}, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := c.read(response.Body)
	return reply{status: response.StatusCode, header: response.Header, body: body, unread: err}, nil
}

func (c *Client) read(body io.Reader) ([]byte, error) {
	if c.AnswerLimit == 0 {
		return io.ReadAll(body)
	}
	read, err := io.ReadAll(io.LimitReader(body, c.AnswerLimit+1))
	if int64(len(read)) > c.AnswerLimit {
		return read[:c.AnswerLimit], fmt.Errorf("it passes the limit of %d bytes", c.AnswerLimit)
	}
	return read, err
}

func decodeFirst(read []byte, answer any) error {
	return json.NewDecoder(bytes.NewReader(read)).Decode(answer)
}

func list[Row any](ctx context.Context, c *Client, path string) ([]Row, error) {
	var rows []Row
	_, err := c.call(ctx, http.MethodGet, path, nil, func(read []byte) error {
		if !bytes.HasPrefix(bytes.TrimSpace(read), []byte("[")) {
			return errors.New("it is not a JSON array")
		}
		return decodeFirst(read, &rows)
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// Subscribe registers a session, or renews it, and its topics.
func (c *Client) Subscribe(ctx context.Context, r listenerwire.SubscribeRequest) (listenerwire.SubscribeResponse, error) {
	var answer listenerwire.SubscribeResponse
	_, err := c.Call(ctx, http.MethodPost, "/v1/interests/subscribe", r, &answer)
	return answer, err
}

// Unsubscribe removes topics from a session's interests and returns the topics the listener says
// it removed.
func (c *Client) Unsubscribe(ctx context.Context, r listenerwire.UnsubscribeRequest) ([]string, error) {
	var answer listenerwire.UnsubscribeResponse
	_, err := c.Call(ctx, http.MethodPost, "/v1/interests/unsubscribe", r, &answer)
	return answer.Removed, err
}

// Publish publishes a message on a topic. A caller that needs the listener's answer, a
// listenerwire.PublishResponse, asks by Call.
func (c *Client) Publish(ctx context.Context, r listenerwire.PublishRequest) error {
	_, err := c.Call(ctx, http.MethodPost, "/v1/messages/publish", r, nil)
	return err
}

// SessionsQuery narrows a read of the sessions. No IDs asks for every session, and one read takes
// at most listenerwire.MaxSessionQueryIDs of them. Unresponsive asks for the sessions that are past
// the live window but not gone beside the live ones.
type SessionsQuery struct {
	IDs          []string
	Unresponsive bool
}

// Sessions reads the sessions the listener holds a registration for.
func (c *Client) Sessions(ctx context.Context, q SessionsQuery) ([]listenerwire.SessionInfo, error) {
	query := url.Values{}
	if len(q.IDs) > 0 {
		query.Set("ids", strings.Join(q.IDs, ","))
	}
	if q.Unresponsive {
		query.Set("include", "unresponsive")
	}
	path := "/v1/sessions"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return list[listenerwire.SessionInfo](ctx, c, path)
}

// Role reads who holds a role. A role with no live holder is a *Refusal with status 404, whose body,
// a listenerwire.RoleRefusal, names the holder and its state where the role has one that is
// unresponsive or gone.
func (c *Client) Role(ctx context.Context, role string) (listenerwire.RoleHolder, error) {
	var answer listenerwire.RoleHolder
	_, err := c.Call(ctx, http.MethodGet, "/v1/roles/"+url.PathEscape(role)+"?include=unresponsive", nil, &answer)
	return answer, err
}

// Interests reads the stored topic subscriptions, or with a subject only the rows with a topic
// that delivers a message published on it, each narrowed to those topics.
func (c *Client) Interests(ctx context.Context, subject string) ([]listenerwire.InterestRow, error) {
	path := "/v1/interests/"
	if subject != "" {
		path += "?subject=" + url.QueryEscape(subject)
	}
	return list[listenerwire.InterestRow](ctx, c, path)
}

// EndSession removes a session's registration.
func (c *Client) EndSession(ctx context.Context, id string) error {
	_, err := c.Call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(id), nil, nil)
	return err
}
