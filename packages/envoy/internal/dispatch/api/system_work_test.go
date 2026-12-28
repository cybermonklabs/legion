package api

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type systemWorker struct {
	path string
	run  func(ctx context.Context, t *testing.T) error
}

// TestTheServersOwnWorkRunsAsSystemWork: each loop that cmd/dispatch runs through Background, and each worker of this
// package that it starts beside a registered server, sends its statements as the tables' owner, though the server's
// Store is a request store, which refuses a statement with no viewer, and names the server as its reader. Control: take
// withHeldViewer out of repairParentStatuses, and its row fails.
func TestTheServersOwnWorkRunsAsSystemWork(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, envoyURL: listener.server.URL})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the test server's Store is no request store, so no row here could fail")
	}
	var user string
	if err := served.deps.Store.Pool.QueryRow(t.Context(), `select current_user`).Scan(&user); !errors.Is(err, store.ErrNoViewer) {
		t.Fatalf("a statement on the request store with neither a viewer nor the mark answered %q, %v; want store.ErrNoViewer", user, err)
	}
	if err := served.deps.Store.Pool.QueryRow(store.WithSystemWork(t.Context()), `select current_user`).Scan(&user); err != nil || store.IsRequestRole(user) {
		t.Fatalf("a statement on the request store under the mark ran as %q, %v; want the owner, on the system pool", user, err)
	}
	issue := createTestIssue(t, handler, "SYSW", "The server's own work")
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment the warm-up counts."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: %d %s", issue, response.Code, response.Body)
	}
	background := served.background()

	workers := []systemWorker{
		{"Background.SettleDeliveries", func(ctx context.Context, t *testing.T) error {
			return background.SettleDeliveries(ctx)
		}},
		{"Background.PostSystemMessage", func(ctx context.Context, t *testing.T) error {
			message := model.SystemMessage{ID: uuid.NewString(), IssueKey: issue, Body: "A system message."}
			id, err := background.PostSystemMessage(ctx, model.Actor{Kind: "system", ID: "system-work-test"}, message)
			if err == nil && id != message.ID {
				t.Errorf("Background.PostSystemMessage answered the id %q, want %q", id, message.ID)
			}
			return err
		}},
		{"Background.RunCheckStates (the check states settler)", func(ctx context.Context, t *testing.T) error {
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
			ctx, cancel := context.WithCancel(ctx)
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
		{"Background.RunGitHubSnippetEvictions", func(ctx context.Context, t *testing.T) error {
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
			ctx, cancel := context.WithCancel(ctx)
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
		{"Background.WarmCommentLists (the comment lists' warm-up, on the server's lifetime)", func(_ context.Context, t *testing.T) error {
			served.warmCommentLists(served.lifetime, commentListWarmPlan{active: time.Hour, minComments: 1, lists: 10})
			if served.commentLists.get(commentListKey{owner: issue, trees: true, sight: commentListSight(t, served, "alice")}) == nil {
				return errors.New("the warm-up kept no comment list of " + issue + ": its read of the lists to warm failed")
			}
			return nil
		}},
		{"Background.RelayIntent", func(ctx context.Context, t *testing.T) error {
			message := createIssueMessage(t, handler, issue, map[string]any{"body": "A message to relay.", "target": "session:s1", "delivery": "steer"}, "alice")
			intents := intentsOf(t, database, message.ID)
			if len(intents) != 1 {
				t.Fatalf("the message to a session left %d delivery intents, want 1", len(intents))
			}
			_, err := background.RelayIntent(ctx, intents[0], nil, model.Fence{})
			return err
		}},
		{"RunParentStatusRepairAtBoot", func(ctx context.Context, t *testing.T) error {
			parent := createTestIssue(t, handler, "SYSP", "A closed parent")
			createChildIssue(t, handler, "SYSP", parent, "The child is open.")
			seedExec(t, database, "close the parent alone", `update issues set status = 'done', closed_at = now() where key = $1`, parent)
			rule, err := NewParentStatusRule(ctx, database.Pool, []string{"SYSP"})
			if err != nil {
				t.Fatal(err)
			}
			deps := served.deps
			deps.ParentStatusRule = rule
			boot, err := runParentStatusRepairAtBoot(ctx, deps)
			boot.detached.Wait()
			if err != nil {
				return err
			}
			var status string
			if err := database.Pool.QueryRow(ctx, `select status from issues where key = $1`, parent).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status != "in_progress" {
				return errors.New("the closed parent of an open issue is still " + status)
			}
			return nil
		}},
		{"RunIssueAskRepair", func(ctx context.Context, t *testing.T) error {
			f := newRepairFixture(t)
			f.deps.Store = storetest.Request(t, f.database)
			closed := createTestIssue(t, f.handler, "SYSA", "Closed with an open ask")
			ask := createSessionAsk(t, f.handler, closed, "Which region?")
			closer := repairActor("session-closer")
			closeWithoutWithdrawing(t, f, closed, &closer, time.Now())
			callers, err := f.database.Pool.Leases()
			if err != nil {
				t.Fatal(err)
			}
			leases, err := callers.For("issue ask repair")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); RunIssueAskRepair(ctx, f.deps, leases, time.Minute, 0) }()
			testwait.Eventually(t, "the repair to withdraw the ask of the closed issue", func() bool {
				return readBlockAsk(t, f.handler, ask).State == "resolved"
			})
			cancel()
			testwait.Receive(t, "the ask repair to stop", done)
			return nil
		}},
		{"GateReader.ResultsAt", func(ctx context.Context, t *testing.T) error {
			gate := newGateRig(t, gateCheck)
			gate.pass(t, "k1", headCommit)
			results, err := gate.gate.ResultsAt(ctx, gate.issue, headCommit, gate.repo, gate.base, 70)
			if err == nil && len(results.Failing) != 0 {
				t.Errorf("the gate fails %v, whose pass stands at the head", results.Failing)
			}
			return err
		}},
		{"MergeBotTeller.Tell", func(ctx context.Context, t *testing.T) error {
			teller, _, left := newTellerCase(t, mergebot.ModeLand)
			told, err := teller.Tell(ctx, left)
			if err == nil && !told {
				return errors.New("the merge bot wrote no comment")
			}
			return err
		}},
		{"DeliveryRankCutover", func(ctx context.Context, t *testing.T) error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			committed, err := DeliveryRankCutover(served.deps, headCommit)(ctx, tx)
			if err != nil {
				return err
			}
			if committed == nil {
				t.Fatal("the cutover was made before, so this run did nothing")
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			committed()
			return nil
		}},
	}

	idle := []string{"Wait", "ListenAgent", "ArmExit", "EventHead", "PageLogin", "EventHorizon", "TimeAuth", "PrepareOpenAPI"}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[Background]()) {
		driven := slices.ContainsFunc(workers, func(row systemWorker) bool {
			name, _, _ := strings.Cut(row.path, " ")
			return name == "Background."+field.Name
		})
		if driven == slices.Contains(idle, field.Name) {
			t.Errorf("Background.%s must have one case here, or stand in idle where it starts no work of the server's own", field.Name)
		}
	}
	for _, row := range workers {
		t.Run(row.path, func(t *testing.T) {
			lost := new(atomic.Pointer[string])
			err := row.run(context.WithValue(t.Context(), expectsLostReader{}, lost), t)
			if place := lost.Load(); place != nil {
				t.Errorf("%s names no reader, so it writes as for one who sees nothing, at %s", row.path, *place)
			}
			if err != nil {
				if errors.Is(err, store.ErrNoViewer) {
					t.Fatalf("%s sent a statement on the request store with neither a viewer nor the system-work mark: %v", row.path, err)
				}
				t.Fatalf("%s: %v", row.path, err)
			}
		})
	}
}
