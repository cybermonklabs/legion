package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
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
			original = append(original, '\n')
			request := httptest.NewRequest(http.MethodPost, "/api/v1/array-write", nil)
			canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
			(&server{}).nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) { WriteJSON(w, http.StatusOK, value) })(canonical, request)
			stored := bytes.Clone(canonical.body.Bytes())
			if canonical.finalStatus() != http.StatusOK || !bytes.Equal(stored, original) {
				t.Fatalf("old SQL reader would receive %d %q, want 200 %q", canonical.finalStatus(), stored, original)
			}
			for _, preference := range []bool{false, true, false, true} {
				request.Header.Del("Prefer")
				if preference {
					request.Header.Set("Prefer", recipientPreference)
				}
				response := httptest.NewRecorder()
				if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header(), stored, canonical.recipients); err != nil {
					t.Fatal(err)
				}
				if response.Header().Get(canonicalWriteValueHeader) != "" {
					t.Fatal("internal canonical marker reached a client")
				}
				if !preference {
					if !bytes.Equal(response.Body.Bytes(), original) || response.Header().Get("Preference-Applied") != "" {
						t.Fatalf("unpreferred answer: %q %v, want %q", response.Body.Bytes(), response.Header(), original)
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

// A kept answer keeps the write's own record, so a replay by its caller, who has come to see the
// project of an event of the write he could not read when he wrote, names that event's recipients
// and its id, and reads known: true. The route is a test route behind the production chain
// (keyedWrites, nameWriteRecipients) whose write makes two events of the world, one of OPEN's
// issue and one of HUSH, since the one handler whose write makes an event its caller may not read,
// a stop, always answers an unknown audience (partialWriteRecipients). The selector stub routes
// HUSH's event alone to rlsOwner, a person PersonClause passes to rlsMember, a full member, so
// only whether he may read that event decides whether she is named.
func TestWriteRecipientsReplayAfterGainedSightNamesTheWholeRecord(t *testing.T) {
	t.Parallel()
	world := newActorSightWorld(t)
	world.hush(t)
	send, open, hushed := twoProjectWrites(t, world)
	world.served.deps.ResolveWriteDestinations = func(_ context.Context, _ *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
		selected := make([]model.WriteEventDestinations, 0, len(ids))
		for _, id := range ids {
			destinations := model.WriteEventDestinations{Event: model.Event{ID: id}}
			if id == hushed {
				destinations.Items = []model.WriteRecipient{{Kind: "person", ID: rlsOwner, State: "inbox"}}
			}
			selected = append(selected, destinations)
		}
		return selected, nil
	}
	const key = "gained-sight"
	names := func(audience model.WriteRecipients) bool {
		return slices.ContainsFunc(audience.Items, func(item model.WriteRecipient) bool {
			return item.Kind == "person" && item.ID == rlsOwner
		})
	}
	// rlsMember may not read HUSH's event: his answer keeps OPEN's id alone, leaves out rlsOwner,
	// whom only HUSH's event reached, and reads unknown.
	if _, first := send(key); !slices.Equal(first.EventIDs, []int64{open}) || names(first) || first.Known {
		t.Fatalf("rlsMember's answer before he sees %s = %+v, want event ids [%d], %s left out and known false", rlsHush, first, open, rlsOwner)
	}
	if record := keptWriteRecipients(t, world, rlsMember, key); !slices.Equal(record.EventIDs, []int64{open, hushed}) || !names(record) || !record.Known {
		t.Errorf("the kept answer's audience = %+v, want the write's own record: event ids [%d %d], %s named and known true", record, open, hushed, rlsOwner)
	}
	listOnProject(t, world.database, rlsHush, "person", rlsMember)
	response, replay := send(key)
	if !replayed(response) {
		t.Fatalf("rlsMember's repeat was run again, want it replayed: %s", response.Body)
	}
	if !slices.Equal(replay.EventIDs, []int64{open, hushed}) || !names(replay) || !replay.Known {
		t.Errorf("rlsMember's replay once he sees %s = %+v, want event ids [%d %d], %s named and known true", rlsHush, replay, open, hushed, rlsOwner)
	}
}

// A session that both events of a write reach, one its writer may read and one he may not, is named
// by what the readable event supplied alone: his answer, and its replay, keep that event's attempt
// and hold no attempt of the other, nor anywhere the item id of that attempt, the id of a post he
// may not read; the session stays named and the audience known, since a recipient that stays named
// loses only what an event its reader may not read supplied. The key keeps both attempts. The
// selector stub gives each event of twoProjectWrites an attempt of its own to sightSeen, whom
// rlsMember sees, under an item id of its own.
func TestWriteRecipientsKeepNoAttemptAnUnreadableEventSuppliedToANamedSession(t *testing.T) {
	t.Parallel()
	world := newActorSightWorld(t)
	world.hush(t)
	send, open, hushed := twoProjectWrites(t, world)
	const openItem, hushedItem = "item-of-the-open-post", "item-of-the-hushed-post"
	itemOf := map[int64]string{open: openItem, hushed: hushedItem}
	world.served.deps.ResolveWriteDestinations = func(_ context.Context, _ *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
		selected := make([]model.WriteEventDestinations, 0, len(ids))
		for _, id := range ids {
			selected = append(selected, model.WriteEventDestinations{Event: model.Event{ID: id}, Items: []model.WriteRecipient{{
				Kind: "session", ID: sightSeen, State: "attempted", Attempts: []model.WriteRecipientAttempt{{
					ItemID: itemOf[id], Target: "session:" + sightSeen, SessionID: new(sightSeen), State: "sent", Attempt: 1, Delivery: "btw",
				}},
			}}})
		}
		return selected, nil
	}
	// attempted is the item ids of the attempts audience names on sightSeen, and whether it names
	// sightSeen at all.
	attempted := func(audience model.WriteRecipients) ([]string, bool) {
		for _, item := range audience.Items {
			if item.Kind == "session" && item.ID == sightSeen {
				items := []string{}
				for _, attempt := range item.Attempts {
					items = append(items, attempt.ItemID)
				}
				return items, true
			}
		}
		return nil, false
	}
	const key = "one-readable-attempt"
	for _, pass := range []string{"answer", "replay"} {
		response, audience := send(key)
		if pass == "replay" && !replayed(response) {
			t.Fatalf("rlsMember's repeat was run again, want it replayed: %s", response.Body)
		}
		items, named := attempted(audience)
		if !named || !audience.Known || !slices.Equal(audience.EventIDs, []int64{open}) {
			t.Errorf("rlsMember's %s = %+v, want %s named, event ids [%d] and known true", pass, audience, sightSeen, open)
		}
		if !slices.Equal(items, []string{openItem}) || strings.Contains(response.Body.String(), hushedItem) {
			t.Errorf("rlsMember's %s names on %s the attempts of items %v, want %s's alone and no trace of %s, the item of the event of %s he may not read: %s",
				pass, sightSeen, items, openItem, hushedItem, rlsHush, response.Body)
		}
	}
	record := keptWriteRecipients(t, world, rlsMember, key)
	if items, named := attempted(record); !named || !slices.Equal(items, []string{openItem, hushedItem}) || !record.Known || !slices.Equal(record.EventIDs, []int64{open, hushed}) {
		t.Errorf("the kept answer's audience = %+v, want the write's own record: %s named with the attempts of %s and %s, event ids [%d %d] and known true",
			record, sightSeen, openItem, hushedItem, open, hushed)
	}
}

// twoProjectWrites is a test route behind the production chain (keyedWrites, nameWriteRecipients)
// whose write makes two events of world: open, the first of OPEN's issue, and hushed, the first of
// HUSH. send is rlsMember's write under key, which must answer 201 and name an audience: its
// response and that audience.
func twoProjectWrites(t *testing.T, world *actorSightWorld) (send func(key string) (*httptest.ResponseRecorder, model.WriteRecipients), open, hushed int64) {
	t.Helper()
	if err := world.database.Pool.QueryRow(t.Context(), `
		select (select min(id) from events where issue_key = $1), (select min(id) from events where project_key = $2)
	`, world.issue, rlsHush).Scan(&open, &hushed); err != nil {
		t.Fatalf("read an event of %s and one of %s: %v", world.issue, rlsHush, err)
	}
	const pattern = "/test/{thing}/two-project-writes"
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+pattern, routeContext(viewed(world.served, world.served.keyedWrites(
		v1Route(world.served, routeDecl{Method: http.MethodPost, Pattern: pattern}, nil),
		world.served.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			events.ObserveCommitted(r.Context(), model.Event{ID: open}, model.Event{ID: hushed})
			WriteJSON(w, http.StatusCreated, map[string]string{"made": "two events"})
		}),
	))))
	send = func(key string) (*httptest.ResponseRecorder, model.WriteRecipients) {
		t.Helper()
		response := keyedRequest(t, mux, http.MethodPost, "/test/thing/two-project-writes", map[string]string{}, rlsMember, key)
		if response.Code != http.StatusCreated {
			t.Fatalf("rlsMember's write: %d %s, want 201", response.Code, response.Body)
		}
		audience := decodeBody[writeRecipientFields](t, response).Recipients
		if audience == nil {
			t.Fatalf("rlsMember's write named no audience: %s", response.Body)
		}
		return response, *audience
	}
	return send, open, hushed
}

// keptWriteRecipients is the write_recipients member of the answer the key key of login keeps.
func keptWriteRecipients(t *testing.T, world *actorSightWorld, login, key string) model.WriteRecipients {
	t.Helper()
	var kept []byte
	if err := world.database.Pool.QueryRow(t.Context(), `
		select response from request_keys where login = $1 and idempotency_key = $2
	`, login, key).Scan(&kept); err != nil {
		t.Fatalf("read the kept answer: %v", err)
	}
	var record struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(kept, &record); err != nil {
		t.Fatalf("decode the kept answer %s: %v", kept, err)
	}
	return record.Recipients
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
	if answer.EventIDs == nil || len(answer.EventIDs) != 0 {
		t.Fatalf("a failed postcommit event read left event identities %v, want an empty list: %+v", answer.EventIDs, answer)
	}
}

// errEventRead is the failure a row has the read of which events of a write its reader may read
// answer (server.writeRecipientEventsFailure), so that read alone fails while the request around
// it answers.
var errEventRead = errors.New("the read of which events of the write its reader may read fails")

// eventReadWrites is twoProjectWrites on a world whose HUSH is private, so every audience
// rlsMember is answered is masked for him, with a selector stub that has OPEN's event alone reach
// rlsOwner, a person PersonClause passes to him, a full member. With a working read of which
// events he may read, his answer names her, OPEN's event alone and a known audience, and the key
// keeps the write's own record: both events, her named and known.
func eventReadWrites(t *testing.T) (world *actorSightWorld, send func(key string) (*httptest.ResponseRecorder, model.WriteRecipients), open, hushed int64) {
	t.Helper()
	world = newActorSightWorld(t)
	world.hush(t)
	send, open, hushed = twoProjectWrites(t, world)
	world.served.deps.ResolveWriteDestinations = func(_ context.Context, _ *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
		selected := make([]model.WriteEventDestinations, 0, len(ids))
		for _, id := range ids {
			destinations := model.WriteEventDestinations{Event: model.Event{ID: id}}
			if id == open {
				destinations.Items = []model.WriteRecipient{{Kind: "person", ID: rlsOwner, State: "inbox"}}
			}
			selected = append(selected, destinations)
		}
		return selected, nil
	}
	return world, send, open, hushed
}

// namesPerson is whether audience names the person login.
func namesPerson(audience model.WriteRecipients, login string) bool {
	return slices.ContainsFunc(audience.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "person" && item.ID == login
	})
}

// A fresh answer whose read of which events of the write its writer may read fails names nobody:
// no event id, no recipient and known false, though an answer of the same write whose read works
// names rlsOwner, whom an event the writer may read reached. That read alone fails
// (errEventRead), so the write still answers 201. The key keeps the write's own record whole,
// so a replay once the read works again names her again.
func TestWriteRecipientsFreshAnswerWhoseEventReadFailsNamesNobody(t *testing.T) {
	t.Parallel()
	world, send, open, hushed := eventReadWrites(t)
	if _, working := send("event-read-works"); !slices.Equal(working.EventIDs, []int64{open}) || !namesPerson(working, rlsOwner) || !working.Known {
		t.Fatalf("rlsMember's answer with a working event read = %+v, want %s named, event ids [%d] and known true: the row would prove nothing", working, rlsOwner, open)
	}
	const key = "fresh-event-read-fails"
	world.served.writeRecipientEventsFailure = errEventRead
	_, failed := send(key)
	world.served.writeRecipientEventsFailure = nil
	if failed.Known {
		t.Errorf("rlsMember's fresh answer under a failed event read reads known true, want false: %+v", failed)
	}
	if failed.EventIDs == nil || len(failed.EventIDs) != 0 {
		t.Errorf("rlsMember's fresh answer under a failed event read keeps event ids %v, want an empty list: %+v", failed.EventIDs, failed)
	}
	if len(failed.Items) != 0 {
		t.Errorf("rlsMember's fresh answer under a failed event read names %+v, want nobody", failed.Items)
	}
	if record := keptWriteRecipients(t, world, rlsMember, key); !slices.Equal(record.EventIDs, []int64{open, hushed}) || !namesPerson(record, rlsOwner) || !record.Known {
		t.Errorf("the kept answer's audience = %+v, want the write's own record: event ids [%d %d], %s named and known true", record, open, hushed, rlsOwner)
	}
	response, replay := send(key)
	if !replayed(response) {
		t.Fatalf("rlsMember's repeat was run again, want it replayed: %s", response.Body)
	}
	if !slices.Equal(replay.EventIDs, []int64{open}) || !namesPerson(replay, rlsOwner) || !replay.Known {
		t.Errorf("rlsMember's replay once the event read works = %+v, want %s named, event ids [%d] and known true", replay, rlsOwner, open)
	}
}

// A keyed replay whose read of which events of the write its writer may read fails names nobody:
// no event id, no recipient and known false, though the first answer under the same key, whose
// read worked, named rlsOwner, whom an event the writer may read reached. That read alone fails
// (errEventRead), so the replay still answers 201. The key keeps the write's own
// record whole, so a later replay whose read works names her again.
func TestWriteRecipientsReplayWhoseEventReadFailsNamesNobody(t *testing.T) {
	t.Parallel()
	world, send, open, hushed := eventReadWrites(t)
	const key = "replay-event-read-fails"
	if _, first := send(key); !slices.Equal(first.EventIDs, []int64{open}) || !namesPerson(first, rlsOwner) || !first.Known {
		t.Fatalf("rlsMember's first answer with a working event read = %+v, want %s named, event ids [%d] and known true: the row would prove nothing", first, rlsOwner, open)
	}
	world.served.writeRecipientEventsFailure = errEventRead
	response, failed := send(key)
	world.served.writeRecipientEventsFailure = nil
	if !replayed(response) {
		t.Fatalf("rlsMember's repeat under a failed event read was run again, want it replayed: %s", response.Body)
	}
	if failed.Known {
		t.Errorf("rlsMember's replay under a failed event read reads known true, want false: %+v", failed)
	}
	if failed.EventIDs == nil || len(failed.EventIDs) != 0 {
		t.Errorf("rlsMember's replay under a failed event read keeps event ids %v, want an empty list: %+v", failed.EventIDs, failed)
	}
	if len(failed.Items) != 0 {
		t.Errorf("rlsMember's replay under a failed event read names %+v, want nobody", failed.Items)
	}
	if record := keptWriteRecipients(t, world, rlsMember, key); !slices.Equal(record.EventIDs, []int64{open, hushed}) || !namesPerson(record, rlsOwner) || !record.Known {
		t.Errorf("the kept answer's audience = %+v, want the write's own record: event ids [%d %d], %s named and known true", record, open, hushed, rlsOwner)
	}
	response, again := send(key)
	if !replayed(response) {
		t.Fatalf("rlsMember's repeat once the event read works was run again, want it replayed: %s", response.Body)
	}
	if !slices.Equal(again.EventIDs, []int64{open}) || !namesPerson(again, rlsOwner) || !again.Known {
		t.Errorf("rlsMember's replay once the event read works = %+v, want %s named, event ids [%d] and known true", again, rlsOwner, open)
	}
}

// A kept answer whose write_recipients member does not decode is replayed with the unknown empty
// audience in that member's place and every other byte as the key kept it, never as it was kept:
// the kept member is the write's own record, unmasked (writeKept), here one that names rlsOwner
// and an event. A body with no such member, or null there, is answered as it is. Neither path
// reads a store, so the server is a bare one.
func TestWriteRecipientsReplayOfAKeptAudienceThatDoesNotDecodeIsUnknownAndEmpty(t *testing.T) {
	t.Parallel()
	unknown, err := json.Marshal(model.WriteRecipients{Known: false, Items: []model.WriteRecipient{}, EventIDs: []int64{}})
	if err != nil {
		t.Fatal(err)
	}
	const before, after = `{"made":"two events","write_recipients":`, `,"tail":[1,2]}` + "\n"
	kept := before + `{"known":"yes","items":[{"kind":"person","id":"` + rlsOwner + `","state":"inbox"}],"event_ids":[7]}` + after
	want := before + string(unknown) + after
	if got := (&server{}).refreshWriteRecipients(t.Context(), []byte(kept)); string(got) != want {
		t.Errorf("the replay of a kept answer whose audience does not decode = %s, want %s", got, want)
	}
	for _, body := range []string{`{"made":"two events","write_recipients":null}` + "\n", `{"made":"two events"}` + "\n"} {
		if got := (&server{}).refreshWriteRecipients(t.Context(), []byte(body)); string(got) != body {
			t.Errorf("the replay of the kept answer %q = %q, want it as it is", body, got)
		}
	}
}

// Row 5 (direct-thread root author): the real POST /api/v1/messages/{id}/reply uses keyedRereads
// (rereadMessageReply), so once the viewer loses the thread's private source_project the HTTP
// replay answers 404 before building an audience. This test proves both: the HTTP replay returns
// 404 without naming the root author, and replayedWriteRecipients on the real message.answered
// event under the post-loss full-member viewer, who may no longer read that event, keeps no event
// id and leaves out alice, whom only that event reached, though PersonClause's open arm still
// passes her, with known: false. The baseline names alice alone and the selector names nobody, so
// under the request-pool control the replay has no recipient to leave out and fails on known.
func TestWriteRecipientsDirectThreadRootAuthorReplay(t *testing.T) {
	t.Parallel()
	const (
		rowName      = "direct_thread_root_author_still_visible_to_full_member"
		project      = "DMPRIV"
		rootAuthor   = "alice"
		viewerPerson = "direct-root-viewer@example.com"
	)
	listenerURL, _ := newRewriteListener(t, "btw", "steer")
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listenerURL})
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, system *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: system}, ids)
	}
	ctx := t.Context()
	seedPeople(t, rig.database, rootAuthor, viewerPerson)
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": project, "name": "Direct source", "default_assignee": rootAuthor,
	}, rootAuthor); created.Code != http.StatusCreated {
		t.Fatalf("row %s, recipient %s: create project %s: %d %s", rowName, rootAuthor, project, created.Code, created.Body)
	}
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.FillSessionProjects(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("row %s, recipient %s: fill session projects: %v", rowName, rootAuthor, err)
	}
	if err := access.TieSession(ctx, rig.database.Pool, askWriter, viewerPerson); err != nil {
		t.Fatalf("row %s, recipient %s: tie %s to %s: %v", rowName, rootAuthor, askWriter, viewerPerson, err)
	}
	placeSessions(t, rig.database, project, askWriter)
	if err := access.RecordTokenProjects(ctx, rig.database.Pool, askWriter, []string{project}, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("row %s, recipient %s: record %s's token projects: %v", rowName, rootAuthor, askWriter, err)
	}
	accessPath := "/api/v1/projects/" + project + "/access/people/" + viewerPerson
	if listed := dispatchRequest(t, rig.handler, http.MethodPut, accessPath, nil, rootAuthor); listed.Code != http.StatusOK {
		t.Fatalf("row %s, recipient %s: list %s on %s: %d %s", rowName, rootAuthor, viewerPerson, project, listed.Code, listed.Body)
	}
	if err := access.WriteWithBucket(ctx, rig.database.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, _, err := access.SetVisibility(ctx, tx, bucket, rig.deps.Events, project, model.ProjectPrivate, model.Actor{Kind: "user", ID: rootAuthor})
		return err
	}); err != nil {
		t.Fatalf("row %s, recipient %s: make %s private: %v", rowName, rootAuthor, project, err)
	}
	caller := newBrokerCaller(t)
	const token = "direct-root-author-writer"
	introspection := liveNamedToken(caller.jkt)
	introspection.Session, introspection.Person, introspection.Projects = askWriter, viewerPerson, []string{project}
	rig.broker.Says(token, introspection)

	direct := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+askWriter+"/messages", map[string]any{
		"body": "Direct question about the private project.", "delivery": "btw",
	}, rootAuthor)
	if direct.Code != http.StatusCreated {
		t.Fatalf("row %s, recipient %s: send direct root message: %d %s", rowName, rootAuthor, direct.Code, direct.Body)
	}
	root := decodeBody[model.Message](t, direct)
	if _, err := rig.database.Pool.Exec(ctx, `update messages set source_project = $2 where id = $1::uuid`, root.ID, project); err != nil {
		t.Fatalf("row %s, recipient %s: bind direct root %s to source_project %s: %v", rowName, rootAuthor, root.ID, project, err)
	}

	replyPath := "/api/v1/messages/" + root.ID + "/reply"
	replyBody := map[string]any{"attempt": 1, "body": "Answering the private direct thread."}
	const key = "direct-root-author-reply"
	sendReply := func() *httptest.ResponseRecorder {
		t.Helper()
		request := caller.presenting(t, http.MethodPost, replyPath, token, replyBody)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set("Prefer", recipientPreference)
		return rig.serve(request)
	}
	firstResponse := sendReply()
	if firstResponse.Code != http.StatusCreated {
		t.Fatalf("row %s, recipient %s: baseline reply = %d %s, want 201", rowName, rootAuthor, firstResponse.Code, firstResponse.Body)
	}
	var baselineReply struct {
		ID         string                 `json:"id"`
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(firstResponse.Body.Bytes(), &baselineReply); err != nil || baselineReply.Recipients == nil || baselineReply.ID == "" {
		t.Fatalf("row %s, recipient %s: want reply id and write_recipients, got %s (%v)", rowName, rootAuthor, firstResponse.Body, err)
	}
	baseline := *baselineReply.Recipients
	if !baseline.Known {
		t.Fatalf("row %s, recipient %s: baseline known = false, want true: %#v", rowName, rootAuthor, baseline)
	}
	if len(baseline.Items) != 1 || baseline.Items[0].Kind != "person" || baseline.Items[0].ID != rootAuthor {
		t.Fatalf("row %s, recipient %s: baseline must name only the direct root author: %#v", rowName, rootAuthor, baseline)
	}
	selected, err := outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, baseline.EventIDs)
	if err != nil || len(selected) != 1 || selected[0].Event.Type != "message.answered" || selected[0].Event.IssueKey != nil {
		t.Fatalf("row %s, recipient %s: want one issue-less message.answered event, got %#v (%v)", rowName, rootAuthor, selected, err)
	}
	if len(selected[0].Items) != 0 || len(selected[0].Subjects) != 0 {
		t.Fatalf("row %s, recipient %s: want no independent selector destination, got %#v", rowName, rootAuthor, selected[0])
	}

	if removed := dispatchRequest(t, rig.handler, http.MethodDelete, accessPath, nil, rootAuthor); removed.Code != http.StatusOK {
		t.Fatalf("row %s, recipient %s: remove %s from %s: %d %s", rowName, rootAuthor, viewerPerson, project, removed.Code, removed.Body)
	}

	httpReplay := sendReply()
	if httpReplay.Code != http.StatusNotFound {
		t.Fatalf("row %s, recipient %s: HTTP replay after project loss = %d %s, want 404", rowName, rootAuthor, httpReplay.Code, httpReplay.Body)
	}
	if strings.Contains(httpReplay.Body.String(), rootAuthor) {
		t.Errorf("row %s, recipient %s: HTTP 404 replay body named root author: %s", rowName, rootAuthor, httpReplay.Body)
	}

	postLossViewer, err := access.ResolveCaller(ctx, rig.database.Pool, model.Actor{
		Kind: "session", ID: askWriter, Owner: new(viewerPerson), Proven: true,
		Credential: &model.Credential{Session: askWriter, Projects: []string{project}},
	})
	if err != nil {
		t.Fatalf("row %s, recipient %s: resolve post-loss viewer for %s/%s: %v", rowName, rootAuthor, askWriter, viewerPerson, err)
	}
	if !postLossViewer.AnyPrivate || !postLossViewer.Open || slices.Contains(postLossViewer.Sees, project) {
		t.Fatalf("row %s, recipient %s: want an open full-member viewer without %s while %s is private, got %#v", rowName, rootAuthor, project, project, postLossViewer)
	}
	var personVisible bool
	if err := rig.database.Pool.QueryRow(ctx, "select "+access.PersonClause("$1::text", "$2"), rootAuthor, access.VisibilityArgument(postLossViewer)).Scan(&personVisible); err != nil {
		t.Fatalf("row %s, recipient %s: judge %s with PersonClause: %v", rowName, rootAuthor, rootAuthor, err)
	}
	if !personVisible {
		t.Fatalf("row %s, recipient %s: PersonClause hid %s from full-member viewer %#v, want visible", rowName, rootAuthor, rootAuthor, postLossViewer)
	}
	postLossCtx := store.WithViewer(ctx, postLossViewer)
	var visibleRows int
	if err := rig.served.deps.Store.Pool.QueryRow(postLossCtx, `select count(*) from messages where id in ($1::uuid, $2::uuid)`, root.ID, baselineReply.ID).Scan(&visibleRows); err != nil {
		t.Fatalf("row %s, recipient %s: check request-pool visibility of direct thread: %v", rowName, rootAuthor, err)
	}
	if visibleRows != 0 {
		t.Fatalf("row %s, recipient %s: request pool still sees %d rows of the private-source direct thread after losing %s, want 0", rowName, rootAuthor, visibleRows, project)
	}

	replayed := rig.served.replayedWriteRecipients(postLossCtx, &baseline)
	if replayed.EventIDs == nil || len(replayed.EventIDs) != 0 {
		t.Fatalf("row %s, recipient %s: want no event id of %v left once the viewer may not read it, got %v", rowName, rootAuthor, baseline.EventIDs, replayed.EventIDs)
	}
	if replayed.Known {
		t.Errorf("row %s, recipient %s: replayed known = true, want false once its one event is unreadable: %#v", rowName, rootAuthor, replayed)
	}
	named := slices.ContainsFunc(replayed.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "person" && item.ID == rootAuthor
	})
	if named {
		t.Errorf("row %s, recipient %s: replayed items name root author %s, whom only an event the viewer may not read reached, want it left out: %#v", rowName, rootAuthor, rootAuthor, replayed)
	}
}

func TestWriteRecipientsCanonical204Negotiation(t *testing.T) {
	t.Parallel()
	for _, firstPrefers := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodDelete, "/api/v2/follower", nil)
		if firstPrefers {
			request.Header.Set("Prefer", recipientPreference)
		}
		canonical := &keyedAnswer{w: httptest.NewRecorder(), request: request}
		(&server{}).nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})(canonical, request)
		if canonical.finalStatus() != http.StatusNoContent || canonical.body.Len() != 0 || canonical.Header().Get("Content-Type") != "" {
			t.Fatalf("old SQL reader would receive %d %q %v", canonical.finalStatus(), canonical.body.Bytes(), canonical.Header())
		}
		for _, preferred := range []bool{false, true} {
			request.Header.Del("Prefer")
			if preferred {
				request.Header.Set("Prefer", recipientPreference)
			}
			response := httptest.NewRecorder()
			if err := deliverWriteAnswer(response, request, canonical.finalStatus(), canonical.Header(), canonical.body.Bytes(), canonical.recipients); err != nil {
				t.Fatal(err)
			}
			if !preferred {
				if response.Code != http.StatusNoContent || response.Body.Len() != 0 || response.Header().Get("Content-Type") != "" {
					t.Fatalf("unpreferred 204: %d %q %v", response.Code, response.Body.Bytes(), response.Header())
				}
			} else {
				var answer struct {
					Value      json.RawMessage        `json:"value"`
					Recipients *model.WriteRecipients `json:"write_recipients"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK ||
					string(answer.Value) != "null" || answer.Recipients == nil || !answer.Recipients.Known {
					t.Fatalf("preferred 204: %d %q (%v)", response.Code, response.Body.Bytes(), err)
				}
			}
		}
	}
}

func TestWriteAnswerMergesVaryWithoutLeakingMetadata(t *testing.T) {
	t.Parallel()
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		if preferred {
			request.Header.Set("Prefer", recipientPreference)
		}
		response := httptest.NewRecorder()
		response.Header().Add("Vary", "Accept-Encoding")
		response.Header().Add("Vary", "Dispatch-Trees, X-Outer")
		headers := http.Header{
			"Vary":                    {"X-Handler, prefer", "Prefer"},
			canonicalWriteValueHeader: {"OK"},
		}
		if err := deliverWriteAnswer(response, request, http.StatusOK, headers, []byte("[]\n"), &model.WriteRecipients{Known: true}); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for _, line := range response.Header().Values("Vary") {
			for _, name := range strings.Split(line, ",") {
				counts[strings.ToLower(strings.TrimSpace(name))]++
			}
		}
		for _, name := range []string{"accept-encoding", "dispatch-trees", "x-outer", "x-handler", "prefer"} {
			if counts[name] != 1 {
				t.Errorf("Vary %s occurs %d times: %v", name, counts[name], response.Header().Values("Vary"))
			}
		}
		if response.Header().Get(canonicalWriteValueHeader) != "" {
			t.Fatal("internal canonical marker reached a client")
		}
	}
}

func TestKeyedRecipientAnswersKeepRollbackWireShape(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   any
		want   string
	}{
		{"204", http.StatusNoContent, nil, ""},
		{"array", http.StatusOK, []string{"<>&", "séance 雪"}, "[\"\\u003c\\u003e\\u0026\",\"séance 雪\"]\n"},
	} {
		for _, firstPrefers := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/firstPrefers=%t", row.name, firstPrefers), func(t *testing.T) {
				var rig *keyedRig
				rig = newKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
					rig.server.nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Add("Vary", "X-Handler")
						if row.status == http.StatusNoContent {
							w.WriteHeader(row.status)
						} else {
							WriteJSON(w, row.status, row.body)
						}
					})(w, r)
				})
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Vary", "Accept-Encoding")
					w.Header().Add("Vary", "Dispatch-Trees")
					rig.handler.ServeHTTP(w, r)
				})
				for attempt, preferred := range []bool{firstPrefers, !firstPrefers, firstPrefers} {
					request := httptest.NewRequest(http.MethodPost, "/test/a/writes", nil)
					request.Header.Set("X-Dispatch-User", "alice")
					request.Header.Set("Idempotency-Key", "wire-shape")
					if preferred {
						request.Header.Set("Prefer", recipientPreference)
					}
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if !preferred {
						if response.Code != row.status || response.Body.String() != row.want {
							t.Fatalf("unpreferred answer: %d %q; want %d %q", response.Code, response.Body.String(), row.status, row.want)
						}
					} else {
						var envelope struct {
							Value      json.RawMessage        `json:"value"`
							Recipients *model.WriteRecipients `json:"write_recipients"`
						}
						if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK ||
							envelope.Recipients == nil || !envelope.Recipients.Known {
							t.Fatalf("preferred answer: %d %q (%v)", response.Code, response.Body.String(), err)
						}
					}
					if replayed(response) != (attempt > 0) || rig.runs.Load() != 1 {
						t.Fatalf("attempt %d: replayed=%t runs=%d", attempt, replayed(response), rig.runs.Load())
					}
					var status int
					var headers http.Header
					var body []byte
					if err := rig.database.Pool.QueryRow(t.Context(), `
						select status, headers, response from request_keys where login = 'alice' and idempotency_key = 'wire-shape'
					`).Scan(&status, &headers, &body); err != nil {
						t.Fatal(err)
					}
					if status != row.status || string(body) != row.want {
						t.Fatalf("rollback SQL reader: %d %q; want %d %q", status, body, row.status, row.want)
					}
					takeSuccessorValues(headers)
					takeFilePickerUpload(headers)
					for name := range headers {
						if strings.Contains(name, " ") || strings.EqualFold(name, canonicalWriteValueHeader) {
							t.Fatalf("rollback reader exposes private metadata: %q", name)
						}
					}
					for _, name := range []string{"Accept-Encoding", "Dispatch-Trees", "X-Handler", "Prefer"} {
						if !strings.Contains(strings.Join(headers.Values("Vary"), ","), name) {
							t.Fatalf("rollback reader loses Vary %s: %v", name, headers)
						}
					}
				}
			})
		}
	}
}

func TestWriteRecipientsDeliverAnArrayPastTheKeptLimit(t *testing.T) {
	t.Parallel()
	value := []string{strings.Repeat("x", keyedAnswerKept)}
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/array", nil)
		if preferred {
			request.Header.Set("Prefer", recipientPreference)
		}
		response := httptest.NewRecorder()
		answer := &keyedAnswer{w: response, request: request}
		(&server{}).nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, value)
		})(answer, request)
		answer.deliver()
		if !answer.passed || answer.body.Len() != 0 || response.Code != http.StatusOK {
			t.Fatalf("large answer: passed=%t kept=%d status=%d", answer.passed, answer.body.Len(), response.Code)
		}
		if !preferred {
			want := "[\"" + value[0] + "\"]\n"
			if response.Body.String() != want {
				t.Fatal("large unpreferred array lost its bytes")
			}
		} else {
			var envelope struct {
				Value      []string               `json:"value"`
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil ||
				!slices.Equal(envelope.Value, value) || envelope.Recipients == nil || !envelope.Recipients.Known {
				t.Fatalf("large preferred answer lost its value or recipients (%v)", err)
			}
		}
	}
}

func TestKeyedNonObjectAnswersKeepWholeRecipientsAndMaskEachReader(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			world := newActorSightWorld(t)
			var open, hushed int64
			if err := world.database.Pool.QueryRow(t.Context(), `
				select (select min(id) from events where issue_key = $1),
				       (select min(id) from events where project_key = $2)
			`, world.issue, rlsHush).Scan(&open, &hushed); err != nil {
				t.Fatal(err)
			}
			world.served.deps.ResolveWriteDestinations = func(_ context.Context, _ *store.Store, ids []int64) ([]model.WriteEventDestinations, error) {
				var selected []model.WriteEventDestinations
				for _, id := range ids {
					item := model.WriteRecipient{Kind: "session", ID: sightHidden, State: "routed"}
					if id == hushed {
						item = model.WriteRecipient{Kind: "person", ID: rlsOwner, State: "inbox"}
					}
					selected = append(selected, model.WriteEventDestinations{Event: model.Event{ID: id}, Items: []model.WriteRecipient{item}})
				}
				return selected, nil
			}
			actor := model.Actor{Kind: "session", ID: sightHidden, Origin: &model.ActorOrigin{SessionTitle: sightHiddenTitle}}
			value := []model.Actor{actor}
			canonical, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			canonical = append(canonical, '\n')
			if status == http.StatusNoContent {
				canonical = []byte{}
			}
			const pattern, path = "/test/{thing}/recipient-wire", "/test/thing/recipient-wire"
			route := v1Route(world.served, routeDecl{Method: http.MethodPost, Pattern: pattern,
				Shape: routeShape{Status: status, Response: value}}, nil)
			var runs int
			handler := routeContext(viewed(world.served, world.served.sightedAnswers(world.served.keyedWrites(route,
				world.served.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
					runs++
					events.ObserveCommitted(r.Context(), model.Event{ID: open}, model.Event{ID: hushed})
					w.Header().Set("Content-Length", fmt.Sprint(len(canonical)))
					if status == http.StatusNoContent {
						w.WriteHeader(status)
					} else {
						WriteJSON(w, status, value)
					}
				}),
			))))
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, withMountedRoute(route, loneCRWarner{}, handler))
			send := func(key string, preferred, hidden bool) {
				t.Helper()
				request := withPerson(brokerRequest(t, http.MethodPost, path, map[string]string{}, "", ""), rlsMember)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				if preferred {
					request.Header.Set("Prefer", recipientPreference)
				}
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				wantStatus := status
				if preferred {
					wantStatus = http.StatusOK
				}
				if response.Code != wantStatus {
					t.Fatalf("%s preferred=%t: %d %s, want %d", key, preferred, response.Code, response.Body, wantStatus)
				}
				var answered []model.Actor
				if preferred {
					var envelope struct {
						Value      []model.Actor          `json:"value"`
						Recipients *model.WriteRecipients `json:"write_recipients"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Recipients == nil {
						t.Fatalf("decode preferred answer %s: %v", response.Body, err)
					}
					answered = envelope.Value
					audience := envelope.Recipients
					if hidden {
						if audience.Known || len(audience.Items) != 0 || !slices.Equal(audience.EventIDs, []int64{open}) {
							t.Errorf("hidden reader's audience = %+v, want nobody, only event %d and known false", audience, open)
						}
					} else if !audience.Known || len(audience.Items) != 2 || !slices.Equal(audience.EventIDs, []int64{open, hushed}) {
						t.Errorf("visible reader's audience = %+v, want the complete record", audience)
					}
				} else if status != http.StatusNoContent {
					if err := json.Unmarshal(response.Body.Bytes(), &answered); err != nil {
						t.Fatal(err)
					}
				} else if response.Body.Len() != 0 {
					t.Errorf("unpreferred 204 has a body: %s", response.Body)
				}
				if status != http.StatusNoContent {
					want := value
					if hidden {
						want = []model.Actor{{Kind: "session", ID: sightHidden}}
					}
					if !reflect.DeepEqual(answered, want) {
						t.Errorf("array's actors = %+v, want %+v", answered, want)
					}
				}
				var kept []byte
				var headers http.Header
				var keptStatus int
				if err := world.database.Pool.QueryRow(t.Context(), `
					select status, headers, response from request_keys where login = $1 and idempotency_key = $2
				`, rlsMember, key).Scan(&keptStatus, &headers, &kept); err != nil {
					t.Fatal(err)
				}
				record := takeStoredWriteRecipients(headers)
				if keptStatus != status || !bytes.Equal(kept, canonical) || record == nil || !record.Known ||
					len(record.Items) != 2 || !slices.Equal(record.EventIDs, []int64{open, hushed}) {
					t.Errorf("key keeps status=%d body=%s audience=%+v, want the canonical status, whole array and whole audience", keptStatus, kept, record)
				}
				for name := range response.Header() {
					if strings.Contains(name, " ") || strings.EqualFold(name, canonicalWriteValueHeader) {
						t.Errorf("private metadata reached the reader: %q", name)
					}
				}
			}
			send("before", false, false)
			world.hush(t)
			for _, key := range []string{"before", "after"} {
				for _, preferred := range []bool{true, false} {
					send(key, preferred, true)
				}
			}
			listOnProject(t, world.database, rlsHush, "person", rlsMember)
			for _, key := range []string{"before", "after"} {
				send(key, true, false)
			}
			if runs != 2 {
				t.Errorf("handler ran %d times, want once for each key", runs)
			}
		})
	}
}

func TestWriteRecipientsReduceAnArrayBeforeStreamingPastTheKeptLimit(t *testing.T) {
	t.Parallel()
	world := newActorSightWorld(t)
	world.hush(t)
	value := []struct {
		Actor   model.Actor `json:"actor"`
		Padding string      `json:"padding"`
	}{{Actor: model.Actor{Kind: "session", ID: sightHidden, Origin: &model.ActorOrigin{SessionTitle: sightHiddenTitle}},
		Padding: strings.Repeat("x", keyedAnswerKept)}}
	for _, preferred := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodPost, "/array", nil)
		request = request.WithContext(store.WithViewer(t.Context(), personViewer(t, world.database, rlsMember)))
		if preferred {
			request.Header.Set("Prefer", recipientPreference)
		}
		response := httptest.NewRecorder()
		answer := &keyedAnswer{w: response, request: request, sight: &answerSight{server: world.served, request: request}}
		world.served.nameWriteRecipients(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1")
			WriteJSON(w, http.StatusOK, value)
		})(answer, request)
		answer.deliver()
		if !answer.passed || !answer.streamed || answer.body.Len() != 0 || len(answer.sent) != 0 {
			t.Errorf("large reduced answer retains bytes: passed=%t streamed=%t kept=%d sent=%d",
				answer.passed, answer.streamed, answer.body.Len(), len(answer.sent))
		}
		body := response.Body.Bytes()
		if preferred {
			var envelope struct {
				Value      json.RawMessage        `json:"value"`
				Recipients *model.WriteRecipients `json:"write_recipients"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil || envelope.Recipients == nil || !envelope.Recipients.Known {
				t.Fatalf("decode large preferred answer: %v", err)
			}
			body = envelope.Value
		}
		var shown []struct {
			Actor   model.Actor `json:"actor"`
			Padding string      `json:"padding"`
		}
		if err := json.Unmarshal(body, &shown); err != nil || len(shown) != 1 ||
			!reflect.DeepEqual(shown[0].Actor, model.Actor{Kind: "session", ID: sightHidden}) || shown[0].Padding != value[0].Padding {
			t.Fatalf("large array lost its value or disclosed the hidden actor: %v", err)
		}
		if response.Header().Get("Content-Length") != "" || strings.Contains(response.Body.String(), sightHiddenTitle) {
			t.Error("large reduced answer kept a stale length or hidden actor metadata")
		}
	}
}
