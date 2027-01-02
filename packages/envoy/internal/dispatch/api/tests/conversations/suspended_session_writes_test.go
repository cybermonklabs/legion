//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A caller who sees a suspended session by its owner's record may write to it, as to a session that the listener does
// not know: the answer names the write's events among its recipients. A caller who does not see the record gets
// what a write to a session that nobody knows gets, with no recipient and no event. Each write is a browser's Send, answered at commit, since the
// fixture's clock does not end the wait for the relay.
func TestACallerWhoSeesASuspendedSessionWritesToIt(t *testing.T) {
	t.Parallel()
	const suspended = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a09"
	f := newAgentRoutesFixture(t)
	apitest.SeedExec(t, f.Rig.Database, "the owner's record of the suspended session", `
		insert into owner_session_records (session_id, person, atespace, actor_uid, state, suspended_since, title, host_label, projects, generation)
		values ($1, 'someone@example.com', 'person-someone', 'actor-a', 'suspended', now(), 'Suspended', 'example-devpods', $2, 1)`,
		suspended, []string{apitest.SightHidden})
	type written struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	for _, path := range []string{"/api/v1/agents/%s/messages", "/api/v2/agents/%s/messages", "/api/v2/agents/%s/comments"} {
		send := func(agent, login string) written {
			t.Helper()
			request := apitest.NewDispatchRequest(t, http.MethodPost, fmt.Sprintf(path, agent), map[string]any{"body": "Are you back?", "delivery": "btw"}, login)
			request.Header.Set("Idempotency-Key", uuid.NewString())
			request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilitySendAtCommit)
			answer := httptest.NewRecorder()
			f.Rig.Handler.ServeHTTP(answer, request)
			return apitest.DecodeBody[written](t, apitest.WantStatus(t, "a write to "+agent+" as "+login, answer, http.StatusCreated))
		}
		if unknown := send(unknownAgent, apitest.SightControl); unknown.Recipients.Known || len(unknown.Recipients.EventIDs) != 0 {
			t.Fatalf("%s: a member's write to a session nobody knows names the recipients %+v, so what follows proves nothing", path, unknown.Recipients)
		}
		if member := send(suspended, apitest.SightControl); len(member.Recipients.EventIDs) == 0 {
			t.Errorf("%s: a member of HIDDEN writes to the suspended session with the recipients %+v, want the write's events", path, member.Recipients)
		}
		if outsider := send(suspended, apitest.SightOutsider); outsider.Recipients.Known || len(outsider.Recipients.Items) != 0 || len(outsider.Recipients.EventIDs) != 0 {
			t.Errorf("%s: an outsider writes to the suspended session with the recipients %+v, want none and not known", path, outsider.Recipients)
		}
	}
}
