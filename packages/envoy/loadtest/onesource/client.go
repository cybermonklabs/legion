package onesource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// Call is one request. Its path and its body can hold a login or a text, so it is never printed.
type Call struct {
	Method string
	Path   string
	Body   any
	Person string
	Token  string
	Wants  []int
}

// Answer is what the server said.
type Answer struct {
	Body        []byte
	Took, First time.Duration
}

// Client sends requests to one server.
type Client struct {
	Base   string
	Agent  string
	People *signin.People
	HTTP   *http.Client
}

const requestWithin = 2 * time.Minute

// NewClient is a client with a pool of connections of its own.
func NewClient(base, agent string, people *signin.People) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost, transport.DisableCompression = 64, true
	return &Client{Base: base, Agent: agent, People: people, HTTP: &http.Client{Transport: transport, Timeout: requestWithin}}
}

const (
	againTries = 6
	againAfter = 200 * time.Millisecond
)

// Again is Do for a read: one that got no answer, or one that only the moment explains, is sent again.
func (c *Client) Again(ctx context.Context, call Call) (answer Answer, err error) {
	for try := range againTries {
		if try > 0 {
			if err := pause(ctx, againAfter<<try); err != nil {
				return answer, err
			}
		}
		answer, err = c.Do(ctx, call)
		var no refused
		if err == nil || errors.As(err, &no) && no.Status < http.StatusInternalServerError && no.Status != http.StatusTooManyRequests {
			return answer, err
		}
	}
	return answer, err
}

// Do sends the request and reads its whole answer.
func (c *Client) Do(ctx context.Context, call Call) (Answer, error) {
	var body io.Reader
	if call.Body != nil {
		raw, err := json.Marshal(call.Body)
		if err != nil {
			return Answer{}, Fail("the body of a request", err)
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, call.Method, c.Base+call.Path, body)
	if err != nil {
		return Answer{}, Fail("a request", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if call.Token != "" {
		request.Header.Set("Authorization", "Bearer "+call.Token)
	} else if call.Person == "" {
		request.Header.Set("Authorization", "Bearer "+c.Agent)
	} else if err := c.People.Set(ctx, request.Header, c.Base, call.Person, call.Method != http.MethodGet); err != nil {
		return Answer{}, Fail("signing in", err)
	}
	began := time.Now()
	response, err := c.HTTP.Do(request)
	if err != nil {
		return Answer{}, Fail("a request", err)
	}
	defer func() { _ = response.Body.Close() }()
	first := time.Since(began)
	raw, err := io.ReadAll(response.Body)
	took := time.Since(began)
	if err != nil {
		return Answer{}, Fail("reading an answer", err)
	}
	good := response.StatusCode >= http.StatusOK && response.StatusCode <= http.StatusNoContent
	if len(call.Wants) > 0 {
		good = slices.Contains(call.Wants, response.StatusCode)
	}
	if !good {
		return Answer{}, Fail("a request", refused{Status(response.StatusCode), codeOf(raw)})
	}
	return Answer{Body: raw, Took: took, First: first}, nil
}
