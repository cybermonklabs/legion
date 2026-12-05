package prtitle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// GitHubAPI is the REST and GraphQL API both transports reach, and APIVersion the REST version
// every request names.
const (
	GitHubAPI  = "https://api.github.com"
	APIVersion = "2022-11-28"
	mediaType  = "application/vnd.github+json"
)

// Response is one answer of GitHub's API: its status, its headers and its body. No header is ever
// printed or put in an outcome; the client reads the budget and the next page out of them.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Transport sends one request to GitHub's API: method, a path relative to the API's root (with
// its query), and a JSON body or nil.
type Transport interface {
	Do(ctx context.Context, method, path string, body []byte) (Response, error)
}

// HTTPTransport calls the API with the standard HTTP client, the proxy the environment names and
// the system's certificate pool, under the caller's token. A nil client is the default one.
func HTTPTransport(base, token string, client *http.Client) Transport {
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyFromEnvironment
		client = &http.Client{Transport: transport, Timeout: time.Minute}
	}
	return &httpTransport{base: strings.TrimSuffix(base, "/"), token: token, client: client}
}

type httpTransport struct {
	base, token string
	client      *http.Client
}

func (t *httpTransport) Do(ctx context.Context, method, path string, body []byte) (Response, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, t.base+"/"+strings.TrimPrefix(path, "/"), reader)
	if err != nil {
		return Response{}, err
	}
	request.Header.Set("Authorization", "Bearer "+t.token)
	request.Header.Set("Accept", mediaType)
	request.Header.Set("X-GitHub-Api-Version", APIVersion)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := t.client.Do(request)
	if err != nil {
		return Response{}, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return Response{}, fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	return Response{Status: response.StatusCode, Header: response.Header, Body: data}, nil
}

// GHTransport calls the API through `gh api --include`, under the role's own gh authentication:
// it reads no token and no credential file.
func GHTransport(program string) Transport { return ghTransport{program: program} }

type ghTransport struct{ program string }

func (t ghTransport) Do(ctx context.Context, method, path string, body []byte) (Response, error) {
	args := []string{"api", "--include", "--method", method, "-H", "Accept: " + mediaType, "-H", "X-GitHub-Api-Version: " + APIVersion, path}
	command := exec.CommandContext(ctx, t.program, args...)
	if body != nil {
		command.Args = append(command.Args, "--input", "-")
		command.Stdin = bytes.NewReader(body)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	runErr := command.Run()
	// gh prints an HTTP error's status, headers and body as it prints a success's, and exits 1.
	if bytes.HasPrefix(stdout.Bytes(), []byte("HTTP/")) {
		return parseIncluded(stdout.Bytes())
	}
	if runErr == nil {
		runErr = errors.New("it printed no HTTP answer")
	}
	why := strings.TrimSpace(stderr.String())
	if line, _, _ := strings.Cut(why, "\n"); line != "" {
		why = ": " + line
	}
	return Response{}, fmt.Errorf("gh api %s %s: %w%s", method, path, runErr, why)
}

// parseIncluded reads what `gh api --include` prints: the status line, the header lines (each
// ending in CRLF), a blank line, and the body.
func parseIncluded(data []byte) (Response, error) {
	head, body, ok := bytes.Cut(data, []byte("\r\n\r\n"))
	if !ok {
		if head, body, ok = bytes.Cut(data, []byte("\n\n")); !ok {
			return Response{}, errors.New("gh printed no blank line after the headers")
		}
	}
	lines := strings.Split(strings.ReplaceAll(string(head), "\r\n", "\n"), "\n")
	fields := strings.Fields(lines[0])
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return Response{}, fmt.Errorf("gh printed %q, not an HTTP status line", lines[0])
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return Response{}, fmt.Errorf("gh printed the status %q", fields[1])
	}
	header := http.Header{}
	for _, line := range lines[1:] {
		if key, value, ok := strings.Cut(line, ":"); ok {
			header.Add(strings.TrimSpace(key), strings.TrimSpace(value))
		}
	}
	return Response{Status: status, Header: header, Body: body}, nil
}

// Rate is a budget GitHub reported on its last answer of one resource.
type Rate struct {
	Remaining int    `json:"remaining"`
	Limit     int    `json:"limit"`
	Resource  string `json:"resource"`
}

// APIError is GitHub's refusal of one request: its status and message, never a header or a
// credential. A transport's failure has status 0 and its own message.
type APIError struct {
	Request string `json:"request"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("%s: %s", e.Request, e.Message)
	}
	return fmt.Sprintf("%s: HTTP %d: %s", e.Request, e.Status, e.Message)
}

// apiError reads GitHub's message out of a refusal's body.
func apiError(method, path string, response Response) *APIError {
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(response.Body, &body)
	if body.Message == "" {
		body.Message = http.StatusText(response.Status)
	}
	return &APIError{Request: method + " " + path, Status: response.Status, Message: body.Message}
}

// BudgetError stops a REST request that the last observed budget leaves no room for: its
// remaining calls are at or below the floor the caller keeps.
type BudgetError struct {
	Request string
	Floor   int
	Rate    Rate
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("%s was not sent: GitHub's last answer left %d of %d REST calls, and the floor kept is %d",
		e.Request, e.Rate.Remaining, e.Rate.Limit, e.Floor)
}

// Client sends the helper's requests through one transport and keeps the REST budget each answer
// reports. With a floor of 0 or more it sends no REST request once the last reported remaining
// calls are at or below that floor, so the request would take them under it.
type Client struct {
	transport Transport
	base      string
	floor     int
	core      *Rate
}

// NewClient makes a client of a transport whose API root is base, keeping keepCalls REST calls,
// or none where keepCalls is negative.
func NewClient(transport Transport, base string, keepCalls int) *Client {
	return &Client{transport: transport, base: strings.TrimSuffix(base, "/"), floor: keepCalls}
}

// DefaultClient calls github.com with the standard HTTP client under a token the caller supplies,
// and through `gh api` under the role's own authentication when it supplies none.
func DefaultClient(token string, keepCalls int) *Client {
	if token != "" {
		return NewClient(HTTPTransport(GitHubAPI, token, nil), GitHubAPI, keepCalls)
	}
	return NewClient(GHTransport("gh"), GitHubAPI, keepCalls)
}

// Rate is the REST budget GitHub reported last, or nil before any answer reported one.
func (c *Client) Rate() *Rate {
	if c.core == nil {
		return nil
	}
	rate := *c.core
	return &rate
}

// observe keeps the REST budget an answer reports. A GraphQL answer's budget is GraphQL's own, so
// it moves nothing here.
func (c *Client) observe(header http.Header) {
	resource := header.Get("X-Ratelimit-Resource")
	if resource != "" && resource != "core" {
		return
	}
	remaining, errRemaining := strconv.Atoi(header.Get("X-Ratelimit-Remaining"))
	limit, errLimit := strconv.Atoi(header.Get("X-Ratelimit-Limit"))
	if errRemaining == nil && errLimit == nil {
		c.core = &Rate{Remaining: remaining, Limit: limit, Resource: "core"}
	}
}

// rest sends one REST request with no body, unless the budget's floor stops it first.
func (c *Client) rest(ctx context.Context, method, path string) (Response, error) {
	if c.floor >= 0 && c.core != nil && c.core.Remaining <= c.floor {
		return Response{}, &BudgetError{Request: method + " " + path, Floor: c.floor, Rate: *c.core}
	}
	response, err := c.transport.Do(ctx, method, path, nil)
	if err != nil {
		return Response{}, &APIError{Request: method + " " + path, Message: err.Error()}
	}
	c.observe(response.Header)
	if response.Status/100 != 2 {
		return response, apiError(method, path, response)
	}
	return response, nil
}

// get reads one REST resource into out.
func (c *Client) get(ctx context.Context, path string, out any) error {
	response, err := c.rest(ctx, http.MethodGet, path)
	if err != nil {
		return err
	}
	return decodeBody("GET "+path, response.Body, out)
}

// pages reads every page of a REST list, following each answer's Link to the next.
func (c *Client) pages(ctx context.Context, path string, each func(body []byte) error) error {
	for path != "" {
		response, err := c.rest(ctx, http.MethodGet, path)
		if err != nil {
			return err
		}
		if err := each(response.Body); err != nil {
			return fmt.Errorf("GET %s: %w", path, err)
		}
		if path, err = c.next(response.Header); err != nil {
			return err
		}
	}
	return nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// next is the path of the page a Link header names as next, or "" on the last page. A next page
// outside the API's root is refused, so no request leaves it.
func (c *Client) next(header http.Header) (string, error) {
	match := nextLink.FindStringSubmatch(header.Get("Link"))
	if match == nil {
		return "", nil
	}
	path, ok := strings.CutPrefix(match[1], c.base+"/")
	if !ok {
		return "", fmt.Errorf("the next page %s is outside %s", match[1], c.base)
	}
	return path, nil
}

// graphql sends one GraphQL query and reads its data into out. GraphQL's budget is apart from
// REST's, so no floor stops it.
func (c *Client) graphql(ctx context.Context, query string, variables map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	response, err := c.transport.Do(ctx, http.MethodPost, "graphql", body)
	if err != nil {
		return &APIError{Request: "POST graphql", Message: err.Error()}
	}
	c.observe(response.Header)
	if response.Status/100 != 2 {
		return apiError(http.MethodPost, "graphql", response)
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := decodeBody("POST graphql", response.Body, &envelope); err != nil {
		return err
	}
	if len(envelope.Errors) > 0 {
		return &APIError{Request: "POST graphql", Status: response.Status, Message: envelope.Errors[0].Message}
	}
	return decodeBody("POST graphql", envelope.Data, out)
}

func decodeBody(request string, body []byte, out any) error {
	if err := json.Unmarshal(body, out); err != nil {
		return &APIError{Request: request, Message: "the answer is not the JSON expected: " + err.Error()}
	}
	return nil
}
