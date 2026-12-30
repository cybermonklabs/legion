//go:build testhooks

package gateway_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestGatewayClaudeReplyOrigin(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"plain", "queued-command", "host-helper"} {
		for _, quota := range []bool{false, true} {
			if branch == "host-helper" && quota {
				continue
			}
			name := branch + "/" + strconv.FormatBool(quota)
			t.Run(name, func(t *testing.T) {
				const recipient = "ses_claude"
				body := "The original message"
				var listenerURL string
				if branch == "queued-command" {
					body = "/compact"
					listener, _ := apitest.NewBroadcastListener(t, `[{"session_id":"`+recipient+`","title":"Claude","capabilities":["aside","steer"]}]`)
					listenerURL = listener.URL
				} else {
					listenerURL = apitest.FailingSendListener(t, recipient)
				}
				handler, database := testserver.NewTargetedMessageHandler(t, listenerURL)
				created := apitest.PostAgentMessage(t, handler, recipient, map[string]any{"body": body, "delivery": "aside"}, "alice")
				root := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "create the delivered message", created, http.StatusCreated))
				testserver.AwaitIntentsSettled(t, database, root.ID)
				if branch == "queued-command" {
					accepted := apitest.WantStatus(t, "accept the queued command as its original session",
						apitest.AcceptDelivery(t, handler, root.ID, 1, recipient), http.StatusOK)
					attempt := apitest.DecodeBody[apitest.AcceptedAttempt](t, accepted)
					if attempt.AcceptedAt == nil || attempt.Attempt != 1 || attempt.SessionID != recipient || attempt.Body != body {
						t.Fatalf("command acceptance = %+v, want %q accepted by %s under attempt 1", attempt, body, recipient)
					}
				}
				readPath := "/api/v1/messages/" + root.ID
				path := readPath + "/reply"
				thread := func() *httptest.ResponseRecorder {
					return apitest.WantStatus(t, "the original sender reads the message thread", apitest.DispatchRequest(t, handler, http.MethodGet, readPath, nil, "alice"), http.StatusOK)
				}
				if read := apitest.DecodeBody[api.MessageReadForTest](t, thread()); read.Message.ID != root.ID || len(read.Replies) != 0 {
					t.Fatalf("the initial message thread = %+v", read)
				}
				var mu sync.Mutex
				var attempts []struct {
					method, path, key, body string
					delivered               int
				}
				var replies int
				var replyID string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					if request.Method == http.MethodGet && request.URL.RequestURI() == readPath && request.Header.Get("X-Fixture-Reader") == "alice" {
						read := thread()
						gatewayCopyReply(w, read, read.Code)
						return
					}
					key := request.Header.Get(contracts.IdempotencyKeyHeader)
					body, err := io.ReadAll(request.Body)
					if request.Method != http.MethodPost || request.URL.RequestURI() != path || key == "" || err != nil {
						t.Errorf("unexpected reply ingress: %s %s key present=%t error=%v", request.Method, request.URL.RequestURI(), key != "", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					a := struct {
						method, path, key, body string
						delivered               int
					}{request.Method, request.URL.RequestURI(), key, string(body), 0}
					defer func() { attempts = append(attempts, a) }()
					forward := func() *httptest.ResponseRecorder {
						copy := httptest.NewRequest(request.Method, request.URL.RequestURI(), strings.NewReader(string(body)))
						copy.Header.Set("Authorization", "Bearer agent-token")
						copy.Header.Set("Content-Type", "application/json")
						copy.Header.Set(contracts.IdempotencyKeyHeader, key)
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, copy)
						replies++
						t.Logf("reply origin %s %s key=%s body=%s HTTP %d %s", copy.Method, copy.URL.RequestURI(), key, body, response.Code, response.Body)
						return response
					}
					if len(attempts) == 0 {
						written := apitest.DecodeBody[core.ReplyRead](t, apitest.WantStatus(t, "post the actual reply", forward(), http.StatusCreated))
						read := apitest.DecodeBody[api.MessageReadForTest](t, thread())
						if len(read.Replies) != 1 || read.Replies[0].ID != written.ID {
							t.Fatalf("before hiding %s the thread read %+v", written.ID, read)
						}
						replyID = written.ID
						apitest.LoseAnswer(t, database, key)
						if quota {
							a.delivered = http.StatusTooManyRequests
							gatewayQuota(w)
							return
						}
					}
					answer := forward()
					apitest.RequireRefused(t, answer, http.StatusConflict, "KEY_COMMITTED")
					if answer.Header().Get(contracts.IdempotencyKeyHeader) != key {
						t.Error("genuine committed reply did not echo the exact submitted key")
					}
					a.delivered = answer.Code
					gatewayCopyReply(w, answer, answer.Code)
				}))
				defer server.Close()
				wantSends := 1
				if quota {
					wantSends = 2
				}
				testFile := os.Getenv("GATEWAY_CLAUDE_TEST")
				pattern := "acknowledges an unconfirmed " + branch + " reply \\(clean\\)"
				if quota {
					pattern = "acknowledges an unconfirmed " + branch + " reply \\(after quota\\)"
				}
				if branch == "host-helper" {
					testFile = os.Getenv("GATEWAY_HOST_ANSWER_TEST")
					pattern = "a terminal message reply over a socket ends the host send without confirmation"
				}
				if testFile != "" {
					if !filepath.IsAbs(testFile) {
						t.Fatal("the host test fixture must name an absolute source path")
					}
					command := exec.CommandContext(t.Context(), "bun", "test", testFile, "--test-name-pattern", pattern)
					command.Dir = filepath.Dir(testFile)
					command.Env = append(gatewayCLIProxyEnv(), "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir(), "GATEWAY_CLAUDE_REPLY_ORIGIN="+server.URL, "GATEWAY_CLAUDE_REPLY_MESSAGE="+root.ID)
					out, err := command.CombinedOutput()
					t.Logf("host result for %s:\n%s", name, out)
					if err != nil || !strings.Contains(string(out), "\n 1 pass") {
						t.Errorf("the selected host test did not pass: %v", err)
					}
				} else {
					body, err := json.Marshal(map[string]any{"actor": model.Actor{Kind: "session", ID: recipient}, "attempt": 1, "body": "The reply"})
					if err != nil {
						t.Fatal(err)
					}
					for i := range wantSends {
						req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, strings.NewReader(string(body)))
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set(contracts.IdempotencyKeyHeader, "fixture-reply-key")
						answer, err := server.Client().Do(req)
						if err != nil {
							t.Fatal(err)
						}
						answer.Body.Close()
						want := http.StatusConflict
						if quota && i == 0 {
							want = http.StatusTooManyRequests
						}
						if answer.StatusCode != want {
							t.Errorf("reply after send %d status %d, want %d", i+1, answer.StatusCode, want)
						}
					}
				}
				mu.Lock()
				defer mu.Unlock()
				read := apitest.DecodeBody[api.MessageReadForTest](t, thread())
				t.Logf("reply ingress=%+v origin=%d stored thread replies=%+v", attempts, replies, read.Replies)
				if len(attempts) != wantSends || replies != 2 || len(read.Replies) != 1 || replyID == "" || read.Replies[0].ID != replyID {
					t.Fatalf("want %d application sends, exactly one mounted commit and one real lost-answer replay, and one stored reply", wantSends)
				}
				if quota && (attempts[0].key != attempts[1].key || attempts[0].body != attempts[1].body) {
					t.Error("the second application send changed the key or bytes")
				}
			})
		}
	}
}
