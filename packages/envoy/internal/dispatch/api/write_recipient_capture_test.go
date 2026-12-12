package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestWriteRecipientCaptureIsolatedDeduplicatedAndSealed(t *testing.T) {
	t.Parallel()
	first, second := &writeEventCapture{}, &writeEventCapture{}
	one := events.WithCommittedObserver(context.Background(), first.observe)
	two := events.WithCommittedObserver(context.Background(), second.observe)
	events.ObserveCommitted(one, model.Event{ID: 1}, model.Event{ID: 1})
	events.ObserveCommitted(two, model.Event{ID: 2})
	sealed := first.finish()
	var late sync.WaitGroup
	for range 8 {
		late.Go(func() { events.ObserveCommitted(context.WithoutCancel(one), model.Event{ID: 3}) })
	}
	late.Wait()
	if !slices.Equal(sealed, []int64{1}) || !slices.Equal(first.finish(), []int64{1}) || !slices.Equal(second.finish(), []int64{2}) {
		t.Fatalf("capture crossed requests, repeated an event or changed after sealing: %v %v %v", sealed, first.ids, second.ids)
	}
}

func TestWriteRecipientsCanonicalArrayNegotiation(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 5000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			value := make([]string, count)
			for index := range value {
				value[index] = fmt.Sprintf("receiving séance 雪 %04d", index)
			}
			original, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
			canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
			(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, http.StatusOK, value) })(canonical, request)
			stored := bytes.Clone(canonical.body.Bytes())
			for _, preference := range []bool{false, true, false, true} {
				request.Header.Del("Prefer")
				if preference {
					request.Header.Set("Prefer", recipientPreference)
				}
				response := httptest.NewRecorder()
				if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header().Clone(), stored); err != nil {
					t.Fatal(err)
				}
				if response.Header().Get(canonicalWriteValueHeader) != "" {
					t.Fatal("internal canonical marker reached a client")
				}
				if !preference {
					if !bytes.Equal(bytes.TrimSpace(response.Body.Bytes()), original) {
						t.Fatal("old reader received a representation envelope")
					}
				} else {
					var answer struct {
						Value      []string               `json:"value"`
						Recipients *model.WriteRecipients `json:"write_recipients"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(answer.Value, value) || answer.Recipients == nil || !answer.Recipients.Known {
						t.Fatalf("negotiated answer lost its value or audience: %#v", answer)
					}
				}
			}
			if !bytes.Equal(stored, canonical.body.Bytes()) {
				t.Fatal("negotiation changed the kept canonical answer")
			}
		})
	}
}

// Each privacy row stands on its own: a selector and listener session, a person hidden from a
// limited writer, and an addressed role whose holder is hidden. Replays must apply today's sight.
// The all-project reader and the all-public/no-limited control retain main's complete audience.
func TestWriteRecipientsNameNoHiddenSessionPersonOrRole(t *testing.T) {
	t.Parallel()
	const (
		subscribedHidden = "ses_recipient_hidden_subscriber"
		privatePerson    = "recipient-private-person"
		hiddenRole       = "recipient-private-reviewer"
		visibleRole      = "recipient-public-reviewer"
	)
	type disclosure struct{ name, field, hidden string }
	for _, row := range []struct {
		name      string
		limited   bool
		public    bool
		interests map[string][]string
		items     func() []model.WriteRecipient
		hidden    []string
		allowed   []string
		sites     []disclosure
	}{
		{
			name: "session_from_selector_and_listener",
			interests: map[string][]string{
				subscribedHidden: {"notifications.dispatch.issue.>"},
				sightMoving:      {"notifications.dispatch.issue.>"},
			},
			items: func() []model.WriteRecipient {
				return []model.WriteRecipient{
					{Kind: "session", ID: sightHidden, State: "routed"},
					{Kind: "session", ID: sightSeen, State: "routed", Attempts: []model.WriteRecipientAttempt{
						{Target: "session:" + sightHidden, SessionID: new(sightHidden), Attempt: 1, State: "sent"},
						{Target: "session:" + sightSeen, SessionID: new(sightHidden), Attempt: 2, State: "sent"},
					}},
				}
			},
			hidden: []string{sightHidden, subscribedHidden}, allowed: []string{sightSeen, sightMoving},
			sites: []disclosure{
				{"selector_session_item_id", "session", sightHidden},
				{"listener_session_item_id", "session", subscribedHidden},
				{"attempt_session_id", "attempt_session_id", sightHidden},
				{"literal_session_attempt_target", "attempt_target", "session:" + sightHidden},
			},
		},
		{
			name: "person_for_limited_writer", limited: true,
			items: func() []model.WriteRecipient {
				return []model.WriteRecipient{
					{Kind: "person", ID: privatePerson, State: "inbox"},
					{Kind: "person", ID: rlsOwner, State: "inbox"},
				}
			},
			hidden: []string{privatePerson}, allowed: []string{rlsOwner},
			sites: []disclosure{{"person_item_id", "person", privatePerson}},
		},
		{
			name: "role_with_hidden_holder",
			items: func() []model.WriteRecipient {
				return []model.WriteRecipient{
					{Kind: "role", ID: hiddenRole, State: "routed", SessionID: new(sightHidden)},
					{Kind: "role", ID: visibleRole, State: "routed", SessionID: new(sightSeen),
						Attempts: []model.WriteRecipientAttempt{
							{Target: "role:" + hiddenRole, SessionID: new(sightHidden), Attempt: 1, State: "sent"},
							{Target: "role:" + visibleRole, SessionID: new(sightHidden), Attempt: 2, State: "sent"},
						}},
				}
			},
			hidden: []string{hiddenRole, sightHidden}, allowed: []string{visibleRole, sightSeen},
			sites: []disclosure{
				{"role_item_id", "role", hiddenRole},
				{"role_holder_session_id", "session_id", sightHidden},
				{"role_attempt_session_id", "attempt_session_id", sightHidden},
				{"role_attempt_target", "attempt_target", "role:" + hiddenRole},
			},
		},
		{
			name: "all_public_no_limited_equals_main", public: true,
			items: func() []model.WriteRecipient {
				return []model.WriteRecipient{
					{Kind: "session", ID: sightHidden, State: "routed"},
					{Kind: "person", ID: rlsMember, State: "inbox"},
					{Kind: "role", ID: visibleRole, State: "routed", SessionID: new(sightSeen), Attempts: []model.WriteRecipientAttempt{
						{ItemID: "probe-item", Target: "role:" + visibleRole, SessionID: new(sightSeen),
							State: "sent", Kept: false, Attempt: 3, Delivery: "btw"},
					}},
				}
			},
			allowed: []string{sightHidden, rlsMember, visibleRole, sightSeen},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := newFakeListener(t, row.interests, nil)
			config := rlsServerConfig{envoyURL: listener}
			var broker *ciphertokentest.StubBroker
			var issuer *serviceTokenIssuer
			if row.public {
				broker, issuer = ciphertokentest.NewStubBroker(t), newServiceTokenIssuer(t)
				config.broker, config.oidc = broker, issuer.verifier(t)
			}
			world := newActorSightWorldWith(t, config)
			placeSessions(t, world.database, rlsHush, subscribedHidden)
			if _, err := world.database.Pool.Exec(t.Context(), `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values
					('role', $1, 'held_by', 'session', $2, now(), '{}', 0),
					('role', $3, 'held_by', 'session', $4, now(), '{}', 0)
			`, hiddenRole, sightHidden, visibleRole, sightSeen); err != nil {
				t.Fatal(err)
			}
			if row.limited {
				seedPeople(t, world.database, privatePerson)
				if _, err := world.database.Pool.Exec(t.Context(),
					`update people set member_kind = 'restricted' where email = $1`, privatePerson); err != nil {
					t.Fatal(err)
				}
				listOnProject(t, world.database, rlsHush, "person", privatePerson)
			}
			var selectedEventIDs []int64
			world.served.deps.ResolveWriteDestinations = func(_ context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
				if system != world.database {
					t.Error("recipient selection did not receive the system store")
				}
				selectedEventIDs = slices.Clone(ids)
				return []model.WriteEventDestinations{{
					Event: model.Event{ID: ids[0], IssueKey: &world.issue, Type: "issue.updated"},
					Items: row.items(), Subjects: []string{"notifications.dispatch.issue." + world.issue + ".comment.created"},
				}}, nil
			}
			send := func(login, key string, ordinary bool) (*httptest.ResponseRecorder, model.WriteRecipients) {
				t.Helper()
				method, path, status := http.MethodPost, "/api/v1/issues/"+world.issue+"/comments", http.StatusCreated
				body := map[string]any{"body": row.name}
				if ordinary {
					method, path, status = http.MethodPatch, "/api/v1/issues/"+world.issue, http.StatusOK
					body = map[string]any{"title": row.name + " " + key}
					key += "-ordinary"
				}
				response := keyedRequest(t, world.handler, method, path, body, login, key)
				if response.Code != status {
					t.Fatalf("%s's %s: %d %s, want %d", login, method, response.Code, response.Body, status)
				}
				audience := decodeBody[writeRecipientFields](t, response).Recipients
				if audience == nil {
					t.Fatal("write named no audience")
				}
				return response, *audience
			}
			if row.public {
				seedPeople(t, world.database, rlsGrouped)
				personal := mintPersonalToken(t, world.handler, rlsOwner, "recipient-control", []string{model.ScopePerson})
				proof := newBrokerCaller(t)
				broker.Says("recipient-named-person", liveNamedToken(proof.jkt))
				broker.Says("recipient-person", personScopedTokenAnswer(proof.jkt))
				broker.Says("recipient-named-job", liveJobNamedToken(proof.jkt))
				broker.Says("recipient-public-job", liveJobPublicToken(proof.jkt))
				for _, caller := range []struct {
					name, login, token string
					proved             bool
				}{
					{name: "browser_owner", login: rlsOwner},
					{name: "browser_member", login: rlsMember},
					{name: "browser_other_member", login: rlsGrouped},
					{name: "shared_token", token: "agent-token"},
					{name: "personal_token", token: personal.Token},
					{name: "workload_token", token: issuer.mint(t, serviceTokenAudience)},
					{name: "broker_named_person", token: "recipient-named-person", proved: true},
					{name: "broker_person", token: "recipient-person", proved: true},
					{name: "broker_named_job", token: "recipient-named-job", proved: true},
					{name: "broker_public_job", token: "recipient-public-job", proved: true},
				} {
					t.Run(caller.name, func(t *testing.T) {
						for _, ordinary := range []bool{false, true} {
							method, path, status := http.MethodPost, "/api/v1/issues/"+world.issue+"/comments", http.StatusCreated
							key := "complete-audience-" + caller.name + "-comment"
							body := map[string]any{"body": key}
							if ordinary {
								method, path, status = http.MethodPatch, "/api/v1/issues/"+world.issue, http.StatusOK
								key = "complete-audience-" + caller.name + "-ordinary"
								body = map[string]any{"title": key}
							}
							if caller.login == "" {
								body["actor"] = model.Actor{Kind: "session", ID: brokerTestSession}
							}
							submit := func() *httptest.ResponseRecorder {
								var request *http.Request
								switch {
								case caller.login != "":
									request = withPerson(brokerRequest(t, method, path, body, "", ""), caller.login)
								case caller.proved:
									request = proof.presenting(t, method, path, caller.token, body)
								default:
									request = brokerRequest(t, method, path, body, "Bearer "+caller.token, "")
								}
								request.Header.Set(contracts.IdempotencyKeyHeader, key)
								return world.serve(t, request)
							}
							first := submit()
							want := model.WriteRecipients{Known: true, Items: row.items(), EventIDs: slices.Clone(selectedEventIDs)}
							for attempt, response := range []*httptest.ResponseRecorder{first, submit()} {
								if response.Code != status || (attempt == 1 && !replayed(response)) {
									t.Fatalf("%s attempt %d: %d replayed=%t %s", method, attempt, response.Code, replayed(response), response.Body)
								}
								got := decodeBody[writeRecipientFields](t, response).Recipients
								if got == nil || !reflect.DeepEqual(*got, want) {
									t.Errorf("%s attempt %d: complete audience = %+v, unfiltered source audience = %+v", method, attempt, got, want)
								}
							}
						}
					})
				}
				return
			}
			for _, ordinary := range []bool{false, true} {
				_, before := send(rlsMember, "before-sight-change", ordinary)
				if !before.Known {
					t.Fatalf("all-public writer's audience is unknown: %+v", before)
				}
				raw, err := json.Marshal(before)
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range append(slices.Clone(row.hidden), row.allowed...) {
					if !strings.Contains(string(raw), name) {
						t.Fatalf("the allowed baseline is missing %q: %s", name, raw)
					}
				}
				for _, site := range row.sites {
					if !slices.Contains(writeRecipientFieldValues(before, site.field), site.hidden) {
						t.Fatalf("%s has no populated baseline for %s: %+v", site.name, site.field, before)
					}
				}
			}
			if row.limited {
				if _, err := world.database.Pool.Exec(t.Context(),
					`update people set member_kind = 'restricted' where email = $1`, rlsMember); err != nil {
					t.Fatal(err)
				}
				listOnProject(t, world.database, rlsOpen, "person", rlsMember)
			}
			world.hush(t)
			for _, ordinary := range []bool{false, true} {
				for _, site := range row.sites {
					mode := "recovered"
					if ordinary {
						mode = "ordinary_cached"
					}
					t.Run(site.name+"/"+mode, func(t *testing.T) {
						for _, key := range []string{"fresh-" + site.name, "before-sight-change"} {
							response, audience := send(rlsMember, key, ordinary)
							if key == "before-sight-change" && !replayed(response) {
								t.Fatal("the formerly visible audience was not replayed")
							}
							if slices.Contains(writeRecipientFieldValues(audience, site.field), site.hidden) {
								t.Errorf("%s discloses %q through %s: %+v", key, site.hidden, site.field, audience)
							}
							if audience.Known {
								t.Errorf("%s claims a known smaller audience: %+v", key, audience)
							}
							raw, err := json.Marshal(audience)
							if err != nil {
								t.Fatal(err)
							}
							for _, allowed := range row.allowed {
								if !strings.Contains(string(raw), allowed) {
									t.Errorf("%s omitted allowed recipient %q: %s", key, allowed, raw)
								}
							}
						}
					})
				}
				_, all := send(rlsOwner, "all-project-reader", ordinary)
				_, repeated := send(rlsOwner, "all-project-reader", ordinary)
				if !reflect.DeepEqual(all, repeated) {
					t.Errorf("all-project reader's replay changed its audience: %+v -> %+v", all, repeated)
				}
				raw, err := json.Marshal(all)
				if err != nil {
					t.Fatal(err)
				}
				if !all.Known {
					t.Errorf("all-project reader lost audience completeness: %s", raw)
				}
				for _, name := range append(slices.Clone(row.hidden), row.allowed...) {
					if !strings.Contains(string(raw), name) {
						t.Errorf("all-project reader omitted allowed recipient %q: %s", name, raw)
					}
				}
			}
		})
	}
}

func writeRecipientFieldValues(audience model.WriteRecipients, field string) []string {
	var values []string
	for _, item := range audience.Items {
		switch field {
		case "session", "person", "role":
			if item.Kind == field {
				values = append(values, item.ID)
			}
		case "session_id":
			if item.SessionID != nil {
				values = append(values, *item.SessionID)
			}
		case "attempt_session_id":
			for _, attempt := range item.Attempts {
				if attempt.SessionID != nil {
					values = append(values, *attempt.SessionID)
				}
			}
		case "attempt_target":
			for _, attempt := range item.Attempts {
				values = append(values, attempt.Target)
			}
		}
	}
	return values
}

func TestWriteRecipientSessionSightFailureNamesNoSession(t *testing.T) {
	t.Parallel()
	world := newActorSightWorld(t)
	world.hush(t)
	ctx, cancel := context.WithCancel(store.WithViewer(t.Context(), personViewer(t, world.database, rlsMember)))
	cancel()
	answer := &model.WriteRecipients{Known: true, EventIDs: []int64{1}, Items: []model.WriteRecipient{
		{Kind: "session", ID: sightSeen, State: "routed"},
		{Kind: "role", ID: "reviewer", State: "routed", SessionID: new(sightHidden), Attempts: []model.WriteRecipientAttempt{
			{Target: "session:" + sightSeen, SessionID: new(sightSeen), State: "sent", Attempt: 1},
		}},
	}}
	world.served.maskWriteRecipients(ctx, answer)
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Known || strings.Contains(string(raw), sightSeen) || strings.Contains(string(raw), sightHidden) {
		t.Fatalf("a failed postcommit sight read disclosed a supplied session or a known smaller audience: %s", raw)
	}
	if !slices.Equal(answer.EventIDs, []int64{1}) {
		t.Fatalf("masking changed the write's event identities: %+v", answer)
	}
}
