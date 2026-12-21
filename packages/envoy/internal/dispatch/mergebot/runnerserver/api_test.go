package runnerserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	shaA  = "1111111111111111111111111111111111111111"
	baseA = "2222222222222222222222222222222222222222"
)

// heldRunner is a runner whose runs hold until release is closed, or the run is cancelled, and
// then end green.
func heldRunner(t *testing.T, s Settings) (*Runner, chan struct{}) {
	t.Helper()
	r := openRunner(t, s)
	release := make(chan struct{})
	r.execute = func(ctx context.Context, rec *record) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		r.finish(rec, func(res *runner.Result) { res.Verdict = runner.Green })
	}
	return r, release
}

func apiSettings(t *testing.T) Settings {
	return testSettings(t, origin{root: t.TempDir(), repo: "owner/name"}, "/bin/false")
}

// testAPI is a runner's API on a port of the test's, admitting Dispatch's account by a test
// issuer's tokens for the runner's audience, and a client of it whose token file holds Dispatch's
// token.
type testAPI struct {
	url       string
	issuer    *oidctest.Issuer
	key       *oidctest.Key
	tokenFile string
	client    runner.Client
}

func serve(t *testing.T, r *Runner) testAPI {
	t.Helper()
	issuer := oidctest.New(t)
	a := testAPI{issuer: issuer, key: issuer.PublishKey(t, "runner-test-key"), tokenFile: filepath.Join(t.TempDir(), "token")}
	verifier := oidc.NewLazyVerifier(issuer.URL(), runnerAudience, oidc.WithWaitArm(testwait.BoundArm(t)))
	server := httptest.NewServer(r.API(verifier, []string{dispatchAccount}))
	t.Cleanup(server.Close)
	a.url = server.URL
	a.writeToken(t, a.token(t, dispatchAccount))
	a.client = runner.NewHTTPClient(server.URL, a.tokenFile, server.Client())
	return a
}

// token is subject's projected token for the runner's audience.
func (a testAPI) token(t *testing.T, subject string) string {
	t.Helper()
	return a.issuer.Mint(t, a.key, a.issuer.Claims(subject, runnerAudience))
}

// writeToken writes the client's token file, as the kubelet rewrites a projected token.
func (a testAPI) writeToken(t *testing.T, token string) {
	t.Helper()
	if err := os.WriteFile(a.tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// send makes one request of the API with token as its bearer, none for "", and answers its status
// and body. A body of bytes is sent as it is, any other as its JSON.
func (a testAPI) send(t *testing.T, method, path, token string, body any) (int, []byte) {
	t.Helper()
	data, raw := body.([]byte)
	if !raw && body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, a.url+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out.Bytes()
}

// post starts body as Dispatch.
func (a testAPI) post(t *testing.T, body any) (int, []byte) {
	t.Helper()
	return a.send(t, http.MethodPost, "/v1/runs", a.token(t, dispatchAccount), body)
}

func requestA() runner.Request {
	return testRequest("run-a", "automation/merge-bot-run", stagingA, 1, shaA, baseA)
}

// asJSON is req as the JSON object a caller sends, for a test to change one field of.
func asJSON(t *testing.T, req runner.Request) map[string]any {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// No route of the API serves a caller without a token of Dispatch's account, the health too.
func TestTheAPIServesNoRouteWithoutAdmission(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/v1/runs"},
		{http.MethodGet, "/v1/runs/run-a"},
		{http.MethodPost, "/v1/runs/run-a/cancel"},
		{http.MethodGet, "/v1/health"},
	} {
		for who, token := range map[string]string{"no token": "", "another account's token": a.token(t, "system:serviceaccount:dispatch:merge-window")} {
			status, body := a.send(t, route.method, route.path, token, requestA())
			var refusal runner.APIError
			if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusUnauthorized || refusal.Code != runner.CodeUnauthorized {
				t.Errorf("%s %s with %s answered %d %s, want 401 %s", route.method, route.path, who, status, body, runner.CodeUnauthorized)
			}
		}
	}
	if result, ok := r.Result("run-a"); ok {
		t.Fatalf("a refused start started run-a: %+v", result)
	}
}

// The client reads its token file again for each call: a token the kubelet rewrote reaches the
// API, and one of another account written there is refused at the next call.
func TestTheClientSendsTheTokenItsFileHoldsAtEachCall(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	if _, err := a.client.Health(context.Background()); err != nil {
		t.Fatalf("the health with Dispatch's token: %v", err)
	}
	a.writeToken(t, a.token(t, "system:serviceaccount:dispatch:merge-window"))
	var refusal *runner.APIError
	if _, err := a.client.Health(context.Background()); !errors.As(err, &refusal) || refusal.Status != http.StatusUnauthorized || refusal.Code != runner.CodeUnauthorized {
		t.Fatalf("the health once the file holds another account's token answered %v, want 401 %s", err, runner.CodeUnauthorized)
	}
	a.writeToken(t, a.token(t, dispatchAccount))
	if _, err := a.client.Health(context.Background()); err != nil {
		t.Fatalf("the health once the file holds Dispatch's token again: %v", err)
	}
}

// A repeated start with the same run answers 200 with the same run, so a start whose 202 was lost
// recovers it.
func TestARepeatedStartReturnsTheSameRun(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	status, body := a.post(t, requestA())
	var first runner.Result
	if err := json.Unmarshal(body, &first); err != nil || status != http.StatusAccepted || first.Run != "run-a" || first.State != runner.StateRunning {
		t.Fatalf("the first start answered %d %s (%v), want 202 with run-a running", status, body, err)
	}
	status, body = a.post(t, requestA())
	var again runner.Result
	if err := json.Unmarshal(body, &again); err != nil || status != http.StatusOK || again.Run != "run-a" || !again.RequestedAt.Equal(first.RequestedAt) {
		t.Fatalf("the repeated start answered %d %s (%v), want 200 with the same run", status, body, err)
	}
	if run, err := a.client.Start(context.Background(), requestA()); err != nil || run != "run-a" {
		t.Fatalf("the client's repeated start answered %q, %v", run, err)
	}
}

// While a staging's run is in flight another staging's start answers 409, and so does another
// push under a run's name.
func TestAStartWhileARunIsInFlightIsRefused(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	if _, err := a.client.Start(context.Background(), requestA()); err != nil {
		t.Fatal(err)
	}
	other := testRequest("run-b", "automation/merge-bot-run", stagingB, 1, shaA, baseA)
	var refusal *runner.APIError
	if _, err := a.client.Start(context.Background(), other); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != runner.CodeInFlight {
		t.Fatalf("another staging's start answered %v, want 409 %s", err, runner.CodeInFlight)
	}
	moved := requestA()
	moved.SHA = baseA
	if _, err := a.client.Start(context.Background(), moved); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != runner.CodeRunConflict {
		t.Fatalf("another push under run-a's name answered %v, want 409 %s", err, runner.CodeRunConflict)
	}
}

// A request whose read access is not shown read-only answers 400 write_grant: a token with no
// permissions, a permission that is not read, and a field the wire does not have, such as a
// staging grant's proxy or access. None of the refusals echoes the token.
func TestAStartWithAWriteGrantIsRefused(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	for name, change := range map[string]func(map[string]any){
		"a token with no permissions": func(b map[string]any) { delete(b["read"].(map[string]any), "permissions") },
		"a permission that is not read": func(b map[string]any) {
			b["read"].(map[string]any)["permissions"] = map[string]any{"contents": "read", "pull_requests": "write"}
		},
		"a permission of a token that is not there": func(b map[string]any) {
			b["read"] = map[string]any{"permissions": map[string]any{"contents": "write"}}
		},
		"read access with a proxy": func(b map[string]any) {
			b["read"].(map[string]any)["proxy"] = map[string]any{"url": "https://proxy.internal.example:3128"}
		},
		"a staging grant's access": func(b map[string]any) {
			b["access"] = map[string]any{"token": "token-that-must-not-leak", "proxy": map[string]any{"url": "https://proxy.internal.example:3128"}}
		},
	} {
		req := requestA()
		body := asJSON(t, req)
		change(body)
		status, answer := a.post(t, body)
		var refusal runner.APIError
		if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != runner.CodeWriteGrant {
			t.Errorf("%s: answered %d %s, want 400 %s", name, status, answer, runner.CodeWriteGrant)
		}
		if strings.Contains(string(answer), req.Read.Token) {
			t.Errorf("%s: the refusal echoes the token: %s", name, answer)
		}
	}
	if result, ok := r.Result("run-a"); ok {
		t.Fatalf("a refused start started run-a: %+v", result)
	}
}

// A request without a run, with a ref of neither shape, or one the runner cannot hold to its own
// repository, staging and push answers 400 bad_request, and so does a body that is no JSON.
func TestAStartTheRunnerCannotRunIsRefused(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	for name, change := range map[string]func(map[string]any){
		"without a run":          func(b map[string]any) { b["run"] = "" },
		"a ref of neither shape": func(b map[string]any) { b["ref"] = "automation/other/" + stagingA + "/1" },
		"a staging that is no UUIDv7": func(b map[string]any) {
			b["staging"] = "01a28ee0-18e1-4a18-a035-eb9d57684edd"
			b["ref"] = "automation/merge-bot/01a28ee0-18e1-4a18-a035-eb9d57684edd/1"
		},
		"a ref of another staging":        func(b map[string]any) { b["staging"] = stagingB },
		"a ref of another push":           func(b map[string]any) { b["push"] = 2 },
		"another repository":              func(b map[string]any) { b["repo"] = "owner/other" },
		"a sha that is no commit id":      func(b map[string]any) { b["sha"] = "HEAD" },
		"a staging ref without a staging": func(b map[string]any) { b["staging"] = "" },
		"no staging and a ref that is not main": func(b map[string]any) {
			b["staging"], b["push"], b["ref"] = "", 0, "refs/heads/main"
		},
		"no staging and a push": func(b map[string]any) { b["staging"], b["push"], b["ref"] = "", 1, "main" },
	} {
		req := requestA()
		body := asJSON(t, req)
		change(body)
		status, answer := a.post(t, body)
		var refusal runner.APIError
		if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != runner.CodeBadRequest {
			t.Errorf("%s: answered %d %s, want 400 %s", name, status, answer, runner.CodeBadRequest)
		}
		if strings.Contains(string(answer), req.Read.Token) {
			t.Errorf("%s: the refusal echoes the token: %s", name, answer)
		}
	}
	if status, body := a.post(t, []byte(`{"run":`)); status != http.StatusBadRequest || !strings.Contains(string(body), runner.CodeBadRequest) {
		t.Errorf("a body that is no JSON answered %d %s, want 400 %s", status, body, runner.CodeBadRequest)
	}
	if result, ok := r.Result("run-a"); ok {
		t.Fatalf("a refused start started run-a: %+v", result)
	}
}

// A request with no read access, for a public repository, is admitted, and so is a record run of
// main: no staging, ref main, push 0.
func TestAStartWithNoReadAccessAndARecordRunAreAdmitted(t *testing.T) {
	t.Parallel()
	for name, req := range map[string]runner.Request{
		"no read access": func() runner.Request { req := requestA(); req.Read = runner.ReadAccess{}; return req }(),
		"a record run of main": func() runner.Request {
			req := requestA()
			req.Staging, req.Push, req.Ref = "", 0, "main"
			return req
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, release := heldRunner(t, apiSettings(t))
			defer close(release)
			a := serve(t, r)
			if run, err := a.client.Start(context.Background(), req); err != nil || run != req.Run {
				t.Fatalf("the start answered %q, %v, want run %s started", run, err, req.Run)
			}
		})
	}
}

// A run its volume records as running when the runner starts, whose process stopped, ends
// unavailable: runner_lost.
func TestARunRunningAtStartEndsRunnerLost(t *testing.T) {
	t.Parallel()
	s := apiSettings(t)
	r, release := heldRunner(t, s)
	defer close(release)
	if _, _, err := r.Start(requestA()); err != nil {
		t.Fatal(err)
	}
	restarted := openRunner(t, s)
	a := serve(t, restarted)
	result, err := a.client.Result(context.Background(), "run-a")
	if err != nil || result.State != runner.StateFinished || result.Verdict != runner.Unavailable || result.Reason != "runner_lost" || result.EndedAt.IsZero() {
		t.Fatalf("the restarted runner's run-a is %+v (%v), want finished unavailable runner_lost", result, err)
	}
	if _, err := a.client.Start(context.Background(), testRequest("run-b", "automation/merge-bot-run", stagingB, 1, shaA, baseA)); err != nil {
		t.Fatalf("the restarted runner refused a new run: %v", err)
	}
}

// A new runner on an empty volume holds no earlier run: 404 unknown_run, which the bot answers
// from the run's GitHub artifact.
func TestTheAPIOfANewRunnerHoldsNoEarlierRun(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	a := serve(t, r)
	var refusal *runner.APIError
	if _, err := a.client.Result(context.Background(), "run-a"); !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound || refusal.Code != runner.CodeUnknownRun {
		t.Fatalf("an earlier run answered %v, want 404 %s", err, runner.CodeUnknownRun)
	}
	if err := a.client.Cancel(context.Background(), "run-a"); !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound {
		t.Fatalf("a cancel of an earlier run answered %v, want 404", err)
	}
}

// The health names the runner's architecture and its exclude tags.
func TestHealthNamesTheArchitectureAndTheExcludeTags(t *testing.T) {
	t.Parallel()
	s := apiSettings(t)
	s.ExcludeTags = []string{"external", "browser"}
	r, release := heldRunner(t, s)
	defer close(release)
	a := serve(t, r)
	health, err := a.client.Health(context.Background())
	if err != nil || health.Arch != s.Arch || strings.Join(health.ExcludeTags, ",") != "external,browser" {
		t.Fatalf("health is %+v (%v), want %s with external,browser", health, err, s.Arch)
	}
}

// The read token reaches no record on the volume and no log line.
func TestAStartsReadTokenIsInNoRecordAndNoLog(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	s := apiSettings(t)
	r, release := heldRunner(t, s)
	req := requestA()
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	close(release)
	r.wait(req.Run)
	record, err := os.ReadFile(filepath.Join(s.Workdir, "runs", "run-a.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(record), req.Read.Token) || strings.Contains(logs.String(), req.Read.Token) {
		t.Fatalf("the read token is in the record or the log:\n%s\n%s", record, logs.String())
	}
	if !strings.Contains(logs.String(), `"read":"[redacted]"`) {
		t.Fatalf("the start's log names no redacted read access:\n%s", logs.String())
	}
}
