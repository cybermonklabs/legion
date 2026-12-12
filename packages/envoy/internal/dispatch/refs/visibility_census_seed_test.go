package refs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func init() { refs.SeedStoreThroughItsWriters = seedStoreThroughItsWriters }

// seedStoreThroughItsWriters writes the rows that address the people and agents of a running
// deployment - a comment a person wrote, a comment a session wrote and an issue routed to a
// role - and then runs the writer that states the store from such rows, graphcensus's backfill:
// the person, the session, the role and the role's page are each a node that writer makes from
// one of those rows, as it makes them for a database written before the store existed. It then
// sends a message to that session through the API's own handler, whose request writes the
// message's delivery attempt and the attempt's node, as a running deployment's does
// (sendTargetedMessage). Then it writes what a person reasoning about that issue writes
// (seedReasoning) and one run of the command bar that person asked (seedRun). No kind is named
// here; which kinds the store then holds is what the census reads from graph_nodes.
func seedStoreThroughItsWriters(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CENSUS', 'Census project', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank, route)
		 values ('CENSUS-1', 'CENSUS', 1, 'Census issue', '{"kind":"user","id":"alice"}', 'U', 'role:census-role')`,
		`insert into comments (issue_key, author, body)
		 values ('CENSUS-1', '{"kind":"user","id":"alice"}', 'A person''s remark.')`,
		`insert into comments (issue_key, author, body)
		 values ('CENSUS-1', '{"kind":"session","id":"census-session"}', 'A session''s remark.')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the rows that address people and agents: %v", err)
		}
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("state the store from those rows through its backfill: %v", err)
	}
	sendTargetedMessage(t, database, "CENSUS-1", "census-session")
	seedReasoning(t, ctx, database)
	seedRun(t, ctx, database)
}

// sendTargetedMessage posts one issue message to session as alice through the API's own route,
// POST /api/v1/issues/{key}/messages, on a server whose stand-in Envoy listener knows that session
// and takes every send to it: the request stores the message and its first delivery attempt, and
// the send that follows settles that attempt sent, which is the path a running deployment's
// delivery takes. The attempt is what the census needs a row of.
func sendTargetedMessage(t *testing.T, database *store.Store, key, session string) {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+session:
			_, _ = w.Write([]byte(`{"session_id":"` + session + `","title":"census","capabilities":["steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"census-envelope","recipient":"` + session + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session"}`))
		}
	}))
	t.Cleanup(listener.Close)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	people := store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(context.Background(), "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	accountTokenFile := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(accountTokenFile, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store:                 database,
		Identity:              identity.HeaderIdentity{People: people},
		ServerURL:             "https://dispatch.example",
		EnvoyURL:              listener.URL,
		EnvoyAccountTokenFile: accountTokenFile,
		Docs:                  documents,
		Events:                broker,
	})
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// t.Context, the server's lifetime, is cancelled before cleanups run, so Wait returns once
	// the work the server started has ended, before the database closes under it.
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	body, err := json.Marshal(map[string]any{"body": "A message to the census session.", "target": "session:" + session, "delivery": "steer"})
	if err != nil {
		t.Fatalf("encode the message: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+key+"/messages", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/issues/%s/messages: status=%d body=%s, want %d", key, response.Code, response.Body.String(), http.StatusCreated)
	}
	var state string
	if err := database.Pool.QueryRow(context.Background(), `
		select d.state from message_deliveries d join messages m on m.id = d.message_id
		where m.issue_key = $1 and d.node_kind is not null
	`, key).Scan(&state); err != nil {
		t.Fatalf("read the message's delivery attempt: %v", err)
	}
	if state != "sent" {
		t.Fatalf("the message's delivery attempt is %s, want sent: the stand-in listener takes every send to %s", state, session)
	}
}

// seedRun records one run of the command bar alice asked, as a going_requests row, and states it
// in the store through the writer that states a run from its row (graphstore.WriteRun): the
// interaction node, its words and its authored_by, in the shape the going POST writes them, since
// both write graphstore.InteractionFacts through graphstore.Write. The POST's own writer is a
// method of api's server, which imports this package, so this external test package takes the
// store write it wraps, from the row as a release before this one leaves it.
func seedRun(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into going_requests (author, project, words, ends_at)
		values ('{"kind":"user","id":"alice"}', 'CENSUS', 'What did the census ask?', now() + interval '30 seconds')
		returning id::text
	`).Scan(&id); err != nil {
		t.Fatalf("record a run of the command bar: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		written, err := graphstore.WriteRun(ctx, tx, id)
		if err == nil && !written.Held {
			err = fmt.Errorf("the record holds no run %s", id)
		}
		return err
	}); err != nil {
		t.Fatalf("state the run in the store through its writer: %v", err)
	}
}

// seedReasoning writes, under the census issue, a pre-mortem lens with one finding and one risk,
// and a constraint, as the reasoning write of api states them (writeReasoningNodes): each node
// through the store's own writer (graphstore.Write), with its part_of tuple to what it stands
// under, the lens's has_kind and the finding's text, in one transaction. That write is api's,
// which imports this package, so this external test package states the same nodes and tuples
// through the store write it wraps.
func seedReasoning(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	const (
		lens       = "ce050000-1e45-4000-8000-000000000001"
		risk       = "ce050000-1e45-4000-8000-000000000002"
		constraint = "ce050000-1e45-4000-8000-000000000003"
		resultLens = "ce050000-1e45-4000-8000-000000000004"
		result     = "ce050000-1e45-4000-8000-000000000005"
		issue      = "CENSUS-1"
	)
	finding := graphstore.KindLens + "/" + lens + "#census-finding"
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	node := func(kind, id string) graphstore.Node {
		return graphstore.Node{
			Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			Project: "CENSUS", MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent,
		}
	}
	tuple := func(fromKind, fromID, kind, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: fromKind, FromID: fromID, Kind: kind, ToKind: toKind, ToID: toID,
			At: at, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	nodes := []graphstore.Node{
		node(graphstore.KindConstraint, constraint),
		node(graphstore.KindLens, lens),
		node(graphstore.KindLens, resultLens),
		node(graphstore.KindRisk, risk),
		node(refs.BlockNodeKind, finding),
	}
	nodes[0].Attributes = graphstore.ConstraintAttributes{Standard: "The census standard."}
	nodes[3].Attributes = graphstore.RiskAttributes{Heading: "The census risk."}
	tuples := []graphstore.Tuple{
		tuple(graphstore.KindLens, lens, graphstore.TuplePartOf, graphstore.KindIssue, issue),
		tuple(graphstore.KindLens, lens, graphstore.TupleHasKind, graphstore.KindLensKind, graphstore.LensKindPreMortem),
		tuple(refs.BlockNodeKind, finding, graphstore.TuplePartOf, graphstore.KindLens, lens),
		tuple(refs.BlockNodeKind, finding, graphstore.AttributeText, graphstore.KindValue, "The census finding."),
		tuple(graphstore.KindRisk, risk, graphstore.TuplePartOf, graphstore.KindLens, lens),
		tuple(graphstore.KindConstraint, constraint, graphstore.TuplePartOf, graphstore.KindIssue, issue),
		tuple(graphstore.KindLens, resultLens, graphstore.TuplePartOf, refs.ResultNodeKind, result),
		tuple(graphstore.KindLens, resultLens, graphstore.TupleHasKind, graphstore.KindLensKind, "botec"),
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		t.Fatalf("write a lens, its finding, its risk and a constraint through the store's writer: %v", err)
	}
}
