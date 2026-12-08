package cijobs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Transport honors parent cancellation and bounds an admitted read by ReadTimeout.
type Transport interface {
	Get(context.Context, string) (Answer, error)
}

// ReadTimeout bounds a complete admitted read independently of the batch's admission cutoff.
const ReadTimeout = time.Minute

type FailureKind string

const (
	FailureTransport FailureKind = "transport"
	FailureRefused   FailureKind = "refused"
	FailureCanceled  FailureKind = "canceled"
)

type ReadError struct {
	Kind   FailureKind
	Detail string
}

func (e *ReadError) Error() string { return e.Detail }

type Command struct {
	Binary string
	Args   []string
	Dir    string
	Env    []string
}
type Output struct {
	Stdout, Stderr []byte
	ExitCode       int
	Err            error
}
type CommandRunner func(context.Context, Command) Output

func runCommand(ctx context.Context, c Command) Output {
	cmd := exec.CommandContext(ctx, c.Binary, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = c.Env
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	return Output{Stdout: out.Bytes(), Stderr: stderr.Bytes(), Err: err, ExitCode: code}
}
func failure(call string, at time.Time, kind FailureKind, detail string) (Answer, error) {
	return Answer{Call: call, At: at, Error: detail, ErrorKind: kind}, &ReadError{Kind: kind, Detail: detail}
}

// BrokerTransport is the alternate App's subprocess route. Profile is an operator input;
// the granted credential is consumed inside the broker child and never enters argv.
type BrokerTransport struct {
	Binary, Dir, Reason, Profile string
	Env                          []string
	Run                          CommandRunner
	Now                          func() time.Time
}

var brokerProfilePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func (b BrokerTransport) Get(ctx context.Context, call string) (Answer, error) {
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	at := now().UTC()
	if !brokerProfilePattern.MatchString(b.Profile) {
		return failure(call, at, FailureRefused, "set a broker read profile matching ^[A-Z][A-Z0-9_]*$")
	}
	repo, _, err := repositoryOf(call)
	if err != nil {
		return failure(call, at, FailureRefused, err.Error())
	}
	if b.Reason == "" || b.Dir == "" {
		return failure(call, at, FailureRefused, "set the alternate broker read reason and working directory")
	}
	binary := b.Binary
	if binary == "" {
		binary = "agent-secrets"
	}
	run := b.Run
	if run == nil {
		run = runCommand
	}
	env := b.Env
	if env == nil {
		env = os.Environ()
	}
	script := `k="$` + b.Profile + `" && unset ` + b.Profile + ` && printf "Authorization: Bearer %s" "$k" | curl -sS -i -H @- -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' "https://api.github.com/$1"`
	readCtx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	o := run(readCtx, Command{Binary: binary, Args: []string{b.Profile, "--target", repo, "--reason", b.Reason, "--", "sh", "-c", script, "ci-jobs", strings.TrimPrefix(call, "/")}, Dir: b.Dir, Env: env})
	if a, err := ParseHTTP(o.Stdout); err == nil {
		a.Call = call
		a.Proxy = a.Status == 407 || a.Header.Get("Cipher-Proxy-Error") != "" || strings.Contains(string(o.Stderr), "CONNECT tunnel failed")
		a.At = at
		return a, nil
	}
	if ctx.Err() != nil {
		return failure(call, at, FailureCanceled, ctx.Err().Error())
	}
	if readCtx.Err() != nil {
		return failure(call, at, FailureTransport, readCtx.Err().Error())
	}
	detail := strings.TrimSpace(string(o.Stderr))
	if detail == "" {
		detail = "broker returned no HTTP response status line"
	}
	kind := FailureRefused
	if strings.Contains(detail, "agent-secrets: "+b.Profile+" from ") {
		kind = FailureTransport
	}
	return failure(call, at, kind, detail)
}

// Router selects an App by owner before the read, never by a failed response.
type Router struct {
	Owners  []string
	Primary Transport
	Broker  BrokerTransport
}

func (r Router) Get(ctx context.Context, call string) (Answer, error) {
	if err := relativeCall(call); err != nil {
		return failure(call, time.Now().UTC(), FailureRefused, err.Error())
	}
	if strings.HasPrefix(strings.TrimPrefix(call, "/"), "installation/repositories?") {
		if r.Primary != nil {
			return r.Primary.Get(ctx, call)
		}
		return failure(call, time.Now().UTC(), FailureRefused, "the installation repository list requires the primary broker grant")
	}
	_, owner, err := repositoryOf(call)
	if err != nil {
		return failure(call, time.Now().UTC(), FailureRefused, err.Error())
	}
	if slices.ContainsFunc(r.Owners, func(known string) bool { return strings.EqualFold(known, owner) }) {
		if r.Primary == nil {
			return failure(call, time.Now().UTC(), FailureRefused, "no primary broker grant for this owner")
		}
		return r.Primary.Get(ctx, call)
	}
	return r.Broker.Get(ctx, call)
}
func repositoryOf(call string) (repo, owner string, err error) {
	if err = relativeCall(call); err != nil {
		return
	}
	parts := strings.Split(strings.TrimPrefix(strings.SplitN(call, "?", 2)[0], "/"), "/")
	if len(parts) < 3 || parts[0] != "repos" || parts[1] == "" || parts[2] == "" {
		err = errors.New("the routed read must name repos/<owner>/<repo>")
		return
	}
	return parts[1] + "/" + parts[2], parts[1], nil
}
func relativeCall(call string) error {
	u, err := url.Parse(call)
	if err != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(call, "//") || u.Fragment != "" || call == "" {
		return errors.New("the GitHub call must be a relative API path")
	}
	return nil
}

type HTTPTransport struct {
	BaseURL string
	Client  *http.Client
	Now     func() time.Time
	bearer  string
}
type proxyAnswer struct {
	status int
	header http.Header
	body   []byte
}

func (p *proxyAnswer) Error() string            { return "broker proxy refused CONNECT" }
func NewHTTPTransport() (*HTTPTransport, error) { return newHTTPTransport(os.Getenv, os.Unsetenv) }
func newHTTPTransport(getenv func(string) string, unset func(string) error) (*HTTPTransport, error) {
	token := getenv("GITHUB_READ")
	if err := unset("GITHUB_READ"); err != nil {
		return nil, errors.New("unset the GitHub read credential failed")
	}
	if token == "" {
		return nil, errors.New("GITHUB_READ is not set; run inside the broker read grant")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
		if response.StatusCode != 407 && response.StatusCode != 503 {
			return nil
		}
		body, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		return &proxyAnswer{status: response.StatusCode, header: response.Header, body: body}
	}
	return &HTTPTransport{BaseURL: "https://api.github.com", bearer: token, Client: &http.Client{Transport: transport, Timeout: ReadTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (h *HTTPTransport) Get(ctx context.Context, call string) (Answer, error) {
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	at := now().UTC()
	fail := func(err error) (Answer, error) {
		if ctx.Err() != nil {
			return failure(h.redact(call), at, FailureCanceled, h.redact(ctx.Err().Error()))
		}
		return failure(h.redact(call), at, FailureTransport, h.redact(err.Error()))
	}
	if err := relativeCall(call); err != nil {
		return fail(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.BaseURL, "/")+"/"+strings.TrimPrefix(call, "/"), nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := h.Client.Do(req)
	if err != nil {
		var proxy *proxyAnswer
		if errors.As(err, &proxy) {
			a := h.answer(call, at, proxy.status, proxy.header, proxy.body)
			a.Proxy = true
			return a, nil
		}
		return fail(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fail(err)
	}
	return h.answer(call, at, response.StatusCode, response.Header, body), nil
}
func (h *HTTPTransport) answer(call string, at time.Time, status int, header http.Header, body []byte) Answer {
	for key, values := range header {
		for i, v := range values {
			values[i] = h.redact(v)
		}
		header[key] = values
	}
	a := Answer{Call: h.redact(call), At: at, Status: status, Header: header}
	if h.bearer != "" && bytes.Contains(body, []byte(h.bearer)) {
		body = bytes.ReplaceAll(body, []byte(h.bearer), []byte("[redacted]"))
	}
	a.setBody(body)
	return a
}
func (h *HTTPTransport) redact(s string) string {
	if h.bearer == "" {
		return s
	}
	return strings.ReplaceAll(s, h.bearer, "[redacted]")
}
