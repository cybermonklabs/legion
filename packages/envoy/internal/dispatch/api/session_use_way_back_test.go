package api

import (
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireHubSaysAfterACheck(t *testing.T, guard *privacyanswer.Guard, database *store.Store, want string) {
	t.Helper()
	if err := guard.Check(t.Context(), database); err != nil {
		t.Fatalf("check the stored privacy answer: %v", err)
	}
	stored, err := guard.Client.Read(t.Context())
	if err != nil || stored.Kind != envoybus.PrivacyAnswerPut || string(stored.Value) != want {
		t.Fatalf("after a check the hub holds %v %q (%v), want %q", stored.Kind, stored.Value, err, want)
	}
}

// TestTheGuardEndsAHubsRestrictedAnswer: a database restored to a time before the row rules were on restricts nobody,
// while the hub still says restricted. A use without a record is refused until the guard has stored what the database
// says, and from then on it is served as before the rules.
func TestTheGuardEndsAHubsRestrictedAnswer(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, atHub(t, envoybus.PrivacyAnswerRestricted))
	seedSessionProjects(t, rig.database, brokerTestProject)
	caller, guard, service := newBrokerCaller(t), rig.served.deps.PrivacyAnswer, rig.served.deps.SessionUses
	const token = "a-token-without-a-recorded-use"
	rig.broker.SaysWithoutSessionUse(token, liveNamedToken(caller.jkt))
	requirePlaces := func(when, session string, restricted bool) {
		t.Helper()
		want := http.StatusOK
		if restricted {
			want = http.StatusServiceUnavailable
		}
		if response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); response.Code != want {
			t.Errorf("%s: the request answers %d %s, want %d", when, response.Code, response.Body, want)
		}
		report, err := listenerSessionAccess(t.Context(), rig.database, nil, envoybus.SessionAccessRequest{Session: session,
			Credential: &envoybus.SessionCredential{Person: brokerTestPerson, Projects: []string{brokerTestProject}, Broker: true, HeldTo: brokerTestProject},
		}, service)
		if served := err == nil && report.Allowed; served == restricted {
			t.Errorf("%s: the listener's report is answered %+v, %v", when, report, err)
		}
		batch := emptySessionUseBatch()
		first, err := service.Ingest(t.Context(), batch)
		if err != nil || first.EffectiveOn == nil || *first.EffectiveOn != restricted {
			t.Fatalf("%s: the broker is answered %+v, %v, want effective_on %t", when, first, err, restricted)
		}
		batch.KnewEffectiveOn, batch.KnewRowRulesSince = first.EffectiveOn, first.RowRulesSince
		if _, err := service.Ingest(t.Context(), batch); err != nil {
			t.Fatalf("%s: the broker's next message: %v", when, err)
		}
		if complete, err := service.Complete(t.Context(), rig.database.Pool); err != nil || complete {
			t.Errorf("%s: every use is known: %t, %v", when, complete, err)
		}
		if open := rig.served.nothingRestricted(); open == restricted {
			t.Errorf("%s: a socket holds its access without another read: %t", when, open)
		}
	}
	requirePlaces("while the hub says restricted", "ses_way_back_restricted", true)
	requireHubSaysAfterACheck(t, guard, rig.database, envoybus.PrivacyAnswerOpen)
	requirePlaces("after the check", "ses_way_back_open", false)
}

// TestAWaitingEntryIsReadOnceTheLastProjectIsPublicAgain: the uses of the session stay unknown, and that hides its
// entries from nobody while nothing is private.
func TestAWaitingEntryIsReadOnceTheLastProjectIsPublicAgain(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, atHub(t, envoybus.PrivacyAnswerOpen))
	guard, service := rig.served.deps.PrivacyAnswer, rig.served.deps.SessionUses
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	const token = "a-token-of-the-unsealed-session"
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Session = unsealedSender
	rig.broker.Says(token, answer)
	requireTaken(t, "a use of the session", rig.send(t, token, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	rig.makePrivate(t)
	requireHubSaysAfterACheck(t, guard, rig.database, envoybus.PrivacyAnswerRestricted)
	sent := postAgentMessage(t, rig.handler, unsealedSender, map[string]any{"body": handedWords, "delivery": "aside"}, brokerTestPerson)
	requireTaken(t, "a message to the session", sent, http.StatusCreated)
	message := handedItem{id: createdID(t, sent), kind: receivedKinds[0]}
	requireReads := func(when string, want int) {
		t.Helper()
		if cause := handedItemWaitsFor(t, rig.database, message); cause != "uses" {
			t.Errorf("%s: the message waits for %q, want uses", when, cause)
		}
		if complete, err := service.Complete(t.Context(), rig.database.Pool); err != nil || complete {
			t.Errorf("%s: every use is known: %t, %v", when, complete, err)
		}
		for _, version := range []string{"v1", "v2"} {
			if read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/messages/"+message.id, nil, "dave"); read.Code != want {
				t.Errorf("%s: another full member reads the message at %s: %d %s, want %d", when, version, read.Code, read.Body, want)
			}
		}
	}
	requireReads("while a project is private", http.StatusNotFound)

	accessWrite(t, rig.database, "make the last private project public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, privateTestProject, model.ProjectPublic,
			model.Actor{Kind: "user", ID: brokerTestPerson}, noWaitRestriction)
		return err
	})
	requireHubSaysAfterACheck(t, guard, rig.database, envoybus.PrivacyAnswerOpen)
	requireReads("once every project is public again", http.StatusOK)
}
