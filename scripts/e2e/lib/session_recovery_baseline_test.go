// This test is copied ONLY into the immutable baseline archive by envoy-session-recovery.ts.
// It uses that revision's registered handlers, PostgreSQL fixture and actual Codex slash router.
package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBaselineCodexSlashProcessDeathStaysAcceptedWithoutWord(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := httptest.NewServer(sessionListenerHandler(t, &live, &sent))
	t.Cleanup(listener.Close)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	created := postAgentMessage(t, handler, "s1", map[string]any{"body": "/unknown-command", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create actual Send returned %d", created.Code)
	}
	message := decodeBody[model.Message](t, created)
	posting := make(chan struct{}, 1)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/messages/"+message.ID+"/reply" {
			select {
			case posting <- struct{}{}:
			default:
			}
			select {
			case <-released:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(release)
	source := os.Getenv("RECOVERY_BASELINE_SOURCE")
	driver := os.Getenv("RECOVERY_BASELINE_CODEX_DRIVER")
	if source == "" || driver == "" {
		t.Fatal("the immutable archive and checked-in child driver are required")
	}
	child := exec.CommandContext(t.Context(), "bun", driver, source, proxy.URL, message.ID, filepath.Join(t.TempDir(), "turns.json"))
	child.Env = append(os.Environ(), "TEST_DISPATCH_TOKEN=agent-token")
	// The child can print only a generic failure; never a response body or user text.
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill() })
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	select {
	case <-posting:
	case err := <-exited:
		t.Fatalf("the baseline Codex router exited before its real refusal request: %v", err)
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the actual baseline Codex process to exit after SIGKILL", exited); err == nil {
		t.Fatal("the baseline child survived SIGKILL")
	}
	release()
	live = false
	var acceptedAt time.Time
	var acceptedAs, state string
	var reply *string
	if err := database.Pool.QueryRow(t.Context(), `select accepted_at, accepted_as, state, reply_id::text
		from message_deliveries where message_id = $1 and attempt = 1`, message.ID).Scan(&acceptedAt, &acceptedAs, &state, &reply); err != nil {
		t.Fatal(err)
	}
	if acceptedAs != "user_turn" || state != "sent" || reply != nil {
		t.Fatal("the old router did not really accept the Send before its refusal was held")
	}
	// Thirty seconds is the same local-only bound as the served stack, plus five seconds for a
	// worker pass. Waiting for this timestamp is the negative assertion, not a readiness delay.
	testwait.Eventually(t, "the immutable baseline beyond the local write deadline", func() bool {
		return !time.Now().Before(acceptedAt.Add(35 * time.Second))
	})
	if err := database.Pool.QueryRow(t.Context(), `select accepted_as, state, reply_id::text
		from message_deliveries where message_id = $1 and attempt = 1`, message.ID).Scan(&acceptedAs, &state, &reply); err != nil {
		t.Fatal(err)
	}
	if acceptedAs != "user_turn" || state != "sent" || reply != nil {
		t.Fatal("baseline did not retain accepted-without-word after the bound")
	}
	t.Logf("baseline Codex actual message %s remained accepted without a reply after its bound", message.ID)
}
