package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Request asks one architecture's runner to test one push of a staging. Run is the identity the
// bot wrote in its staging record before it called, so a repeat of the call names the same run.
type Request struct {
	Run     string      `json:"run"`
	Repo    string      `json:"repo"`
	Staging string      `json:"staging"`
	Push    int         `json:"push"`
	SHA     string      `json:"sha"`
	Base    string      `json:"base"`
	Ref     string      `json:"ref"`
	Access  StageAccess `json:"access"`
}

// StageAccess is how the runner fetches the staging: the token and proxy of the conflict worker's
// StageRequest. It holds a credential, so every form of it a log or an error can print is
// redacted; only its JSON carries it, from the bot to the runner.
type StageAccess struct {
	Token string           `json:"token"`
	Proxy *conflicts.Proxy `json:"proxy,omitempty"`
}

const redacted = "[redacted]"

func (StageAccess) String() string               { return redacted }
func (StageAccess) GoString() string             { return redacted }
func (StageAccess) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (a StageAccess) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }

// Verdict is a runner run's verdict: Green only when every check the run owed passed and the
// verdict reader judged every requested label PASS and complete; Unavailable where the runner or
// its executor could not judge the push, which the bot answers with the GitHub run.
type Verdict string

const (
	Green       Verdict = "green"
	Red         Verdict = "red"
	Unavailable Verdict = "unavailable"
)

// A run is running from its start until its verdict, and finished after.
const (
	StateRunning  = "running"
	StateFinished = "finished"
)

// CheckResult is one owed check of RequiredChecks and its outcome on the runner's architecture.
type CheckResult struct {
	ID      string  `json:"id"`
	Outcome Outcome `json:"outcome"`
	Detail  string  `json:"detail,omitempty"`
}

// Outputs names each output file of a run by its digest.
type Outputs struct {
	Digests map[string]string `json:"digests"`
}

// Result is a run as the runner holds it. ExitCodes holds each Bazel command's exit status by
// "<arch>/<check>", the test command's under "<arch>/tests"; ServerRestarted says, by
// architecture, that the run found no Bazel server of the run before it, or left another.
type Result struct {
	Run             string          `json:"run"`
	Repo            string          `json:"repo"`
	SHA             string          `json:"sha"`
	State           string          `json:"state"`
	Verdict         Verdict         `json:"verdict,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	ExitCodes       map[string]int  `json:"exit_codes"`
	RequestedAt     time.Time       `json:"requested_at"`
	StartedAt       time.Time       `json:"started_at,omitzero"`
	EndedAt         time.Time       `json:"ended_at,omitzero"`
	ServerRestarted map[string]bool `json:"server_restarted"`
	Checks          []CheckResult   `json:"checks"`
	Targets         []TargetResult  `json:"targets"`
	Outputs         Outputs         `json:"outputs"`
}

// Health is what a runner tells the bot of itself: its architecture, the tags it leaves out of
// every run, and the start signal of each property set it serves.
type Health struct {
	Arch        string            `json:"arch"`
	ExcludeTags []string          `json:"exclude_tags"`
	Probes      map[string]string `json:"probes"`
}

// Client is the bot's side of one runner's API.
type Client interface {
	Start(context.Context, Request) (string, error)
	Result(context.Context, string) (Result, error)
	Cancel(context.Context, string) error
	Health(context.Context) (Health, error)
}

// The codes of the API's refusals, in the error field of their JSON body.
const (
	CodeBadRequest  = "bad_request"
	CodeInFlight    = "run_in_flight"
	CodeRunConflict = "run_conflict"
	CodeUnknownRun  = "unknown_run"
	CodeStopping    = "runner_stopping"
	// CodeSpoolFull refuses a run while the spool holds more than its limit; the bot reads it as
	// unavailable: spool_full.
	CodeSpoolFull      = "spool_full"
	CodeUnknownArchive = "unknown_archive"
)

// APIError is a refusal of the runner's API: its status and the code of its body.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"error"`
	Message string `json:"message,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("merge bot runner: %d %s: %s", e.Status, e.Code, e.Message)
}

var (
	runName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// stagingRef is a staging push's branch: automation/merge-bot-run/ where the runner judges the
	// staging, automation/merge-bot/ where GitHub's group run does; both name the staging, a
	// UUIDv7, and the push's number.
	stagingRef = regexp.MustCompile(`^automation/merge-bot(?:-run)?/([0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})/([1-9][0-9]{0,8})$`)
)

// ValidRepository reports whether repo is owner/name, each part letters, digits, '_', '.' or '-'.
func ValidRepository(repo string) bool { return repoName.MatchString(repo) }

// check refuses a request the runner cannot run, naming the field and never the credential.
func (req Request) check(repo string) error {
	refuse := func(format string, args ...any) error {
		return &APIError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: fmt.Sprintf(format, args...)}
	}
	switch {
	case !runName.MatchString(req.Run):
		return refuse("run must be 1 to 128 letters, digits, '.', '_', ':' or '-', starting with a letter or digit")
	case req.Repo != repo:
		return refuse("repo %q is not %q, the repository this runner tests", req.Repo, repo)
	case !commitID.MatchString(req.SHA):
		return refuse("sha must be a 40-hex commit id")
	case !commitID.MatchString(req.Base):
		return refuse("base must be a 40-hex commit id")
	case req.Access.Token == "":
		return refuse("access names no token")
	}
	m := stagingRef.FindStringSubmatch(req.Ref)
	if m == nil {
		return refuse("ref %q is neither automation/merge-bot-run/<UUIDv7>/<n> nor automation/merge-bot/<UUIDv7>/<n>", req.Ref)
	}
	if m[1] != req.Staging || m[2] != strconv.Itoa(req.Push) {
		return refuse("ref %q names another staging or push than staging %q push %d", req.Ref, req.Staging, req.Push)
	}
	if p := req.Access.Proxy; p != nil {
		u, err := url.Parse(p.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User == nil {
			return refuse("access.proxy.url is no absolute http(s) URL with a user (not echoed)")
		}
		if password, ok := u.User.Password(); !ok || password == "" {
			return refuse("access.proxy.url names no password (not echoed)")
		}
		if !strings.Contains(p.CA, "-----BEGIN CERTIFICATE-----") {
			return refuse("access.proxy.ca holds no PEM certificate")
		}
	}
	return nil
}

// same says two requests name one push of one staging at one commit: a repeat of the call.
func (req Request) same(other Request) bool {
	return req.Run == other.Run && req.Repo == other.Repo && req.Staging == other.Staging && req.Push == other.Push &&
		req.SHA == other.SHA && req.Base == other.Base && req.Ref == other.Ref
}

// API is the runner's in-cluster API, which only the bot reaches.
func (r *Runner) API() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", r.serveStart)
	mux.HandleFunc("GET /v1/runs/{run}", r.serveResult)
	mux.HandleFunc("POST /v1/runs/{run}/cancel", r.serveCancel)
	mux.HandleFunc("GET /v1/health", r.serveHealth)
	mux.HandleFunc("POST /v1/archives/{digest}/url", r.serveArchiveURL)
	mux.HandleFunc("DELETE /v1/archives/{digest}", r.serveDropArchive)
	return mux
}

func (r *Runner) serveStart(w http.ResponseWriter, req *http.Request) {
	var body Request
	decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		writeError(w, &APIError{Status: http.StatusBadRequest, Code: CodeBadRequest, Message: "the body is not one request: " + jsonFault(err)})
		return
	}
	result, created, err := r.Start(body)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}

func (r *Runner) serveResult(w http.ResponseWriter, req *http.Request) {
	result, ok := r.Result(req.PathValue("run"))
	if !ok {
		writeError(w, &APIError{Status: http.StatusNotFound, Code: CodeUnknownRun, Message: "this runner holds no run " + strconv.Quote(req.PathValue("run"))})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (r *Runner) serveCancel(w http.ResponseWriter, req *http.Request) {
	result, err := r.Cancel(req.PathValue("run"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (r *Runner) serveHealth(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, r.Health(req.Context()))
}

// ArchiveURL is a signed URL of the public archive listener and its expiry.
type ArchiveURL struct {
	URL     string    `json:"url"`
	Expires time.Time `json:"expires"`
}

func (r *Runner) serveArchiveURL(w http.ResponseWriter, req *http.Request) {
	signed, expires, err := r.SignedURL(req.PathValue("digest"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ArchiveURL{URL: signed, Expires: expires})
}

func (r *Runner) serveDropArchive(w http.ResponseWriter, req *http.Request) {
	if err := r.DropArchive(req.PathValue("digest")); err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// jsonFault names what was wrong with a body without echoing any of it.
func jsonFault(err error) string {
	var syntax *json.SyntaxError
	var field *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		return fmt.Sprintf("invalid JSON at byte %d", syntax.Offset)
	case errors.As(err, &field):
		return fmt.Sprintf("field %s is not a %s", field.Field, field.Type)
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		return err.Error()
	}
	return "unreadable"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var api *APIError
	if !errors.As(err, &api) {
		api = &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: err.Error()}
	}
	writeJSON(w, api.Status, api)
}

// NewHTTPClient is a Client of the runner at baseURL.
func NewHTTPClient(baseURL string, hc *http.Client) Client {
	return &httpClient{base: strings.TrimRight(baseURL, "/"), hc: hc}
}

type httpClient struct {
	base string
	hc   *http.Client
}

func (c *httpClient) Start(ctx context.Context, req Request) (string, error) {
	var result Result
	if err := c.call(ctx, http.MethodPost, "/v1/runs", req, &result, http.StatusAccepted, http.StatusOK); err != nil {
		return "", err
	}
	return result.Run, nil
}

func (c *httpClient) Result(ctx context.Context, run string) (Result, error) {
	var result Result
	err := c.call(ctx, http.MethodGet, "/v1/runs/"+url.PathEscape(run), nil, &result, http.StatusOK)
	return result, err
}

func (c *httpClient) Cancel(ctx context.Context, run string) error {
	return c.call(ctx, http.MethodPost, "/v1/runs/"+url.PathEscape(run)+"/cancel", nil, &Result{}, http.StatusOK)
}

func (c *httpClient) Health(ctx context.Context) (Health, error) {
	var health Health
	err := c.call(ctx, http.MethodGet, "/v1/health", nil, &health, http.StatusOK)
	return health, err
}

func (c *httpClient) call(ctx context.Context, method, path string, body, out any, want ...int) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	for _, status := range want {
		if resp.StatusCode == status {
			return json.Unmarshal(data, out)
		}
	}
	refusal := &APIError{Status: resp.StatusCode}
	if json.Unmarshal(data, refusal) != nil || refusal.Code == "" {
		refusal.Code, refusal.Message = "unexpected_status", resp.Status
	}
	return refusal
}
