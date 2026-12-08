package cijobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Transport returns HTTP refusals as answers, not errors. Errors describe a read for which
// no complete HTTP answer arrived, or a local refusal before the request was sent.
type Transport interface {
	Get(context.Context, string) (Answer, error)
}
type FailureKind string

const (
	FailureTransport FailureKind = "transport"
	FailureRefused   FailureKind = "refused"
	FailureBudget    FailureKind = "budget-spent"
)

type ReadError struct {
	Kind   FailureKind
	Until  time.Time
	Detail string
}

func (e *ReadError) Error() string { return e.Detail }

// Command and Output let tests run the transport without gh, a broker, or a network.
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

// GHTransport runs one gh api -i read. Dir is required and must be outside a checkout:
// an ownerless path otherwise inherits the checkout owner's installation in Legion's gh.
type GHTransport struct {
	Binary, Dir string
	Env         []string
	Run         CommandRunner
	Now         func() time.Time
}

func (g GHTransport) Get(ctx context.Context, call string) (Answer, error) {
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	at := now().UTC()
	if err := outsideCheckout(g.Dir); err != nil {
		return failure(call, at, FailureRefused, err.Error(), time.Time{})
	}
	binary := g.Binary
	if binary == "" {
		binary = "gh"
	}
	env := g.Env
	if env == nil {
		env = os.Environ()
	}
	run := g.Run
	if run == nil {
		run = runCommand
	}
	o := run(ctx, Command{binary, []string{"api", "-i", call}, g.Dir, env})
	if a, e := ParseHTTP(o.Stdout); e == nil {
		a.Call = call
		a.At = at
		return a, nil
	}
	detail := strings.TrimSpace(string(o.Stderr))
	if detail == "" {
		if ctx.Err() != nil {
			detail = ctx.Err().Error()
		} else if o.Err != nil {
			detail = o.Err.Error()
		} else {
			detail = "gh returned no HTTP response status line"
		}
	}
	if strings.Contains(detail, "legion gh: this session's budget of ") && strings.Contains(detail, "is spent") {
		return failure(call, at, FailureBudget, detail, budgetRenewal(detail, at))
	}
	kind := FailureTransport
	if o.ExitCode == 2 && strings.HasPrefix(detail, "legion gh:") {
		kind = FailureRefused
	}
	return failure(call, at, kind, detail, time.Time{})
}

var renewalPattern = regexp.MustCompile(`it renews at ([0-9]{2}):([0-9]{2})Z`)

func budgetRenewal(detail string, at time.Time) time.Time {
	fallback := at.UTC().Truncate(time.Hour).Add(time.Hour)
	parts := renewalPattern.FindStringSubmatch(detail)
	if parts == nil {
		return fallback
	}
	clock, e := time.Parse("15:04", parts[1]+":"+parts[2])
	if e != nil {
		return fallback
	}
	next := time.Date(at.Year(), at.Month(), at.Day(), clock.Hour(), clock.Minute(), 0, 0, time.UTC)
	if !next.After(at) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}
func failure(call string, at time.Time, kind FailureKind, detail string, until time.Time) (Answer, error) {
	return Answer{Call: call, At: at, Error: detail, ErrorKind: kind, RetryAt: until}, &ReadError{Kind: kind, Detail: detail, Until: until}
}
func outsideCheckout(dir string) error {
	if dir == "" {
		return errors.New("set the transport working directory outside a checkout")
	}
	abs, e := filepath.Abs(dir)
	if e != nil {
		return e
	}
	abs, e = filepath.EvalSymlinks(abs)
	if e != nil {
		return e
	}
	for path := abs; ; path = filepath.Dir(path) {
		for _, marker := range []string{".git", ".jj"} {
			if _, e := os.Stat(filepath.Join(path, marker)); e == nil {
				return errors.New("transport working directory is inside a checkout")
			} else if !errors.Is(e, os.ErrNotExist) {
				return e
			}
		}
		if path == filepath.Dir(path) {
			return nil
		}
	}
}

// BrokerTransport is the subprocess route for an owner outside the role App's installations.
// The secret is consumed and unset inside the broker command, never put in argv or logs.
type BrokerTransport struct {
	Binary, Dir, Reason string
	Profile             string
	Env                 []string
	Run                 CommandRunner
	Now                 func() time.Time
}

var brokerProfilePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func (b BrokerTransport) Get(ctx context.Context, call string) (Answer, error) {
	now := time.Now
	if b.Now != nil {
		now = b.Now
	}
	at := now().UTC()
	if !brokerProfilePattern.MatchString(b.Profile) {
		return failure(call, at, FailureRefused, "set a broker read profile matching ^[A-Z][A-Z0-9_]*$", time.Time{})
	}
	repo, _, e := repositoryOf(call)
	if e != nil {
		return failure(call, at, FailureRefused, e.Error(), time.Time{})
	}
	if e := outsideCheckout(b.Dir); e != nil {
		return failure(call, at, FailureRefused, e.Error(), time.Time{})
	}
	if b.Reason == "" {
		return failure(call, at, FailureRefused, "set a reason for the broker read", time.Time{})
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
	o := run(ctx, Command{binary, []string{b.Profile, "--target", repo, "--reason", b.Reason, "--", "sh", "-c", script, "ci-jobs", strings.TrimPrefix(call, "/")}, b.Dir, env})
	if a, e := ParseHTTP(o.Stdout); e == nil {
		a.Call = call
		a.At = at
		return a, nil
	}
	detail := strings.TrimSpace(string(o.Stderr))
	if detail == "" {
		detail = "broker returned no HTTP response status line"
	}
	kind := FailureRefused
	if strings.Contains(detail, "agent-secrets: "+b.Profile+" from ") {
		kind = FailureTransport
	}
	return failure(call, at, kind, detail, time.Time{})
}

// Router selects by owner, not by whether one individual request happened to fail.
// Kubernetes mounts the owner directories as symlinks; hidden projection directories are not owners.
type Router struct {
	OwnersDir string
	GH        GHTransport
	Broker    BrokerTransport
}

func (r Router) Get(ctx context.Context, call string) (Answer, error) {
	_, owner, e := repositoryOf(call)
	if e != nil {
		return Answer{}, e
	}
	dir := r.OwnersDir
	if dir == "" {
		dir = os.Getenv("LEGION_GH_OWNERS_DIR")
	}
	if dir == "" {
		return Answer{}, errors.New("set the role App's owners directory")
	}
	entries, e := os.ReadDir(dir)
	if e != nil {
		return Answer{}, fmt.Errorf("read role App owners: %w", e)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || !strings.EqualFold(entry.Name(), owner) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, e := os.Stat(path)
		if e != nil {
			return Answer{}, fmt.Errorf("read owner directory: %w", e)
		}
		if !info.IsDir() {
			continue
		}
		g := r.GH
		env := g.Env
		if env == nil {
			env = os.Environ()
		}
		g.Env = replaceEnv(env, "GH_CONFIG_DIR", path)
		return g.Get(ctx, call)
	}
	return r.Broker.Get(ctx, call)
}
func replaceEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !strings.HasPrefix(entry, key+"=") {
			out = append(out, entry)
		}
	}
	return append(out, key+"="+value)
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
	u, e := url.Parse(call)
	if e != nil || u.IsAbs() || u.Host != "" || strings.HasPrefix(call, "//") || u.Fragment != "" || call == "" {
		return errors.New("the GitHub call must be a relative API path")
	}
	return nil
}

// HTTPTransport holds the broker credential only in memory. Each batch constructs one before
// starting any child process. The client uses the broker's proxy and Go's system certificate pool.
type HTTPTransport struct {
	BaseURL string
	Client  *http.Client
	Now     func() time.Time
	bearer  string
}

func NewHTTPTransport() (*HTTPTransport, error) { return newHTTPTransport(os.Getenv, os.Unsetenv) }
func newHTTPTransport(getenv func(string) string, unset func(string) error) (*HTTPTransport, error) {
	token := getenv("GITHUB_READ")
	if e := unset("GITHUB_READ"); e != nil {
		return nil, errors.New("unset the GitHub read credential failed")
	}
	if token == "" {
		return nil, errors.New("GITHUB_READ is not set; run inside the broker read grant")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	return &HTTPTransport{BaseURL: "https://api.github.com", bearer: token, Client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (h *HTTPTransport) Get(ctx context.Context, call string) (Answer, error) {
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	at := now().UTC()
	fail := func(err error) (Answer, error) {
		return failure(h.redact(call), at, FailureTransport, h.redact(err.Error()), time.Time{})
	}
	if e := relativeCall(call); e != nil {
		return fail(e)
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.BaseURL, "/")+"/"+strings.TrimPrefix(call, "/"), nil)
	if e != nil {
		return fail(e)
	}
	req.Header.Set("Authorization", "Bearer "+h.bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, e := h.Client.Do(req)
	if e != nil {
		return fail(e)
	}
	defer response.Body.Close()
	body, e := io.ReadAll(response.Body)
	if e != nil {
		return fail(e)
	}
	header := response.Header
	for key, values := range header {
		for i, v := range values {
			values[i] = h.redact(v)
		}
		header[key] = values
	}
	a := Answer{Call: h.redact(call), At: at, Status: response.StatusCode, Header: header}
	if h.bearer != "" && bytes.Contains(body, []byte(h.bearer)) {
		body = bytes.ReplaceAll(body, []byte(h.bearer), []byte("[redacted]"))
	}
	a.setBody(body)
	return a, nil
}
func (h *HTTPTransport) redact(s string) string {
	if h.bearer == "" {
		return s
	}
	return strings.ReplaceAll(s, h.bearer, "[redacted]")
}
