package dispatchdaemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func challenge(w http.ResponseWriter, nonce string) {
	w.Header().Set("DPoP-Nonce", nonce)
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"code":"USE_DPOP_NONCE","error":"sign again with the daemon's nonce"}`)
}

func TestDaemonNonceRetry(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, func(d *daemonFixture, w http.ResponseWriter, r *http.Request, n int) {
		if d.calls[n-1].proof.Nonce != testNonce {
			challenge(w, testNonce)
			return
		}
		d.accept(w, r)
	})
	if _, err := cli.TaskTake(t.Context(), takeBuild()); err != nil {
		t.Error(err)
	}
	calls := daemon.check(t, 2, 1)
	if len(calls) == 2 {
		first, second := calls[0], calls[1]
		if first.proof.Nonce != "" || second.proof.Nonce != testNonce || first.proof.ID == second.proof.ID {
			t.Errorf("proofs must have distinct IDs and only the second nonce: %+v %+v", first.proof, second.proof)
		}
		if !bytes.Equal(first.body, second.body) || first.path != taskWritePath || second.path != first.path {
			t.Errorf("nonce retry changed the action: %+v %+v", first, second)
		}
	}
	dispatch.noCalls(t)
}

func TestDaemonSecondChallengeStops(t *testing.T) {
	cli, _, daemon, _ := setupClient(t, func(d *daemonFixture, w http.ResponseWriter, r *http.Request, n int) {
		switch n {
		case 1:
			challenge(w, testNonce)
		case 2:
			challenge(w, "replacement-daemon-nonce")
		default:
			d.accept(w, r)
		}
	})
	_, err := cli.IssueClose(t.Context(), closeIssue())
	wantError(t, err, 1, "USE_DPOP_NONCE", "sign again with the daemon's nonce")
	daemon.check(t, 2, 0)
}

func TestDaemonRefusal(t *testing.T) {
	cli, _, daemon, _ := setupClient(t, func(_ *daemonFixture, w http.ResponseWriter, _ *http.Request, _ int) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"code":"ARCHITECT_REQUIRED","error":"this agent is the tester"}`)
	})
	_, err := cli.IssueClose(t.Context(), closeIssue())
	wantError(t, err, 1, "ARCHITECT_REQUIRED", "this agent is the tester")
	daemon.check(t, 1, 0)
}

func TestDaemonConnectionRefused(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	daemon.server.Close()
	var attempts atomic.Int64
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GetConn: func(string) { attempts.Add(1) }})
	_, err := cli.TaskTake(ctx, takeBuild())
	wantError(t, err, 1, "DAEMON_UNREACHABLE", "Legion daemon")
	if count := attempts.Load(); count != 1 {
		t.Errorf("connection attempts = %d, want 1", count)
	}
	daemon.check(t, 0, 0)
	dispatch.noCalls(t)
}

func TestDaemonMissingConfiguration(t *testing.T) {
	for _, tc := range []struct{ name, variable, value, code string }{
		{"no_url", "LEGION_DAEMON_URL", "", "NO_DAEMON_URL"},
		{"non_http_url", "LEGION_DAEMON_URL", "file:///daemon", "INVALID_DAEMON_URL"},
		{"no_host", "LEGION_DAEMON_URL", "https://", "INVALID_DAEMON_URL"},
		{"no_key", "AGENT_SECRETS_KEY_DIR", "", "NO_PROCESS_KEY"},
		{"explicit_missing_key", "LEGION_PROCESS_KEY_FILE", "absent.pem", "NO_PROCESS_KEY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, env, daemon, dispatch := setupClient(t, nil)
			env[tc.variable] = tc.value
			_, err := cli.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
			wantError(t, err, 1, tc.code, tc.variable)
			daemon.check(t, 0, 0)
			dispatch.noCalls(t)
		})
	}
}

func TestDaemonUsesExplicitProcessKey(t *testing.T) {
	path, thumbprint := testKey(t, "pane.pem")
	decoy, _ := testKey(t, "key.pem")
	daemon := fakeDaemon(t, thumbprint, nil)
	env := map[string]string{
		"LEGION_DAEMON_URL": daemon.server.URL, "LEGION_PROCESS_KEY_FILE": path, "AGENT_SECRETS_KEY_DIR": filepath.Dir(decoy),
	}
	cli := Client{Clock: testClock{}, Getenv: func(name string) string { return env[name] }}
	if _, err := cli.IssueClose(t.Context(), closeIssue()); err != nil {
		t.Error(err)
	}
	wantCall(t, daemon, closeWritePath, closeBody)
}

func TestDaemonReadsSEC1ProcessKey(t *testing.T) {
	path, holder := testPEMKey(t, "pane.pem", "EC PRIVATE KEY")
	daemon := fakeDaemon(t, holder, nil)
	env := map[string]string{
		"LEGION_DAEMON_URL": daemon.server.URL, "LEGION_PROCESS_KEY_FILE": path,
	}
	cli := Client{Clock: testClock{}, Getenv: func(name string) string { return env[name] }}
	if _, err := cli.IssueClose(t.Context(), closeIssue()); err != nil {
		t.Error(err)
	}
	wantCall(t, daemon, closeWritePath, closeBody)
}

func TestDaemonLostAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, read string
		call       func(Client, *testing.T) (json.RawMessage, error)
	}{
		{"plan_register", "dispatch read DSP-1/plan@v3", func(c Client, t *testing.T) (json.RawMessage, error) {
			return c.PlanRegister(t.Context(), PlanRegisterOptions{Ref: testPlan})
		}},
		{"task_take", "dispatch read DSP-2", func(c Client, t *testing.T) (json.RawMessage, error) {
			return c.TaskTake(t.Context(), takeBuild())
		}},
		{"issue_close", "dispatch read DSP-3", func(c Client, t *testing.T) (json.RawMessage, error) {
			return c.IssueClose(t.Context(), closeIssue())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli, _, daemon, _ := setupClient(t, func(d *daemonFixture, w http.ResponseWriter, _ *http.Request, _ int) {
				d.accepted++
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
			})
			answer, err := tc.call(cli, t)
			wantError(t, err, 75, "WRITE_OUTCOME_UNKNOWN", tc.read)
			if len(answer) != 0 {
				t.Errorf("unknown write returned a success body %s", answer)
			}
			daemon.check(t, 1, 1)
		})
	}
}

func TestDaemonBodyDeadline(t *testing.T) {
	deadline := make(chan time.Time, 1)
	cli, _, daemon, _ := setupClient(t, func(d *daemonFixture, w http.ResponseWriter, r *http.Request, _ int) {
		d.accepted++
		w.Header().Set("Content-Length", "2")
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		deadline <- testNow.Add(45 * time.Second)
		<-r.Context().Done()
	})
	cli.Clock = testClock{after: deadline}
	_, err := cli.IssueClose(t.Context(), closeIssue())
	wantError(t, err, 75, "WRITE_OUTCOME_UNKNOWN", "dispatch read DSP-3")
	daemon.check(t, 1, 1)
}

func TestDaemonRedirectDoesNotSendAgain(t *testing.T) {
	var redirects atomic.Int64
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirects.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer destination.Close()
	cli, _, daemon, _ := setupClient(t, func(_ *daemonFixture, w http.ResponseWriter, r *http.Request, _ int) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	})
	_, err := cli.IssueClose(t.Context(), closeIssue())
	wantError(t, err, 1, "DAEMON_REFUSED", "302")
	if redirects.Load() != 0 {
		t.Error("daemon redirect caused another request")
	}
	daemon.check(t, 1, 0)
}
