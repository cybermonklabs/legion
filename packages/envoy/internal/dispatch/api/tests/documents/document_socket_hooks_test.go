//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func asStored(t *testing.T, actor model.Actor) model.Actor {
	t.Helper()
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode %+v: %v", actor, err)
	}
	var stored model.Actor
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return stored
}

func TestADocumentSocketAdmitsABrokerTokenAsItsSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil, withBrokerTokenServer)
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", apitest.BrokerTestProject, created.Code, created.Body.String())
	}
	for index, token := range []struct {
		name                 string
		title, first, second string
		answer               func(jkt string) ciphertoken.Introspection
	}{
		{"a token of the document's project", "Harbor buoy maintenance", "Buoys bob near the jetty.", "Lanterns glow at dusk.", apitest.LiveNamedToken},
		{"a token acting as its person", "Alpine trail markers", "Cairns guide hikers upward.", "Snowfields glare at noon.", apitest.PersonScopedTokenAnswer},
		{"a named token naming its person and no project", "Desert cactus census", "Saguaros store rainwater.", "Coyotes howl past midnight.",
			func(jkt string) ciphertoken.Introspection {
				answer := apitest.LiveNamedToken(jkt)
				answer.Projects = nil
				return answer
			}},
	} {
		t.Run(token.name, func(t *testing.T) {
			room := rig.IssueSpec(t, apitest.BrokerTestProject, token.title, token.first)
			caller := testserver.NewBrokerCaller(t)
			value := fmt.Sprintf("a-token-that-opens-its-own-document-%d", index)
			rig.Broker.Says(value, token.answer(caller.Jkt))

			edited := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/artifacts/"+room+"/edits", value, map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": token.first, "with": token.second}},
			}))
			if edited.Code != http.StatusOK {
				t.Fatalf("the API write with the token: status=%d body=%s", edited.Code, edited.Body.String())
			}
			apitest.WaitForArtifactVersion(t, rig.Tokens.Handler, room, 2)
			var encoded []byte
			if err := rig.Database.Pool.QueryRow(context.Background(), `
				select authors from artifact_versions where artifact_id = $1 and number = 2
			`, room).Scan(&encoded); err != nil {
				t.Fatalf("read the API write's version: %v", err)
			}
			var written []model.Actor
			if err := json.Unmarshal(encoded, &written); err != nil || len(written) != 1 {
				t.Fatalf("the API write's version lists the authors %s (%v), want its writer alone", encoded, err)
			}
			apitest.RequireSessionProven(t, "the API write's author", written[0], true)

			peer := rig.OpenDocument(t, room, false, testserver.PresentingAt(t, caller, room, value))
			if scope := apitest.TokenMessageScope(t, peer); scope != "readonly" {
				t.Fatalf("the token's socket is answered %q, want readonly: a token's connection writes nothing", scope)
			}
			registered := rig.Documents.ConnectedActors(room)
			if len(registered) != 1 {
				t.Fatalf("the room registered %+v, want the token's session alone", registered)
			}
			connection := asStored(t, registered[0])
			if !reflect.DeepEqual(connection, written[0]) {
				t.Fatalf("the room registered the socket as %+v, want the author %+v the API write with the same token recorded", connection, written[0])
			}
			encoded, _ = graphstore.ActingCredential(connection).(json.RawMessage)
			var credential struct {
				Author struct{ Kind, ID string } `json:"author"`
			}
			if err := json.Unmarshal(encoded, &credential); err != nil || credential.Author.Kind != "person" || credential.Author.ID != apitest.BrokerTestPerson {
				t.Fatalf("graphstore reads the socket's connection as %s (%v), want the token's person %s", encoded, err, apitest.BrokerTestPerson)
			}
		})
	}
}

func TestADocumentSocketTakesAPresentedTokenOverACookie(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil)
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)

	t.Run("a sound token beside the cookie of another person", func(t *testing.T) {
		const token = "a-sound-token-beside-a-cookie"
		rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
		peer := rig.OpenDocument(t, rig.ArtifactID, true, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
		if scope := apitest.TokenMessageScope(t, peer); scope != "readonly" {
			t.Fatalf("the socket is answered %q, want readonly: the token decides, and a token's connection writes nothing", scope)
		}
		registered := rig.Documents.ConnectedActors(rig.ArtifactID)
		if len(registered) != 1 {
			t.Fatalf("the room registered %+v, want one connection", registered)
		}
		apitest.RequireSessionProven(t, "the actor the room registered for the socket", registered[0], true)
		if registered[0].Owner == nil || *registered[0].Owner != apitest.BrokerTestPerson {
			t.Fatalf("the room registered the socket for the owner %v, want the token's person %s", registered[0].Owner, apitest.BrokerTestPerson)
		}
	})

	t.Run("a token the broker does not hold live beside a sound cookie", func(t *testing.T) {
		door := openedDoor(t, rig.Server, rig.ArtifactID, rig.Cookie)
		headers := door.Presenting(t, caller, "a-token-the-broker-never-issued")
		headers.Set("Cookie", rig.Cookie.Name+"="+rig.Cookie.Value)
		answer := door.knock(t, headers)
		if answer.opened {
			t.Fatalf("the socket opened (%d) on the cookie beside a token the broker does not hold live, want 401 BROKER_TOKEN_NOT_ACTIVE", answer.status)
		}
		var refusal apitest.RefusalAnswer
		if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE as JSON: the token decides", answer.status, strings.TrimSpace(answer.body))
		}
	})
}
