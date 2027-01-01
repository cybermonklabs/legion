package listenerservertest_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
)

func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }

func send(t *testing.T, server *listenerservertest.Server, authorize, target, role, text string) (int, string, string) {
	t.Helper()
	body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":%q,"payload":"{}","idempotency_key":%q,"role":%q}`, target, text, "key-"+text, role)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, server.URL+"/v1/messages/send", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", authorize)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{}}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("send %q to %s: %v", text, target, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to the send of %q: %v", text, err)
	}
	return response.StatusCode, response.Header.Get("Retry-After"), string(answer)
}

// The server runs the listener's binary behind Dispatch's principal and its own issuer: a send
// marked with a role, on Dispatch's token, to the session that holds the role reaches that session
// once, marked, from its own agent subject and not the role's kept lane, and the same send on a
// token of a subject the listener does not list is refused 401 and stores nothing. A session an
// earlier listener stored past this one's write bound is listed, and read by its id.
func TestTheServerRunsTheListenerThatItsHelpersDrive(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	const role, text, refused = "server-role", "a marked send to the holder", "a send on an unlisted token"
	holder := server.Register(t, "ses_server_holder", "Holder", "steer")
	server.Claim(t, holder.ID, role)

	if status, _, body := send(t, server, "Bearer "+server.Token(t, listenerservertest.DispatchPrincipal), holder.ID, role, text); status != http.StatusOK {
		t.Fatalf("the send for %s on Dispatch's token: status %d %s, want 200", role, status, body)
	}
	if status, _, body := send(t, server, "Bearer "+server.Token(t, "system:serviceaccount:example:other"), holder.ID, role, refused); status != http.StatusUnauthorized {
		t.Fatalf("the send on a token of a subject the listener does not list: status %d %s, want 401", status, body)
	}
	frames := holder.Heard(t, []string{text}, refused)
	if got := frames[text]; len(got) != 1 || got[0].Envelope.Role != role {
		t.Fatalf("the holder received %v of the send, want one copy marked %s", got, role)
	}
	if got := frames[refused]; len(got) != 0 {
		t.Fatalf("the holder received %d copies of the refused send, want none", len(got))
	}
	if stored := server.StoredForSession(t, holder.ID, text); stored != 1 {
		t.Fatalf("the holder's agent subject holds %d copies of the send, want 1", stored)
	}
	if stored := server.StoredForRole(t, role, text); stored != 0 {
		t.Fatalf("role %s's kept lane holds %d copies of a send its holder took, want none", role, stored)
	}

	_, unreadable := listenerservertest.LegacySessionIDs()
	server.StoreSession(t, unreadable, "earlier")
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/registry/"+unreadable, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerservertest.SharedToken)
	response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
	if err != nil {
		t.Fatalf("GET /v1/registry/<the %d-byte id>: %v", len(unreadable), err)
	}
	defer response.Body.Close()
	var info struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&info) != nil || info.SessionID != unreadable || info.Title != "earlier" {
		t.Fatalf("GET /v1/registry/<the %d-byte id> answered %d %+v, want 200 naming it by its title", len(unreadable), response.StatusCode, info)
	}
}

// A server whose issuer's key set cannot be read (WithKeysFailing) runs a listener that reaches no
// verdict on Dispatch's token: it answers the send 503 with Retry-After 1, not 401, and logs that
// it retries the issuer.
func TestAServerWhoseKeysFailAnswersDispatchsToken503(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t, listenerservertest.WithKeysFailing(http.StatusServiceUnavailable))
	target := server.Register(t, "ses_server_keys_failing", "Target", "steer")
	status, retry, body := send(t, server, "Bearer "+server.Token(t, listenerservertest.DispatchPrincipal), target.ID, "", "a send the listener cannot check")
	if status != http.StatusServiceUnavailable || retry != "1" || !strings.Contains(body, "identity_unchecked") {
		t.Fatalf("the send on Dispatch's token while the key set cannot be read: status %d, Retry-After %q, %s; want 503, Retry-After 1, code identity_unchecked",
			status, retry, body)
	}
	if stored := server.StoredForSession(t, target.ID, "a send the listener cannot check"); stored != 0 {
		t.Fatalf("the target's agent subject holds %d copies of a send the listener could not check, want none", stored)
	}
}

func TestASessionThatEndSessionStoppedReadsStopped(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	ended := server.Register(t, "ses_server_ended", "Ended", "steer")
	server.EndSession(t, ended.ID)
	lookup := func(query string) (int, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/registry/"+ended.ID+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+listenerservertest.SharedToken)
		response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
		if err != nil {
			t.Fatalf("GET /v1/registry/%s%s: %v", ended.ID, query, err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read the answer to GET /v1/registry/%s%s: %v", ended.ID, query, err)
		}
		return response.StatusCode, string(answer)
	}
	testwait.Eventually(t, "the listener to read "+ended.ID+" as no live session", func() bool {
		status, _ := lookup("")
		return status == http.StatusNotFound
	})
	status, answer := lookup("?include=unresponsive,stopped")
	var info struct {
		State string `json:"state"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(answer), &info) != nil || info.State != "stopped" {
		t.Fatalf("GET /v1/registry/%s?include=unresponsive,stopped answered %d %s, want 200 with state stopped", ended.ID, status, answer)
	}
}

func TestRemoveRegistrationWaitsForTheRegistryToForgetTheSession(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	const sessionID = "ses_listener_ending"
	const lookup = "/v1/registry/" + sessionID + "?include=unresponsive"
	server.StoreSession(t, sessionID, "Ending session")

	listenerURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(listenerURL)
	transport := &http.Transport{}
	proxy.Transport = transport
	t.Cleanup(transport.CloseIdleConnections)
	live := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, lookup, nil)
	request.Header.Set("Authorization", "Bearer "+listenerservertest.SharedToken)
	proxy.ServeHTTP(live, request)
	if live.Code != http.StatusOK {
		t.Fatalf("registry lookup before deletion: status %d %s, want 200", live.Code, live.Body)
	}

	var sentStale, observedAbsent atomic.Bool
	proxy.ModifyResponse = func(response *http.Response) error {
		if response.Request.URL.RequestURI() == lookup && response.StatusCode == http.StatusNotFound {
			observedAbsent.Store(true)
		}
		return nil
	}
	lagging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.RequestURI() == lookup && !sentStale.Swap(true) {
			w.Header().Set("Content-Type", live.Header().Get("Content-Type"))
			w.WriteHeader(live.Code)
			_, _ = w.Write(live.Body.Bytes())
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(lagging.Close)
	server.URL = lagging.URL

	server.RemoveRegistration(t, sessionID)
	if !observedAbsent.Load() {
		t.Fatal("RemoveRegistration returned before the registry answered that the session was absent")
	}
}
