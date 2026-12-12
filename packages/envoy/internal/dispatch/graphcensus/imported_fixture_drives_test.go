package graphcensus_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// fixtureMessageDrives is the drive of the one site of the register that only a server with its
// test hooks on mounts, the fixture import of a historical issue message (api's
// writeFixtureMessage). The writers rig mounts no hook, so the drive runs on a server of its own
// over a database of its own, with both switches on, as a runtime that serves truthful copies runs:
// the hook mounted (Deps.TestHooksEnabled) and the document service carrying its test hooks. The
// import writes the message's node in its issue's project and appends no event, so what the node
// write states carries the sentinel.
func fixtureMessageDrives(t *testing.T) []graphcensus.StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	people := store.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(context.Background(), "alice"); err != nil {
		t.Fatalf("record alice: %v", err)
	}
	caller := identity.HeaderIdentity{People: people}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Identity: caller, Origins: text.NewOrigins(writersServerURL),
		Settle: time.Hour, TestHooks: true,
	})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the hooked document service: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: caller, ServerURL: writersServerURL, Clock: clocktest.Held(),
		Docs: documents, Events: broker, TestHooksEnabled: true,
	})
	if err != nil {
		t.Fatalf("build the hooked API's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// As the writers rig's: t.Context ends before the cleanups run, so Wait returns once what the
	// server started has ended, before the database closes under it.
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	hooked := &writersRig{database: database, documents: documents, handler: mux}
	const (
		source, copied       = "4b0c9f52-7e1d-4c47-9a35-3f1e0d6a2b81", "a7e5d3c1-2b4f-4a69-8c0e-6f9d1b3e5a72"
		askSource, askCopied = "6c1d8e43-9a2f-4b58-8c14-2e3f4a5b6c7d", "b8f6e4d2-3c5a-4b70-9d1f-7a8e2c4f6b83"
	)
	const (
		body     = "A message another Dispatch sent, copied as its record."
		question = "A standalone question another Dispatch opened, copied as its record."
	)
	digest := sha256.Sum256([]byte(body))
	askDigest := sha256.Sum256([]byte(question))
	var issue string
	answer := "Recorded answer."
	answerDigest := sha256.Sum256([]byte(answer))
	return []graphcensus.StoreDrive{{
		Name: "api/fixture_message_import.go#writeFixtureMessage", Database: database,
		Sites: []string{"api/fixture_message_import.go#writeFixtureMessage"},
		Ready: func(t *testing.T) {
			hooked.request(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "HOOK", "name": "Hooked"}, "alice", http.StatusCreated)
			issue = decoded[struct {
				Key string `json:"key"`
			}](t, hooked.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "HOOK", "title": "A copy's historical messages", "spec": "# Spec\n\nA copy.\n",
			}, "alice", http.StatusCreated)).Key
		},
		Drive: func(t *testing.T) {
			hooked.request(t, http.MethodPost, "/api/v1/messages/_test/import", map[string]any{
				"issue": issue,
				"message": map[string]any{
					"source_id": source, "id": copied, "author": map[string]any{"kind": "user", "id": "alice"},
					"created_at": "2026-03-04T09:30:00.123456Z", "source_body": body, "source_sha256": hex.EncodeToString(digest[:]),
				},
				"ids": []map[string]any{{"kind": "message", "source": source, "target": copied}},
			}, "alice", http.StatusCreated)
		},
		// The message's visibility, state and project, at the sentinel, which the term message
		// counts as it counts an ordinary message's.
		Counts: objectNodeCounted(graphstore.KindMessage),
	}, {
		Name: "api/fixture_ask_import.go#writeFixtureAsk", Database: database,
		Sites: []string{"api/asks.go#queueNewAsk", "api/fixture_ask_import.go#writeFixtureAsk"},
		Drive: func(t *testing.T) {
			hooked.request(t, http.MethodPost, "/api/v1/asks/_test/import", map[string]any{
				"issue": issue,
				"ask": map[string]any{
					"source_id": askSource, "id": askCopied, "kind": "question",
					"author":     map[string]any{"kind": "session", "id": "ses_fixture_asker"},
					"created_at": "2026-03-04T09:31:00.123456Z", "source_question": question,
					"source_sha256": hex.EncodeToString(askDigest[:]), "state": "answered",
					"answer": map[string]any{"user": "alice", "source_text": answer,
						"source_sha256": hex.EncodeToString(answerDigest[:]), "at": "2026-03-04T09:31:01.123456Z"},
				},
				"ids": []map[string]any{{"kind": "ask", "source": askSource, "target": askCopied}},
			}, "alice", http.StatusCreated)
		},
		// Creation's visibility, state, project, author and follow, plus the recorded decision and
		// the answering person's node, whose state and visibility the person term counts.
		Counts: merged(sessionNodeCounted, personNodeCounted, objectNodeCounted(graphstore.KindAsk), askAuthorCounted, followCounted, answerCounted),
	}}
}
