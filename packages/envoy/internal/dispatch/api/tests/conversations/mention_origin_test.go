//go:build testhooks

package conversations_test

import (
	"encoding/base64"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAskWithALongOriginRecordsItsMention(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "test author", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.NamedPersonProject},
	}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "mint a bearer that can read the private test project", minted, http.StatusCreated)
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	rng := rand.NewChaCha8([32]byte{1})
	var raw [4096]byte
	for i := range raw {
		raw[i] = byte(rng.Uint64())
	}
	cwd := "/tmp/" + base64.RawURLEncoding.EncodeToString(raw[:])
	actor := model.Actor{Kind: "session", ID: "session-long-origin", Origin: &model.ActorOrigin{Cwd: cwd}}
	apitest.SeedSession(t, f.Database, actor.ID, apitest.NamedPersonProject)
	for _, probe := range []struct {
		name, question string
		mentioned      bool
	}{
		{"no mention", "Can you read the notes?", false},
		{"person mention", "Can [@Reader](dispatch://person/" + apitest.NamedPersonSilent + ") read the notes?", true},
	} {
		t.Run(probe.name, func(t *testing.T) {
			response := apitest.AgentRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/asks",
				map[string]any{"question": probe.question, "actor": actor}, token)
			apitest.NamedPersonStatus(t, "create ask with a long origin", response, http.StatusCreated)
			ask := apitest.DecodeBody[model.Ask](t, response)
			if ask.Author.Origin == nil || ask.Author.Origin.Cwd != cwd {
				t.Fatal("the accepted ask did not preserve the long origin")
			}
			var recorded bool
			if err := f.Database.Pool.QueryRow(t.Context(), `
				select exists(select from item_person_mentions where ask_id = $1 and login = $2
					and writer = jsonb_build_object('kind', 'session', 'id', $3::text))
			`, ask.ID, apitest.NamedPersonSilent, actor.ID).Scan(&recorded); err != nil || recorded != probe.mentioned {
				t.Errorf("the long-origin mention record was present=%t (%v); want %t", recorded, err, probe.mentioned)
			}
		})
	}
}
