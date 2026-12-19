package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Importing api here admits its real lens/risk kinds without changing the root
// graphstore test binary's deliberately closed author-only registry.
func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

var reasoningWriterSites = []string{
	"api/reasoning_write.go#writeReasoningNodes",
	"api/reasoning_write.go#writeReasoningPointer",
	"api/reasoning_write.go#writeNodeState",
	"api/going.go#recordGoingRequest",
	"api/issue_patch.go#writeIssueAttempt",
	"api/asks.go#writeAskEdit",
	"api/comment_actions.go#editCommentAs",
	"api/comment_delete.go#deleteCommentAs",
	"api/message_corrections.go#editMessageAs",
	"api/message_corrections.go#deleteMessageAs",
	"api/artifact_removal.go#removeArtifactAttempt",
	"graphcensus/backfill.go#writeEndedPreventions",
	"graphcensus/orphans.go#StateStaleLensesGone",
	"graphstore/lens_catalogue.go#AddLensKind",
}

// Each named row executes the real writer, not a source inventory or a substitute
// transaction. The root package separately checks the partition between reasoning,
// state and run-only sites and prior-node-lock sites.
func TestEveryReasoningStateAndRunWriterHasATransactionPlan(t *testing.T) {
	t.Parallel()
	for _, site := range append([]string{"WriteState"}, reasoningWriterSites...) {
		t.Run(site, func(t *testing.T) {
			rig := newPlanRig(t)
			drive, extra := rig.writer(t, site)
			rig.trace.Begin()
			drive()
			lockstep.RequireTransactionPlan(t, rig.database, rig.trace, site, extra...)
		})
	}
}

type planRig struct {
	database *store.Store
	traced   *store.Store
	trace    *lockstep.PlanTrace
	handler  http.Handler
	call     http.Handler
	issue    string
}

func newPlanRig(t *testing.T) *planRig {
	t.Helper()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("plan-test-key"), nil)
	caller := identity.HeaderIdentity{People: people}
	broker := events.NewBroker()
	clock := clocktest.Held()
	const origin = "https://dispatch.acme.invalid"
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins(origin), Clock: clock})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down documents: %v", err)
		}
	})
	// The going route answers each request in a run it detaches (startGoingRun), which with no
	// answerer stores its no-model frame in a graph transaction of its own on the same traced
	// store, while the request's plan is read: an answerer that stores no frame keeps the run's
	// writes out of the request's trace.
	deps, err := api.NewDeps(api.DepsInput{Store: database, Identity: caller, Docs: documents, Events: broker, ServerURL: origin, Clock: clock, Answerer: framelessAnswerer{}})
	if err != nil {
		t.Fatal(err)
	}
	rig := &planRig{database: database, trace: new(lockstep.PlanTrace)}
	mount := func(deps api.Deps) http.Handler {
		mux := http.NewServeMux()
		t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
		return mux
	}
	rig.handler = mount(deps)
	rig.traced = storetest.SingleConnection(t, storetest.TracedStore(t, database, rig.trace))
	deps.Store = rig.traced
	rig.call = mount(deps)
	rig.request(t, rig.handler, "", http.MethodPost, "/api/v1/projects", map[string]any{"key": "ACME", "name": "ACME"}, "alice", http.StatusCreated)
	created := decode[struct{ Key string }](t, rig.request(t, rig.handler, "", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "ACME", "title": "Reasoning transaction plans", "spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is declared.\n:::\n",
	}, "alice", http.StatusCreated))
	rig.issue = created.Key
	return rig
}

// framelessAnswerer answers a going request with no frame, so its run stores nothing.
type framelessAnswerer struct{}

func (framelessAnswerer) Run(context.Context, going.Request, func(going.Event) error) error {
	return nil
}

func (r *planRig) request(t *testing.T, handler http.Handler, run, method, path string, body any, login string, want int) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	if run != "" {
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s = %d %s; want %d", method, path, response.Code, response.Body.String(), want)
	}
	return response.Body.Bytes()
}

func decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return value
}

type addressed struct{ ID, Address string }

func (r *planRig) lens(t *testing.T, on string) addressed {
	t.Helper()
	return decode[addressed](t, r.request(t, r.handler, "", http.MethodPost, "/api/v1/issues/"+r.issue+"/lenses",
		map[string]any{"on": on, "kind": graphstore.LensKindPreMortem}, "alice", http.StatusCreated))
}

func (r *planRig) risk(t *testing.T, lens addressed, hidden bool) addressed {
	t.Helper()
	input := map[string]any{"lens": lens.Address, "heading": "A declared risk", "early_warning": "A warning", "prevention": "A prevention"}
	login := "alice"
	if hidden {
		input["visibility"] = "author"
		login = "bob"
	}
	return decode[addressed](t, r.request(t, r.handler, "", http.MethodPost, "/api/v1/issues/"+r.issue+"/risks", input, login, http.StatusCreated))
}

func (r *planRig) document(t *testing.T, name, content string) model.Artifact {
	t.Helper()
	input := map[string]any{"name": name}
	if content != "" {
		input["content"] = content
	}
	return decode[struct{ Artifact model.Artifact }](t, r.request(t, r.handler, "", http.MethodPost,
		"/api/v1/issues/"+r.issue+"/artifacts", input, "alice", http.StatusCreated)).Artifact
}

// removeAsTheReleaseBefore removes the untouched document as the release before this one
// removes it: its rows go, and nothing states its node, a lens on it or what stands under that
// lens gone, so each such lens is stale (refs.StaleSQL). One transaction takes the issue's owner
// lock and then the document's room lock (docs.LockDocumentRoom), the order a removal takes them
// in, so no durable write of the document lands between its deletes. It deletes the rows of the
// four keys to artifacts(id) that carry no cascade and that an untouched document can hold, its
// first version and the seed of its live text among them, and last the artifact row, whose
// delete takes the rows of every key that cascades.
func (r *planRig) removeAsTheReleaseBefore(t *testing.T, document model.Artifact) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, r.database.Pool, func(tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(r.issue)); err != nil {
			return err
		}
		if err := docs.LockDocumentRoom(ctx, tx, document.ID); err != nil {
			return err
		}
		for _, statement := range []string{
			`delete from artifact_versions where artifact_id = $1::uuid`,
			`delete from doc_updates where artifact_id = $1::uuid`,
			`delete from doc_snapshots where artifact_id = $1::uuid`,
			`delete from doc_checkpoints where artifact_id = $1::uuid`,
			`delete from artifacts where id = $1::uuid`,
		} {
			if _, err := tx.Exec(ctx, statement, document.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("remove the document %s as the release before does: %v", document.ID, err)
	}
}

// A real stored run, without starting an answer goroutine whose frame belongs to
// a prior-node-lock site rather than to the writer this observation isolates.
func (r *planRig) run(t *testing.T) string {
	t.Helper()
	id := uuid.NewString()
	at := time.Now().UTC()
	who := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(context.Background(), r.database.Pool, func(tx pgx.Tx) error {
		nodes, tuples := graphstore.InteractionFacts(graphstore.Interaction{ID: id, Author: who, Project: "ACME", Words: "Restate this object", At: at, EndsAt: at.Add(time.Hour)})
		if err := graphstore.Write(context.Background(), tx, nodes, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), `insert into going_requests (id, author, project, words, created_at, ends_at)
			values ($1::uuid, '{"kind":"user","id":"alice"}', 'ACME', 'Restate this object', $2, $3)`, id, at, at.Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (r *planRig) writer(t *testing.T, site string) (func(), []store.GraphNode) {
	t.Helper()
	ctx := context.Background()
	post := func(path string, input any, want int) func() {
		return func() {
			r.request(t, r.call, "", http.MethodPost, "/api/v1/issues/"+r.issue+path, input, "alice", want)
		}
	}
	switch site {
	case "api/reasoning_write.go#writeReasoningNodes":
		return post("/lenses", map[string]any{"on": "dispatch://" + r.issue + "/spec", "kind": "trade-off", "findings": []string{"A finding whose node must be planned"}}, http.StatusCreated), nil
	case "api/reasoning_write.go#writeReasoningPointer", "graphcensus/backfill.go#writeEndedPreventions":
		lens := r.lens(t, "dispatch://"+r.issue+"/spec")
		risk := r.risk(t, lens, false)
		document := r.document(t, "verification.md", ":::check{#k1 serves=\""+refs.BlockRef("dispatch://"+r.issue+"/spec", "r1")+"\" surface=\"cli\" run=\"acme-check\"}\nA prevention check.\n:::\n")
		check := refs.BlockRef("dispatch://"+r.issue+"/artifact/"+document.Slug, "k1")
		pointer := map[string]any{"kind": graphstore.TuplePreventedBy, "action": "append", "to": check}
		path := "/api/v1/issues/" + r.issue + "/nodes/" + url.PathEscape(risk.Address) + "/pointers"
		extra := []store.GraphNode{{Kind: graphstore.KindRisk, ID: risk.ID}}
		if site == "api/reasoning_write.go#writeReasoningPointer" {
			return func() { r.request(t, r.call, "", http.MethodPost, path, pointer, "alice", http.StatusOK) }, extra
		}
		r.request(t, r.handler, "", http.MethodPost, path, pointer, "alice", http.StatusOK)
		// Bring the existing public backfill to a no-work baseline, then leave
		// precisely the old-release retirement this pass repairs.
		if _, err := graphcensus.Backfill(ctx, r.database, io.Discard); err != nil {
			t.Fatal(err)
		}
		if _, err := r.database.Pool.Exec(ctx, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, document.ID); err != nil {
			t.Fatal(err)
		}
		return func() {
			if _, err := graphcensus.Backfill(ctx, r.traced, io.Discard); err != nil {
				t.Fatal(err)
			}
			ends, err := graphstore.CurrentOut(ctx, r.database.Pool, graphstore.KindRisk, risk.ID, []string{graphstore.TuplePreventedBy})
			if err != nil || len(ends) != 0 {
				t.Fatalf("prevention cleanup left %v (%v)", ends, err)
			}
		}, extra
	case "WriteState", "api/reasoning_write.go#writeNodeState", "graphcensus/orphans.go#StateStaleLensesGone", "api/artifact_removal.go#removeArtifactAttempt":
		document := r.document(t, "untouched.md", "")
		lens := r.lens(t, "dispatch://"+r.issue+"/artifact/"+document.Slug)
		risk := r.risk(t, lens, true)
		extra := []store.GraphNode{{Kind: graphstore.KindLens, ID: lens.ID}, {Kind: graphstore.KindRisk, ID: risk.ID}}
		var drive func()
		switch site {
		case "WriteState":
			root, found, err := graphstore.ReadAnyNode(ctx, r.database.Pool, graphstore.KindLens, lens.ID)
			if err != nil || !found {
				t.Fatalf("read the state root: found=%t %v", found, err)
			}
			drive = func() {
				if err := pgx.BeginFunc(ctx, r.traced.Pool, func(tx pgx.Tx) error {
					if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(model.Actor{Kind: "user", ID: "alice"})); err != nil {
						return err
					}
					_, err := graphstore.WriteState(ctx, tx, []graphstore.Node{root}, graphstore.StateGone, time.Now().UTC(), model.Actor{Kind: "user", ID: "alice"})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
		case "api/reasoning_write.go#writeNodeState":
			drive = post("/nodes/"+url.PathEscape(lens.Address)+"/state", map[string]any{"state": graphstore.StateGone}, http.StatusOK)
		case "graphcensus/orphans.go#StateStaleLensesGone":
			r.removeAsTheReleaseBefore(t, document)
			drive = func() {
				if count, err := graphcensus.StateStaleLensesGone(ctx, r.traced); err != nil || count != 2 {
					t.Fatalf("stale-lens cascade = %d (%v); want two nodes", count, err)
				}
			}
		case "api/artifact_removal.go#removeArtifactAttempt":
			drive = func() {
				r.request(t, r.call, "", http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice", http.StatusNoContent)
			}
		}
		return func() {
			drive()
			for _, node := range extra {
				var state string
				if err := r.database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`, node.Kind, node.ID).Scan(&state); err != nil || state != graphstore.StateGone {
					t.Fatalf("cascade left %s/%s at %q (%v)", node.Kind, node.ID, state, err)
				}
			}
		}, extra
	case "graphstore/lens_catalogue.go#AddLensKind":
		return func() {
			if err := pgx.BeginFunc(ctx, r.traced.Pool, func(tx pgx.Tx) error {
				_, err := graphstore.AddLensKind(ctx, tx, graphstore.LensKind{ID: "acme-plan", Words: "ACME reasoning", Source: "ACME source", Reference: "ACME reference"}, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, nil
	case "api/going.go#recordGoingRequest":
		return func() {
			r.request(t, r.call, "", http.MethodPost, "/api/v1/going/requests", map[string]any{"project": "ACME", "words": "Which nodes did this request plan?"}, "alice", http.StatusCreated)
		}, nil
	case "api/issue_patch.go#writeIssueAttempt", "api/asks.go#writeAskEdit", "api/comment_actions.go#editCommentAs", "api/comment_delete.go#deleteCommentAs", "api/message_corrections.go#editMessageAs", "api/message_corrections.go#deleteMessageAs":
		run := r.run(t)
		method, path, kind, id := http.MethodPatch, "/api/v1/issues/"+r.issue, graphstore.KindIssue, r.issue
		var input any = map[string]any{"labels": []string{"declared"}}
		switch site {
		case "api/asks.go#writeAskEdit":
			kind = graphstore.KindAsk
			id = decode[struct{ ID string }](t, r.request(t, r.handler, "", http.MethodPost, "/api/v1/issues/"+r.issue+"/asks", map[string]any{"question": "Which object changes?"}, "alice", http.StatusCreated)).ID
			path, input = "/api/v1/asks/"+id, map[string]any{"question": "Which object does this run change?"}
		case "api/comment_actions.go#editCommentAs", "api/comment_delete.go#deleteCommentAs":
			kind = graphstore.KindComment
			id = decode[struct{ ID string }](t, r.request(t, r.handler, "", http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{"body": "Original comment."}, "alice", http.StatusCreated)).ID
			path, input = "/api/v1/comments/"+id, map[string]any{"body": "Changed comment."}
			if site == "api/comment_delete.go#deleteCommentAs" {
				method, input = http.MethodDelete, nil
			}
		case "api/message_corrections.go#editMessageAs", "api/message_corrections.go#deleteMessageAs":
			kind = graphstore.KindMessage
			id = decode[struct{ ID string }](t, r.request(t, r.handler, "", http.MethodPost, "/api/v1/issues/"+r.issue+"/messages", map[string]any{"body": "Original message."}, "alice", http.StatusCreated)).ID
			path, input = "/api/v1/messages/"+id, map[string]any{"body": "Changed message."}
			if site == "api/message_corrections.go#deleteMessageAs" {
				method, input = http.MethodDelete, nil
			}
		}
		return func() {
			r.request(t, r.call, run, method, path, input, "alice", http.StatusOK)
			var marks int
			if err := r.database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = 'changed_by_run' and to_id = $3 and source_event > 0`, kind, id, run).Scan(&marks); err != nil || marks != 1 {
				t.Fatalf("run-only restatement wrote %d caused marks (%v); want one", marks, err)
			}
		}, []store.GraphNode{{Kind: kind, ID: id}, {Kind: graphstore.KindInteraction, ID: run}}
	default:
		t.Fatalf("no behavioral driver for %s", site)
		return nil, nil
	}
}
