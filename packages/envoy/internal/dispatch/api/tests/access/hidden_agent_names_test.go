//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const otherSecretAgent = "session-of-HIDDEN-0002"

type claimWrite struct {
	name string
	send func(issue, login, key string) *httptest.ResponseRecorder
}

func (w *agentWorld) claimedBy(t *testing.T, issue, session string) {
	t.Helper()
	response := apitest.BearerRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session, "origin": agentOrigin(agentTitles[session])},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s claims %s: %d %s", session, issue, response.Code, response.Body)
	}
}

func (w *agentWorld) claimWrites(t *testing.T) []claimWrite {
	return []claimWrite{
		{"a claim", func(issue, login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{}, login, key)
		}},
		{"a claim of version 2", func(issue, login, key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{}, login, key)
		}},
		{"a claim in the problem form", func(issue, login, key string) *httptest.ResponseRecorder {
			response := apitest.KeyedRequest(t, w.problemClaim, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{}, login, key)
			requireProblemOfItsError(t, "a claim in the problem form", response)
			return response
		}},
	}
}

func requireProblemOfItsError(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	problem := apitest.DecodeBody[struct {
		Detail string `json:"detail"`
		Error  string `json:"error"`
	}](t, response)
	if response.Header().Get("Content-Type") != apirefusal.ProblemContentType || problem.Error == "" || problem.Detail != problem.Error {
		t.Errorf("%s: %s %s, want a problem whose detail is its error", what, response.Header().Get("Content-Type"), response.Body)
	}
}

func claimRefusalOf(t *testing.T, what string, response *httptest.ResponseRecorder, code string) core.IssueClaimedError {
	t.Helper()
	refusal := apitest.DecodeBody[core.IssueClaimedError](t, response)
	if response.Code != http.StatusConflict || refusal.Code != code || refusal.Claim == nil {
		t.Fatalf("%s: %d %s, want 409 %s with the claim", what, response.Code, response.Body, code)
	}
	return refusal
}

func TestAClaimsRefusalNamesItsHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		w.claimedBy(t, w.Seen.Issue, secretAgent)
		w.claimedBy(t, w.SeenWaiting, seenAgent)
		for _, write := range w.claimWrites(t) {
			for _, issue := range []string{w.Seen.Issue, w.SeenWaiting} {
				openly[write.name+issue] = write.send(issue, apitest.SightOutsider, "").Body.String()
			}
		}
	})
	hidden := model.Actor{Kind: "system", ID: "dispatch"}
	for _, write := range w.claimWrites(t) {
		for issue, title := range map[string]string{w.Seen.Issue: secretTitle, w.SeenWaiting: seenTitle} {
			key := uuid.NewString()
			keys := []string{"", key, key}
			var full core.IssueClaimedError
			for attempt, key := range keys {
				told := write.send(issue, apitest.SightControl, key)
				full = claimRefusalOf(t, write.name+" of who sees the holder", told, "ISSUE_CLAIMED")
				if told.Body.String() != openly[write.name+issue] || !strings.Contains(full.Error, title) || full.Claim.Actor.Origin == nil {
					t.Errorf("%s of who sees the holder: %s, want the refusal that a public deployment gives: %s", write.name, told.Body, openly[write.name+issue])
				}
				if apitest.Replayed(told) != (attempt == 2) {
					t.Errorf("%s of who sees the holder, sent %d times before: %v, want a repeat of the third alone", write.name, attempt, told.Header())
				}
			}
			for attempt, key := range keys {
				response := write.send(issue, apitest.SightOutsider, key)
				if apitest.Replayed(response) != (attempt == 2) {
					t.Errorf("%s of an outsider, sent %d times before: %v, want a repeat of the third alone", write.name, attempt, response.Header())
				}
				refusal := claimRefusalOf(t, write.name+" of an outsider", response, "ISSUE_CLAIMED")
				if refusal.Claim.At != full.Claim.At || strings.Contains(response.Body.String(), strings.Fields(title)[0]) {
					t.Errorf("%s of an outsider: %s, want the time of %s and none of its title or place", write.name, response.Body, full.Error)
				}
				if issue == w.Seen.Issue {
					requireNamesNoSecret(t, write.name+" of an outsider", response.Body.String())
					if refusal.Claim.Actor != hidden {
						t.Errorf("%s names the holder %+v, want %+v", write.name, refusal.Claim.Actor, hidden)
					}
				} else if want := (model.Actor{Kind: "session", ID: seenAgent}); refusal.Claim.Actor != want || !strings.Contains(refusal.Error, seenAgent) {
					t.Errorf("%s of an outsider: %s, want the holder %+v in the claim and in the sentence", write.name, response.Body, want)
				}
			}
		}
	}

	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Projects = []string{apitest.SightSeen}
	w.Rig.Broker.Says("agent-of-SEEN", token)
	path := "/api/v1/issues/" + w.Seen.Issue + "/claim"
	release := w.Rig.Serve(caller.Presenting(t, http.MethodDelete, path, "agent-of-SEEN", map[string]any{}))
	if refusal := claimRefusalOf(t, "a release by an agent of SEEN", release, "ISSUE_CLAIMED"); refusal.Claim.Actor != hidden {
		t.Errorf("a release names the holder %+v, want %+v", refusal.Claim.Actor, hidden)
	}
	requireNamesNoSecret(t, "a release by an agent of SEEN", release.Body.String())

	w.tie(t, seenAgent, apitest.SightOutsider)
	for _, write := range w.claimWrites(t) {
		if read := write.send(w.SeenWaiting, apitest.SightOutsider, "").Body.String(); read != openly[write.name+w.SeenWaiting] {
			t.Errorf("%s of who may read the holder's conversation: %s, want %s", write.name, read, openly[write.name+w.SeenWaiting])
		}
	}
}

func TestAContendedClaimNamesItsHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.Seen.Issue, secretAgent) })
	w.place(t, otherSecretAgent, apitest.SightHidden)
	w.tie(t, otherSecretAgent, apitest.SightControl)
	var lookups atomic.Int32
	w.listener.set(func(l *agentListener) {
		l.onLookup = func() {
			holder := []string{secretAgent, otherSecretAgent}[lookups.Add(1)%2]
			if _, err := w.Rig.Database.Pool.Exec(context.Background(), `
				update issues set claimed_at = now(), claimed_by = jsonb_build_object(
					'kind', 'session', 'id', $2::text, 'origin', jsonb_build_object('session_title', $3::text))
				where key = $1`, w.Seen.Issue, holder, secretTitle); err != nil {
				t.Errorf("hand the claim to %s: %v", holder, err)
			}
		}
	})
	for _, write := range w.claimWrites(t) {
		if told := claimRefusalOf(t, write.name+" of who sees the holder", write.send(w.Seen.Issue, apitest.SightControl, ""), "CLAIM_CONTENDED"); told.Claim.Actor.Kind != "session" ||
			!strings.Contains(told.Error, told.Claim.Actor.ID+" ("+secretTitle+")") {
			t.Errorf("%s of who sees the holder: %+v, want the holder and its title", write.name, told)
		}
		key := uuid.NewString()
		for _, key := range []string{"", key, key} {
			response := write.send(w.Seen.Issue, apitest.SightOutsider, key)
			requireNamesNoSecret(t, write.name+" of an outsider", strings.ReplaceAll(response.Body.String(), otherSecretAgent, secretAgent))
			if refusal := claimRefusalOf(t, write.name+" of an outsider", response, "CLAIM_CONTENDED"); refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) ||
				!strings.Contains(refusal.Error, w.Seen.Issue) {
				t.Errorf("%s of an outsider: %s, want a claim on the issue by an agent it may not see", write.name, response.Body)
			}
		}
	}
}

func TestAnUnreadHolderIsNamedOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		w.claimedBy(t, w.Seen.Issue, secretAgent)
		w.claimedBy(t, w.SeenWaiting, seenAgent)
		w.listener.set(func(l *agentListener) { l.down = true })
		for _, write := range w.claimWrites(t) {
			for _, issue := range []string{w.Seen.Issue, w.SeenWaiting} {
				openly[write.name+issue] = write.send(issue, apitest.SightOutsider, "").Body.String()
			}
		}
	})
	for _, write := range w.claimWrites(t) {
		if openly := openly[write.name+w.Seen.Issue]; !strings.Contains(openly, secretAgent) {
			t.Fatalf("%s while the listener is down answers %s, want the holder named while its project is public", write.name, openly)
		}
		for issue, login := range map[string]string{w.Seen.Issue: apitest.SightControl, w.SeenWaiting: apitest.SightOutsider} {
			if told := write.send(issue, login, ""); told.Code != http.StatusServiceUnavailable || told.Body.String() != openly[write.name+issue] {
				t.Errorf("%s of %s for %s: %d %s, want %s", write.name, issue, login, told.Code, told.Body, openly[write.name+issue])
			}
		}
		for _, key := range []string{"", uuid.NewString()} {
			response := write.send(w.Seen.Issue, apitest.SightOutsider, key)
			requireNamesNoSecret(t, write.name+" of an outsider", response.Body.String())
			if refusal := apitest.DecodeBody[apitest.RefusedAnswer](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != "ENVOY_UNAVAILABLE" {
				t.Errorf("%s of an outsider: %d %s, want 503 ENVOY_UNAVAILABLE", write.name, response.Code, response.Body)
			}
		}
	}
}

func TestAHoldersOwnProjectAndOwnerCountBesideItsStoredRow(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	apitest.SeedExec(t, w.Rig.Database, "an agent with its own row alone", `insert into agent_sessions (id, project_key) values ($1, $2)`, ownRowOnly, apitest.SightHidden)
	w.placeApart(t, storedApart, apitest.SightHidden, apitest.SightSeen)
	w.placeApart(t, workedApart, apitest.SightSeen, apitest.SightHidden)
	for _, row := range []struct {
		name, session, project, owner, reader string
		named                                 bool
	}{
		{"no stored row and a hidden project", unplaced, apitest.SightHidden, "", apitest.SightOutsider, false},
		{"a stored row in a seen project and a hidden project", seenAgent, apitest.SightHidden, "", apitest.SightOutsider, false},
		{"a stored row in a seen project and that project", seenAgent, apitest.SightSeen, "", apitest.SightOutsider, true},
		{"no stored row, for the limited reader", unplaced, "", apitest.SightRestricted, apitest.SightRestricted, true},
		{"no stored row, for another person", unplaced, "", apitest.SightControl, apitest.SightRestricted, false},
		{"no stored row and a hidden project, for the limited reader", unplaced, apitest.SightHidden, apitest.SightRestricted, apitest.SightRestricted, false},
		{"a stored row in a hidden project, for the limited reader", secretAgent, "", apitest.SightRestricted, apitest.SightRestricted, false},
		{"its own row alone in a hidden project, for the limited reader", ownRowOnly, "", apitest.SightRestricted, apitest.SightRestricted, false},
		{"a hidden stored project and work in a seen one", storedApart, "", "", apitest.SightOutsider, false},
		{"a hidden stored project and work in a seen one, for the limited reader", storedApart, "", "", apitest.SightRestricted, false},
		{"a seen stored project and work in a hidden one", workedApart, "", "", apitest.SightOutsider, false},
	} {
		title := agentTitles[row.session]
		holder := map[string]any{"kind": "session", "id": row.session, "origin": agentOrigin(title)}
		for member, value := range map[string]string{"project": row.project, "owner": row.owner} {
			if value != "" {
				holder[member] = value
			}
		}
		claimedBy, _ := json.Marshal(holder)
		apitest.SeedExec(t, w.Rig.Database, "the claim of "+row.name, `update issues set claimed_at = now(), claimed_by = $2::text::jsonb where key = $1`, w.Seen.Issue, string(claimedBy))
		for _, down := range []bool{false, true} {
			w.listener.set(func(l *agentListener) { l.down = down })
			for _, write := range w.claimWrites(t) {
				response := write.send(w.Seen.Issue, row.reader, "")
				body, what := response.Body.String(), fmt.Sprintf("%s of %s, listener down %t", write.name, row.name, down)
				if down {
					if response.Code != http.StatusServiceUnavailable {
						t.Errorf("%s: %d %s, want 503", what, response.Code, body)
					}
				} else if refusal := claimRefusalOf(t, what, response, "ISSUE_CLAIMED"); !row.named && refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) {
					t.Errorf("%s: %s, want a holder that is not named", what, body)
				}
				if strings.Contains(body, row.session) != row.named {
					t.Errorf("%s: %s, want the holder named: %t", what, body, row.named)
				}
				if strings.Contains(body, strings.Fields(title)[0]) || strings.Contains(body, apitest.SightHidden) {
					t.Errorf("%s: %s, want no title, no place and no hidden project", what, body)
				}
			}
		}
	}
}

func TestAnAgentIsNamedToItselfWhateverItsProjectIs(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	holder, _ := json.Marshal(map[string]any{"kind": "session", "id": ownRowOnly, "project": apitest.SightHidden, "owner": apitest.BrokerTestPerson})
	apitest.SeedExec(t, w.Rig.Database, "claim the issue for an agent of HIDDEN", `
		update issues set claimed_at = now(), claimed_by = $2::text::jsonb where key = $1`, w.Seen.Issue, string(holder))
	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Session, token.Projects = ownRowOnly, []string{apitest.SightSeen}
	w.Rig.Broker.Says("the-holder", token)
	path, key := "/api/v2/issues/"+w.Seen.Issue+"/claim", uuid.NewString()
	claimRefusalOf(t, "a claim of the agent's person", apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPut, path, map[string]any{}, apitest.BrokerTestPerson, key), "ISSUE_CLAIMED")
	request := caller.Presenting(t, http.MethodPut, path, "the-holder", map[string]any{})
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	again := w.Rig.Serve(request)
	if refusal := claimRefusalOf(t, "the same claim of the agent", again, "ISSUE_CLAIMED"); !apitest.Replayed(again) || refusal.Claim.Actor.ID != ownRowOnly || !strings.Contains(refusal.Error, ownRowOnly) {
		t.Errorf("the holder repeats the request of its person: %s, want the refusal that names the holder", again.Body)
	}

	sight, err := core.ReadAgentSight(t.Context(), w.Rig.Database.Pool, model.Viewer{Sees: []string{apitest.SightSeen}, AnyPrivate: true}, []string{""})
	if err != nil {
		t.Fatal(err)
	}
	if nameless := (model.Actor{Kind: "session", Project: new(apitest.SightHidden)}); !sight.HidesActor(nameless) {
		t.Errorf("a caller that is no session is told of %+v, want it hidden", nameless)
	}
}

type writerAround struct{ http.ResponseWriter }

func (w writerAround) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type notedRefusal struct {
	*httptest.ResponseRecorder
	name string
	code apicode.Code
}

func (n *notedRefusal) HoldRefusal(name string) { n.name = name }

func (n *notedRefusal) RecordRefusalCode(code apicode.Code, _ int) { n.code = code }

func TestAnAnswerIsJudgedHoweverItIsWritten(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	head := fmt.Sprintf(`{"code":"ISSUE_CLAIMED","error":"session %s (%s) claimed this issue at noon; ask it","note":%q`,
		secretAgent, secretTitle, strings.Repeat("x", core.KeyedAnswerKeptForTest))
	tail := fmt.Sprintf(`,"claim":{"actor":{"kind":"session","id":%q,"origin":{"session_title":%q}},"at":"2026-12-30T12:00:00Z"}}`, secretAgent, secretTitle)
	whole := head + tail
	problem, err := apirefusal.ProblemOf("ISSUE_CLAIMED", "The issue is claimed", http.StatusConflict, []byte(whole))
	if err != nil {
		t.Fatal(err)
	}
	send := func(viewer *model.Viewer, handler func(http.ResponseWriter, *http.Request, *httptest.ResponseRecorder)) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		if viewer != nil {
			request = request.WithContext(core.WithHeldViewer(request.Context(), *viewer))
		}
		response := httptest.NewRecorder()
		testserver.DirectServer(w.Rig.Deps).ShowAgentsByCaller(func(writer http.ResponseWriter, r *http.Request) {
			handler(writer, r, response)
		})(response, request)
		return response
	}
	begin := func(writer http.ResponseWriter, contentType string, status int) {
		writer.Header().Set("Content-Type", contentType)
		writer.WriteHeader(status)
	}
	put := func(writer io.Writer, piece string) {
		if _, err := io.WriteString(writer, piece); err != nil {
			t.Errorf("write a piece of an answer: %v", err)
		}
	}
	flush := func(writer http.ResponseWriter) {
		if err := http.NewResponseController(writer).Flush(); err != nil {
			t.Errorf("flush an answer: %v", err)
		}
	}

	for _, refused := range []struct {
		name                  string
		statesLength, problem bool
		write                 func(http.ResponseWriter, *http.Request)
	}{
		{name: "under a request key, too large to keep", write: func(writer http.ResponseWriter, r *http.Request) {
			answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: writer, Request: r})
			begin(answer, "application/json", http.StatusConflict)
			put(answer, head)
			put(answer, tail)
			core.KeyedAnswerDeliverForTest(answer)
		}},
		{name: "in pieces with a flush between them", write: func(writer http.ResponseWriter, _ *http.Request) {
			begin(writer, "application/json; charset=utf-8", http.StatusConflict)
			put(writer, head)
			flush(writer)
			put(writer, tail)
		}},
		{name: "with its length", statesLength: true, write: func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Length", strconv.Itoa(len(whole)))
			begin(writer, "application/json", http.StatusConflict)
			put(writer, whole)
		}},
		{name: "copied from a reader", write: func(writer http.ResponseWriter, _ *http.Request) {
			begin(writer, "application/json", http.StatusConflict)
			if _, err := io.Copy(writer, io.LimitReader(strings.NewReader(whole), int64(len(whole)))); err != nil {
				t.Errorf("copy an answer: %v", err)
			}
		}},
		{name: "from another process", write: func(writer http.ResponseWriter, _ *http.Request) {
			apirefusal.Relay(writer, http.StatusConflict, []byte(whole))
		}},
		{name: "as a value", write: func(writer http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(writer, http.StatusConflict, json.RawMessage(whole))
		}},
		{name: "as a problem with its length", statesLength: true, problem: true, write: func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Length", strconv.Itoa(len(problem)))
			begin(writer, apirefusal.ProblemContentType, http.StatusConflict)
			put(writer, string(problem))
		}},
	} {
		response := send(nil, func(writer http.ResponseWriter, r *http.Request, sent *httptest.ResponseRecorder) {
			refused.write(writer, r)
			if sent.Body.Len() != 0 || sent.Flushed {
				t.Errorf("a refusal %s: %d bytes went out before the handler returned, flushed %t", refused.name, sent.Body.Len(), sent.Flushed)
			}
		})
		refusal := claimRefusalOf(t, "a refusal "+refused.name, response, "ISSUE_CLAIMED")
		if refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) || response.Body.Len() <= core.KeyedAnswerKeptForTest {
			t.Errorf("a refusal %s: %d bytes with the holder %+v, want all of it and no holder named", refused.name, response.Body.Len(), refusal.Claim.Actor)
		}
		requireNamesNoSecret(t, "a refusal "+refused.name, response.Body.String())
		if length := response.Header().Get("Content-Length"); (length != "") != refused.statesLength || length != "" && length != strconv.Itoa(response.Body.Len()) {
			t.Errorf("a refusal %s has Content-Length %q, want its %d bytes where the handler stated a length", refused.name, length, response.Body.Len())
		}
		if refused.problem {
			requireProblemOfItsError(t, "a refusal "+refused.name, response)
		}
	}

	for name, passes := range map[string]struct {
		viewer      *model.Viewer
		contentType string
		status      int
	}{
		"a refusal to a caller who sees every row": {&model.Viewer{Open: true}, "application/json", http.StatusConflict},
		"an answer in pieces":                      {nil, "application/json", http.StatusOK},
		"a stream":                                 {nil, "text/event-stream", http.StatusOK},
		"a refusal in plain text":                  {nil, "text/plain", http.StatusConflict},
	} {
		response := send(passes.viewer, func(writer http.ResponseWriter, _ *http.Request, sent *httptest.ResponseRecorder) {
			begin(writer, passes.contentType, passes.status)
			put(writer, head)
			flush(writer)
			if sent.Body.String() != head || !sent.Flushed {
				t.Errorf("%s: %d bytes are out after a flush, want the %d written", name, sent.Body.Len(), len(head))
			}
			writer.WriteHeader(http.StatusInternalServerError)
			put(writer, tail)
			if sent.Body.String() != whole {
				t.Errorf("%s that fails halfway: %d bytes are out, want the %d written", name, sent.Body.Len(), len(whole))
			}
		})
		if response.Code != passes.status || response.Body.String() != whole {
			t.Errorf("%s: %d with %d bytes, want %d with the bytes of the handler", name, response.Code, response.Body.Len(), passes.status)
		}
	}

	frozen := send(nil, func(writer http.ResponseWriter, _ *http.Request, _ *httptest.ResponseRecorder) {
		core.WriteJSON(writer, http.StatusConflict, json.RawMessage(strings.Replace(whole, "claimed this issue at noon; ask it", "claimed this issue at noon and is frozen", 1)))
	})
	if refusal := claimRefusalOf(t, "a refusal with a state in an unknown sentence", frozen, "ISSUE_CLAIMED"); !strings.HasSuffix(refusal.Error, " claimed this issue at noon") {
		t.Errorf("a refusal with a state in an unknown sentence says %q, want nothing after the time of the claim", refusal.Error)
	}

	const setting = `{"session_id":"agent","envelope_id":"letter","attempt":"first","error":"too late"}`
	if response := send(nil, func(writer http.ResponseWriter, _ *http.Request, _ *httptest.ResponseRecorder) {
		core.WriteJSON(writer, http.StatusOK, json.RawMessage(setting))
	}); strings.TrimSpace(response.Body.String()) != setting {
		t.Errorf("an object whose attempt is no number: %s, want it as it was written: %s", response.Body, setting)
	}

	delivered := json.RawMessage(fmt.Sprintf(`{"deliveries":[{"attempt":1,"target":"role:%s","session_id":%q,"envelope_id":"envelope-1","error":null,"resolve_error":null}]}`, openRole, secretAgent))
	for name, write := range map[string]func(http.ResponseWriter, *http.Request){
		"under a request key": func(writer http.ResponseWriter, r *http.Request) {
			answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: writer, Request: r})
			core.WriteJSON(answer, http.StatusOK, delivered)
			if kept := core.KeyedAnswerBodyForTest(answer).String(); !strings.Contains(kept, secretAgent) {
				t.Errorf("the key store gets %s, want the answer as the write made it", kept)
			}
			core.KeyedAnswerDeliverForTest(answer)
		},
		"as a value": func(writer http.ResponseWriter, _ *http.Request) { core.WriteJSON(writer, http.StatusOK, delivered) },
		"as a value through another writer": func(writer http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(writerAround{writer}, http.StatusOK, delivered)
		},
	} {
		response := send(nil, func(writer http.ResponseWriter, r *http.Request, _ *httptest.ResponseRecorder) { write(writer, r) })
		if attempts := attemptsRead(t, response.Body.String()); response.Code != http.StatusOK || len(attempts) != 1 || !strings.Contains(attempts[0], openRole) {
			t.Errorf("a delivery %s: %d %s, want its attempt to the role", name, response.Code, response.Body)
		}
		requireNamesNoSecret(t, "a delivery "+name, response.Body.String())
	}

	noted := &notedRefusal{ResponseRecorder: httptest.NewRecorder()}
	testserver.DirectServer(w.Rig.Deps).ShowAgentsByCaller(func(writer http.ResponseWriter, r *http.Request) {
		core.WriteError(writer, r, apicode.IssueNotFound, "no such issue")
	})(noted, httptest.NewRequest(http.MethodGet, "/", nil))
	if noted.Code != http.StatusNotFound || noted.name != apicode.IssueNotFound.V1Name() || noted.code != apicode.IssueNotFound {
		t.Errorf("a refusal answers %d and is noted as %q, %v, want 404 and its code for the access log and for a layer that answers it again", noted.Code, noted.name, noted.code)
	}
}

type attemptRead struct {
	Target     string  `json:"target"`
	SessionID  *string `json:"session_id"`
	EnvelopeID *string `json:"envelope_id"`
	Error      *string `json:"error"`
	Resolve    *string `json:"resolve_error"`
}

func attemptsRead(t *testing.T, body string) []string {
	t.Helper()
	var found []string
	var walk func(json.RawMessage)
	walk = func(encoded json.RawMessage) {
		var members map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(encoded, &members) == nil {
			_, attempt := members["envelope_id"]
			_, mention := members["delivery"]
			if attempt || mention {
				var read attemptRead
				if err := json.Unmarshal(encoded, &read); err != nil {
					t.Fatalf("decode the attempt %s: %v", encoded, err)
				}
				text, _ := json.Marshal(read)
				found = append(found, string(text))
			}
			for _, member := range members {
				walk(member)
			}
		} else if json.Unmarshal(encoded, &items) == nil {
			for _, item := range items {
				walk(item)
			}
		}
	}
	walk(json.RawMessage(body))
	slices.Sort(found)
	return slices.Compact(found)
}

func (w *agentWorld) posted(t *testing.T, kind, target, delivery string) string {
	t.Helper()
	input := map[string]any{"body": "A question to an agent.", "delivery": delivery}
	if kind == "message" {
		input["target"] = target
		message := apitest.CreateIssueMessage(t, w.Rig.Handler, w.Seen.Issue, input, apitest.SightControl)
		testserver.SettledMessageDelivery(t, w.Rig.Database, message.ID, 1)
		return message.ID
	}
	return w.mentioned(t, target, input)
}

func (w *agentWorld) mentioned(t *testing.T, target string, input map[string]any) string {
	t.Helper()
	input["mentions"] = []map[string]any{{"target": target}}
	response := w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", input)
	if response.Code != http.StatusCreated {
		t.Fatalf("mention %s: %d %s", target, response.Code, response.Body)
	}
	id := apitest.DecodeBody[model.Comment](t, response).ID
	testserver.SettledCommentDeliveries(t, w.Rig.Database, id)
	return id
}

func (w *agentWorld) read(t *testing.T, login, path string) string {
	t.Helper()
	response := w.as(t, login, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body)
	}
	return response.Body.String()
}

func TestADeliveryTellsOfItsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	type post struct{ kind, target, delivery, twin string }
	posts := map[string]post{}
	paths := map[string][]string{}
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, kind := range []string{"comment", "message"} {
			for _, row := range []post{
				{target: "session:" + secretAgent, delivery: "steer", twin: "session:" + noAgent},
				{target: "session:" + secretAgent, delivery: "btw"},
				{target: "role:" + openRole, delivery: "steer", twin: "role:" + emptyRole},
				{target: "role:" + openRole, delivery: "btw"},
				{target: "session:" + seenAgent, delivery: "steer"},
			} {
				row.kind = kind
				if row.twin != "" {
					row.twin = w.posted(t, kind, row.twin, row.delivery)
				}
				id := w.posted(t, kind, row.target, row.delivery)
				posts[id] = row
				paths[id] = []string{"/api/v1/" + kind + "s/" + id, "/api/v2/" + kind + "s/" + id}
				for _, path := range paths[id] {
					openly[path] = w.read(t, apitest.SightControl, path)
				}
			}
		}
	})
	for id, post := range posts {
		for _, path := range paths[id] {
			name := post.target + " in " + post.delivery + " at " + strings.Replace(path, id, "{id}", 1)
			if told := w.read(t, apitest.SightControl, path); told != openly[path] {
				t.Errorf("%s as who sees the agent: %s, want what a public deployment reads: %s", name, told, openly[path])
			}
			shown := w.read(t, apitest.SightOutsider, path)
			if post.target == "session:"+seenAgent {
				want := strings.ReplaceAll(openly[path], " ("+seenTitle+")", "")
				if want == openly[path] || shown != want {
					t.Errorf("%s as an outsider: %s, want it without the agent's title: %s", name, shown, want)
				}
				continue
			}
			requireNamesNoSecret(t, name, strings.ReplaceAll(shown, secretAgent, ""))
			if strings.HasPrefix(post.target, "role:") {
				requireNamesNoSecret(t, name, shown)
			}
			if post.twin == "" {
				if attempts := attemptsRead(t, shown); len(attempts) == 0 || strings.Contains(strings.Join(attempts, ""), "envelope-for-") {
					t.Errorf("%s as an outsider: %q, want its attempts without the envelope", name, attempts)
				}
				continue
			}
			twin := strings.Replace(path, id, post.twin, 1)
			want := strings.NewReplacer(noAgent, secretAgent, emptyRole, openRole).Replace(strings.Join(attemptsRead(t, w.read(t, apitest.SightOutsider, twin)), "\n"))
			if got := strings.Join(attemptsRead(t, shown), "\n"); got != want || got == "" {
				t.Errorf("%s as an outsider:\n%s\nwant what one that names nobody reads:\n%s", name, got, want)
			}
		}
	}
	w.tie(t, seenAgent, apitest.SightOutsider)
	for id, post := range posts {
		for _, path := range paths[id] {
			if post.target == "session:"+seenAgent {
				if shown := w.read(t, apitest.SightOutsider, path); shown != openly[path] {
					t.Errorf("GET %s as who may read the agent's conversation: %s, want %s", path, shown, openly[path])
				}
			}
		}
	}
	w.HiddenNoLonger(t)
	for path, want := range openly {
		if shown := w.read(t, apitest.SightOutsider, path); shown != want {
			t.Errorf("GET %s once no project is private: %s, want %s", path, shown, want)
		}
	}
}

func TestADeliverysReasonGoesOutWhereNothingInItIsHidden(t *testing.T) {
	t.Parallel()
	const withheld = "the reason is not shown to you"
	const report = "the tool stopped at step 3"
	const lapsed = "role " + openRole + " holder %s lapsed; claim retained (last seen unavailable)"
	var toRole, toSeen, toSecret, reported string
	w := newAgentWorld(t, func(w *agentWorld) {
		toRole = w.posted(t, "comment", "role:"+openRole, "btw")
		toSeen = w.posted(t, "comment", "session:"+seenAgent, "btw")
		toSecret = w.posted(t, "comment", "session:"+secretAgent, "btw")
		reported = w.posted(t, "comment", "session:"+seenAgent, "btw")
		if response := apitest.BearerRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/comments/"+reported+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": seenAgent}, "attempt": 1, "error": report,
		}); response.Code != http.StatusOK {
			t.Fatalf("the agent reports a failure: %d %s", response.Code, response.Body)
		}
	})
	reads := func(what, login, comment, want string) {
		t.Helper()
		read := apitest.DecodeBody[core.CommentRead](t, w.as(t, login, http.MethodGet, "/api/v1/comments/"+comment, nil)).Comment.Deliveries
		if len(read) != 1 || read[0].Error == nil || *read[0].Error != want {
			t.Errorf("%s as %s reads %+v, want the reason %q", what, login, read, want)
		}
	}
	type reason struct {
		what, comment string
		session       any
		text, want    string
	}
	stored := func(comment string, session any, text string) {
		t.Helper()
		apitest.SeedExec(t, w.Rig.Database, "a stored reason", `
			update comment_deliveries set state = 'failed', session_id = $2, error = $3 where comment_id = $1`, comment, session, text)
	}
	judged := func(rows []reason) {
		t.Helper()
		for _, row := range rows {
			stored(row.comment, row.session, row.text)
			reads(row.what, apitest.SightControl, row.comment, row.text)
			reads(row.what, apitest.SightOutsider, row.comment, row.want)
		}
	}
	unknown, listener := "the lane of "+secretAgent+" is full", "envoy listener answered: "
	past := fmt.Sprintf(core.IntentPastBoundFormat, 24)
	judged([]reason{
		{"a role that nobody holds", toRole, nil, "no holder for role " + openRole, "no holder for role " + openRole},
		{"a role by the words of the role service", toRole, nil, rolesend.Words("holder_lapsed"), rolesend.Words("holder_lapsed")},
		{"a role whose hidden holder lapsed", toRole, nil, fmt.Sprintf(lapsed, secretAgent), "no holder for role " + openRole},
		{"a role whose seen holder lapsed", toRole, nil, fmt.Sprintf(lapsed, seenAgent), fmt.Sprintf(lapsed, seenAgent)},
		{"a role past the bound", toRole, nil, past, past},
		{"a hidden agent in a wording that is not listed", toSecret, secretAgent, unknown, "no live session " + secretAgent},
		{"a hidden agent in the listener's own words", toSecret, secretAgent, listener + "too many sends", "no live session " + secretAgent},
		{"a hidden agent past the bound", toSecret, secretAgent, past, past},
		{"a seen agent's own report", toSeen, seenAgent, report, withheld},
		{"a seen agent in the listener's own words", toSeen, seenAgent, listener + unknown, listener + withheld},
		{"a seen agent's own words in the form of a mode that it lacks", toSeen, seenAgent, "session " + seenAgent + " does not advertise /private/checkout", withheld},
		{"a seen agent that is gone", toSeen, seenAgent, "no live session " + seenAgent, "no live session " + seenAgent},
	})
	for text, want := range map[string]string{unknown: withheld, listener + unknown: listener + withheld} {
		stored(toRole, nil, text)
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
			reads("a role in a wording that is not listed", login, toRole, want)
		}
	}
	reads("a report", apitest.SightControl, reported, report)
	reads("a report", apitest.SightOutsider, reported, withheld)
	w.tie(t, seenAgent, apitest.SightOutsider)
	reads("a report of an agent that the reader may read", apitest.SightOutsider, reported, report)
	judged([]reason{
		{"a readable agent in the listener's own words", toSeen, seenAgent, listener + "too many sends", listener + "too many sends"},
		{"a readable agent whose reason names a hidden one", toSeen, seenAgent, "handed over: no live session " + secretAgent, withheld},
	})
	for _, form := range []string{
		"publish legion hand-off to notifications.legion.{token}.agents.{agent}: bus: publish denied",
		`publish denied to "notifications.agent.{agent}": nats: permissions violation`,
		`publish denied to "notifications.agent.{project}.{agent}": nats: permissions violation`,
		`publish denied to "notifications.dispatch.agent.{project}.{agent}": nats: permissions violation`,
		`publish denied to "notifications.envoy.notice.{project}.{agent}": nats: permissions violation`,
		`publish denied to "notifications.envoy.exceptions.notifications.agent.{project}.{agent}": nats: permissions violation`,
		`publish denied to "notifications.envoy.resume.{agent}": nats: permissions violation`,
		`publish denied to "notifications.envoy.takeover.reviewer.{agent}.turn-1": nats: permissions violation`,
		`publish denied to "notifications.envoy.takeover.{project}.reviewer.` + seenAgent + `.handover-{agent}": nats: permissions violation`,
		`publish denied to "envoy.private.direct_send.origin.{agent}.6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a.1": nats: permissions violation`,
		`request to "$JS.API.DIRECT.GET.KV_envoy_sessions.$KV.envoy_sessions.{agent}": timeout`,
		`request to "$KV.envoy_interests.{agent}": timeout`,
		`request to "$KV.legion_agents.session.{agent}": timeout`,
		"read role holder session: read session {agent}: nats: timeout",
		`publish denied to "notifications.role.{project}.reviewer": nats: permissions violation`,
		`publish denied to "notifications.role.legion-{token}-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.kept.role.legion-{token}-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.kept.for.30.role.{project}.reviewer": nats: permissions violation`,
		`publish denied to "notifications.role.SEEN.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.role.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.kept.role.SEEN.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.kept.for.30.role.SEEN.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.exceptions.notifications.role.SEEN.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.exceptions.notifications.envoy.kept.role.legion-seen-{token}-7-tester": nats: permissions violation`,
		`publish denied to "notifications.envoy.takeover.SEEN.legion-seen-{token}-7-tester.` + seenAgent + `.turn-1": nats: permissions violation`,
	} {
		naming := func(agent, project string) string {
			return listener + strings.NewReplacer("{agent}", agent, "{project}", project, "{token}", strings.ToLower(project)).Replace(form)
		}
		shown, hidden, inHidden := naming(seenAgent, apitest.SightSeen), naming(secretAgent, apitest.SightHidden), naming(seenAgent, apitest.SightHidden)
		judged([]reason{{"a readable agent with a reason about it", toSeen, seenAgent, shown, shown}, {"a readable agent with a reason about a hidden one", toSeen, seenAgent, hidden, withheld}})
		if inHidden != shown {
			judged([]reason{{"a readable agent with a reason about a hidden project", toSeen, seenAgent, inHidden, withheld}})
		}
		if strings.Contains(form, "{agent}") {
			stored(toRole, nil, hidden)
			reads("a role with a reason about a hidden agent", apitest.SightOutsider, toRole, "no holder for role "+openRole)
		}
	}
}

func TestAListOfPostsTellsOfTheirAgentsOnlyToWhoMaySeeThem(t *testing.T) {
	t.Parallel()
	const neighbour = "neighbour@example.com"
	const neighboursAgent = "session-of-NEIGHBOUR-0001"
	openly := map[string]string{}
	var paths []string
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, kind := range []string{"comment", "message"} {
			w.posted(t, kind, "session:"+secretAgent, "steer")
			w.posted(t, kind, "role:"+openRole, "btw")
			w.posted(t, kind, "session:"+seenAgent, "steer")
		}
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider} {
			ask := testserver.SeededID(t, w.Rig, "ask", "/api/v1/issues/"+w.Seen.Issue+"/asks", map[string]any{"question": "Which agent takes it?", "asked_of": person})
			for _, agent := range []string{secretAgent, seenAgent} {
				w.mentioned(t, "session:"+agent, map[string]any{"body": "Can this one?", "delivery": "steer", "ask_id": ask})
			}
		}
		paths = []string{
			"/api/v1/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments?limit=5",
			"/api/v1/issues/" + w.Seen.Issue + "/messages", "/api/v2/issues/" + w.Seen.Issue + "/messages",
			"/api/v2/me/inbox",
		}
		for _, path := range paths {
			openly[path] = w.read(t, apitest.SightControl, path)
			if !strings.Contains(openly[path], secretTitle) || !strings.Contains(openly[path], seenTitle) {
				t.Fatalf("GET %s while every project is public: %s, want both agents by their titles", path, openly[path])
			}
		}
	})
	for _, path := range slices.Concat(paths, paths) {
		if told := w.read(t, apitest.SightControl, path); path != "/api/v2/me/inbox" && told != openly[path] {
			t.Errorf("GET %s as who sees the agents: %s, want what a public deployment reads: %s", path, told, openly[path])
		} else if !strings.Contains(told, secretTitle) || !strings.Contains(told, seenTitle) {
			t.Errorf("GET %s as who sees the agents: %s, want both by their titles", path, told)
		}
		shown := w.read(t, apitest.SightOutsider, path)
		unnamed := strings.ReplaceAll(strings.ReplaceAll(shown, "session:"+secretAgent, ""), "no live session "+secretAgent, "")
		if strings.HasSuffix(path, "/messages") {
			unnamed = strings.Replace(unnamed, `"session_id":"`+secretAgent+`"`, "", 1)
		}
		requireNamesNoSecret(t, "GET "+path, unnamed)
		if strings.Contains(shown, seenTitle) || !strings.Contains(shown, "session "+seenAgent+" does not advertise steer") {
			t.Errorf("GET %s as an outsider: %s, want the seen agent without its title", path, shown)
		}
	}

	testserver.SeedMember(t, w.Rig.Database, w.Rig.Deps, neighbour, "restricted", apitest.SightSeen)
	w.tie(t, seenAgent, neighbour)
	for _, path := range paths[:3] {
		for range 2 {
			if told, shown := w.read(t, neighbour, path), w.read(t, apitest.SightRestricted, path); !strings.Contains(told, seenTitle) || strings.Contains(shown, seenTitle) {
				t.Errorf("GET %s by two members on the same project: the agent's own person reads %s\nand the other %s\nwant the title for its person alone", path, told, shown)
			}
		}
	}

	w.tie(t, seenAgent, apitest.SightOutsider)
	for _, path := range paths[:3] {
		before := w.read(t, apitest.SightOutsider, path)
		if !strings.Contains(before, seenTitle) {
			t.Errorf("GET %s as who may read the agent's conversation: %s, want its title", path, before)
		}
	}
	w.place(t, seenAgent, apitest.SightHidden)
	for _, path := range paths[:3] {
		if after := w.read(t, apitest.SightOutsider, path); strings.Contains(after, seenTitle) || !strings.Contains(after, "no live session "+seenAgent) {
			t.Errorf("GET %s once the agent's own project (agent_sessions) and one that it worked in (session_projects) are hidden, either of which hides it: %s, want it to read as no session", path, after)
		}
	}
}

func recipientsOf(t *testing.T, response *httptest.ResponseRecorder) model.WriteRecipients {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, response)
	if response.Code != http.StatusCreated || answer.Recipients == nil {
		t.Fatalf("the write: %d %s, want 201 with its recipients", response.Code, response.Body)
	}
	recipients := *answer.Recipients
	recipients.EventIDs = nil
	recipients.Items = slices.DeleteFunc(recipients.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" })
	for index := range recipients.Items {
		for attempt := range recipients.Items[index].Attempts {
			recipients.Items[index].Attempts[attempt].ItemID = ""
		}
	}
	return recipients
}

func (w *agentWorld) commented(t *testing.T, login, route, key string, targets ...string) *httptest.ResponseRecorder {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "route the issue", `update issues set route = nullif($2, '') where key = $1`, w.Seen.Issue, route)
	body := map[string]any{"body": "A word to who follows."}
	if len(targets) != 0 {
		mentions := make([]map[string]any, len(targets))
		for index, target := range targets {
			mentions[index] = map[string]any{"target": target}
		}
		body["mentions"], body["delivery"] = mentions, "steer"
	}
	return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", body, login, key)
}

func (w *agentWorld) commentedTwice(t *testing.T, login, route, target string, between func()) map[string]*httptest.ResponseRecorder {
	t.Helper()
	key := uuid.NewString()
	first := w.commented(t, login, route, key, target)
	testserver.SettledCommentDeliveries(t, w.Rig.Database, apitest.DecodeBody[model.Comment](t, first).ID)
	between()
	again := w.commented(t, login, route, key, target)
	if apitest.Replayed(first) || !apitest.Replayed(again) {
		t.Fatalf("a comment to %s sent twice under one key: %s, want the first answer again", target, again.Body)
	}
	return map[string]*httptest.ResponseRecorder{"first": first, "again": again}
}

func TestAWriteNamesARecipientOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.Seen.Issue, secretAgent) })
	seen := model.WriteRecipient{Kind: "session", ID: seenAgent, State: "subscribed"}
	for _, row := range []struct {
		name, login, route string
		known              bool
		want               []model.WriteRecipient
	}{
		{"who sees the agent, by its hidden role", apitest.SightControl, "role:" + secretRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: secretRole, State: "routed", SessionID: new(secretAgent)}, seen}},
		{"an outsider, by its hidden role", apitest.SightOutsider, "role:" + secretRole, true, []model.WriteRecipient{seen}},
		{"who sees the agent, by an open role", apitest.SightControl, "role:" + openRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "routed", SessionID: new(secretAgent)}, seen}},
		{"an outsider, by an open role", apitest.SightOutsider, "role:" + openRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "will_keep"}, seen}},
		{"an outsider, by a role that nobody holds", apitest.SightOutsider, "role:" + emptyRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: emptyRole, State: "will_keep"}, seen}},
		{"an outsider, by no role", apitest.SightOutsider, "", true, []model.WriteRecipient{seen}},
		{"a limited member, by an open role", apitest.SightRestricted, "role:" + openRole, false,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "will_keep"}, seen}},
	} {
		response := w.commented(t, row.login, row.route, "")
		got := recipientsOf(t, response)
		if got.Known != row.known || !reflect.DeepEqual(got.Items, row.want) {
			t.Errorf("a comment of %s: %s, want known %t and %+v", row.name, response.Body, row.known, row.want)
		}
	}

	for _, row := range []struct{ name, target, twin string }{
		{"an agent", "session:" + secretAgent, "session:" + noAgent},
		{"a role of a hidden project", "role:" + secretRole, "role:" + noSuchRole},
		{"an open role", "role:" + openRole, "role:" + emptyRole},
	} {
		asTwin := strings.NewReplacer(secretAgent, noAgent, secretRole, noSuchRole, openRole, emptyRole)
		twins := w.commentedTwice(t, apitest.SightOutsider, "", row.twin, func() {})
		for what, response := range w.commentedTwice(t, apitest.SightOutsider, "", row.target, func() {}) {
			named, unknown := recipientsOf(t, response), recipientsOf(t, twins[what])
			encoded, _ := json.Marshal(named)
			want, _ := json.Marshal(unknown)
			if len(named.Items) != 2 || asTwin.Replace(string(encoded)) != string(want) {
				t.Errorf("%s that an outsider names itself, %s: %s, want what one that names nobody reads: %s", row.name, what, encoded, want)
			}
			requireNamesNoSecret(t, row.name+" that an outsider names itself, "+what, strings.NewReplacer(row.target, "", secretRole, "", secretAgent, "").Replace(response.Body.String()))
			if !strings.HasPrefix(row.target, "session:") && strings.Contains(response.Body.String(), secretAgent) {
				t.Errorf("%s that an outsider names itself, %s: %s, want its holder unnamed", row.name, what, response.Body)
			}
		}
	}
}

func TestAMessageToARoleDoesNotNameAHolderWithTheNameOfTheRole(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	w.place(t, namesake, apitest.SightHidden)
	w.heldBy(openRole, namesake)
	sent := func(login, role string) string {
		key := uuid.NewString()
		send := func() *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/messages",
				map[string]any{"body": "Who takes it?", "target": "role:" + role, "delivery": "steer"}, login, key)
		}
		testserver.SettledMessageDelivery(t, w.Rig.Database, apitest.DecodeBody[model.Message](t, send()).ID, 1)
		encoded, _ := json.Marshal(recipientsOf(t, send()))
		return string(encoded)
	}
	if told := sent(apitest.SightControl, openRole); !strings.Contains(told, `"session_id":"`+namesake+`"`) {
		t.Fatalf("a message of who sees the holder names %s, want its session %s", told, namesake)
	}
	shown, unheld := sent(apitest.SightOutsider, openRole), sent(apitest.SightOutsider, emptyRole)
	if want := strings.ReplaceAll(unheld, emptyRole, openRole); shown != want {
		t.Errorf("a message of an outsider to a role that a hidden agent of the same name holds names %s, want what a role that nobody holds reads: %s", shown, want)
	}
}

func TestARepeatNamesTheHolderThatTheRoleHasNow(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	named := func(holder string) string {
		if holder == secretAgent {
			return ""
		}
		return holder
	}
	for _, row := range []struct{ name, before, after string }{
		{"a hidden holder to a seen one", secretAgent, seenAgent},
		{"a seen holder to a hidden one", seenAgent, secretAgent},
	} {
		sent := func(role, before, after string) map[string]*httptest.ResponseRecorder {
			w.heldBy(role, before)
			return w.commentedTwice(t, apitest.SightOutsider, "role:"+role, "role:"+role, func() { w.heldBy(role, after) })
		}
		answers, twins := sent(openRole, row.before, row.after), sent(emptyRole, named(row.before), named(row.after))
		for what, holder := range map[string]string{"first": row.before, "again": row.after} {
			requireNamesNoSecret(t, "a role that went from "+row.name+", "+what, answers[what].Body.String())
			got, unheld := recipientsOf(t, answers[what]), recipientsOf(t, twins[what])
			encoded, _ := json.Marshal(got)
			want, _ := json.Marshal(unheld)
			if strings.ReplaceAll(string(encoded), openRole, emptyRole) != string(want) {
				t.Errorf("a role that went from %s, %s: %s, want what a role reads that nobody held in place of the hidden one: %s", row.name, what, encoded, want)
			}
			if len(got.Items) == 0 || got.Items[0].ID != openRole || core.Deref(got.Items[0].SessionID) != named(holder) {
				t.Errorf("a role that went from %s, %s: %s, want its holder %q", row.name, what, encoded, named(holder))
			}
		}
	}
}

func TestTheStoredProjectHidesAnAgentBesideTheProjectsThatItWorkedIn(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	for session, project := range map[string]struct {
		stored, worked string
		hidden         bool
	}{
		storedApart: {apitest.SightHidden, apitest.SightSeen, true},
		workedApart: {apitest.SightSeen, apitest.SightHidden, true},
		storedBare:  {"", apitest.SightSeen, false},
	} {
		w.placeApart(t, session, project.stored, project.worked)
		w.followedBy(session)
		follower := []model.WriteRecipient{{Kind: "session", ID: session, State: "subscribed"}}
		shown := follower
		if project.hidden {
			shown = []model.WriteRecipient{}
		}
		for login, want := range map[string][]model.WriteRecipient{apitest.SightControl: follower, apitest.SightOutsider: shown, apitest.SightRestricted: shown} {
			if got := recipientsOf(t, w.commented(t, login, "", "")).Items; !reflect.DeepEqual(got, want) {
				t.Errorf("a comment of %s with a follower stored in %q that worked in %s names %+v, want %+v", login, project.stored, project.worked, got, want)
			}
		}
		for caller, told := range map[string]bool{session: true, seenAgent: !project.hidden} {
			viewer := model.Viewer{Session: caller, Sees: []string{apitest.SightSeen}, AnyPrivate: true}
			seen, err := core.VisibleSessions(t.Context(), w.Rig.Database.Pool, viewer, []string{session})
			if err != nil {
				t.Fatal(err)
			}
			sight, err := core.ReadAgentSight(t.Context(), w.Rig.Database.Pool, viewer, []string{session})
			if err != nil {
				t.Fatal(err)
			}
			if seen[session] != told || sight.Hides(session) == told {
				t.Errorf("%s is told of the agent stored in %q that worked in %s: %t in a list and %t in an answer, want %t",
					caller, project.stored, project.worked, seen[session], !sight.Hides(session), told)
			}
		}
	}
}

func TestAnAnswerJudgesItsAgentsByTheAccessThatChoseItsRows(t *testing.T) {
	t.Parallel()
	hook := &apitest.AfterTheViewerRead{}
	var offered string
	w := newTracedAgentWorld(t, hook, func(w *agentWorld) {
		ask := testserver.SeededID(t, w.Rig, "ask", "/api/v1/issues/"+w.Seen.Issue+"/asks", map[string]any{"question": "Which agent takes it?", "asked_of": apitest.SightControl})
		w.mentioned(t, "session:"+secretAgent, map[string]any{"body": "Can this one?", "delivery": "steer", "ask_id": ask})
		direct := apitest.DecodeBody[model.Message](t, apitest.PostAgentMessage(t, w.Rig.Handler, seenAgent, map[string]any{"body": "Can you take it?", "delivery": "btw"}, apitest.SightControl))
		testserver.SettledMessageDelivery(t, w.Rig.Database, direct.ID, 1)
		apitest.SeedExec(t, w.Rig.Database, "hand the message on to the agent of HIDDEN", `
			update message_deliveries set session_id = $2, state = 'failed', error = $3 where message_id = $1`,
			direct.ID, secretAgent, "session "+secretAgent+" ("+secretTitle+") does not advertise steer")
		offered = apitest.CreateSearchIssue(t, w.Rig.Handler, apitest.SightSeen, "Zymurgy ledger totals drift each quarter", "")
	})
	hook.Act = func() {
		apitest.AccessWrite(t, w.Rig.Database, "take "+apitest.SightHidden+" from the reader", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(context.Background(), tx, w.Rig.Deps.Events, apitest.SightHidden, access.PrincipalPerson, apitest.SightControl, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	type answered struct {
		what, tells string
		send        func() string
		told        func(body string) []string
	}
	attempts := func(body string) []string { return attemptsRead(t, body) }
	var rows []answered
	for _, path := range []string{"/api/v2/me/inbox", "/api/v1/inbox", "/api/v2/asks?include=thread", "/api/v1/agents/" + seenAgent + "/messages", "/api/v2/agents/" + seenAgent + "/messages"} {
		rows = append(rows, answered{"GET " + path, secretTitle, func() string { return w.read(t, apitest.SightControl, path) }, attempts})
	}
	key := uuid.NewString()
	rows = append(rows, answered{"the repeat of a keyed write", secretAgent, func() string {
		response := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/asks", map[string]any{"question": "Should the zymurgy ledger totals round down?"}, apitest.SightControl, key)
		if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), offered) {
			t.Fatalf("a keyed ask: %d %s, want 201 with the offer of %s", response.Code, response.Body, offered)
		}
		return response.Body.String()
	}, func(body string) []string { return []string{body} }})
	for _, row := range rows {
		testserver.SeedMember(t, w.Rig.Database, w.Rig.Deps, apitest.SightControl, "full", apitest.SightHidden)
		if told := row.send(); !strings.Contains(told, row.tells) {
			t.Fatalf("%s as who sees the agent: %s, want %s", row.what, told, row.tells)
		}
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		during := row.send()
		if !hook.Ran.Load() {
			t.Fatalf("%s read no access of its caller, so none ended", row.what)
		}
		after := row.send()
		requireNamesNoSecret(t, row.what+" once the access ended", strings.ReplaceAll(after, secretAgent, ""))
		if got, want := row.told(during), row.told(after); len(got) == 0 || !slices.Equal(got, want) || strings.Contains(after, row.tells) {
			t.Errorf("%s with an access that ended before its rows were read:\n%s\nwant what is read after it:\n%s", row.what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestARepeatIsJudgedForTheCallerOfThatMoment(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.SeenWaiting, secretAgent) })
	key := uuid.NewString()
	apitest.SeedExec(t, w.Rig.Database, "route the issue", `update issues set route = $2 where key = $1`, w.Seen.Issue, "role:"+openRole)
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", map[string]any{
			"body": "Who holds the role?", "delivery": "btw", "mentions": []map[string]any{{"target": "role:" + openRole}},
		}, apitest.SightOutsider, key)
	}
	first := send()
	id := apitest.DecodeBody[model.Comment](t, first).ID
	testserver.SettledCommentDeliveries(t, w.Rig.Database, id)
	hidden := send()
	for what, response := range map[string]*httptest.ResponseRecorder{"first": first, "again": hidden} {
		if response.Code != http.StatusCreated {
			t.Fatalf("the comment, %s: %d %s", what, response.Code, response.Body)
		}
		requireNamesNoSecret(t, "the comment's answer, "+what, response.Body.String())
	}
	claims, claimKeys := w.claimWrites(t), map[string]string{}
	for _, claim := range claims {
		claimKeys[claim.name] = uuid.NewString()
		requireNamesNoSecret(t, claim.name, claim.send(w.SeenWaiting, apitest.SightOutsider, claimKeys[claim.name]).Body.String())
	}
	w.HiddenNoLonger(t)
	for _, claim := range claims {
		shown := claim.send(w.SeenWaiting, apitest.SightOutsider, claimKeys[claim.name])
		if refusal := claimRefusalOf(t, claim.name+" once no project is private", shown, "ISSUE_CLAIMED"); !apitest.Replayed(shown) || !strings.Contains(refusal.Error, secretAgent) {
			t.Errorf("%s again once no project is private: %s, want its holder", claim.name, shown.Body)
		}
	}
	if shown := send(); !apitest.Replayed(shown) || !strings.Contains(shown.Body.String(), secretAgent) {
		t.Errorf("the same request once no project is private: %s, want the holder of the role", shown.Body)
	}
}
