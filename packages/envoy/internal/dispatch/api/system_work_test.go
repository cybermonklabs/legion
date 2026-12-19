package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheServersOwnWorkRunsAsSystemWork: each path of the server's own work that sends its
// statements through the request store (Deps.Store) runs on a context carrying the system-work
// mark (store.WithSystemWork), so the request pool sends them to the system pool, where a context
// with neither a viewer nor the mark is refused (store.ErrNoViewer) before any SQL. Each row runs
// the path's own helper on the context the server hands it - a Background field, which marks the
// context it is given, or the server's lifetime, which register marks once (s.lifetime, postContext,
// the mention sender's context) - on a server whose Store is a request store, and requires the
// helper's work done. Before the rows, the test shows the instrument can fail: the request store
// refuses a statement on a bare context and runs a marked one as the owner, not as dispatch_app.
func TestTheServersOwnWorkRunsAsSystemWork(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, envoyURL: listener.URL})
	if !deps.Store.Pool.IsRequest() {
		t.Fatal("the test server's Store is no request store, so no row here could fail")
	}
	var user string
	if err := deps.Store.Pool.QueryRow(t.Context(), `select current_user`).Scan(&user); !errors.Is(err, store.ErrNoViewer) {
		t.Fatalf("a statement on the request store with neither a viewer nor the mark answered %q, %v; want store.ErrNoViewer", user, err)
	}
	if err := deps.Store.Pool.QueryRow(store.WithSystemWork(t.Context()), `select current_user`).Scan(&user); err != nil || user == store.RequestRole {
		t.Fatalf("a statement on the request store under the mark ran as %q, %v; want the owner, on the system pool", user, err)
	}
	issue := createTestIssue(t, handler, "SYSW", "The server's own work")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment the warm-up counts."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", issue, response.Code, response.Body)
	}
	background := served.background()

	for _, row := range []struct {
		path string
		run  func(t *testing.T) error
	}{
		{"Background.ResumeDeliveries (the delivery sweep)", func(t *testing.T) error {
			return background.ResumeDeliveries(t.Context())
		}},
		{"Background.PostSystemMessage", func(t *testing.T) error {
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "A system message."}
			id, err := background.PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "system-work-test"}, message)
			if err == nil && id != message.ID {
				t.Errorf("Background.PostSystemMessage answered the id %q, want %q", id, message.ID)
			}
			return err
		}},
		{"Background.RunCheckStates (the check states settler)", func(t *testing.T) error {
			type wait struct {
				at    time.Time
				armed bool
			}
			waits := make(chan wait, 8)
			served.checkStatesHooks.waiting = func(at time.Time, armed bool) {
				select {
				case waits <- wait{at, armed}:
				default:
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); background.RunCheckStates(ctx, nil, make(chan struct{})) }()
			// The loop reports its boot attempt before the boot pass, armed for at once (the zero
			// time); the next report follows that pass: a rest where nothing is owed, a retry where
			// the pass failed.
			boot := testwait.Receive(t, "the settler to arm its boot pass", waits)
			after := testwait.Receive(t, "the settler's boot pass to end", waits)
			cancel()
			testwait.Receive(t, "the settler to stop", done)
			if !boot.armed || !boot.at.IsZero() {
				return errors.New("the settler's first report is not its boot attempt armed for at once")
			}
			if after.armed {
				return errors.New("its boot pass armed a retry at " + after.at.Format(time.RFC3339Nano) + " where nothing is owed: the read of the owed marks failed")
			}
			return nil
		}},
		{"Background.RunGitHubSnippetEvictions", func(t *testing.T) error {
			cache := &served.githubSnippets
			cache.init()
			cache.mu.Lock()
			cache.files.Put("acme/gone@commit:main.go", "bytes")
			cache.generations["acme/gone"] = 7
			cache.mu.Unlock()
			compared := make(chan struct{}, 8)
			cache.compared = func() {
				select {
				case compared <- struct{}{}:
				default:
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			wake := make(chan struct{}, 1)
			go func() { defer close(done); background.RunGitHubSnippetEvictions(ctx, wake) }()
			wake <- struct{}{}
			testwait.Receive(t, "the eviction pass to end", compared)
			cancel()
			testwait.Receive(t, "the eviction loop to stop", done)
			cache.mu.Lock()
			_, kept := cache.generations["acme/gone"]
			cache.mu.Unlock()
			if kept {
				return errors.New("the pass kept acme/gone, whose durable generation (none, 0) differs from the 7 recorded: its read of the durable generations failed")
			}
			return nil
		}},
		{"the comment lists' warm-up, on the server's lifetime (Background.WarmCommentLists)", func(t *testing.T) error {
			served.warmCommentLists(served.lifetime, commentListWarmPlan{active: time.Hour, minComments: 1, lists: 10})
			if served.commentLists.get(commentListKey{owner: issue, trees: true}) == nil {
				return errors.New("the warm-up kept no comment list of " + issue + ": its read of the lists to warm failed")
			}
			return nil
		}},
		{"a record's retry, on the server's lifetime (retryRecord)", func(t *testing.T) error {
			retried := make(chan error, 1)
			served.retryRecord(context.Canceled, func(ctx context.Context) error {
				err := served.insertRelatedChecks(ctx, nil)
				retried <- err
				return err
			}, "dispatch: the system work test's record was not written")
			return testwait.Receive(t, "the record's retry", retried)
		}},
		{"a definition's side question recorded unsent, on postContext (the Rewrite run's context)", func(t *testing.T) error {
			return served.recordSideQuestionNotSent(uuid.NewString())
		}},
		{"a definition's side question settled, on postContext", func(t *testing.T) error {
			return served.settleSideQuestion(uuid.NewString(), "a writer", "a question")
		}},
		{"the mention sender's statements, on its context", func(t *testing.T) error {
			_, err := served.rereadMentionClaims(served.mentions.ctx, nil)
			return err
		}},
		{"the route roster's fetch, on the server's lifetime (storedRouteRoster)", func(t *testing.T) error {
			_, _, _, _, err := served.storedRouteRoster(served.lifetime)
			return err
		}},
		{"a store of display trees detached onto the server's lifetime (storeTreesDetached)", func(t *testing.T) error {
			stored := make(chan error, 1)
			served.storeTreesDetached(served.lifetime, func(ctx context.Context, _ texttrees.Table) error {
				_, err := deps.Store.Pool.Exec(ctx, `select 1`)
				stored <- err
				return err
			}, "subject", "system work test")
			return testwait.Receive(t, "the detached store", stored)
		}},
		{"the ask repair's test hook, on postContext", func(t *testing.T) error {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/_test/ask-repair", nil, "alice")
			if response.Code != http.StatusOK {
				return errors.New("POST " + issue + "/_test/ask-repair answered " + response.Body.String())
			}
			return nil
		}},
	} {
		t.Run(row.path, func(t *testing.T) {
			if err := row.run(t); err != nil {
				if errors.Is(err, store.ErrNoViewer) {
					t.Fatalf("%s sent a statement on the request store with neither a viewer nor the system-work mark: %v", row.path, err)
				}
				t.Fatalf("%s: %v", row.path, err)
			}
		})
	}
}
