package onesource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// Call is one request. Its path and its body can hold a login or a text, so it is never printed.
// Renamed is its path for a build that has another name for the route or for a key of the query. By signs for a Token
// that names a session. Ready makes the call right before it is sent, where an earlier one would not hold any more, and
// Act sends what is no single request.
type Call struct {
	Method  string
	Path    string
	Renamed string
	Body    any
	Person  string
	Token   string
	By      *Tokens
	Wants   []int
	Ready   func(context.Context) (Call, error)
	Act     func(context.Context) (Answer, error)
}

func (c Call) now(ctx context.Context) (Call, error) {
	if c.Ready == nil {
		return c, nil
	}
	return c.Ready(ctx)
}

type attached struct{ name, text string }

func (a attached) form() (io.Reader, string) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("name", a.name)
	if file, err := form.CreateFormFile("file", a.name); err == nil {
		_, _ = io.WriteString(file, a.text)
	}
	_ = form.Close()
	return &body, form.FormDataContentType()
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

	renamed sync.Map
}

const (
	requestWithin = 2 * time.Minute
	codeNoKey     = "QUERY_KEY_UNKNOWN"
	codeEnded     = "API_V1_ENDED"
)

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

// Do sends the request and reads its whole answer. It remembers which of the two paths the server
// knows, so that a later call of the same route is one request.
func (c *Client) Do(ctx context.Context, call Call) (Answer, error) {
	if call.Act != nil {
		return call.Act(ctx)
	}
	if call.Renamed == "" {
		return c.send(ctx, call)
	}
	route, _, _ := strings.Cut(call.Path, "?")
	_, renamed := c.renamed.Load(route)
	first, second := call, call
	if second.Path = call.Renamed; renamed {
		first, second = second, first
	}
	answer, err := c.send(ctx, first)
	var no refused
	if !errors.As(err, &no) || no.code != codeNoKey && no.code != codeEnded {
		return answer, err
	}
	if answer, err = c.send(ctx, second); err != nil {
		return answer, err
	}
	if renamed {
		c.renamed.Delete(route)
	} else {
		c.renamed.Store(route, true)
	}
	return answer, nil
}

func (c *Client) send(ctx context.Context, call Call) (Answer, error) {
	var body io.Reader
	kind := "application/json"
	if file, is := call.Body.(attached); is {
		body, kind = file.form()
	} else if call.Body != nil {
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
		request.Header.Set("Content-Type", kind)
	}
	if call.By != nil {
		if err := call.By.sign(request, call.Token); err != nil {
			return Answer{}, Fail("the proof of a session", err)
		}
	} else if call.Token != "" {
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
