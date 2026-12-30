//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pendingAuthorsOf(t *testing.T, database *store.Store, room string) []model.Actor {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select actor from doc_pending_authors where artifact_id = $1 order by written_through
	`, room)
	if err != nil {
		t.Fatalf("read the pending authors of %s: %v", room, err)
	}
	encoded, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the pending authors of %s: %v", room, err)
	}
	authors := make([]model.Actor, 0, len(encoded))
	for _, actor := range encoded {
		var author model.Actor
		if err := json.Unmarshal(actor, &author); err != nil {
			t.Fatalf("decode a pending author of %s: %v", room, err)
		}
		authors = append(authors, author)
	}
	return authors
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestADocumentSocketsAccessLogNamesItsTokenCaller(t *testing.T) {
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil)
	rig.CreateSpec(t)
	logged := apitest.CaptureLog(t)
	caller := testserver.NewBrokerCaller(t)
	path := "/ws/doc/" + rig.ArtifactID
	socketLines := func(t *testing.T) []string {
		t.Helper()
		var lines []string
		for _, line := range apitest.AccessLines(t, logged) {
			if accesslogtest.Field(line, "path") == path {
				lines = append(lines, line)
			}
		}
		return lines
	}
	for index, token := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		writer string
	}{
		{"a token that names a person", apitest.LiveNamedToken, apitest.BrokerTestPerson},
		{"a service's token", apitest.ServiceOnlyToken, "service:" + apitest.BrokerTestService},
		{"an account entry's token naming no person", apitest.PersonlessAccountToken, "service:" + apitest.BrokerTestAccount},
	} {
		t.Run(token.name, func(t *testing.T) {
			value := fmt.Sprintf("a-token-the-access-log-names-%d", index)
			rig.Broker.Says(value, token.answer(caller.Jkt))
			before := len(socketLines(t))
			peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, value))
			peer.CloseAndWait(t)
			lines := socketLines(t)
			if len(lines) != before+1 {
				t.Fatalf("the socket's request wrote %d access-log lines, want one:\n%s", len(lines)-before, strings.Join(lines[before:], "\n"))
			}
			line := lines[before]
			apitest.Carries(t, line, "caller_kind=session", "caller="+apitest.BrokerTestSession, "credential=broker-token:"+token.writer)
		})
	}
}

// A nonblank bearer decides the upgrade without reading a cookie beside it. A personal
// token is looked up once and keeps its own write or read-only authority. The socket rejects
// the shared bearer and service-account token without asking the service account's verifier.
func TestADocumentSocketResolvesOnlyItsSupportedBearer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	rig.CreateSpec(t)
	writer := apitest.MintPersonalToken(t, rig.Tokens.Handler, apitest.BrokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := apitest.MintPersonalToken(t, rig.Tokens.Handler, apitest.BrokerTestPerson, "read-only socket", []string{model.ScopeRead, model.ScopePerson}).Token
	serviceAccount := rig.ServiceTokens.MintMethod(t, apitest.ServiceTokenAudience)
	door := openedDoor(t, rig.Server, rig.ArtifactID, rig.Cookie)
	header := func(token string) http.Header {
		return http.Header{"Cookie": {rig.Cookie.Name + "=" + rig.Cookie.Value}, "Authorization": {"Bearer " + token}}
	}
	lookups := rig.Logins.Looked.Load()
	for _, token := range []string{"agent-token", serviceAccount} {
		answer := door.knock(t, header(token))
		if answer.opened || answer.status != http.StatusUnauthorized || apitest.RefusalCode([]byte(answer.body)) != "DOC_SOCKET_CREDENTIAL_REFUSED" {
			t.Fatalf("unsupported bearer with a cookie answered %d %s, want 401 DOC_SOCKET_CREDENTIAL_REFUSED", answer.status, answer.body)
		}
	}
	for _, row := range []struct{ token, scope string }{{writer, "read-write"}, {reader, "readonly"}} {
		start := rig.Statements.Count()
		peer := rig.OpenDocument(t, rig.ArtifactID, true, header(row.token))
		if scope := apitest.TokenMessageScope(t, peer); scope != row.scope {
			t.Fatalf("the personal bearer's socket was granted %q, want %q", scope, row.scope)
		}
		var reads int
		for _, statement := range rig.Statements.Since(start) {
			if apitest.AgentTokenLookup.MatchString(statement.Sql) {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("resolving the %s personal bearer read its token row %d times, want once", row.scope, reads)
		}
		if row.scope == "read-write" {
			apitest.RequireEditStored(t, rig.Database, peer, rig.ArtifactID, "Typed by the personal bearer.")
			authors := pendingAuthorsOf(t, rig.Database, rig.ArtifactID)
			if len(authors) != 1 || authors[0].ID != apitest.BrokerTestPerson || authors[0].Act == nil {
				t.Fatalf("the edit records %+v, want the personal bearer and its recorded act", authors)
			}
		}
		peer.CloseAndWait(t)
	}
	if got := rig.Logins.Looked.Load() - lookups; got != 0 {
		t.Errorf("the document sockets read the cookie %d times, want none", got)
	}
	if verified := rig.ServiceVerifies.Calls.Load(); verified != 0 {
		t.Errorf("the document sockets asked the service-account verifier %d times, want none", verified)
	}

	if whoami := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+writer, "")); whoami.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami on the same server: status=%d body=%s", whoami.Code, whoami.Body.String())
	}
	if person := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/access/person?person="+apitest.DocumentSocketPerson, nil, "Bearer "+serviceAccount, "")); person.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/access/person by the listed service account on the same server: status=%d body=%s", person.Code, person.Body.String())
	}
	if rig.ServiceVerifies.Calls.Load() == 0 {
		t.Fatalf("the API on the same server read the service-account bearer with %d verifications, want at least one: the records do not see this server's reads",
			rig.ServiceVerifies.Calls.Load())
	}
}

func TestATokensDocumentSocketTakesNoEdit(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDocumentSocketTokenRig(t, time.Hour, nil)
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-person-scoped-token-whose-socket-writes-nothing"
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = "ses_takesnoedit"
	rig.Broker.Says(token, answer)

	peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))
	t.Logf("the room answered the token's socket %q", apitest.TokenMessageScope(t, peer))
	apitest.RequireEditDropped(t, rig.Database, peer, rig.ArtifactID, "Typed through the token's socket.")

	const written = "The spec, as the token wrote it through the edits route."
	edited := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/artifacts/"+rig.ArtifactID+"/edits", token, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "The spec.", "with": written}},
	}))
	if edited.Code != http.StatusOK {
		t.Fatalf("the same token's POST /api/v1/artifacts/%s/edits: status=%d body=%s, want 200", rig.ArtifactID, edited.Code, edited.Body.String())
	}
	testwait.Until(t, fmt.Sprintf("the edits route's write %q to be stored (the stored document)", written), func() (string, bool) {
		stored := apitest.StoredDocumentText(t, rig.Database, rig.ArtifactID)
		return stored, strings.Contains(stored, written)
	})
}
