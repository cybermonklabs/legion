//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestJoinReadClaims(t *testing.T) {
	const first, second, colleagues, signedIn = "01a0e090-4848-7473-acc5-0000000000a1", "01a0e090-4848-7473-acc5-0000000000a2", "01a0e090-4848-7473-acc5-0000000000a3", "01a0e090-4848-7473-acc5-0000000000a4"
	var sessions []map[string]any
	for _, id := range []string{first, second, colleagues, signedIn} {
		sessions = append(sessions, map[string]any{"session_id": id, "title": "Work of " + id[len(id)-2:], "dir": "/srv", "machine_id": "m1", "last_seen": time.Now().UnixMilli(), "state": "live"})
	}
	listenerURL, _ := testserver.NewFakeListener(t, nil, sessions)
	upstream, err := url.Parse(listenerURL)
	if err != nil {
		t.Fatal(err)
	}
	passOn := httputil.NewSingleHostReverseProxy(upstream)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, one := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if !one || id == "" || strings.Contains(id, "/") {
			passOn.ServeHTTP(w, r)
			return
		}
		for _, session := range sessions {
			if session["session_id"] == id {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(session)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(front.Close)
	rig := newPublicRigWith(t, nil, false, testserver.TestServerOptions{EnvoyURL: front.URL})
	rig.changeAccess(t, func(t *testing.T, rig *privacyRig) { rig.setMemberKind(t, dave, model.MemberRestricted) })
	daves := apitest.MintListingToken(t, rig.Handler, dave, "dave's", []string{"OPEN"})
	bobs := apitest.MintPersonalToken(t, rig.Handler, bob, "bob's", nil).Token
	claim := func(what, issue, agent, token string) {
		t.Helper()
		answer := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{"actor": apitest.NamedSession(agent)}, token)
		body := answer.Body.String()
		if answer.Code == http.StatusOK {
			body = "claimed_by has the agent: " + map[bool]string{true: "yes", false: "no"}[strings.Contains(body, agent)]
		}
		t.Logf("RESULT %s: %d %.420s", what, answer.Code, body)
	}
	file := func() string {
		return apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{"project": "OPEN", "title": "Issue", "force": true}, bob)).Key
	}
	offers := func(what, issue, token string) {
		t.Helper()
		answer := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues?project=OPEN&claim=takeable", nil, token)
		t.Logf("RESULT %s: %d, offered as takeable: %t", what, answer.Code, strings.Contains(answer.Body.String(), `"`+issue+`"`))
	}
	one := file()
	claim("1a dave's first agent takes a free issue", one, first, daves)
	offers("1b the list for dave's token, while the first agent runs", one, daves)
	claim("1c dave's second agent takes it from the running first", one, second, daves)

	two := file()
	claim("2a bob's agent takes a free issue", two, colleagues, bobs)
	claim("2b dave's second agent takes it from bob's running agent", two, second, daves)
	three := file()
	claim("2c dave's token names bob's agent", three, colleagues, daves)
	offers("2d the list for dave's token, bob's agent runs", two, daves)
	claim("2e dave's second agent takes bob's agent's issue after that", two, second, daves)

	rig.usedBy(t, signedIn, dave, "OPEN")
	four := file()
	claim("3a dave's signed-in agent takes a free issue", four, signedIn, daves)
	claim("3b dave's second agent takes it from the running signed-in one", four, second, daves)
}
