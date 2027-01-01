//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestForgetDropsTheAnswersKeptFromTheDatabase(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	_, comments, feed := apitest.ListTargets(t, handler, "FORGT", 3)
	targets := []string{comments, feed}
	for _, target := range targets {
		testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	}
	readAgain := func(target string) uint64 {
		answered := core.ListAnswerCacheAnsweredForTest(served.ListAnswers)
		testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
		return core.ListAnswerCacheAnsweredForTest(served.ListAnswers) - answered
	}
	keptLists := func() int {
		lists := served.CommentLists
		core.CommentListCacheMuForTest(lists).Lock()
		defer core.CommentListCacheMuForTest(lists).Unlock()
		return len(core.CommentListCacheItemsForTest(lists))
	}
	for _, target := range targets {
		if written := readAgain(target); written != 1 {
			t.Fatalf("before the hook, a second read of %s wrote %d kept answers, want 1", target, written)
		}
	}
	if kept := keptLists(); kept == 0 {
		t.Fatal("before the hook, the comment lists kept no list, so their forgetting shows nothing")
	}

	if status, body := core.ServerRunTestHookForTest(served.Server, t.Context(), core.TestHookCall{Hook: core.HookForgetDatabase}); status != http.StatusOK {
		t.Fatalf("the forget hook answered %d %s, want 200", status, body)
	}

	if kept := keptLists(); kept != 0 {
		t.Errorf("after the hook, the comment lists keep %d lists from before it", kept)
	}
	for _, target := range targets {
		if written := readAgain(target); written != 0 {
			t.Errorf("after the hook, a read of %s wrote %d answers kept from before it, want 0", target, written)
		}
	}
}

// The restored route_roster row can be older than the rosters the server keeps, and the cache takes
// only a roster sent after the one it holds, so the hook drops both: after it, the cache keeps the
// older row's roster and holds no fetched one.
func TestForgetDropsTheKeptRouteRosters(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rosters := api.ServerRostersForTest(served)
	newer := time.Now()
	older := newer.Add(-time.Minute)
	rosterSentAt := func(sent time.Time) core.RouteRosterForTest {
		return core.RouteRosterSentAtForTest(core.BuildRouteRosterForTest(nil), sent)
	}
	mu := core.RosterCacheMuForTest(rosters)
	kept := func() (built, fetched time.Time) {
		mu.Lock()
		defer mu.Unlock()
		return *core.RosterCacheBuiltSentForTest(rosters), core.RouteRosterSentForTest(*core.RosterCacheFetchedForTest(rosters))
	}
	core.RosterCacheKeepForTest(rosters, rosterSentAt(newer))
	mu.Lock()
	*core.RosterCacheFetchedForTest(rosters) = rosterSentAt(newer)
	mu.Unlock()
	core.RosterCacheKeepForTest(rosters, rosterSentAt(older))
	if built, fetched := kept(); !built.Equal(newer) || !fetched.Equal(newer) {
		t.Fatalf("before the hook, the cache keeps a roster sent at %s and a fetched one sent at %s, want both at %s: an older roster must not replace them",
			built, fetched, newer)
	}

	if status, body := core.ServerRunTestHookForTest(served.Server, t.Context(), core.TestHookCall{Hook: core.HookForgetDatabase}); status != http.StatusOK {
		t.Fatalf("the forget hook answered %d %s, want 200", status, body)
	}

	if built, fetched := kept(); !built.IsZero() || !fetched.IsZero() {
		t.Errorf("after the hook, the cache keeps a roster sent at %s and a fetched one sent at %s, want neither", built, fetched)
	}
	core.RosterCacheKeepForTest(rosters, rosterSentAt(older))
	if built, _ := kept(); !built.Equal(older) {
		t.Errorf("after the hook, the cache keeps a roster sent at %s, want the restored row's roster sent at %s", built, older)
	}
}

func TestForgetReadsTheRestoredArtifactVersionText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	ctx := t.Context()
	const old = "Text from the previous row."
	const restored = "Text from the seed."
	markdown := func(text string) string { return ":::requirement{#r1}\n" + text + "\n:::\n" }
	apitest.CreateReferenceAPIProject(t, handler, "FGT")
	issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "FGT", "title": "Document", "spec": markdown(old),
	}))
	read := func(want string) {
		t.Helper()
		text, held, err := graphkit.ServerOwedBlockTextForTest(served.Server, ctx, issue.PrimaryArtifactID, 1, "r1")
		if err != nil || !held || !strings.Contains(text, want) {
			t.Fatalf("version 1 block text = %q, held = %t, err = %v, want %q", text, held, err, want)
		}
	}
	read(old)
	tag, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`,
		issue.PrimaryArtifactID, markdown(restored))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore version 1 text: %d rows, %v", tag.RowsAffected(), err)
	}
	read(old)
	forget := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/database/_test/forget", nil, "alice")
	if forget.Code != http.StatusOK {
		t.Fatalf("forget answered %d %s", forget.Code, forget.Body)
	}
	read(restored)
}

func TestForgetRecordsTheSessionOwnerAgain(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	ctx := t.Context()
	caller := ciphertoken.Caller{Session: "ses_forget", Person: "alice@example.com"}
	presented := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/whoami", nil)
	record := func() {
		t.Helper()
		if err := core.ServerRecordSessionTokenForTest(served.Server, presented, caller); err != nil {
			t.Fatal(err)
		}
	}
	ownerExists := func(want bool) {
		t.Helper()
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select exists (
			select 1 from session_owners where session_id = $1 and login = $2
		)`, caller.Session, caller.Person).Scan(&exists); err != nil || exists != want {
			t.Fatalf("owner row exists = %t, err = %v, want %t", exists, err, want)
		}
	}
	record()
	ownerExists(true)
	tag, err := database.Pool.Exec(ctx, `delete from session_owners where session_id = $1 and login = $2`, caller.Session, caller.Person)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore session owners: %d deleted, %v", tag.RowsAffected(), err)
	}
	record()
	ownerExists(false)
	forget := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/database/_test/forget", nil, "alice")
	if forget.Code != http.StatusOK {
		t.Fatalf("forget answered %d %s", forget.Code, forget.Body)
	}
	record()
	ownerExists(true)
}

func TestForgetSucceedsWhenAPeerDeregistersAfterTheSnapshot(t *testing.T) {
	t.Parallel()
	const first = "00000000-0000-4000-8000-000000000011"
	gate := storetest.NewStatementGate()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks: true, TestHookProcessID: func() string { return first }, Tracer: gate,
	})
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance, signing_keys, owner_lock_protocol)
		values ($1, '{test}', $2)`, first, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register the process answering the hook: %v", err)
	}
	registration, err := processes.Register(ctx, database.Pool, processes.Instance{SigningKeys: []string{"test"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The peer is a process with its test hooks on, as cmd/dispatch makes it.
	registration.AnnounceDeregistration()
	deregistered := false
	t.Cleanup(func() {
		if !deregistered {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := registration.Deregister(cleanup); err != nil {
				t.Error(err)
			}
		}
	})
	peerHandler, _, _, peer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, TestHookProcessID: func() string { return registration.ID },
	})
	peerHTTP := httptest.NewServer(peerHandler)
	defer peerHTTP.Close()
	lifetime, stop := context.WithCancel(t.Context())
	listener := api.StartTestHookFanoutForTest(peer, lifetime)
	t.Cleanup(func() { stop(); listener.Running.Wait() })
	testwait.Eventually(t, "both test-hook listeners to hold their locks", func() bool {
		keys, err := core.TestHookFanoutHeldKeysForTest(served.Hooks.Fanout, ctx)
		return err == nil && len(keys) == 2
	})

	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == `select pg_notify($1, $2)` && query.Args[0] == core.TestHooksChannel
	}, func(context.Context, *pgx.Conn) {
		stop()
		listener.Running.Wait()
		peerHTTP.Close()
		deregistered = true
		if err := registration.Deregister(ctx); err != nil {
			t.Fatalf("deregister the drained peer: %v", err)
		}
	})
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/database/_test/forget", nil, "alice").WithContext(call))
	if !deregistered {
		t.Fatal("the peer did not deregister before the hook notification")
	}
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != `{"ok":true}` {
		t.Fatalf("with the peer %s drained and deregistered, forget answered %d %s", registration.ID, response.Code, response.Body)
	}
}

func TestForgetFailsWhenARegisteredPeerLosesItsListener(t *testing.T) {
	t.Parallel()
	const first = "00000000-0000-4000-8000-000000000011"
	const second = "00000000-0000-4000-8000-000000000012"
	gate := storetest.NewStatementGate()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks: true, TestHookProcessID: func() string { return first }, Tracer: gate,
	})
	peerHTTP, _, _, peer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, TestHookProcessID: func() string { return second },
	})
	ctx := testwait.Context(t)
	for _, id := range []string{first, second} {
		if _, err := database.Pool.Exec(ctx, `insert into server_processes (instance, signing_keys, owner_lock_protocol)
			values ($1, '{test}', $2)`, id, store.OwnerLockProtocol); err != nil {
			t.Fatalf("register process %s: %v", id, err)
		}
	}
	lifetime, stop := context.WithCancel(t.Context())
	listener := api.StartTestHookFanoutForTest(peer, lifetime)
	t.Cleanup(func() { stop(); listener.Running.Wait() })
	testwait.Eventually(t, "both test-hook listeners to hold their locks", func() bool {
		keys, err := core.TestHookFanoutHeldKeysForTest(served.Hooks.Fanout, ctx)
		return err == nil && len(keys) == 2
	})
	const path = "/api/v1/database/_test/forget"
	if ok := apitest.DispatchRequest(t, handler, http.MethodPost, path, nil, "alice"); ok.Code != http.StatusOK {
		t.Fatalf("with both listeners, forget answered %d %s", ok.Code, ok.Body)
	}
	stop()
	listener.Running.Wait()
	testwait.Eventually(t, "the peer's test-hook lock to disappear", func() bool {
		keys, err := core.TestHookFanoutHeldKeysForTest(served.Hooks.Fanout, ctx)
		return err == nil && len(keys) == 1
	})
	if ok := apitest.DispatchRequest(t, peerHTTP, http.MethodGet, "/api/v1/whoami", nil, "alice"); ok.Code != http.StatusOK {
		t.Fatalf("the peer stopped serving HTTP with its listener: %d %s", ok.Code, ok.Body)
	}
	expectTimeout := func() {
		t.Helper()
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodPost, path, nil, "alice").WithContext(call))
		if response.Code != http.StatusGatewayTimeout || !strings.Contains(response.Body.String(), second) {
			t.Fatalf("with a peer still serving HTTP without its listener, forget answered %d %s", response.Code, response.Body)
		}
	}
	expectTimeout()

	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == `select pg_notify($1, $2)` && query.Args[0] == core.TestHooksChannel
	}, func(context.Context, *pgx.Conn) {
		tag, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, second)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("prune the silent peer: %d rows, %v", tag.RowsAffected(), err)
		}
	})
	expectTimeout()
	if ok := apitest.DispatchRequest(t, peerHTTP, http.MethodGet, "/api/v1/whoami", nil, "alice"); ok.Code != http.StatusOK {
		t.Fatalf("the peer stopped serving HTTP after its registration was pruned: %d %s", ok.Code, ok.Body)
	}
	var registered bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from server_processes where instance = $1)`, second).Scan(&registered); err != nil || registered {
		t.Fatalf("the silent peer is still registered or could not be read: registered = %t, err = %v", registered, err)
	}
}

// The forget hook forgets the document service's renderings through a method docs.API does not
// name (docs.Service.ForgetColdReads). A document service without that method would forget none
// of them, so the hook fails there and does not answer 200 over the renderings it kept.
func TestForgetFailsWhereTheDocumentServiceCannotForget(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewInteractionServer(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return documentsThatCannotForget{API: service}
	})
	status, body := core.ServerRunTestHookForTest(served.Server, t.Context(), core.TestHookCall{Hook: core.HookForgetDatabase})
	if status != http.StatusInternalServerError || !strings.Contains(string(body), "TEST_HOOK_FAILED") {
		t.Fatalf("with a document service that cannot forget its renderings, the forget hook answered %d %s, want 500 TEST_HOOK_FAILED", status, body)
	}
}

// documentsThatCannotForget is a document service whose method set is docs.API alone.
type documentsThatCannotForget struct{ docs.API }

// A list answer that a read began to build before the forget hook is not kept after it: after a
// restore the same key can come again, and the kept bytes would hold the rows from before the
// restore. The hook runs while the activity feed reads its events, after the read made its key and
// before it keeps its answer. The read after the hook builds its answer again, and that answer is
// kept: the read after it is answered from it.
func TestForgetDropsAListAnswerBegunBeforeIt(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: gate})
	key, _, feed := apitest.ListTargets(t, handler, "FGTB", 2)
	readAgain := func() uint64 {
		answered := core.ListAnswerCacheAnsweredForTest(served.ListAnswers)
		testserver.ListRead(t, handler, feed, apitest.ListReadOptions{Trees: true})
		return core.ListAnswerCacheAnsweredForTest(served.ListAnswers) - answered
	}
	forgot := false
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return !strings.HasPrefix(query.SQL, "select i.last_seq") && strings.Contains(query.SQL, "from events e") &&
			slices.Contains(query.Args, any(key))
	}, func(ctx context.Context, _ *pgx.Conn) {
		if status, body := core.ServerRunTestHookForTest(served.Server, ctx, core.TestHookCall{Hook: core.HookForgetDatabase}); status != http.StatusOK {
			t.Errorf("the forget hook answered %d %s, want 200", status, body)
		}
		forgot = true
	})
	testserver.ListRead(t, handler, feed, apitest.ListReadOptions{Trees: true})
	if !forgot {
		t.Fatalf("the read of %s ran no statement on its events, so the hook did not run inside it", feed)
	}
	if written := readAgain(); written != 0 {
		t.Errorf("after the hook, a read of %s wrote %d answers that a read begun before the hook kept, want 0", feed, written)
	}
	if written := readAgain(); written != 1 {
		t.Errorf("control: a second read of %s after the hook wrote %d kept answers, want 1", feed, written)
	}
}

// The kept comment list of a read begun before the forget hook is not kept after it either. The
// hook runs while the comment list reads its comments, before it keeps the list it builds from them.
func TestForgetDropsACommentListBegunBeforeIt(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: gate})
	key, comments, _ := apitest.ListTargets(t, handler, "FGTC", 2)
	keptLists := func() int {
		lists := served.CommentLists
		core.CommentListCacheMuForTest(lists).Lock()
		defer core.CommentListCacheMuForTest(lists).Unlock()
		return len(core.CommentListCacheItemsForTest(lists))
	}
	forgot := false
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return strings.Contains(query.SQL, "from comments\n") && strings.Contains(query.SQL, "anchor->>'artifact_id' = $2") &&
			len(query.Args) > 0 && query.Args[0] == any(key)
	}, func(ctx context.Context, _ *pgx.Conn) {
		if status, body := core.ServerRunTestHookForTest(served.Server, ctx, core.TestHookCall{Hook: core.HookForgetDatabase}); status != http.StatusOK {
			t.Errorf("the forget hook answered %d %s, want 200", status, body)
		}
		forgot = true
	})
	testserver.ListRead(t, handler, comments, apitest.ListReadOptions{Trees: true})
	if !forgot {
		t.Fatalf("the read of %s ran no statement on its comments, so the hook did not run inside it", comments)
	}
	if kept := keptLists(); kept != 0 {
		t.Errorf("after the hook, the comment lists keep %d lists that a read begun before the hook built, want 0", kept)
	}
	testserver.ListRead(t, handler, comments, apitest.ListReadOptions{Trees: true})
	if kept := keptLists(); kept != 1 {
		t.Errorf("control: after a read of %s begun after the hook, the comment lists keep %d lists, want 1", comments, kept)
	}
}

// A list read takes the list answers' generation, then reads its basis (the first statement its
// ETag and its answer come from). When the forget hook runs after that basis read, the read's
// answer names the generation from before the hook, so no answer is kept: after a restore the same
// basis can come again with other rows behind it. Each of the five list reads that keep an answer
// runs the hook when its basis statement has ended, before the read goes on. The read after the
// hook builds its answer again, and that answer is kept.
func TestForgetDropsAListAnswerWhoseBasisWasReadBeforeIt(t *testing.T) {
	t.Parallel()
	// The event feeds' basis is the issue's last event (issueEventBasis). The comment lists' basis is
	// the owner's comment watermark and last event (ReadCommentListBasis), one statement for an
	// issue and another for a document.
	eventBasis := func(query pgx.TraceQueryStartData, key string) bool {
		return strings.HasPrefix(query.SQL, "select i.last_seq") && slices.Contains(query.Args, any(key))
	}
	issueCommentBasis := func(query pgx.TraceQueryStartData, key string) bool {
		return strings.Contains(query.SQL, "left join issues i on i.key = $1") &&
			strings.Contains(query.SQL, "from comment_watermarks where issue_key = $1") && len(query.Args) == 1 && query.Args[0] == any(key)
	}
	documentCommentBasis := func(query pgx.TraceQueryStartData, id string) bool {
		return strings.Contains(query.SQL, "exists(select 1 from artifacts where id = $1)") &&
			strings.Contains(query.SQL, "from comment_watermarks where artifact_id = $1") && len(query.Args) == 1 && query.Args[0] == any(id)
	}
	// issueList reads a list of the issue: its owner, the value its basis statement names, is the key.
	issueList := func(version, list string) func(*testing.T, http.Handler, string, string) (string, string) {
		return func(_ *testing.T, _ http.Handler, _, key string) (string, string) {
			return "/api/" + version + "/issues/" + key + "/" + list, key
		}
	}
	// documentComments reads the comments of a project document: its owner is the document's id.
	documentComments := func(t *testing.T, handler http.Handler, project, _ string) (string, string) {
		id := documentWithComment(t, handler, project)
		return "/api/v2/artifacts/" + id + "/comments", id
	}
	for _, list := range []struct {
		name, project string
		// target gives the list's address and its owner, given the project and its issue with comments.
		target func(t *testing.T, handler http.Handler, project, key string) (target, owner string)
		// basis accepts the list's basis statement for the owner.
		basis func(query pgx.TraceQueryStartData, owner string) bool
	}{
		{"the v1 event feed", "FGTD", issueList("v1", "events"), eventBasis},
		{"the v2 event feed", "FGTE", issueList("v2", "events"), eventBasis},
		{"the v2 comment list", "FGTF", issueList("v2", "comments"), issueCommentBasis},
		{"the v2 document comment list", "FGTG", documentComments, documentCommentBasis},
		{"the v1 comment list", "FGTH", issueList("v1", "comments"), issueCommentBasis},
	} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			after := &afterStatement{}
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: after})
			target, owner := list.target(t, handler, list.project, apitest.IssueWithComments(t, handler, list.project, 2))
			read := func() {
				t.Helper()
				if response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true}); response.Code != http.StatusOK {
					t.Fatalf("GET %s answered %d %s, want 200", target, response.Code, response.Body.String())
				}
			}
			readAgain := func() uint64 {
				t.Helper()
				answered := core.ListAnswerCacheAnsweredForTest(served.ListAnswers)
				read()
				return core.ListAnswerCacheAnsweredForTest(served.ListAnswers) - answered
			}
			forgot := false
			after.arm(func(query pgx.TraceQueryStartData) bool {
				return list.basis(query, owner)
			}, func(ctx context.Context) {
				if status, body := core.ServerRunTestHookForTest(served.Server, ctx, core.TestHookCall{Hook: core.HookForgetDatabase}); status != http.StatusOK {
					t.Errorf("the forget hook answered %d %s, want 200", status, body)
				}
				forgot = true
			})
			read()
			if !forgot {
				t.Fatalf("the read of %s ran no basis statement, so the hook did not run after it", target)
			}
			if written := readAgain(); written != 0 {
				t.Errorf("after the hook, a read of %s was answered %d times from the answer of a read whose basis was read before the hook, want 0", target, written)
			}
			if written := readAgain(); written != 1 {
				t.Errorf("control: a second read of %s after the hook was answered %d times from a kept answer, want 1", target, written)
			}
		})
	}
}

// documentWithComment uploads a document to the project, comments on it, and gives its id.
func documentWithComment(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	uploaded := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, apitest.WriteAs(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n\nThe notes.\n"}, http.StatusCreated))
	if uploaded.Artifact.ID == "" {
		t.Fatalf("the upload of notes.md to %s answered no artifact id", project)
	}
	apitest.WriteAs(t, handler, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/comments",
		map[string]any{"body": "A remark on the notes."}, http.StatusCreated)
	return uploaded.Artifact.ID
}

// afterStatement is a pgx tracer that runs then once, in the goroutine of the statement, when the
// first statement match accepts has ended: its rows are read, and its caller has not gone on.
type afterStatement struct {
	mu    sync.Mutex
	match func(pgx.TraceQueryStartData) bool
	then  func(context.Context)
}

type afterStatementMark struct{}

func (a *afterStatement) arm(match func(pgx.TraceQueryStartData) bool, then func(context.Context)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.match, a.then = match, then
}

func (a *afterStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.match == nil || !a.match(data) {
		return ctx
	}
	then := a.then
	a.match, a.then = nil, nil
	return context.WithValue(ctx, afterStatementMark{}, then)
}

func (a *afterStatement) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if then, ok := ctx.Value(afterStatementMark{}).(func(context.Context)); ok {
		then(context.WithValue(ctx, afterStatementMark{}, nil))
	}
}
