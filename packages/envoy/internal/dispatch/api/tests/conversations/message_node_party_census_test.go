//go:build testhooks

package conversations_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

func TestMessageNodesKeepThreadAddressesSeparateFromContentParties(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	testserver.SeedMember(t, database, deps, "alice", "restricted", "")
	testserver.SeedMember(t, database, deps, "bob", "restricted", "")
	testserver.SeedMember(t, database, deps, "dave", "full", "")
	const sender = "census-origin"
	const recipient = "census-recipient"
	apitest.SeedExec(t, database, "sessions with no person", `insert into agent_sessions (id, person) values ($1, null), ($2, null)`, sender, recipient)

	requireCensus := func(q store.Queryer, rows, differs int64) {
		t.Helper()
		reports, err := graphcensus.ProjectCensus(t.Context(), q)
		if err != nil {
			t.Fatalf("read the message project census: %v", err)
		}
		want := graphcensus.ProjectKindReport{Kind: graphstore.KindMessage, Rows: rows, Differs: differs}
		for _, report := range reports {
			if report.Kind == graphstore.KindMessage {
				if report != want {
					t.Fatalf("message project census = %+v, want %+v", report, want)
				}
				return
			}
		}
		t.Fatal("the project census returned no message report")
	}

	target := "session:" + recipient
	deps.Store = served.Deps.Store
	ctx := store.WithSystemWork(poolguard.WithTransactionTracking(t.Context()))
	sessionRoot, _, err := testserver.DirectServer(deps).CreateStoredMessage(ctx, "", nil,
		core.CreateMessageInput{Body: "Words sent between two sessions with no person.", Target: &target}, "btw", false,
		model.Actor{Kind: "session", ID: sender})
	if err != nil {
		t.Fatalf("send a direct message from a session with no person: %v", err)
	}
	requireCensus(database.Pool, 1, 0)

	const personWords = "A person's direct words keep their recorded person party."
	personRoot := testserver.CreatedID(t, apitest.PostAgentMessage(t, handler, recipient, map[string]any{
		"body": personWords, "delivery": "btw",
	}, "alice"))
	requireCensus(database.Pool, 2, 0)

	const replyWords = "The session's reply keeps the root's semantic addresses."
	reply := testserver.CreatedID(t, apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/messages/"+personRoot+"/reply", map[string]any{
		"actor": model.Actor{Kind: "session", ID: recipient}, "attempt": 1, "body": replyWords,
	}, "agent-token"))
	requireCensus(database.Pool, 3, 0)

	for _, row := range []struct {
		name, id, owner, words string
		parties, addresses     []string
		readers                []string
	}{
		{
			name: "session root", id: sessionRoot.ID, owner: "session:" + sender, words: sessionRoot.Body,
			parties: []string{}, addresses: []string{"session:census-origin", "session:census-recipient"},
			readers: []string{"dave"},
		},
		{
			name: "person root", id: personRoot, owner: "person:alice", words: personWords,
			parties: []string{"person:alice"}, addresses: []string{"person:alice", "session:census-recipient"},
			readers: []string{"dave", "alice"},
		},
		{
			name: "session reply", id: reply, owner: "session:" + recipient, words: replyWords,
			parties: []string{"person:alice"}, addresses: []string{"person:alice", "session:census-recipient"},
			readers: []string{"dave", "alice"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var project, nodeProject *string
			var owner string
			var parties, addresses, clauseParties []string
			if err := database.Pool.QueryRow(t.Context(), `
				select m.project_key, m.owner, m.parties, n.project_key, n.parties,
				       `+access.MessagePartiesSQL("m.id::text")+`
				from messages m join graph_nodes n on n.kind = 'message' and n.id = m.id::text
				where m.id = $1
			`, row.id).Scan(&project, &owner, &parties, &nodeProject, &addresses, &clauseParties); err != nil {
				t.Fatalf("read the message's content parties and semantic node addresses: %v", err)
			}
			if project != nil || nodeProject != nil || owner != row.owner {
				t.Fatalf("projects=%v/%v owner=%q, want no project and owner %q", project, nodeProject, owner, row.owner)
			}
			if parties == nil || clauseParties == nil || !slices.Equal(parties, row.parties) ||
				!slices.Equal(clauseParties, row.parties) {
				t.Fatalf("message parties=%v, access clause parties=%v; want %v", parties, clauseParties, row.parties)
			}
			if !slices.Equal(addresses, row.addresses) {
				t.Fatalf("message node addresses=%v, want the thread root's %v", addresses, row.addresses)
			}
			for _, version := range []string{"v1", "v2"} {
				for _, reader := range row.readers {
					read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/messages/"+row.id, nil, reader)
					apitest.RequireTaken(t, reader+" reads "+row.name+" through "+version, read, http.StatusOK)
					if !strings.Contains(read.Body.String(), row.words) {
						t.Fatalf("%s's %s read lacks the stored words: %s", reader, version, read.Body)
					}
				}
			}
		})
	}

	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + personRoot[:18] + "?session=" + recipient
		writer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, "the recorded writer resolves the short message id", writer, http.StatusOK)
		if !strings.Contains(writer.Body.String(), personWords) {
			t.Fatalf("the writer's prefix read lacks their words: %s", writer.Body)
		}
		hidden := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
		apitest.RequireTaken(t, "an unrelated limited person naming the semantic session cannot resolve the message", hidden, http.StatusNotFound)
		if strings.Contains(hidden.Body.String(), personWords) || strings.Contains(hidden.Body.String(), replyWords) {
			t.Fatalf("the prefix read exposed another person's direct words: %s", hidden.Body)
		}
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	changed, err := tx.Exec(t.Context(), `
		update graph_nodes n set parties = m.parties
		from messages m where n.kind = 'message' and n.id = m.id::text and m.id = $1
	`, personRoot)
	if err != nil {
		t.Fatalf("replace one node's semantic addresses with its content person parties: %v", err)
	}
	if changed.RowsAffected() != 1 {
		t.Fatalf("the census control changed %d nodes, want one", changed.RowsAffected())
	}
	requireCensus(tx, 3, 1)
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireCensus(database.Pool, 3, 0)
}
