package listenerclient_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

type doerFunc func(*http.Request) (*http.Response, error)

func (do doerFunc) Do(request *http.Request) (*http.Response, error) { return do(request) }

func answering(t *testing.T, answer http.HandlerFunc) *listenerclient.Client {
	t.Helper()
	server := httptest.NewServer(answer)
	t.Cleanup(server.Close)
	return &listenerclient.Client{URL: server.URL, HTTP: server.Client()}
}

func cutShort(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Length", strconv.Itoa(len(body)+1))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func TestARefusalCarriesTheListenersStatusHeaderAndBody(t *testing.T) {
	t.Parallel()
	const lapsed = `{"error":"no live session holds the role","reason":"holder_lapsed","holder":"ses_a"}`
	long := strings.Repeat("r", 300) + "TAIL"
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
		status int
		body   string
		text   string
	}{
		{"a role whose holder lapsed", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, lapsed)
		}, http.StatusNotFound, lapsed, "GET /v1/roles/a%2Fb returned 404: " + lapsed},
		{"a body cut short", func(w http.ResponseWriter, _ *http.Request) {
			cutShort(w, http.StatusServiceUnavailable, `{"error":"the bus`)
		}, http.StatusServiceUnavailable, `{"error":"the bus`, `GET /v1/roles/a%2Fb returned 503: {"error":"the bus`},
		{"no body", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}, http.StatusBadGateway, "", "GET /v1/roles/a%2Fb returned 502"},
		{"a body longer than an error names", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, long)
		}, http.StatusInternalServerError, long, "GET /v1/roles/a%2Fb returned 500: " + long[:300] + "…"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := answering(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "5")
				row.answer(w, r)
			})
			_, err := client.Role(t.Context(), "a/b")
			var refusal *listenerclient.Refusal
			if !errors.As(err, &refusal) {
				t.Fatalf("Role = %v, want a *Refusal", err)
			}
			if refusal.Status != row.status || string(refusal.Body) != row.body || refusal.Header.Get("Retry-After") != "5" {
				t.Errorf("refusal = %d %q with Retry-After %q, want %d %q with 5",
					refusal.Status, refusal.Body, refusal.Header.Get("Retry-After"), row.status, row.body)
			}
			if err.Error() != row.text {
				t.Errorf("refusal reads %q, want %q", err, row.text)
			}
		})
	}
}

func TestEveryClientCallAsksItsRouteWithTheBearerOnlyWhenThereIsOne(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []string
	client := answering(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, fmt.Sprintf("%s %s %q %q %s", r.Method, r.URL.RequestURI(),
			r.Header.Values("Authorization"), r.Header.Values("Content-Type"), body))
		mu.Unlock()
		answer := `{}`
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/sessions" || r.URL.Path == "/v1/interests/") {
			answer = `[]`
		}
		_, _ = io.WriteString(w, answer)
	})
	for _, bearer := range []struct{ token, sent string }{{"", `[]`}, {"stack-token", `["Bearer stack-token"]`}} {
		client.Token = bearer.token
		for _, row := range []struct {
			call func() error
			want string
		}{
			{func() error {
				_, err := client.Subscribe(t.Context(), listenerwire.SubscribeRequest{SessionID: "ses_a", Topics: []string{}, Capabilities: []string{}})
				return err
			}, `POST /v1/interests/subscribe %s ["application/json"] {"session_id":"ses_a","topics":[],"capabilities":[]}`},
			{func() error {
				_, err := client.Unsubscribe(t.Context(), listenerwire.UnsubscribeRequest{SessionID: "ses_a", Topics: []string{"t"}})
				return err
			}, `POST /v1/interests/unsubscribe %s ["application/json"] {"session_id":"ses_a","topics":["t"]}`},
			{func() error {
				return client.Publish(t.Context(), listenerwire.PublishRequest{Topic: "notifications.team.a"})
			}, `POST /v1/messages/publish %s ["application/json"] {"topic":"notifications.team.a"}`},
			{func() error {
				_, err := client.Sessions(t.Context(), listenerwire.SessionsQuery{})
				return err
			}, `GET /v1/sessions %s [] `},
			{func() error {
				_, err := client.Sessions(t.Context(), listenerwire.SessionsQuery{IDs: []string{"a", "b"}, IncludeUnresponsive: true})
				return err
			}, `GET /v1/sessions?ids=a%%2Cb&include=unresponsive %s [] `},
			{func() error {
				_, err := client.Sessions(t.Context(), listenerwire.SessionsQuery{IDs: []string{}})
				return err
			}, `GET /v1/sessions?ids= %s [] `},
			{func() error {
				_, err := client.Role(t.Context(), "team/lead")
				return err
			}, `GET /v1/roles/team%%2Flead?include=unresponsive %s [] `},
			{func() error {
				_, err := client.Interests(t.Context(), "")
				return err
			}, `GET /v1/interests/ %s [] `},
			{func() error {
				_, err := client.Interests(t.Context(), "team.a b")
				return err
			}, `GET /v1/interests/?subject=team.a+b %s [] `},
			{func() error { return client.EndSession(t.Context(), "ses/a") }, `DELETE /v1/sessions/ses%%2Fa %s [] `},
		} {
			want := fmt.Sprintf(row.want, bearer.sent)
			if err := row.call(); err != nil {
				t.Errorf("%s: %v", want, err)
			}
			mu.Lock()
			if !slices.Equal(asked, []string{want}) {
				t.Errorf("the listener was asked %q, want %q once", asked, want)
			}
			asked = nil
			mu.Unlock()
		}
	}
}

func TestATakenCallWhoseAnswerCannotBeReadIsAnUnreadError(t *testing.T) {
	t.Parallel()
	const list = `[{"session_id":"ses_a"}]`
	whole := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
	}
	sessions := func(client *listenerclient.Client) error {
		rows, err := client.Sessions(t.Context(), listenerwire.SessionsQuery{})
		if err == nil && (len(rows) != 1 || rows[0].SessionID != "ses_a") {
			return fmt.Errorf("Sessions = %+v, want the one session ses_a", rows)
		}
		return err
	}
	publish := func(client *listenerclient.Client) error {
		return client.Publish(t.Context(), listenerwire.PublishRequest{})
	}
	for _, row := range []struct {
		name   string
		answer http.HandlerFunc
		limit  int64
		call   func(*listenerclient.Client) error
		want   string
	}{
		{"a list of the limit's size", whole(list), int64(len(list)), sessions, ""},
		{"a list past the limit", whole(list + " "), int64(len(list)), sessions,
			"unreadable answer to GET /v1/sessions: it passes the limit of 24 bytes"},
		{"a list cut short", func(w http.ResponseWriter, _ *http.Request) { cutShort(w, http.StatusOK, list) }, 0, sessions,
			"unreadable answer to GET /v1/sessions: unexpected EOF"},
		{"an unfinished list in a whole answer", whole(`[{"session_id":"ses_a"}`), 0, sessions,
			"unreadable answer to GET /v1/sessions: unexpected EOF"},
		{"a null list", whole(`null`), 0, sessions, "unreadable answer to GET /v1/sessions: it is null and not a list"},
		{"an object for a list", whole(`{"sessions":[]}`), 0, sessions,
			"unreadable answer to GET /v1/sessions: json: cannot unmarshal object into Go value of type []listenerwire.SessionInfo"},
		{"no body for a list", whole(``), 0, sessions, "unreadable answer to GET /v1/sessions: EOF"},
		{"a list that is not JSON", whole(`[<html>`), 0, sessions,
			"unreadable answer to GET /v1/sessions: invalid character '<' looking for beginning of value"},
		{"an answer nobody decodes, whole", whole(`taken`), 5, publish, ""},
		{"an answer nobody decodes, past the limit", whole(`taken`), 4, publish,
			"unreadable answer to POST /v1/messages/publish: it passes the limit of 4 bytes"},
		{"an answer nobody decodes, cut short", func(w http.ResponseWriter, _ *http.Request) { cutShort(w, http.StatusOK, `taken`) }, 0, publish,
			"unreadable answer to POST /v1/messages/publish: unexpected EOF"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := answering(t, row.answer)
			client.AnswerLimit = row.limit
			err := row.call(client)
			if row.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var unread *listenerclient.UnreadError
			if !errors.As(err, &unread) || err.Error() != row.want {
				t.Fatalf("the call = %v, want an *UnreadError reading %q", err, row.want)
			}
			if errors.Is(err, io.ErrUnexpectedEOF) != strings.HasSuffix(row.want, io.ErrUnexpectedEOF.Error()) {
				t.Errorf("errors.Is(%v, io.ErrUnexpectedEOF) disagrees with its text", err)
			}
		})
	}
}

func TestADoersErrorPassesThroughUnchanged(t *testing.T) {
	t.Parallel()
	failure := errors.New("the call window ended")
	client := &listenerclient.Client{URL: "http://listener.example", HTTP: doerFunc(func(*http.Request) (*http.Response, error) {
		return nil, failure
	})}
	status, err := client.Call(t.Context(), http.MethodGet, "/v1/sessions", nil, nil)
	if err != failure || status != 0 { //nolint:errorlint // the very error, not one that wraps it
		t.Fatalf("Call = %d, %v, want 0 and the Doer's own error", status, err)
	}
}

func TestAURLThatDoesNotParseIsNotRepeated(t *testing.T) {
	t.Parallel()
	client := &listenerclient.Client{URL: "http://listener:hunter%zzotter@listener.example", HTTP: doerFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a request was sent to a URL that does not parse")
		return nil, errors.New("sent")
	})}
	_, err := client.Sessions(t.Context(), listenerwire.SessionsQuery{IncludeUnresponsive: true})
	if err == nil || !strings.Contains(err.Error(), "GET /v1/sessions") {
		t.Fatalf("Sessions = %v, want an error naming the route", err)
	}
	for _, part := range []string{"hunter", "otter", "%zz", "listener.example"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("the error %q holds %q of the URL", err, part)
		}
	}
	var parse *url.Error
	if errors.As(err, &parse) {
		t.Errorf("the error wraps the parser's own, %v", parse)
	}
}
