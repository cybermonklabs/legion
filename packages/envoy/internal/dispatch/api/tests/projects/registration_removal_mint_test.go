//go:build testhooks

package projects_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A personal token that an outside person mints while an administrator removes their full
// registration (PATCH /api/v2/people/{email} with registration null) does not outlive the removal,
// whichever of the two takes the person's row first. A mint that takes it first commits before the
// removal revokes, and the removal revokes the new token with the others. A mint that waits for the
// removal finds that the removal ended its credential, is refused with 401, and leaves no token.
func TestATokenMintThatMeetsARemovalLeavesNoLiveToken(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{ProjectsTestOptions: testserver.ProjectsTestOptions{
		Outsider: func(email string) bool { return strings.HasSuffix(email, "@elsewhere.example") },
	}})
	f.Project(t, "SHARED")
	invite := func(t *testing.T, email string) {
		t.Helper()
		apitest.WantAccess(t, "register "+email, f.Send(t, http.MethodPut, "/api/v2/members/"+email, map[string]any{"member_kind": "full"}, apitest.AccessAdmin),
			http.StatusOK, apicode.Code{})
		apitest.WantAccess(t, "list "+email+" on SHARED", f.Send(t, http.MethodPut, "/api/v2/projects/SHARED/access/persons/"+email, nil, apitest.AccessOwner),
			http.StatusOK, apicode.Code{})
		apitest.SeedExec(t, f.Database, "sign "+email+" in", `update people set last_request_at = now(), refresh_token = 'a sealed refresh token', confirmed_at = now() where email = $1`, email)
		apitest.SeedExec(t, f.Database, "give "+email+" a browser session", `insert into user_sessions (login, generation) values ($1, 3)`, email)
	}
	removal := func(t *testing.T, ctx context.Context, email string) <-chan *httptest.ResponseRecorder {
		return serveAsync(f.Handler, apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/people/"+email, map[string]any{"registration": nil}, apitest.AccessAdmin).WithContext(ctx))
	}
	mintBody := func(name string, scopes ...string) map[string]any {
		return map[string]any{"name": name, "scopes": scopes}
	}
	liveTokens := func(t *testing.T, email string) int {
		t.Helper()
		var live int
		if err := f.Database.Pool.QueryRow(t.Context(), `select (select count(*) from agent_tokens where owner = $1 and revoked_at is null)
			+ (select count(*) from agent_read_tokens where owner = $1 and revoked_at is null)`, email).Scan(&live); err != nil {
			t.Fatalf("count the live tokens of %s: %v", email, err)
		}
		return live
	}

	t.Run("the mint holds the row first", func(t *testing.T) {
		const outsider, name = "first@elsewhere.example", "a token minted as the removal starts"
		invite(t, outsider)
		ctx, reached, release := pauseCommitWhen(t, `select exists (select from agent_tokens where owner = $1 and name = $2)`, outsider, name)
		minted := serveAsync(f.Handler, apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2/me/agent-tokens", mintBody(name, model.ScopePerson), outsider).WithContext(ctx))
		awaitCommit(t, "the mint", reached, minted)
		removed := removal(t, t.Context(), outsider)
		early := waitedOrAnswered(t, f.Database, "the removal", `%from people where email = $1 for update%`, removed)
		release()
		mint := <-minted
		apitest.WantAccess(t, "the mint that held the row first", mint, http.StatusCreated, apicode.Code{})
		if early == nil {
			early = <-removed
		}
		apitest.WantAccess(t, "the removal that met the mint", early, http.StatusOK, apicode.Code{})
		token := apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, mint).Token
		if me := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/me", nil, token); me.Code != http.StatusUnauthorized {
			t.Errorf("the token minted as the removal started answers %d %.300s after the removal, want 401", me.Code, me.Body.String())
		}
		if live := liveTokens(t, outsider); live != 0 {
			t.Errorf("%d tokens of %s stand after the removal, want none", live, outsider)
		}
	})

	t.Run("the removal holds the row first", func(t *testing.T) {
		const outsider, name = "second@elsewhere.example", "a token minted as the removal commits"
		invite(t, outsider)
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", mintBody("the minting token", model.ScopePerson, model.ScopeApprove), outsider)
		apitest.WantAccess(t, outsider+" mints a token that mints tokens", minted, http.StatusCreated, apicode.Code{})
		token := apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, minted).Token
		// The token's first use writes its last use (agent_tokens.last_used_at), which would wait for
		// the removal's revocation of its row rather than for the person's row. A token in use, as
		// an agent's is, has written that use within the minute, and the identity cache holds it.
		if me := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/me", nil, token); me.Code != http.StatusOK {
			t.Fatalf("the minting token before the removal: %d %.300s, want 200", me.Code, me.Body.String())
		}
		ctx, reached, release := pauseCommitWhen(t, `select exists (select from people where email = $1 and registered_at is null)`, outsider)
		removed := removal(t, ctx, outsider)
		awaitCommit(t, "the removal", reached, removed)
		minting := serveAsync(f.Handler, apitest.NewAgentRequest(t, http.MethodPost, "/api/v2/me/agent-tokens", mintBody(name, model.ScopePerson), token).WithContext(t.Context()))
		mint := waitedOrAnswered(t, f.Database, "the mint", `%from people where email = $1 for share%`, minting)
		release()
		apitest.WantAccess(t, "the removal that held the row first", <-removed, http.StatusOK, apicode.Code{})
		if mint == nil {
			mint = <-minting
		}
		if mint.Code != http.StatusUnauthorized {
			t.Errorf("the mint that waited for the removal answered %d %.300s, want 401: the removal ended its token", mint.Code, mint.Body.String())
		}
		if live := liveTokens(t, outsider); live != 0 {
			t.Errorf("%d tokens of %s stand after the removal, want none", live, outsider)
		}
	})
}

// serveAsync serves request on another goroutine and answers its response once it is written.
func serveAsync(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()
	return done
}

// pauseCommitWhen answers a context whose transactions pause at their commit, where the statement
// holds selects true in them, until release; reached closes at the first pause.
func pauseCommitWhen(t *testing.T, holds string, args ...any) (ctx context.Context, reached <-chan struct{}, release func()) {
	t.Helper()
	paused, resumed := make(chan struct{}), make(chan struct{})
	pause := sync.OnceFunc(func() { close(paused) })
	release = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(release)
	return store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var held bool
		if err := tx.QueryRow(ctx, holds, args...).Scan(&held); err != nil || !held {
			return err
		}
		pause()
		<-resumed
		return nil
	}), paused, release
}

// awaitCommit waits until call pauses at its commit, and fails the test if it answers first.
func awaitCommit(t *testing.T, call string, reached <-chan struct{}, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, call+" to pause at its commit", func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		case response := <-answered:
			t.Fatalf("%s answered %d before it paused at its commit: %.300s", call, response.Code, response.Body.String())
		default:
		}
		return false, false
	})
}

// waitedOrAnswered waits until call waits on a lock whose statement is like like, and answers nil,
// or until call answers, and answers its response: a call that took no such lock answers at once.
func waitedOrAnswered(t *testing.T, database *store.Store, call, like string, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var early *httptest.ResponseRecorder
	testwait.Until(t, call+" to wait on a lock at "+like+" or to answer", func() (int, bool) {
		select {
		case early = <-answered:
			return 0, true
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), database, like)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
	return early
}
