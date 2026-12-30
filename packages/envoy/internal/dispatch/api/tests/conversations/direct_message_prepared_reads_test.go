//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func seedSuccessorMessage(t *testing.T, database *store.Store, issue, id, recipient, body string) string {
	t.Helper()
	apitest.SeedExec(t, database, "a message for the conversation read", `
		insert into messages (id, issue_key, author, body, target)
		values ($1::uuid, null, '{"kind":"user","id":"alice"}'::jsonb, $2, $3)
	`, id, body, "session:"+recipient)
	return "dispatch://" + issue + "/message/" + id
}

func observedSuccessorListener(t *testing.T, listener *apitest.RoleRouteListener, see func(*http.Request, string)) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stem, session := strings.CutPrefix(r.URL.Path, "/v1/sessions/")
		if id, found := strings.CutSuffix(stem, "/successors"); r.Method == http.MethodGet && session && found {
			see(r, id)
		}
		listener.Serve(w, r)
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

func TestReferenceReadMembersShareTheListenerReplyAndDecideForTheirOwnSessions(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "before" {
			t.Errorf("listener was asked about %q, want before", target)
		}
		calls.Add(1)
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two messages in one conversation", "A spec.")
	const first, second = "0a000000-0000-4000-8000-000000000001", "0a000000-0000-4000-8000-000000000002"
	const firstText, secondText = "The map is ready.", "Read the scale first."
	a := seedSuccessorMessage(t, database, issue.Key, first, "before", firstText)
	b := seedSuccessorMessage(t, database, issue.Key, second, "before", secondText)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+a+" and "+b+".")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	path := func(resource string, query url.Values) string { return "/api/v1/" + resource + "?" + query.Encode() }
	for _, mode := range []string{"live", "pending", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			switch mode {
			case "pending":
				listener.Hold()
				defer listener.Release()
			case "unavailable":
				listener.Silence()
			}
			for _, deniedFirst := range []bool{false, true} {
				edges := path("references", url.Values{"from": {commentRef}, "session": {"after"}})
				names := path("reference-targets", url.Values{"ref": {b, a, b}, "session": {"after"}})
				allowed := path("references", url.Values{"view": {"node"}, "to": {a}, "session": {"after"}})
				denied := path("references", url.Values{"view": {"node"}, "to": {a}, "session": {"other"}})
				reads := []string{edges, names, allowed, denied}
				if deniedFirst {
					slices.Reverse(reads)
				}
				before := calls.Load()
				response := apitest.BearerRequest(t, handler, http.MethodGet, apitest.ReferenceReadsOf("v2", reads...), nil)
				answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
				if response.Code != http.StatusOK || len(answer.Items) != len(reads) {
					t.Fatalf("batch answered %d %s, want all four reads", response.Code, response.Body)
				}
				if made := calls.Load() - before; made != 1 {
					t.Errorf("one HTTP request asked the listener %d times for before, want one", made)
				}
				for _, item := range answer.Items {
					switch item.Read {
					case allowed, denied:
						want := http.StatusServiceUnavailable
						if mode == "live" && item.Read == allowed {
							want = http.StatusOK
						} else if mode == "live" {
							want = http.StatusForbidden
						}
						var body struct {
							Node model.GraphNode
							Code string
						}
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != want || (body.Node.ID == first) != (want == http.StatusOK) || (body.Code == "ENVOY_UNAVAILABLE") != (want == http.StatusServiceUnavailable) {
							t.Errorf("member %q answered %d %s, want %d and its matching node or refusal", item.Read, item.Status, item.Body, want)
						}
					case edges:
						var body core.GraphReferencesRead
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK {
							t.Fatalf("edge member answered %d %s: %v", item.Status, item.Body, err)
						}
						var ids []string
						for _, edge := range body.Edges {
							ids = append(ids, edge.Node.ID)
						}
						slices.Sort(ids)
						var want []string
						if mode == "live" {
							want = []string{first, second}
						}
						if !slices.Equal(ids, want) {
							t.Errorf("edge IDs %v, want %v", ids, want)
						}
					case names:
						var body displaymodel.ReferenceTargets
						if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK || len(body.Targets) != 3 {
							t.Fatalf("target member answered %d %s: %v", item.Status, item.Body, err)
						}
						for index, want := range []string{secondText, firstText, secondText} {
							if mode != "live" {
								want = ""
							}
							if got := body.Targets[index]; got.Name != want || got.Gone != (mode != "live") || (got.Author == nil) == (mode == "live") {
								t.Errorf("target %d is %+v, want name %q and admission matching %s", index, got, want, mode)
							}
						}
					}
				}
			}
		})
	}
}

func TestMessageBlockAndLensReadsUseTheConversationDecision(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "old" {
			t.Errorf("listener was asked about %q, want old", target)
		}
		calls.Add(1)
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Read lenses of a whole message", "A spec.")
	posted := apitest.PostAgentMessage(t, handler, "old", map[string]any{"body": "The note has two paragraphs.\n\nRead the second paragraph too.", "delivery": "aside"}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("seed through message writer: %d %s", posted.Code, posted.Body)
	}
	id := apitest.DecodeBody[model.Message](t, posted).ID
	testserver.AwaitIntentsSettled(t, database, id)
	ref := "dispatch://" + issue.Key + "/message/" + id
	for _, row := range []struct {
		name, path string
		denied     int
	}{
		{"v1 blocks", "/api/v1/messages/" + id + "/blocks", http.StatusForbidden},
		{"v2 blocks with prefix", "/api/v2/messages/" + id[:8] + "?include=blocks", http.StatusNotFound},
		{"v1 lenses", "/api/v1/lenses?on=" + url.QueryEscape(ref), http.StatusNotFound},
		{"v2 lenses", "/api/v2/lenses?on=" + url.QueryEscape(ref), http.StatusNotFound},
	} {
		t.Run(row.name, func(t *testing.T) {
			read := func(session string) (*httptest.ResponseRecorder, int64) {
				before := calls.Load()
				response := apitest.ReadDirectAs(handler, apitest.BearerCaller(session, "agent-token", session), row.path, false)
				return response, calls.Load() - before
			}
			original, originalCalls := read("old")
			if original.Code != http.StatusOK || originalCalls != 0 {
				t.Fatalf("recipient read answered %d %s with %d successor calls", original.Code, original.Body, originalCalls)
			}
			successor, successorCalls := read("new")
			if successor.Code != http.StatusOK || successorCalls != 1 {
				t.Errorf("successor read answered %d %s after %d lookups, want 200 and one lookup", successor.Code, successor.Body, successorCalls)
			}
			if successor.Code == http.StatusOK {
				if strings.Contains(row.name, "lenses") && successor.Body.String() != original.Body.String() {
					t.Errorf("lens read differs from recipient: %s vs %s", successor.Body, original.Body)
				} else if strings.HasPrefix(row.name, "v1 blocks") && successor.Body.String() != original.Body.String() {
					t.Errorf("item blocks differ from recipient: %s vs %s", successor.Body, original.Body)
				} else if strings.HasPrefix(row.name, "v2 blocks") {
					a := apitest.DecodeBody[map[string]json.RawMessage](t, original)["blocks"]
					b := apitest.DecodeBody[map[string]json.RawMessage](t, successor)["blocks"]
					if len(a) == 0 || string(a) != string(b) {
						t.Errorf("v2 blocks differ from recipient: %s vs %s", a, b)
					}
				}
			}
			outsider, _ := read("other")
			if outsider.Code != row.denied || strings.Contains(outsider.Body.String(), "second paragraph") || strings.Contains(outsider.Body.String(), `"blocks":`) {
				t.Errorf("outsider read answered %d %s, want %d and no item contents", outsider.Code, outsider.Body, row.denied)
			}
		})
	}
}

func TestIssueOnlyReasoningWritesDoNotAskAboutADirectMessage(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, _ string) { calls.Add(1) })
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	const id = "a5000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, rig.Database, rig.Issue, id, "old", "A note outside the issue.")
	actor := model.Actor{Kind: "session", ID: "new"}
	for _, row := range []struct {
		path string
		body map[string]any
	}{
		{"/lenses", map[string]any{"kind": "trade-off", "on": rig.Spec, "triggered_by": ref, "actor": actor}},
		{apitest.NodePath(ref, "findings"), map[string]any{"text": "An attempted finding.", "actor": actor}},
	} {
		before := calls.Load()
		response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+row.path+"?session=new", row.body)
		if response.Code != http.StatusNotFound || calls.Load() != before {
			t.Errorf("%s answered %d %s after %d lookups, want 404 and no listener call", row.path, response.Code, response.Body, calls.Load()-before)
		}
	}
}

func TestPreventedByChecksTheCurrentMessageAfterTheListenerAnswers(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	type pausedLookup struct {
		target  string
		release chan struct{}
	}
	entered := make(chan pausedLookup, 8)
	var armed atomic.Bool
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		if !armed.Load() {
			return
		}
		lookup := pausedLookup{target: target, release: make(chan struct{})}
		entered <- lookup
		select {
		case <-r.Context().Done():
		case <-lookup.release:
		}
	})
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	ctx := context.Background()
	premortem := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
	const id = "a6000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, rig.Database, rig.Issue, id, "old", "One message in place of a check.")
	owner := store.IssueOwner(rig.Issue)
	try := func() []store.Owner {
		t.Helper()
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		held, err := store.TryLockOwners(ctx, tx, owner)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	control, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(ctx)
	if err := store.LockOwners(ctx, control, owner); err != nil {
		t.Fatal(err)
	}
	if got := try(); len(got) != 0 {
		t.Fatalf("wrong lock probe: taking %v worked while its owner held it", got)
	}
	if err := control.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if got := try(); !slices.Equal(got, []store.Owner{owner}) {
		t.Fatalf("quiet lock probe acquired %v, want %v", got, owner)
	}
	write := func(address, session string) *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/risks?session="+session, map[string]any{
			"lens": premortem.Address, "heading": "A write stalls.", "early_warning": "No reply.", "prevention": "Check the reply.",
			"prevented_by": address, "actor": model.Actor{Kind: "session", ID: session},
		})
	}
	if response := write(rig.Check, "old"); response.Code != http.StatusCreated {
		t.Fatalf("a valid check answered %d %s", response.Code, response.Body)
	}
	if response := write(ref, "old"); response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusedAnswer](t, response).Code != "INVALID_POINTER" {
		t.Fatalf("recipient answered %d %s, want 400 INVALID_POINTER", response.Code, response.Body)
	}
	beforeNodes, beforeTuples := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy)
	armed.Store(true)
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() { finished <- write(ref, "new") }()
	await := func(target string) pausedLookup {
		t.Helper()
		select {
		case call := <-entered:
			if call.target != target {
				close(call.release)
				t.Fatalf("listener asked about %s, want %s", call.target, target)
			}
			return call
		case response := <-finished:
			t.Fatalf("write answered %d %s before asking about %s", response.Code, response.Body, target)
		case <-time.After(5 * time.Second):
			t.Fatalf("write never asked about %s", target)
		}
		return pausedLookup{}
	}
	first := await("old")
	if held := try(); !slices.Equal(held, []store.Owner{owner}) {
		t.Errorf("issue owner cannot be acquired during the lookup for old: held %v", held)
	}
	apitest.SeedExec(t, rig.Database, "move the conversation to a different recipient", `update messages set target = 'session:other' where id = $1::uuid`, id)
	close(first.release)
	select {
	case next := <-entered:
		close(next.release)
		if next.target != "other" {
			t.Errorf("locked recheck looked up %s, want other", next.target)
		}
	case response := <-finished:
		t.Fatalf("write answered before asking about the current recipient: %d %s", response.Code, response.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("write did not recheck the current recipient")
	}
	response := <-finished
	if response.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusedAnswer](t, response).Code != "NOT_FOUND" {
		t.Errorf("changed message answered %d %s, want 404 NOT_FOUND", response.Code, response.Body)
	}
	if nodes, tuples := rig.Counts(graphstore.KindRisk, graphstore.TuplePreventedBy); nodes != beforeNodes || tuples != beforeTuples {
		t.Errorf("refused write changed risk/tuple counts from %d/%d to %d/%d", beforeNodes, beforeTuples, nodes, tuples)
	}
}

type successorMemberKey struct{}

type successorMemberTransactions struct {
	mu   sync.Mutex
	pids map[string]uint32
}

func (m *successorMemberTransactions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	member, _ := ctx.Value(successorMemberKey{}).(string)
	if member != "" && strings.HasPrefix(strings.ToLower(data.SQL), "begin") {
		m.mu.Lock()
		m.pids[member] = conn.PgConn().PID()
		m.mu.Unlock()
	}
	return ctx
}

func (*successorMemberTransactions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestTheBatchListenerProbeDistinguishesTheAskingTransactionFromItsSibling(t *testing.T) {
	t.Parallel()
	fixture := storetest.Open(t)
	trace := &successorMemberTransactions{pids: map[string]uint32{}}
	requests := storetest.Reopened(t, fixture, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	type siblingProbe struct {
		ready, sampled chan struct{}
		calls          atomic.Int64
	}
	var own, sibling atomic.Int64
	var paused atomic.Pointer[siblingProbe]
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		if target != "before" {
			t.Errorf("unknown target %q", target)
		}
		probe := paused.Load()
		if probe == nil {
			t.Error("listener reached outside a batch probe")
			return
		}
		if probe.calls.Add(1) != 1 {
			t.Error("listener was asked again for the same batch member")
			return
		}
		defer close(probe.sampled)
		select {
		case <-probe.ready:
		case <-r.Context().Done():
			t.Error("listener reached before seeing the sibling transaction")
			return
		case <-time.After(6 * time.Second):
			t.Error("listener did not see the sibling transaction")
			return
		}
		trace.mu.Lock()
		siblings, asking := trace.pids["parked"], trace.pids["asking"]
		trace.mu.Unlock()
		if siblings == 0 || asking == siblings {
			t.Errorf("expected a separate sibling transaction, got asking PID %d and sibling PID %d", asking, siblings)
			return
		}
		var askingOpen, siblingOpen int64
		err := fixture.Pool.QueryRow(r.Context(), `
			select count(*) filter (where pid = $1), count(*) filter (where pid = $2)
			from pg_stat_activity where datname = current_database() and xact_start is not null
		`, int32(asking), int32(siblings)).Scan(&askingOpen, &siblingOpen)
		if err != nil {
			t.Errorf("read each member's transaction at the listener: %v", err)
		}
		own.Add(askingOpen)
		sibling.Add(siblingOpen)
	})
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			member := r.URL.Query().Get("probe_member")
			r = r.WithContext(context.WithValue(r.Context(), successorMemberKey{}, member))
			probe := paused.Load()
			if member == "parked" || r.URL.Query().Get("probe_hold") == "yes" {
				ctx := context.WithValue(context.Background(), successorMemberKey{}, member)
				tx, err := requests.Pool.Begin(ctx)
				if err != nil {
					t.Errorf("open %s's control transaction: %v", member, err)
					return
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, "select 1"); err != nil {
					t.Errorf("read in %s's transaction: %v", member, err)
					return
				}
				if member == "parked" {
					close(probe.ready)
					select {
					case <-probe.sampled:
					case <-time.After(6 * time.Second):
						t.Error("parked member did not see the listener complete")
					}
					_ = tx.Rollback(ctx)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: requests, EnvoyURL: listenerURL,
		GraphTestOptions: testserver.GraphTestOptions{ReferenceReadGate: gate},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A batch with a paused member", "A spec.")
	const id = "b1000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, database, issue.Key, id, "before", "An edge across a conversation.")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+ref+".")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	for _, control := range []bool{true, false} {
		t.Run(fmt.Sprintf("asking transaction held by fixture=%t", control), func(t *testing.T) {
			own.Store(0)
			sibling.Store(0)
			trace.mu.Lock()
			clear(trace.pids)
			trace.mu.Unlock()
			probe := &siblingProbe{ready: make(chan struct{}), sampled: make(chan struct{})}
			paused.Store(probe)
			defer paused.Store(nil)
			query := url.Values{"from": {commentRef}, "session": {"after"}, "probe_member": {"asking"}}
			if control {
				query.Del("from")
				query.Set("to", ref)
				query.Set("view", "node")
				query.Set("probe_hold", "yes")
			}
			path := apitest.ReferenceReadsOf("v2", "/api/v1/references?"+query.Encode(), "/api/v1/issues/"+issue.Key+"/summary?probe_member=parked")
			response := apitest.BearerRequest(t, handler, http.MethodGet, path, nil)
			if calls := probe.calls.Load(); calls != 1 {
				t.Fatalf("batch reached the listener %d times, want exactly one: %d %s", calls, response.Code, response.Body)
			}
			answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
			if response.Code != http.StatusOK || len(answer.Items) != 2 || answer.Items[0].Status != http.StatusOK || answer.Items[1].Status != http.StatusOK || !strings.Contains(string(answer.Items[0].Body), id) {
				t.Fatalf("batch did not return its two reads and the direct message: %d %s", response.Code, response.Body)
			}
			want := int64(0)
			if control {
				want = 1
			}
			if own.Load() != want || sibling.Load() != 1 {
				t.Errorf("lookup saw %d asking and %d sibling transactions, want %d and 1", own.Load(), sibling.Load(), want)
			}
		})
	}
}

type searchRecordAnswer struct {
	ID string `json:"id"`
	Results []map[string]json.RawMessage `json:"results"`
	OpenedHits []map[string]json.RawMessage `json:"opened_hits"`
}

func TestMovedMessageKeepsSearchRecordRanksAndGatesAReasoningParent(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("before", "after")
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, target string) {
		if target != "before" {
			t.Errorf("listener got %q, want before", target)
		}
		calls.Add(1)
	})
	rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	const words = "The person who saw the receipt."
	message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{"body": words}, "alice")
	messageRef := "dispatch://" + rig.Issue + "/message/" + message.ID
	lens := rig.Invoke(messageRef, "trade-off", "alice", nil)
	now := time.Now().UTC()
	search := apitest.SeedSearchRecords(t, rig.Database, apitest.SeededSearchRecord{
		At: now, CallerID: "alice", Kinds: []string{"message"}, Ids: []string{message.ID},
	})[0]
	hit := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits",
		map[string]any{"kind": "message", "id": message.ID, "rank": 1}, "alice")
	if hit.Code != http.StatusCreated {
		t.Fatalf("record the opened issue message: %d %s", hit.Code, hit.Body)
	}
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Minute).Format(time.RFC3339Nano)}, "to": {now.Add(time.Minute).Format(time.RFC3339Nano)},
	}.Encode()
	read := func(caller apitest.DirectReadCaller) searchRecordAnswer {
		t.Helper()
		response := apitest.ReadDirectAs(rig.Handler, caller, window, false)
		answer := apitest.DecodeBody[core.Page[searchRecordAnswer]](t, response)
		if response.Code != http.StatusOK || len(answer.Items) != 1 || answer.Items[0].ID != search ||
			len(answer.Items[0].Results) != 1 || len(answer.Items[0].OpenedHits) != 1 {
			t.Fatalf("%s did not see both ranks of the kept record: %d %s", caller.Name, response.Code, response.Body)
		}
		return answer.Items[0]
	}
	person := apitest.PersonCaller("record owner", "alice")
	before := read(person)
	for _, result := range []map[string]json.RawMessage{before.Results[0], before.OpenedHits[0]} {
		if string(result["id"]) != `"`+message.ID+`"` || string(result["title"]) != `"`+words+`"` {
			t.Fatalf("issue-message control has no message %s with title %q: %v", message.ID, words, result)
		}
	}
	moved := `update messages set issue_key = null, target = 'session:before' where id = $1`
	apitest.SeedExec(t, rig.Database, "move the recorded message off the issue", moved, message.ID)
	lensPath := "/api/v1/references?" + url.Values{"to": {lens.Address}, "view": {"node"}}.Encode()
	for _, row := range []struct {
		caller apitest.DirectReadCaller
		parent bool
	}{
		{person, true},
		{apitest.BearerCaller("actual recipient", "agent-token", "before"), true},
		{apitest.BearerCaller("confirmed successor", "agent-token", "after"), true},
		{apitest.BearerCaller("unrelated session", "agent-token", "outside"), false},
	} {
		t.Run(row.caller.Name, func(t *testing.T) {
			count := calls.Load()
			record := read(row.caller)
			for _, result := range []map[string]json.RawMessage{record.Results[0], record.OpenedHits[0]} {
				if string(result["rank"]) != "1" || result["id"] != nil || result["title"] != nil || result["ref"] != nil || result["owner"] != nil {
					t.Errorf("moved message's search rank exposed its item: %v", result)
				}
			}
			t.Logf("search-record hydration asked the listener %d times", calls.Load()-count)
			count = calls.Load()
			response := apitest.ReadDirectAs(rig.Handler, row.caller, lensPath, false)
			lensRead := apitest.DecodeBody[core.GraphReferencesRead](t, response).Node
			if response.Code != http.StatusOK || lensRead.ID != lens.ID || (lensRead.Parent != nil) != row.parent ||
				row.parent && lensRead.Parent.ID != message.ID {
				t.Errorf("reasoning node answered %d %s, want lens %s and visible parent=%t", response.Code, response.Body, lens.ID, row.parent)
			}
			t.Logf("reasoning placement asked the listener %d times", calls.Load()-count)
		})
	}
}

func TestAReferencePageCompletesFromTheEdgesReadBeforeTheListenerWait(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	listener.Replace("old", "new")
	started, release := make(chan struct{}), make(chan struct{})
	var wait atomic.Bool
	var releaseOnce sync.Once
	releaseListener := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseListener()
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		if target != "old" {
			t.Errorf("unexpected lookup %q", target)
		}
		if wait.Swap(false) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				t.Error("the listener wait was canceled before the committed edit")
			}
		}
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A captured page", "A spec.")
	const id = "b2000000-0000-4000-8000-000000000002"
	const before, after = "The wording captured for this page.", "The next read sees new wording."
	ref := seedSuccessorMessage(t, database, issue.Key, id, "old", before)
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+ref+".")
	query := url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}, "limit": {"1"}, "session": {"new"}}
	path := "/api/v2/references?" + query.Encode()
	read := func() *httptest.ResponseRecorder {
		return apitest.BearerRequest(t, handler, http.MethodGet, path, nil)
	}
	assertPage := func(response *httptest.ResponseRecorder, text string) {
		t.Helper()
		var body struct {
			Items []model.GraphEdge
			Total int
		}
		body = apitest.DecodeBody[struct {
			Items []model.GraphEdge
			Total int
		}](t, response)
		if response.Code != http.StatusOK || body.Total != 1 || len(body.Items) != 1 || body.Items[0].Node.ID != id ||
			body.Items[0].Excerpt == nil || body.Items[0].Excerpt.Text != text {
			t.Errorf("page answered %d %s, want total 1, edge %s and excerpt %q", response.Code, response.Body, id, text)
		}
	}
	wait.Store(true)
	captured := make(chan *httptest.ResponseRecorder, 1)
	go func() { captured <- read() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the page never asked the listener")
	}
	apitest.SeedExec(t, database, "commit a message edit while the listener is stopped", `update messages set body = $2 where id = $1`, id, after)
	releaseListener()
	assertPage(<-captured, before)
	assertPage(read(), after)
}

func TestBatchSuccessorLookupsBoundConcurrentCallsWithoutDroppingTargets(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	const (
		members   = 2
		total     = 12
		maxActive = 8
	)
	var active, peak atomic.Int64
	var lock sync.Mutex
	calls := map[string]int{}
	entered := make(chan string, total)
	released := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	defer release()
	listenerURL := observedSuccessorListener(t, listener, func(r *http.Request, target string) {
		peakMax := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); peakMax > old && !peak.CompareAndSwap(old, peakMax); old = peak.Load() {
		}
		lock.Lock()
		calls[target]++
		lock.Unlock()
		entered <- target
		select {
		case <-released:
		case <-r.Context().Done():
		}
	})
	var gated atomic.Int64
	gate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gated.Add(1)
			slots, held := api.SuccessorLookupCapacityForTest(r.Context())
			if !held {
				t.Error("the batch member inherited no successor lookup gate")
			} else if slots != maxActive {
				t.Errorf("the batch member's successor gate admits %d calls, want %d", slots, maxActive)
			}
			next.ServeHTTP(w, r)
		})
	}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		EnvoyURL: listenerURL, GraphTestOptions: testserver.GraphTestOptions{ReferenceReadGate: gate},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A batch of distinct messages", "A spec.")
	var reads []string
	var wants [][]string
	for member := range members {
		query := url.Values{"session": {"new"}}
		var names []string
		for index := range total / members {
			i := member*(total/members) + index
			target, name := fmt.Sprintf("before-%d", i), fmt.Sprintf("Message number %d.", i)
			listener.Replace(target, "new")
			ref := seedSuccessorMessage(t, database, issue.Key, fmt.Sprintf("b3000000-0000-4000-8000-%012d", i), target, name)
			query.Add("ref", ref)
			names = append(names, name)
		}
		reads = append(reads, "/api/v1/reference-targets?"+query.Encode())
		wants = append(wants, names)
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- apitest.BearerRequest(t, handler, http.MethodGet, apitest.ReferenceReadsOf("v2", reads...), nil) }()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	var wave int
	for wave < maxActive {
		select {
		case <-entered:
			wave++
		case <-deadline.C:
			t.Errorf("only %d successor lookups entered before the listener released its first wave", wave)
			release()
			wave = maxActive
		}
	}
	release()
	response := <-result
	if got := gated.Load(); got != members {
		t.Errorf("%d batch members reached the gate, want %d", got, members)
	}
	answer := apitest.DecodeBody[core.Page[api.ReferenceReadForTest]](t, response)
	if response.Code != http.StatusOK || len(answer.Items) != len(reads) {
		t.Fatalf("batch answered %d %s, want both target reads", response.Code, response.Body)
	}
	for index, item := range answer.Items {
		var body displaymodel.ReferenceTargets
		var names []string
		if err := json.Unmarshal(item.Body, &body); err != nil || item.Status != http.StatusOK {
			t.Fatalf("member %d answered %d %s: %v", index, item.Status, item.Body, err)
		}
		for _, target := range body.Targets {
			names = append(names, target.Name)
		}
		if !slices.Equal(names, wants[index]) {
			t.Errorf("member %d named %v, want ordered names %v", index, names, wants[index])
		}
	}
	lock.Lock()
	defer lock.Unlock()
	if len(calls) != total || active.Load() != 0 || peak.Load() <= 1 || peak.Load() > maxActive {
		t.Errorf("lookups made=%v still active=%d peak=%d, want all %d and between 2 and %d active", calls, active.Load(), peak.Load(), total, maxActive)
	}
	for target, count := range calls {
		if count != 1 {
			t.Errorf("%s was asked %d times", target, count)
		}
	}
}

func TestReferenceSuccessorReadChecksTheProvenSessionAndPrincipal(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	var calls atomic.Int64
	listenerURL := observedSuccessorListener(t, listener, func(_ *http.Request, _ string) { calls.Add(1) })
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "A handover claim", "A spec.")
	const id = "b4000000-0000-4000-8000-000000000001"
	ref := seedSuccessorMessage(t, rig.Database, issue.Key, id, "previous", "Only the holder of the right proof reads this.")
	listener.ReplaceAs("previous", apitest.BrokerTestSession, "named:"+apitest.BrokerTestProject+":"+apitest.BrokerTestPerson)
	for _, row := range []struct {
		name, person, session string
		status                int
		lookups               int64
	}{
		{"matching principal", apitest.BrokerTestPerson, apitest.BrokerTestSession, http.StatusOK, 1},
		{"other principal", "bob", apitest.BrokerTestSession, http.StatusForbidden, 1},
		{"another session nominated", apitest.BrokerTestPerson, "ses_nohandover", http.StatusForbidden, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			token := fmt.Sprintf("successor-admission-%d", calls.Load())
			credential := apitest.LiveNamedToken(caller.Jkt)
			credential.Person = row.person
			rig.Broker.Says(token, credential)
			path := "/api/v1/references?" + url.Values{"to": {ref}, "view": {"node"}, "session": {row.session}}.Encode()
			before := calls.Load()
			response := rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
			if response.Code != row.status || (apitest.DecodeBody[core.GraphReferencesRead](t, response).Node.ID == id) != (row.status == http.StatusOK) {
				t.Errorf("reference read answered %d %s, want %d and node only for the matching proof", response.Code, response.Body, row.status)
			}
			if got := calls.Load() - before; got != row.lookups {
				t.Errorf("listener got %d calls, want %d", got, row.lookups)
			}
		})
	}
}
