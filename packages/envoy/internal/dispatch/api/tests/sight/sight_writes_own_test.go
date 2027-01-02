//go:build testhooks

package sight_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (w *sightWalk) own(writer sightCaller, person string, past *sightPast) {
	w.t.Helper()
	visible, hidden, cited, above := w.routed.visible.Key, w.f.HiddenSession, w.cited(), w.routed.above.Key
	const post, put, patch, remove = http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete
	trees := map[string]string{texttrees.Header: "1"}
	send := func(as sightCaller, step, method, pattern, path string, body map[string]any, pair bool, sent ...string) *httptest.ResponseRecorder {
		w.t.Helper()
		sent = append(sightHeldBy(path, body, sent), cited)
		return w.try(as, "", sightWrite{step: step, method: method, pattern: pattern, path: path, body: body, headers: trees, sent: sent, pair: pair})
	}
	ask := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return send(writer, step, method, pattern, path, body, false)
	}
	named := []string{above, w.routed.below.Key, w.routed.waiting.Key, hidden, w.f.Hidden.Comment, w.f.Hidden.Ask, w.f.Hidden.Document}
	pair := func(step, method, pattern, path string, body map[string]any) *httptest.ResponseRecorder {
		w.t.Helper()
		return send(writer, step, method, pattern, path, body, true, named...)
	}

	for _, v := range []string{"/api/v1", "/api/v2"} {
		ask("the rank of visible issues beside hidden ones", post, v+"/delivery-rank", v+"/delivery-rank", map[string]any{"issues": []string{visible, w.f.Seen.Issue, w.f.SeenWaiting}})
		pair("the rank of visible and hidden issues", post, v+"/delivery-rank", v+"/delivery-rank", map[string]any{"issues": []string{visible, above, w.routed.waiting.Key}})
	}
	const opened = "/api/v2/search-records/{id}/opened-hits"
	if past.search != "" && past.hit.ID != "" {
		pair("a hidden hit of an earlier own search opened", post, opened, strings.Replace(opened, "{id}", past.search, 1),
			map[string]any{"kind": past.hit.Kind, "id": past.hit.ID, "rank": past.hit.Rank})
	}
	found := w.send(writer, sightWrite{step: "an own search", method: http.MethodGet, path: "/api/v2/search-results?q=visible"})
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
	if search, hit := sightHitOf(found, func(sightHit) bool { return true }); search != "" && hit.ID != "" {
		ask("a visible hit of an own search opened", post, opened, strings.Replace(opened, "{id}", search, 1), map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": hit.Rank})
	}

	text := "See dispatch://" + above + ", dispatch://" + above + "/spec and [the notes](dispatch://" + apitest.SightHidden + "/artifact/notes.md)."
	for route, body := range map[string]map[string]any{
		"/api/v1/markdown/round-trip": {"markdown": text}, "/api/v2/markdown-round-trips": {"markdown": text},
		"/api/v1/markdown/file-round-trip": {"file": []byte(text)}, "/api/v2/markdown-file-round-trips": {"file": []byte(text)},
	} {
		send(writer, "a text that names hidden addresses", post, route, route, body, body["file"] == nil, append(named, text)...)
	}
	const roundTrips = "/api/v2/markdown-round-trips"
	send(writer, "a file that names hidden addresses", post, roundTrips, roundTrips, map[string]any{"file": []byte(text)}, false, append(named, text)...)

	const requests, runs = "/api/v2/going-requests", "/api/v2/going-runs"
	about := func(issue, project string) map[string]any {
		return map[string]any{"path": "/issues/" + issue, "project": project, "issue": issue}
	}
	asked := sightMadeID(ask("a question to the command bar that cites a hidden issue", post, requests, requests, map[string]any{"words": "What of dispatch://" + cited + "?", "project": apitest.SightSeen, "context": about(visible, apitest.SightSeen)}))
	pair("a question to the command bar about the hidden project", post, requests, requests, map[string]any{"words": "What stands there?", "project": apitest.SightHidden})
	pair("a question to the command bar from a hidden issue's page", post, requests, requests, map[string]any{"words": "What stands there?", "context": about(above, apitest.SightHidden)})
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
	if asked != "" {
		ask("that question withdrawn", put, requests+"/{id}/cancellation", requests+"/"+asked+"/cancellation", map[string]any{"reason": "stopped"})
	}
	const assistant = "/api/v2/assistant-runs"
	question := "What of dispatch://" + cited + "?"
	asked = sightMadeID(ask("a question to the assistant that cites a hidden issue", post, assistant, assistant, map[string]any{"kind": "question", "words": question, "project": apitest.SightSeen, "context": about(visible, apitest.SightSeen)}))
	pair("a question to the assistant about the hidden project", post, assistant, assistant, map[string]any{"kind": "question", "words": "What stands there?", "project": apitest.SightHidden})
	pair("a question to the assistant from a hidden issue's page", post, assistant, assistant, map[string]any{"kind": "question", "words": "What stands there?", "context": about(above, apitest.SightHidden)})
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
	if asked != "" {
		send(writer, "that question to the assistant withdrawn", patch, assistant+"/{id}", assistant+"/"+asked, map[string]any{"state": "withdrawn", "reason": "stopped"}, false, question)
	}

	bar, unlisted := writer, writer
	if writer.agent == nil {
		unlisted.bearer = testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, person, model.ScopePerson)
		bar.bearer = cmp.Or(past.bearer, unlisted.bearer)
	}
	stop := func(by sightCaller, response *httptest.ResponseRecorder, twin string) {
		if run := sightMadeID(response); run != "" {
			w.try(by, "", sightWrite{step: "an own run stopped", method: put, pattern: runs + "/{id}/state", path: runs + "/" + run + "/state", twin: twin,
				body: map[string]any{"state": "stopped"}, headers: trees, sent: []string{cited}, again: true})
		}
	}
	citing := map[string]any{"words": "Look at dispatch://" + cited + ".", "context": about(visible, apitest.SightSeen)}
	cites := send(unlisted, "a run that cites a hidden issue", post, runs, runs, citing, false)
	if writer.agent != nil {
		byToken := sightCaller{who: writer.who, bearer: testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, person, model.ScopePerson)}
		cites = w.made(byToken, sightWrite{step: "a run of the agent's person", method: post, path: runs, headers: trees, body: citing})
	}
	stop(unlisted, cites, "")
	const nobodysPage = "a run from the page of an issue that nobody made"
	nobodys, twin := w.send(bar, sightWrite{step: nobodysPage, method: post, path: runs, headers: trees, body: map[string]any{"words": "Look at it.", "context": about("ZNOPE-1", "ZNOPE")}}), ""
	if elsewhere := sightMadeID(nobodys); elsewhere != "" {
		twin = runs + "/" + elsewhere + "/state"
	} else if writer.agent == nil && nobodys.Code != http.StatusNotFound {
		w.t.Errorf("%s, as %s: %d %.300s, want a run or a 404", nobodysPage, writer.who, nobodys.Code, nobodys.Body.String())
	}
	stop(bar, send(bar, "a run from a hidden issue's page", post, runs, runs, map[string]any{"words": "Look at it.", "context": about(above, apitest.SightHidden)}, true, named...), twin)
	if past.run != "" {
		at := runs + "/" + past.run
		stop(bar, send(bar, "a run that goes on from an own run about a hidden issue", post, runs, runs, map[string]any{"words": "Go on.", "continues": past.run}, false), "")
		for how, reader := range map[string]sightCaller{"": writer, ", by a personal token": bar} {
			if how != "" && writer.agent != nil {
				continue
			}
			send(reader, "an own run about a hidden issue read"+how, http.MethodGet, runs+"/{id}", at, nil, false)
			send(reader, "the plan of an own run about a hidden issue read"+how, http.MethodGet, runs+"/{id}/plan", at+"/plan", nil, false)
		}
	}
	judged := func(whose, run string) {
		if run == "" {
			return
		}
		at := runs + "/" + run
		ask("the plan of "+whose+" approved", put, runs+"/{id}/plan-review", at+"/plan-review", map[string]any{"decision": "approve", "plan": 1, "version": "v1", "rows": []map[string]any{{"row": 0, "tick": true}}})
		ask("the plan of "+whose+" refused", put, runs+"/{id}/plan-review", at+"/plan-review", map[string]any{"decision": "reject", "plan": 1, "version": "v1"})
		ask("the plan of "+whose+" undone", put, runs+"/{id}/reversal", at+"/reversal", nil)
		at = assistant + "/" + run
		ask("the plan of "+whose+" approved", put, assistant+"/{id}/plan-review", at+"/plan-review", map[string]any{"decision": "approve", "plan": 1, "version": "v1", "rows": []map[string]any{{"row": 0, "tick": true}}})
		ask("the plan of "+whose+" refused", put, assistant+"/{id}/plan-review", at+"/plan-review", map[string]any{"decision": "reject", "plan": 1, "version": "v1"})
		ask("the plan of "+whose+" undone", put, assistant+"/{id}/reversal", at+"/reversal", nil)
	}
	judged("an own run that cites a hidden issue", sightMadeID(cites))
	judged("an own run about a hidden issue", past.run)

	box := testserver.NewBrokerCaller(w.t)
	boxSession, boxToken := uuid.NewString(), "a-box-token-of-"+writer.who
	answer := apitest.PersonScopedTokenAnswer(box.Jkt)
	answer.Person, answer.Session, answer.Machine, answer.Projects = person, boxSession, "box@project.iam.gserviceaccount.com", []string{apitest.SightSeen}
	w.tour.BrokerSays(boxToken, answer)
	const proof = "the registration proof of the walk"
	w.tour.MoveRegistrations.Store(boxSession, map[string]string{"session_id": boxSession, "registration_principal": "person:" + person, "key_thumbprint": box.Jkt, "proof_hash": apitest.MoveProofHash(proof)})
	boxed := writer
	boxed.agent = &testserver.TourCaller{Token: boxToken, Broker: box}
	send(boxed, "a move of the own box session", post, "/api/v2/session-moves", "/api/v2/session-moves", map[string]any{"sandbox_uid": uuid.NewString(), "registration_proof": proof}, false)
	user, topic := model.Actor{Kind: "user", ID: "alice"}, contracts.LegacyDispatchIssueSubject(above, ">")
	noteSight(w.judge.own, writer.who, sightOwnTopic+topic)
	request := testserver.SeedUnsubscribeEvent(w.t, w.tour.Database, core.IssueOwnerForTest(above), "subscription.removed", user, model.SubscriptionRemovedEventPayload{
		SessionID: boxSession, By: user, Topics: []string{topic}}, time.Time{})
	const unsubscribe = "/api/v2/agents/{session_id}/unsubscribe-requests"
	sessions := strings.Replace(unsubscribe, "{session_id}", boxSession, 1)
	send(boxed, "the requests to the own session to leave a hidden issue", http.MethodGet, unsubscribe, sessions, nil, false)
	send(boxed, "the report that the own session left a hidden issue", put, unsubscribe+"/{event_id}/report", sessions+"/"+events.EnvelopeEventID(request.ID)+"/report", nil, false)

	for at, v := range []string{"/api/v1", "/api/v2"} {
		tokens := v + "/me/agent-tokens"
		pair("a token that lists the hidden project", post, tokens, tokens, map[string]any{"name": "a new token", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.SightHidden}})
		listing := map[string]any{"name": "a visible token", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.SightSeen}}
		made := ask("a token that lists a visible project", post, tokens, tokens, listing)
		if writer.agent != nil {
			made = w.made(sightCaller{who: writer.who, login: person}, sightWrite{step: "a token of the agent's person", method: post, path: tokens, body: listing})
		}
		ends := func(whose, token string) {
			if token == "" {
				return
			}
			ask(whose+" changed", patch, tokens+"/{id}", tokens+"/"+token, map[string]any{"scopes": []string{model.ScopePerson}})
			ask(whose+" deleted", remove, tokens+"/{id}", tokens+"/"+token, nil)
			ask(whose+" revoked", remove, "/api/v2/tokens/{id}", "/api/v2/tokens/"+token, nil)
		}
		ends("an own new token", sightMadeID(made))
		if at < len(past.tokens) {
			ends("an own earlier token that lists HIDDEN", past.tokens[at])
		}
	}
	ask("an own GitHub account removed", remove, "/api/v2/me/github-account", "/api/v2/me/github-account", nil)
	const push = "/api/v2/me/push-subscriptions"
	w.try(writer, "", sightWrite{step: "an own push address", method: post, pattern: push, path: push, body: apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"), headers: map[string]string{"Origin": apitest.TestServerURL}})
	ask("the own push address removed", remove, push+"/{id}", push+"/"+apitest.PushTestEndpointID, nil)
	ask("an own sign-in ended", remove, "/api/v2/me/signins/{id}", "/api/v2/me/signins/"+uuid.NewString(), nil)
	ask("an own machine login ended", remove, "/api/v2/machine-logins/{id}", "/api/v2/machine-logins/"+uuid.NewString(), nil)
}

func (w *sightWalk) made(maker sightCaller, write sightWrite) *httptest.ResponseRecorder {
	w.t.Helper()
	response := w.send(maker, write)
	if sightMadeID(response) == "" {
		w.t.Errorf("%s, for %s: %d %.300s, want it made", write.step, maker.who, response.Code, response.Body.String())
	}
	return response
}

func sightHeldBy(path string, body map[string]any, ids []string) []string {
	text := path
	for _, value := range body {
		if file, raw := value.([]byte); raw {
			text += " " + string(file)
		} else if encoded, err := json.Marshal(value); err == nil {
			text += " " + string(encoded)
		}
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return !regexp.MustCompile(regexp.QuoteMeta(id) + `(\D|$)`).MatchString(text)
	})
}

func (w *sightWalk) walkOwn() {
	w.t.Helper()
	w.reset()
	for _, writer := range w.some(w.member, w.outsider, w.restricted, w.agent, w.noList) {
		person, past := writer.login, w.routed.past[writer.who]
		if person == "" {
			person = w.world.agentsPerson()
		}
		if past == nil {
			past = &sightPast{}
		}
		w.own(writer, person, past)
	}
	if w.world == sightWhilePrivate {
		verified := sightCaller{who: "outsider-verified", login: apitest.TourPrincipalLogin}
		if signedIn := w.send(verified, sightWrite{step: "a verified sign-in", method: http.MethodGet, path: "/api/v2/me"}); signedIn.Code != http.StatusOK {
			w.t.Errorf("seed a verified sign-in: %d %.300s", signedIn.Code, signedIn.Body.String())
		}
		w.try(verified, "", sightWrite{step: "a verified person's GitHub account removed", method: http.MethodDelete, pattern: "/api/v2/me/github-account", path: "/api/v2/me/github-account"})
	}
	w.reset()
}
