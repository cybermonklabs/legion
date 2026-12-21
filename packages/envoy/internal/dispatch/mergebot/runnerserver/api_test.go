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

func serve(t *testing.T, r *Runner) (*httptest.Server, runner.Client) {
	t.Helper()
	server := httptest.NewServer(r.API())
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("dispatch-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return server, runner.NewHTTPClient(server.URL, token, server.Client())
}

func post(t *testing.T, url string, body any) (int, []byte) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(data))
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

func requestA() runner.Request {
	return testRequest("run-a", "automation/merge-bot-run", stagingA, 1, shaA, baseA)
}

// A repeated start with the same run answers 200 with the same run, so a start whose 202 was lost
// recovers it.
func TestARepeatedStartReturnsTheSameRun(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	server, client := serve(t, r)
	status, body := post(t, server.URL+"/v1/runs", requestA())
	var first runner.Result
	if err := json.Unmarshal(body, &first); err != nil || status != http.StatusAccepted || first.Run != "run-a" || first.State != runner.StateRunning {
		t.Fatalf("the first start answered %d %s (%v), want 202 with run-a running", status, body, err)
	}
	status, body = post(t, server.URL+"/v1/runs", requestA())
	var again runner.Result
	if err := json.Unmarshal(body, &again); err != nil || status != http.StatusOK || again.Run != "run-a" || !again.RequestedAt.Equal(first.RequestedAt) {
		t.Fatalf("the repeated start answered %d %s (%v), want 200 with the same run", status, body, err)
	}
	if run, err := client.Start(context.Background(), requestA()); err != nil || run != "run-a" {
		t.Fatalf("the client's repeated start answered %q, %v", run, err)
	}
}

// While a run is in flight another staging's start answers 409, and so does another push under a
// run's name.
func TestAStartWhileARunIsInFlightIsRefused(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	_, client := serve(t, r)
	if _, err := client.Start(context.Background(), requestA()); err != nil {
		t.Fatal(err)
	}
	other := testRequest("run-b", "automation/merge-bot-run", stagingB, 1, shaA, baseA)
	var refusal *runner.APIError
	if _, err := client.Start(context.Background(), other); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != runner.CodeInFlight {
		t.Fatalf("another staging's start answered %v, want 409 %s", err, runner.CodeInFlight)
	}
	moved := requestA()
	moved.SHA = baseA
	if _, err := client.Start(context.Background(), moved); !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || refusal.Code != runner.CodeRunConflict {
		t.Fatalf("another push under run-a's name answered %v, want 409 %s", err, runner.CodeRunConflict)
	}
}

// A request without read access, without a run, or with a ref of neither shape answers 400, and
// so does one the runner cannot hold to its own repository and staging, and one whose read access
// carries a field the wire does not have, as a staging grant's proxy.
func TestARequestTheRunnerCannotRunIsRefused(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	server, _ := serve(t, r)
	asJSON := func(req runner.Request) map[string]any {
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
	for name, change := range map[string]func(map[string]any){
		"without read access":    func(b map[string]any) { delete(b, "read") },
		"without a run":          func(b map[string]any) { b["run"] = "" },
		"a ref of neither shape": func(b map[string]any) { b["ref"] = "automation/other/" + stagingA + "/1" },
		"a staging that is no UUIDv7": func(b map[string]any) {
			b["staging"] = "01a28ee0-18e1-4a18-a035-eb9d57684edd"
			b["ref"] = "automation/merge-bot/01a28ee0-18e1-4a18-a035-eb9d57684edd/1"
		},
		"a ref of another staging":   func(b map[string]any) { b["staging"] = stagingB },
		"a ref of another push":      func(b map[string]any) { b["push"] = 2 },
		"another repository":         func(b map[string]any) { b["repo"] = "owner/other" },
		"a sha that is no commit id": func(b map[string]any) { b["sha"] = "HEAD" },
		"read access with a proxy": func(b map[string]any) {
			b["read"].(map[string]any)["proxy"] = map[string]any{"url": "https://proxy.internal.example:3128"}
		},
	} {
		req := requestA()
		body := asJSON(req)
		change(body)
		status, answer := post(t, server.URL+"/v1/runs", body)
		var refusal runner.APIError
		if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusBadRequest || refusal.Code != runner.CodeBadRequest {
			t.Errorf("%s: answered %d %s, want 400 %s", name, status, answer, runner.CodeBadRequest)
		}
		if strings.Contains(string(answer), req.Read.Token) {
			t.Errorf("%s: the refusal echoes the token: %s", name, answer)
		}
	}
	status, body := post(t, server.URL+"/v1/runs", map[string]any{"run": "run-a", "surprise": true})
	if status != http.StatusBadRequest {
		t.Errorf("a body with an unknown field answered %d %s, want 400", status, body)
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
	_, client := serve(t, restarted)
	result, err := client.Result(context.Background(), "run-a")
	if err != nil || result.State != runner.StateFinished || result.Verdict != runner.Unavailable || result.Reason != "runner_lost" || result.EndedAt.IsZero() {
		t.Fatalf("the restarted runner's run-a is %+v (%v), want finished unavailable runner_lost", result, err)
	}
	if _, err := client.Start(context.Background(), testRequest("run-b", "automation/merge-bot-run", stagingB, 1, shaA, baseA)); err != nil {
		t.Fatalf("the restarted runner refused a new run: %v", err)
	}
}

// A new runner on an empty volume holds no earlier run: 404 unknown_run, which the bot answers
// from the run's GitHub artifact.
func TestANewRunnerHoldsNoEarlierRun(t *testing.T) {
	t.Parallel()
	r, release := heldRunner(t, apiSettings(t))
	defer close(release)
	server, client := serve(t, r)
	var refusal *runner.APIError
	if _, err := client.Result(context.Background(), "run-a"); !errors.As(err, &refusal) || refusal.Status != http.StatusNotFound || refusal.Code != runner.CodeUnknownRun {
		t.Fatalf("an earlier run answered %v, want 404 %s", err, runner.CodeUnknownRun)
	}
	resp, err := http.Post(server.URL+"/v1/runs/run-a/cancel", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a cancel of an earlier run answered %d, want 404", resp.StatusCode)
	}
}

// The health names the runner's architecture and its exclude tags.
func TestHealthNamesTheArchitectureAndTheExcludeTags(t *testing.T) {
	t.Parallel()
	s := apiSettings(t)
	s.ExcludeTags = []string{"external", "browser"}
	r, release := heldRunner(t, s)
	defer close(release)
	_, client := serve(t, r)
	health, err := client.Health(context.Background())
	if err != nil || health.Arch != s.Arch || strings.Join(health.ExcludeTags, ",") != "external,browser" {
		t.Fatalf("health is %+v (%v), want %s with external,browser", health, err, s.Arch)
	}
}

// The read token reaches no record on the volume and no log line.
func TestTheTokenIsInNoRecordAndNoLog(t *testing.T) {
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
