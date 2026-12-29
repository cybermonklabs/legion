package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheServersOwnWorkRunsAsSystemWork(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, listener.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, envoyURL: listener.URL})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the test server's Store is no request store, so no row here could fail")
	}
	var user string
	if err := served.deps.Store.Pool.QueryRow(t.Context(), `select current_user`).Scan(&user); !errors.Is(err, store.ErrNoViewer) {
		t.Fatalf("a statement on the request store with neither a viewer nor the mark answered %q, %v; want store.ErrNoViewer", user, err)
	}
	if err := served.deps.Store.Pool.QueryRow(store.WithSystemWork(t.Context()), `select current_user`).Scan(&user); err != nil || user == store.RequestRole {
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
		{"Background.SettleDeliveries", func(t *testing.T) error {
			return background.SettleDeliveries(t.Context())
		}},
		{"Background.PostSystemMessage", func(t *testing.T) error {
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "A system message."}
			id, err := background.PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "system-work-test"}, message)
			if err == nil && id != message.ID {
				t.Errorf("Background.PostSystemMessage answered the id %q, want %q", id, message.ID)
			}
			return err
		}},
		{"Background.QueueSystemComment and the commit it answers", func(t *testing.T) error {
			tx, err := served.deps.System.Pool.Begin(t.Context())
			if err != nil {
				return err
			}
			defer tx.Rollback(t.Context())
			paragraph := strings.TrimSpace(strings.Repeat("A system comment. ", contracts.DispatchEventBodyMax/20))
			body := "It is about dispatch://" + issue + ".\n\n" + paragraph + "\n\n" + paragraph
			commit, err := background.QueueSystemComment(t.Context(), tx, model.Actor{Kind: "system", ID: "system-work-test"}, model.SystemComment{IssueKey: &issue, Body: body})
			if err != nil {
				return err
			}
			if err := commit(t.Context(), func(context.Context, pgx.Tx) error { return nil }); err != nil {
				return err
			}
			var stored bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from comments where issue_key = $1 and body = $2)`, issue, body).Scan(&stored); err != nil {
				return err
			}
			if !stored {
				return errors.New("the commit kept no comment on " + issue)
			}
			if _, kept := storedTreeIn(t, database, pmdoc.DisplayBody, body); !kept {
				return errors.New("the commit stored no display tree of a body that its event cuts: its write after the commit failed")
			}
			return nil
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
