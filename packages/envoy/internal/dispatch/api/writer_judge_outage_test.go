package api

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// While the listener does not answer Dispatch's read of its sessions, an event's judge
// (writerJudge) reaches no session for a writer that does not see every project: the roster cannot
// clear one, and a session's id tells nothing, since the listener's registry takes an id of any key
// of its bucket - '=' among them - and lets it claim a Legion role. Carol, restricted and listed on
// TEST alone, is judged on TEST-1 against two live holders of the reviewer of the private PRIV-1:
// priv-held-session, whose id reads as a Legion agent's, and priv=held, whose does not. Neither is
// reached while the session list answers 503, and the judge answers the listener's own error for
// both, so the event backs off with those copies still owed. The control, with the listener
// answering: neither is reached, and with no error. Review10785 wrote this probe of #10785's round
// 5, where priv=held was reached in the outage.
func TestAnUnansweredSessionListReachesNoSessionWhateverItsIdLooksLike(t *testing.T) {
	t.Parallel()
	capabilities := []string{"aside", "btw", "steer"}
	holders := map[string]fakeSession{
		"priv-held-session": {title: "reviewer of PRIV-1", capabilities: capabilities, roles: []string{"legion-priv-priv-1-reviewer"}},
		"priv=held":         {title: "reviewer of PRIV-1, odd id", capabilities: capabilities, roles: []string{"legion-priv-priv-1-reviewer"}},
	}
	// judgeOf is carol's judge of a post on TEST-1, on a server whose listener holds both sessions;
	// with sessionsUnread its read of the session list answers 503, as a listener that cannot
	// answer does, and every other route is the listener's.
	judgeOf := func(t *testing.T, sessionsUnread bool) func(model.Route) (bool, error) {
		t.Helper()
		listener := newQueueingListener(t, holders)
		listenerURL := listener.url
		if sessionsUnread {
			behind, err := url.Parse(listener.url)
			if err != nil {
				t.Fatalf("parse the listener's URL: %v", err)
			}
			proxy := httputil.NewSingleHostReverseProxy(behind)
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				proxy.ServeHTTP(w, r)
			}))
			testcleanup.Add(t, front.Close)
			listenerURL = front.URL
		}
		handler, database, deps, srv := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
		seedRestrictedCarol(t, handler, database, deps)
		issue := "TEST-1"
		return srv.writerJudge(t.Context(), model.Actor{Kind: "user", ID: restrictedCarol}, &issue, nil)
	}
	up := judgeOf(t, false)
	for id := range holders {
		if reached, err := up(model.Route{Kind: "session", ID: id}); reached || err != nil {
			t.Errorf("with the listener answering, carol reaches %s = %t, %v; want false, nil", id, reached, err)
		}
	}
	down := judgeOf(t, true)
	for id := range holders {
		if reached, err := down(model.Route{Kind: "session", ID: id}); reached || err == nil {
			t.Errorf("with the session list unanswered, carol reaches %s = %t, %v; want false and the listener's error, so the copy waits", id, reached, err)
		}
	}
}
