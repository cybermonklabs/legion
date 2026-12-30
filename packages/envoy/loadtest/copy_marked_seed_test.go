package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const copySessionMark = "Predecessor"

func openMarkedCopyFixture(t *testing.T) *store.Store {
	t.Helper()
	seedBin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Target: "../cmd/dispatch-seed"})
	return storetest.OpenBuilt(t, storetest.Built{Key: copyFixtureTemplateKey + "-marked-" + copySessionMark, Build: func(ctx context.Context, databaseURL string) error {
		return populateCopyFixtureTemplate(ctx, seedBin, databaseURL, copySessionMark)
	}})
}

type copyStubSession struct {
	title        string
	capabilities []string
	refusal      string
}

type copyListenerStub struct {
	url     string
	mu      sync.Mutex
	unknown []string
}

func newCopyListenerStub(t *testing.T, sessions map[string]copyStubSession) *copyListenerStub {
	t.Helper()
	stub := &copyListenerStub{}
	write := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("answer the listener call: %v", err)
		}
	}
	info := func(id string, session copyStubSession) listenerwire.SessionInfo {
		return listenerwire.SessionInfo{
			SessionID: id, State: "live", MachineID: copySessionMark + "-machine", Host: copySessionMark,
			TmuxPlace: &listenerwire.TmuxPlace{SessionName: copySessionMark, WindowName: copySessionMark, PaneID: "%1"},
			Dir:       "/home/" + copySessionMark, Title: session.title, Capabilities: session.capabilities,
			Topics: []string{}, Roles: []string{}, LastSeen: time.Now().UnixMilli(), Delivery: "consumer",
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			rows := make([]listenerwire.SessionInfo, 0, len(sessions))
			for _, id := range slices.Sorted(maps.Keys(sessions)) {
				rows = append(rows, info(id, sessions[id]))
			}
			write(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			session, known := sessions[id]
			if !known {
				write(w, http.StatusNotFound, listenerwire.APIError{Error: "no live session " + id})
				return
			}
			write(w, http.StatusOK, info(id, session))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				write(w, http.StatusBadRequest, listenerwire.APIError{Error: err.Error()})
				return
			}
			session, known := sessions[request.TargetSession]
			switch {
			case !known:
				write(w, http.StatusNotFound, listenerwire.APIError{Error: "no live session " + request.TargetSession})
			case session.refusal != "":
				write(w, http.StatusForbidden, listenerwire.APIError{Error: session.refusal})
			default:
				write(w, http.StatusOK, listenerwire.SendResponse{Envelope: listenerwire.Envelope{EventID: "envelope-" + request.TargetSession},
					Recipient: request.TargetSession, RecipientState: "live", State: "connected"})
			}
		default:
			stub.mu.Lock()
			stub.unknown = append(stub.unknown, r.Method+" "+r.URL.Path)
			stub.mu.Unlock()
			write(w, http.StatusNotFound, listenerwire.APIError{Error: "not found"})
		}
	}))
	t.Cleanup(server.Close)
	stub.url = server.URL
	return stub
}

func relayCopyIntents(t *testing.T, ctx context.Context, pool *store.Pool, relay model.RelayFunc) {
	t.Helper()
	const tries = 8
	for range tries {
		rows, err := pool.Query(ctx, `select id::text, post_kind, post_id::text, target, attempt, event_id,
				coalesce(event_owner, ''), coalesce(event_seq, 0),
				(select e.created_at from events e where e.id = d.event_id) as event_created_at, addressee, reason, delivery, connected_only,
				dedupe_id, state, attempt_count, next_attempt_at, claimed_at, first_tried_at, last_error, created_at, settled_at, false
			from delivery_intents d where state = 'pending' order by created_at, id`)
		if err != nil {
			t.Fatalf("read the pending delivery intents: %v", err)
		}
		intents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[model.DeliveryIntent])
		if err != nil {
			t.Fatalf("read the pending delivery intents: %v", err)
		}
		if len(intents) == 0 {
			return
		}
		for _, intent := range intents {
			if _, err := relay(ctx, intent, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the delivery intent %s of %s %s: %v", intent.ID, intent.PostKind, intent.PostID, err)
			}
		}
	}
	t.Fatalf("the delivery intents are still pending after %d passes of the relay", tries)
}

// TestACopyOfAMarkedSeedHoldsNoSessionsTitleDirectoryOrHost seeds the per-kind fixture with
// dispatch-seed --session-mark Predecessor, which writes the word into the host, machine,
// directory, tmux place and pane of the origin of every session actor the seed writes, and into
// the title of each but a Legion session's, whose title keeps the shape Legion reads; the fixture's
// stored session titles hold it too. Through the server, with Envoy pointed at a listener stub
// whose live sessions hold the word in their titles, directories and hosts, it writes a message to
// each of three seeded sessions with a stored title and one session the stub alone lists, and a
// comment that mentions the four, delivered by the server's own relay: one session takes the send,
// one advertises no steer, so the server refuses it with envoy_resolve.go's text, and the stub
// refuses the other two with the listener's texts (cmd/listener/api.go deliveryModeVerdict): does
// not advertise, and a delivery mode that cannot be read unambiguously. It reads the agents roster,
// which stores the stub's live list (route_roster), and makes a delivery session
// group whose name holds the word. Predecessor is a word of the server's code
// (copy_vocabulary.txt), which the id rule keeps, so only the scrub of actor origins and session
// titles removes it. Before the copy at multiple 2, public projects only, each table those writes
// reach holds the word; after it no row of any table holds it, as text or as bytes.
//
//nolint:paralleltest // The broker verifier uses http.DefaultTransport.
func TestACopyOfAMarkedSeedHoldsNoSessionsTitleDirectoryOrHost(t *testing.T) {
	started := time.Now()
	database := openMarkedCopyFixture(t)
	t.Logf("the marked fixture is ready in %s", time.Since(started).Round(time.Millisecond))
	ctx := context.Background()
	const mark = copySessionMark
	var issue string
	if err := database.Pool.QueryRow(ctx, `select i.key from issues i join projects p on p.key = i.project_key
		where p.visibility = 'public' order by i.created_at, i.key limit 1`).Scan(&issue); err != nil {
		t.Fatalf("find a public issue in the marked fixture: %v", err)
	}
	var actors, unmarked int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where coalesce(actor->'origin'->>'host', '') <> $1
			or strpos(coalesce(actor->'origin'->>'cwd', ''), $1) = 0 or strpos(coalesce(actor->'origin'->>'tmux', ''), $1) = 0
			or (strpos(coalesce(actor->'origin'->>'session_title', ''), $1) = 0 and not starts_with(coalesce(actor->'origin'->>'session_title', ''), 'Legion ')))
		from events where actor->>'kind' = 'session'`, mark).Scan(&actors, &unmarked); err != nil || actors == 0 || unmarked != 0 {
		t.Fatalf("of the %d events the marked seed wrote as a session, %d carry an origin without %s in its host, directory, tmux place or title (but a Legion title): %v",
			actors, unmarked, mark, err)
	}
	rows, err := database.Pool.Query(ctx, `select session_id from session_titles where strpos(title, $1) > 0 and session_id ~ '^[A-Za-z0-9_-]+$'
		order by session_id limit 3`, mark)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 3 {
		t.Fatalf("the marked fixture stores %d titles holding %s of sessions a route can name, want 3: %v", len(ids), mark, err)
	}
	ids = append(ids, "ses-marked-unreadable")
	accepts, quiet, refuses, unreadable := ids[0], ids[1], ids[2], ids[3]
	title := func(id string) string { return mark + " live " + id }
	sessions := map[string]copyStubSession{
		accepts:    {title: title(accepts), capabilities: []string{"steer", "btw", "aside"}},
		quiet:      {title: title(quiet), capabilities: []string{"btw"}},
		refuses:    {title: title(refuses), capabilities: []string{"steer"}, refusal: fmt.Sprintf("session %s (%s) does not advertise %s", refuses, title(refuses), "steer")},
		unreadable: {title: title(unreadable), capabilities: []string{"steer"}, refusal: fmt.Sprintf("session %s (%s) sent a delivery mode that cannot be read unambiguously", unreadable, title(unreadable))},
	}
	stub := newCopyListenerStub(t, sessions)
	token := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(token, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	handler, background := newCopyTestServerWith(t, database, func(input *dispatchapi.DepsInput) {
		input.EnvoyURL, input.EnvoyAccountTokenFile = stub.url, token
	})
	t.Run("write the deliveries", func(t *testing.T) {
		mentions := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			body, err := json.Marshal(map[string]string{"body": "A message to the session.", "target": "session:" + id, "delivery": "steer"})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+issue+"/messages", string(body))
			mentions = append(mentions, map[string]string{"target": "session:" + id})
		}
		body, err := json.Marshal(map[string]any{"body": "A comment that mentions the sessions.", "mentions": mentions, "delivery": "steer"})
		if err != nil {
			t.Fatal(err)
		}
		copyTestPost(t, handler, "/api/v1/issues/"+issue+"/comments", string(body))
		relayCopyIntents(t, ctx, database.Pool, background.RelayIntent)
		var agents json.RawMessage
		copyProtocolRead(t, handler, "/api/v1/agents", "alice", &agents)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		actor := model.Actor{Kind: "session", ID: accepts, Origin: &model.ActorOrigin{
			Host: mark, Machine: mark + "-box", Cwd: "/home/" + mark, Tmux: mark, Pane: mark, SessionTitle: title(accepts),
		}}
		if _, err := delivery.CreateSessionGroup(ctx, tx, mark+" crew", ids, actor); err != nil {
			t.Fatalf("make the group: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	stub.mu.Lock()
	unknown := slices.Clone(stub.unknown)
	stub.mu.Unlock()
	if len(unknown) > 0 {
		t.Errorf("the server called the listener at routes the stub does not serve: %v", unknown)
	}
	rows, err = database.Pool.Query(ctx, `
		select 'message ' || session_id, state || ' | ' || coalesce(error, '') || ' | ' from message_deliveries
		union all
		select 'comment ' || session_id, state || ' | ' || coalesce(error, '') || ' | ' || coalesce(resolve_error, '') from comment_deliveries`)
	if err != nil {
		t.Fatal(err)
	}
	delivered := map[string]string{}
	var attempt, outcome string
	if _, err := pgx.ForEachRow(rows, []any{&attempt, &outcome}, func() error {
		delivered[attempt] = outcome
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unadvertised := fmt.Sprintf("session %s (%s) does not advertise steer", quiet, title(quiet))
	want := map[string]string{
		"message " + accepts:    "sent |  | ",
		"message " + quiet:      "failed | " + unadvertised + " | ",
		"message " + refuses:    "failed | " + sessions[refuses].refusal + " | ",
		"message " + unreadable: "failed | " + sessions[unreadable].refusal + " | ",
		"comment " + accepts:    "sent |  | ",
		"comment " + quiet:      "failed | " + unadvertised + " | " + unadvertised,
		"comment " + refuses:    "failed | " + sessions[refuses].refusal + " | ",
		"comment " + unreadable: "failed | " + sessions[unreadable].refusal + " | ",
	}
	if !maps.Equal(delivered, want) {
		t.Errorf("the server's delivery attempts (state | error | resolve_error) are\n%v\nwant\n%v", delivered, want)
	}
	var titled, refused int
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where type = 'message.delivery' and strpos(payload->>'title', $1) > 0),
			count(*) filter (where type = 'comment.delivery' and strpos(payload->>'error', $1) > 0)
		from events`, mark).Scan(&titled, &refused); err != nil || titled == 0 || refused == 0 {
		t.Errorf("the server wrote %d message.delivery events whose title holds %s and %d comment.delivery events whose error does, want both: %v", titled, mark, refused, err)
	}
	before := copyMarkerRows(t, ctx, database.Pool, mark)
	for _, table := range []string{"public.events", "public.session_titles", "public.workflow_nodes", "public.workflow_tuples", "public.message_deliveries",
		"public.comment_deliveries", "public.delivery_intents", "public.delivery_session_groups", "public.route_roster"} {
		if before[table].rows == 0 {
			t.Errorf("the marked seed and the server's writes left no row of %s holding %s; the tables holding it: %v", table, mark, slices.Sorted(maps.Keys(before)))
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	after := copyMarkerRows(t, ctx, database.Pool, mark)
	var held int64
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		held += after[table].rows
		lines = append(lines, fmt.Sprintf("%s: %d rows, among them %s", table, after[table].rows, strings.Join(after[table].samples, " | ")))
	}
	if held > 0 {
		t.Errorf("the copy holds the session mark %s in %d rows:\n%s", mark, held, strings.Join(lines, "\n"))
	}
}
