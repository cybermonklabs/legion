// Package azurefoundry posts one JSON request to a model on Azure AI Foundry and reads its one JSON
// answer, for the embedder (embed.AzureClient) and the reranker (rerank.AzureClient).
package azurefoundry

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const drainLimit = 64 << 10

// TokenSource hands a Poster a bearer token for each call, such as embed.EntraTokenSource.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Config configures a Poster. Name begins the text of each error. Route, with Query, is appended to
// Endpoint, an absolute URL. Exactly one of APIKey and Tokens is set. HTTPClient, http.DefaultClient
// when nil, is never changed: the Poster calls on a copy that refuses redirects. AnswerLimit, above
// zero, is the most bytes of an answer that Do accepts.
type Config struct {
	Name, Endpoint, Route string
	Query                 url.Values
	APIKey                string
	Tokens                TokenSource
	HTTPClient            *http.Client
	AnswerLimit           int64
}

// Poster posts to one route of one endpoint with one credential.
type Poster struct {
	cfg             Config
	url, host, path string
	http            *http.Client
}

// New checks cfg and returns its Poster. It makes no call, so a service down at boot never refuses
// boot, and it does not require https: the boot settings decide which plain-http endpoints to refuse.
func New(cfg Config) (*Poster, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%s: endpoint: %w", cfg.Name, err)
	case !endpoint.IsAbs() || endpoint.Host == "" || endpoint.RawQuery != "" || endpoint.Fragment != "":
		return nil, fmt.Errorf("%s: endpoint must be an absolute URL with a host and no query or fragment", cfg.Name)
	case (cfg.APIKey == "") == (cfg.Tokens == nil):
		return nil, fmt.Errorf("%s: needs exactly one credential: an API key or a token source", cfg.Name)
	case cfg.AnswerLimit <= 0:
		return nil, fmt.Errorf("%s: needs an answer limit above zero", cfg.Name)
	}
	path := strings.TrimRight(endpoint.Path, "/")
	target := *endpoint
	target.Path, target.RawPath, target.RawQuery = path+cfg.Route, "", cfg.Query.Encode()
	client := redirects.Refused(cmp.Or(cfg.HTTPClient, http.DefaultClient))
	return &Poster{cfg: cfg, url: target.String(), host: strings.ToLower(endpoint.Host), path: path, http: client}, nil
}

// Host is the endpoint's host, in lower case.
func (p *Poster) Host() string { return p.host }

// Path is the endpoint's path, with no last slash.
func (p *Poster) Path() string { return p.path }

// Request is a POST of payload, encoded as JSON, to the route, with the credential: the api-key
// header, or a bearer token that Tokens hands out for ctx. A sign-in that fails posts nothing.
func (p *Poster) Request(ctx context.Context, payload any) (*http.Request, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, p.failed(KindRequest, fmt.Errorf("encode request: %w", err))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return nil, p.failed(KindRequest, fmt.Errorf("build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if p.cfg.Tokens == nil {
		request.Header.Set("api-key", p.cfg.APIKey)
		return request, nil
	}
	token, err := p.cfg.Tokens.Token(ctx)
	if err != nil {
		return nil, p.failed(KindSignIn, fmt.Errorf("sign-in: %w", err))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	return request, nil
}

// Do sends request and decodes its answer into answer. It refuses a status outside 2xx, an answer
// past AnswerLimit, and an answer that is not one JSON value followed by white space alone. It reads
// up to 64 KiB past the answer, or of a refusal's body, before it closes the body, so the connection
// can serve the next call when no more than that was left. A transport failure names no URL the call
// was given (redact.CauseAt). It returns the header of any answer.
func (p *Poster) Do(request *http.Request, answer any) (http.Header, error) {
	// arch: sends id=dispatch-model-embedding in="Dispatch server" to="Model providers" via="HTTP or HTTPS" crosses="Search text, document embeddings, relevance scores, and optional warmup calls" direction="two-way"
	response, err := p.http.Do(request)
	if err != nil {
		return nil, p.failed(KindTransport, redact.CauseAt(err, p.cfg.Endpoint, p.url))
	}
	rest := int64(drainLimit)
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, rest))
		_ = response.Body.Close()
	}()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		var refusal struct{ Error struct{ Code string } }
		body, _ := io.ReadAll(io.LimitReader(response.Body, rest))
		rest -= int64(len(body))
		_ = json.Unmarshal(body, &refusal)
		failed := &Error{Kind: KindHTTP, Status: response.StatusCode, Code: refusal.Error.Code}
		failed.err = fmt.Errorf("%s: HTTP %d", p.cfg.Name, failed.Status)
		if failed.Code != "" {
			failed.err = fmt.Errorf("%w, error code %q", failed.err, failed.Code)
		}
		return response.Header, failed
	}
	limited := &io.LimitedReader{R: response.Body, N: p.cfg.AnswerLimit + 1}
	decoder := json.NewDecoder(limited)
	if err = decoder.Decode(answer); err == nil {
		if _, next := decoder.Token(); next != io.EOF {
			err = fmt.Errorf("after the answer's JSON value: %w", cmp.Or(next, errors.New("a second value")))
		}
	}
	switch {
	case limited.N == 0:
		return response.Header, p.failed(KindTooLarge, fmt.Errorf("answer exceeds %d bytes", p.cfg.AnswerLimit))
	case err != nil:
		return response.Header, p.failed(KindDecode, fmt.Errorf("decode answer: %w", err))
	}
	return response.Header, nil
}

func (p *Poster) failed(kind Kind, err error) error {
	return &Error{Kind: kind, err: fmt.Errorf("%s: %w", p.cfg.Name, err)}
}

// Kind is the kind of a failed call: one fixed word, which a log line may hold.
type Kind string

// The kinds of a failed call. Do and Request give each but KindAnswer, which marks a client's
// refusal of an answer that decoded (BadAnswer).
const (
	KindRequest   Kind = "request"
	KindSignIn    Kind = "sign_in"
	KindTransport Kind = "transport"
	KindHTTP      Kind = "http"
	KindTooLarge  Kind = "too_large"
	KindDecode    Kind = "decode"
	KindAnswer    Kind = "bad_answer"
)

// Error is a failed call: its Kind, and for an answer outside 2xx its HTTP Status and Azure's error
// Code. Its text can hold words the service or the sign-in sent, so search logs a failed rerank by
// Kind and Status alone.
type Error struct {
	Kind   Kind
	Status int
	Code   string
	err    error
}

func (e *Error) Error() string { return e.err.Error() }

func (e *Error) Unwrap() error { return e.err }

// BadAnswer is err, a client's refusal of an answer that Do decoded, as an Error of KindAnswer.
func BadAnswer(err error) error { return &Error{Kind: KindAnswer, err: err} }
