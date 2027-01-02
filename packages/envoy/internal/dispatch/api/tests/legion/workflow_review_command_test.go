//go:build testhooks

package legion_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testtmp"
)

func TestDirectReviewCommandRestartsAfterLostReply(t *testing.T) {
	t.Parallel()
	f, launch := startDirectReview(t)
	home := t.TempDir()
	task := map[string]any{
		"state": "started", "issue": f.Issue.Key, "task_key": "review", "attempt": launch.attempt,
		"launch": launch.input.Launch, "binding_id": launch.input.BindingID, "team_run": f.Team,
		"session": launch.worker.Token, "at": time.Now().UTC(),
	}
	taskFile, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "task.json"), taskFile, 0o600); err != nil {
		t.Fatal(err)
	}
	socket, served := directReviewLauncherSocket(t, f.Issue.Key, launch.worker.Token, home)
	keyFile := filepath.Join(home, "key.pem")
	launch.worker.Broker.WriteCLIKey(t, keyFile)

	path := "/api/v2/issues/" + f.Issue.Key + "/runs/" + launch.attempt + "/reports"
	type reportExchange struct {
		key    string
		body   []byte
		answer *httptest.ResponseRecorder
	}
	exchanges := make(chan reportExchange, 1)
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPut || req.URL.Path != path {
			f.Handler.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Errorf("read the command's report request: %v", err)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		f.Handler.ServeHTTP(answer, req)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("drop the committed report answer: %v", err)
			return
		}
		select {
		case exchanges <- reportExchange{req.Header.Get("Idempotency-Key"), body, answer}:
		default:
			t.Error("the command sent the report twice before the restart")
		}
		_ = conn.Close()
	}))
	t.Cleanup(front.Close)
	f.restart(t, "http://"+front.Listener.Addr().String())
	front.Start()

	facts, err := json.Marshal(launch.input.Facts)
	if err != nil {
		t.Fatal(err)
	}
	out := apitest.RunDispatchCLIWithCredential(t, front.URL, launch.worker.Token, home, []string{
		"ENVOY_LAUNCHER_SOCKET=" + socket,
		"DISPATCH_BROKER_TOKEN_FILE=" + apitest.AccountTokenFile(t, launch.worker.Token),
		"DISPATCH_BROKER_DPOP_KEY_FILE=" + keyFile,
	}, "report", "--body", string(facts))
	front.Close()
	if out.Code != 0 {
		t.Fatalf("dispatch report did not leave a saved report after the lost reply: %s", out)
	}
	if err := <-served; err != nil {
		t.Fatalf("serve the command's launcher identity: %v", err)
	}
	var exchange reportExchange
	select {
	case exchange = <-exchanges:
	default:
		t.Fatalf("dispatch report never reached the assigned report path: %s", out)
	}
	first := apitest.WantStatus(t, "commit the spawned command's verdict before the reply was lost", exchange.answer, http.StatusOK)
	original := apitest.DecodeBody[report.Receipt](t, first)
	if exchange.key == "" {
		t.Fatal("dispatch report sent no request key")
	}
	savedBytes, err := os.ReadFile(filepath.Join(home, exchange.key+".json"))
	if err != nil {
		t.Fatalf("read the request saved by the spawned command: %v", err)
	}
	var saved struct {
		Body string `json:"body"`
		Key  string `json:"key"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(savedBytes, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Key != exchange.key || saved.Path != path || saved.Body != string(exchange.body) {
		t.Fatal("the body, key or path in the saved request differed from the dispatched request")
	}
	if _, err := os.Stat(filepath.Join(home, exchange.key+".answer.json")); !os.IsNotExist(err) {
		t.Fatalf("the lost reply left an answer file: %v", err)
	}

	f.restart(t)
	retry := f.ReportRequest(t, launch.attempt, launch.worker, nil, saved.Key)
	retry.Header.Set("Content-Type", "application/json")
	retry.Body = io.NopCloser(bytes.NewBufferString(saved.Body))
	retry.ContentLength = int64(len(saved.Body))
	replayed := apitest.WantStatus(t, "submit the command's exact saved request to the restarted Dispatch",
		f.Serve(retry), http.StatusOK)
	if !apitest.Replayed(replayed) || replayed.Body.String() != first.Body.String() {
		t.Fatalf("saved request returned %s, replayed=%t, want original %s", replayed.Body, apitest.Replayed(replayed), first.Body)
	}
	requireReviewDecision(t, f, launch, original, report.TaskPass)
}

func directReviewLauncherSocket(t *testing.T, issue, session, directory string) (string, <-chan error) {
	t.Helper()
	path := testtmp.Socket(t, "review")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen with the managed launcher identity: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	served := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			served <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
			served <- err
			return
		}
		var msg struct{ ID string }
		if err := json.NewDecoder(conn).Decode(&msg); err != nil {
			served <- err
			return
		}
		served <- json.NewEncoder(conn).Encode(map[string]any{
			"id": msg.ID, "state": "ok", "role": "reviewer", "session": session, "issue": issue, "saved": directory,
		})
	}()
	return path, served
}
