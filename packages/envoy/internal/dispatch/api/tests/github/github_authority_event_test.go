//go:build testhooks

package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func endSnippetAuthority(t *testing.T, rig *snippetAuthorityRig, change store.GitHubAuthorityChange, browser bool) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := store.EndGitHubAuthority(t.Context(), tx, change); err != nil {
		t.Fatal(err)
	}
	if browser {
		_, err := events.NewBroker().Append(t.Context(), tx, model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent,
			Actor:   model.Actor{Kind: "system", ID: "github-events"},
			Payload: wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{"3130"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func startSnippetAuthorityListener(t *testing.T, rig *snippetAuthorityRig, served *api.ServerForTest) (disconnect func(), reconnect func()) {
	compared := make(chan struct{}, 16)
	(*core.GitHubSnippetFilesComparedForTest(api.ServerGithubSnippetsForTest(served))) = func() {
		select {
		case compared <- struct{}{}:
		default:
		}
	}
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	connected := make(chan struct{}, 8)
	disconnected := make(chan struct{}, 8)
	gate := make(chan struct{})
	var once sync.Once
	var pid uint32
	attempt := 0
	hub := &pglisten.Hub{Owner: "GitHub authority event test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		attempt++
		if attempt > 1 {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := rig.database.Pool.Listener(ctx)
		if err == nil {
			pid = conn.PgConn().PID()
		}
		return conn, err
	}}
	wake := hub.Wake(store.GitHubAuthorityChannel)
	hub.OnConnected(func() { connected <- struct{}{} })
	hub.OnDisconnected(func() { disconnected <- struct{}{} })
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	go func() { defer close(loopDone); api.ServerRunGitHubSnippetEvictionsForTest(served, ctx, wake) }()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "authority listener stopped", hubDone)
		testwait.Receive(t, "authority eviction loop stopped", loopDone)
	})
	testwait.Receive(t, "authority listener connected", connected)
	testwait.Receive(t, "the generation comparison at the loop's start", compared)
	testwait.Receive(t, "the generation comparison that the listener's connection wakes", compared)
	firstPID := pid
	return func() {
			if _, err := rig.database.Pool.Exec(t.Context(), `select pg_terminate_backend($1)`, firstPID); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "authority listener disconnected", disconnected)
		}, func() {
			once.Do(func() { close(gate) })
			testwait.Receive(t, "authority listener reconnected", connected)
		}
}

func warmSnippetAuthority(t *testing.T, rig *snippetAuthorityRig) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "unrelated repository generation", `insert into github_repository_generations
		(repository,repository_id,generation) values ('acme/untouched',44,9)`)
	for process, served := range rig.servers {
		answer, _ := testserver.SnippetAnswer(t, rig.response(t, process, "alice", "main", "main.go"))
		requireLines(t, answer, apitest.SnippetBranchHead, 10, 12)
		cache := &(*api.ServerGithubSnippetsForTest(served))
		core.GitHubSnippetFilesMuForTest(cache).Lock()
		core.GitHubSnippetFilesFilesForTest(cache).Put("acme/untouched@commit:main.go", "unrelated bytes")
		core.GitHubSnippetFilesUndrawableForTest(cache).Put(apitest.SnippetRepository+"@commit:missing.go", "")
		core.GitHubSnippetFilesGenerationsForTest(cache)["acme/untouched"] = 9
		core.GitHubSnippetFilesMuForTest(cache).Unlock()
	}
}

func awaitSnippetEviction(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	testwait.Until(t, "targeted hot snippet eviction", func() (string, bool) {
		cache := &(*api.ServerGithubSnippetsForTest(served))
		core.GitHubSnippetFilesMuForTest(cache).Lock()
		defer core.GitHubSnippetFilesMuForTest(cache).Unlock()
		_, file := core.GitHubSnippetFilesFilesForTest(cache).Get(apitest.SnippetRepository + "@" + apitest.SnippetBranchHead + ":main.go")
		_, negative := core.GitHubSnippetFilesUndrawableForTest(cache).Get(apitest.SnippetRepository + "@commit:missing.go")
		_, branch := core.GitHubSnippetFilesBranchesForTest(cache)[apitest.SnippetRepository+"@main/main.go"]
		_, generation := core.GitHubSnippetFilesGenerationsForTest(cache)[apitest.SnippetRepository]
		_, untouched := core.GitHubSnippetFilesFilesForTest(cache).Get("acme/untouched@commit:main.go")
		if !untouched || core.GitHubSnippetFilesGenerationsForTest(cache)["acme/untouched"] != 9 {
			t.Fatal("targeted invalidation removed an unrelated repository")
		}
		return fmt.Sprintf("file=%t negative=%t branch=%t generation=%t", file, negative, branch, generation), !file && !negative && !branch && !generation
	})
}

func TestGitHubAuthorityEventHintEvictsBothProcessesAndReachesBrowserRelay(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	warmSnippetAuthority(t, rig)
	for _, served := range rig.servers {
		startSnippetAuthorityListener(t, rig, served)
	}
	subscription, err := (*api.ServerEventRelayForTest(rig.servers[1])).Subscribe(testwait.Context(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	defer subscription.Cancel()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, true)
	for _, served := range rig.servers {
		awaitSnippetEviction(t, served)
	}
	for {
		notice := testwait.Receive(t, "browser relay repository invalidation", subscription.Events)
		if notice.Event.Type != wireevents.GitHubRepositoryInvalidatedEvent {
			continue
		}
		raw, err := json.Marshal(notice.Event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		var payload wireevents.GitHubRepositoryInvalidatedEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil || len(payload.RepositoryIDs) != 1 || payload.RepositoryIDs[0] != "3130" || notice.Event.Notify {
			t.Fatalf("relay payload=%s notify=%t error=%v", raw, notice.Event.Notify, err)
		}
		break
	}
}

func TestGitHubAuthorityEventMissedHintUsesDurableStateAndReconnectCatchup(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	warmSnippetAuthority(t, rig)
	var reconnects []func()
	for _, served := range rig.servers {
		disconnect, reconnect := startSnippetAuthorityListener(t, rig, served)
		disconnect()
		reconnects = append(reconnects, reconnect)
	}
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, false)
	for process := range rig.servers {
		answer, body := testserver.SnippetAnswer(t, rig.response(t, process, "alice", apitest.SnippetBranchHead, "main.go"))
		requireNoSnippet(t, "durable invalidation with no notification listener", answer, body)
	}
	for _, reconnect := range reconnects {
		reconnect()
	}
	for _, served := range rig.servers {
		awaitSnippetEviction(t, served)
	}
}

func TestTheSnippetEvictionLoopReadsAgainASecondAfterEachFailedRead(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, database, "a generation table that no read finds",
		`alter table github_repository_generations rename to github_repository_generations_away`)
	fake := clocktest.New(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	wake := make(chan struct{}, 1)
	loop := api.ServerGitHubSnippetEvictionsForTest(served, wake, fake)
	run := dutytest.RunWoken(t, dutytest.Loop{
		Name:     "the snippet eviction loop",
		Build:    func(context.Context) duty.WokenLoop { return loop },
		Register: func(end func()) { testcleanup.Add(t, end) },
	})
	after := func(passes int64) dutytest.Wait {
		t.Helper()
		for {
			if wait := run.Next(t, fmt.Sprintf("the loop's wait after pass %d", passes)); wait.Passes >= passes {
				return wait
			}
		}
	}
	if rest := after(1); rest.OK {
		t.Fatalf("a pass at boot with no copy held waits until %s, want a rest: it has no generation to read", rest.At)
	}
	cache := api.ServerGithubSnippetsForTest(served)
	core.GitHubSnippetFilesMuForTest(cache).Lock()
	core.GitHubSnippetFilesGenerationsForTest(cache)["acme/ended"] = 9
	core.GitHubSnippetFilesMuForTest(cache).Unlock()

	wake <- struct{}{}
	for pass := int64(2); pass <= 4; pass++ {
		if wait, want := after(pass), fake.Now().Add(time.Second); !wait.OK || !wait.At.Equal(want) {
			t.Fatalf("failed read %d waits until %s (timer %t), want %s", pass-1, wait.At, wait.OK, want)
		}
		fake.Advance(time.Second)
	}
	after(5)
	wake <- struct{}{}
	if wait, want := after(6), fake.Now().Add(time.Second); !wait.OK || !wait.At.Equal(want) {
		t.Fatalf("the failed read that a wake starts inside a wait waits until %s (timer %t), want %s", wait.At, wait.OK, want)
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if next := loop.Pass(ended); !next.IsZero() {
		t.Errorf("a read that the end of the server cuts short asks for another at %s, want none", next)
	}

	apitest.SeedExec(t, database, "the generation table again",
		`alter table github_repository_generations_away rename to github_repository_generations`)
	fake.Advance(time.Second)
	if rest := after(7); rest.OK {
		t.Errorf("a read that succeeds waits until %s, want a rest", rest.At)
	}
	core.GitHubSnippetFilesMuForTest(cache).Lock()
	defer core.GitHubSnippetFilesMuForTest(cache).Unlock()
	if generation, held := core.GitHubSnippetFilesGenerationsForTest(cache)["acme/ended"]; held {
		t.Errorf("the repository whose generation ended is still held at generation %d", generation)
	}
}

func TestGitHubAuthorityEventHeldPublicAnswerCannotRestoreAuthority(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "held PUBLIC provider answer", arrived)
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, false)
	release()
	answer, body := testserver.SnippetAnswer(t, testwait.Receive(t, "held answer after event", responses))
	requireNoSnippet(t, "held PUBLIC answer invalidated by numeric repository id", answer, body)
	for process := range rig.servers {
		answer, body := testserver.SnippetAnswer(t, rig.response(t, process, "alice", apitest.SnippetCommit, "main.go"))
		requireNoSnippet(t, "source retained after the event", answer, body)
	}
}
