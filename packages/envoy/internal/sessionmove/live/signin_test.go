package live_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

var (
	link     = strings.Repeat("c", 64)
	newLink  = strings.Repeat("d", 64)
	transfer = strings.Repeat("1", 32)
	changed  = fmt.Sprintf(`"place": 1, "link": %q, "at": "2026-12-31T10:02:12.5Z", "transfer": %q, "from": "legacy", "to": "native"`, newLink, transfer)
)

type service struct {
	status int
	header map[string]string
	answer string
	asked  []*http.Request
	bodies []string
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if r.Method != http.MethodGet && json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "no body", http.StatusBadRequest)
		return
	}
	s.asked, s.bodies = append(s.asked, r), append(s.bodies, string(body))
	for name, value := range s.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(s.status)
	_, _ = w.Write([]byte(s.answer))
}

func signInAt(t *testing.T, s *service) (sessionmove.SignIn, string) {
	t.Helper()
	return serviceAt(t, s, live.NewSignIn)
}

func serviceAt[client any](t *testing.T, s *service, open func(string, natscred.TokenReader) (client, error)) (client, string) {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("token-one"), 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := open(server.URL+"/", natscred.ServiceFile(file, "--token-file"))
	if err != nil {
		t.Fatal(err)
	}
	return opened, file
}

func TestTheOperatorGetsANewLink(t *testing.T) {
	t.Parallel()
	s := &service{status: http.StatusOK, answer: fmt.Sprintf(`{"path": "native", "link": %q}`, newLink)}
	operator, _ := serviceAt(t, s, live.NewOperator)
	if got, err := operator.NewLink(testwait.Context(t), moved, native.SideNative, link); err != nil || got != newLink {
		t.Errorf("the new link is %q, %v", got, err)
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(s.bodies[0]), &sent); err != nil || !reflect.DeepEqual(sent, map[string]string{"from": "any", "to": "native", "after": link}) {
		t.Errorf("the request held %s, %v", s.bodies[0], err)
	}
	for _, answer := range []string{
		fmt.Sprintf(`{"path": "legacy", "link": %q}`, newLink), fmt.Sprintf(`{"path": "native", "link": %q}`, link), `{"path": "native", "link": "short"}`, `{}`,
	} {
		s.answer = answer
		var unanswered *sessionmove.Unanswered
		if got, err := operator.NewLink(testwait.Context(t), moved, native.SideNative, link); got != "" || !errors.As(err, &unanswered) {
			t.Errorf("the answer %s gave %q, %v", answer, got, err)
		}
	}
	s.status, s.answer = http.StatusConflict, `{"error": "other_path", "path": "legacy"}`
	if _, err := operator.NewLink(testwait.Context(t), moved, native.SideNative, link); !reflect.DeepEqual(err, error(&sessionmove.Refused{Code: "other_path", Path: "legacy"})) {
		t.Errorf("a refusal gave %#v", err)
	}
}

func TestTheOperatorRestoresPathsAndListsTheChangedOnes(t *testing.T) {
	t.Parallel()
	s := &service{status: http.StatusOK, answer: `{"path": "native"}`}
	operator, _ := serviceAt(t, s, live.NewOperator)
	for i, want := range []struct {
		restore sessionmove.Restore
		body    map[string]any
	}{
		{sessionmove.Restore{To: native.SideLegacy, TransferID: transfer, Place: 2}, map[string]any{"from": "any", "to": "legacy", "transfer": transfer, "place": 2.}},
		{sessionmove.Restore{To: native.SideNative}, map[string]any{"from": "any", "to": "native"}},
	} {
		if err := operator.Restore(testwait.Context(t), moved, want.restore); err != nil {
			t.Fatal(err)
		}
		var sent map[string]any
		if err := json.Unmarshal([]byte(s.bodies[i]), &sent); err != nil || !reflect.DeepEqual(sent, want.body) || s.asked[i].Method != http.MethodPut || s.asked[i].URL.Path != "/v1/nats/sessions/ses_moved/path" {
			t.Errorf("the request %s %s held %s, %v", s.asked[i].Method, s.asked[i].URL, s.bodies[i], err)
		}
	}

	const first, next = "changed_since=1970-01-01T00%3A00%3A00Z", "after=ses_moved&changed_since=1970-01-01T00%3A00%3A00Z"
	row := fmt.Sprintf(`{"session": "ses_moved", "path": "native", "change": {%s}, "from_path_ends": "2026-12-31T10:14:12Z", "from_path_ended": true}`, changed)
	change := sessionmove.Change{TransferID: transfer, Place: 1, Link: newLink, At: time.Date(2026, 12, 31, 10, 2, 12, 5e8, time.UTC), Side: native.SideNative, Ended: true}
	s.answer = `{"changes": [` + row + `], "next": "ses_moved"}`
	page, after, err := operator.Changed(testwait.Context(t), "")
	if want := []sessionmove.ChangedPath{{Session: moved, Path: sessionmove.Path{Path: "native", Changes: []sessionmove.Change{change}}}}; err != nil || after != moved || !reflect.DeepEqual(page, want) || s.asked[2].URL.RawQuery != first {
		t.Errorf("the first page is %+v with %q after it, %v, for %s", page, after, err, s.asked[2].URL)
	}
	s.answer = `{"changes": [], "next": ""}`
	if page, after, err = operator.Changed(testwait.Context(t), moved); err != nil || after != "" || len(page) != 0 || s.asked[3].URL.RawQuery != next {
		t.Errorf("the last page is %+v with %q after it, %v, for %s", page, after, err, s.asked[3].URL)
	}
	for _, answer := range []string{
		`{}`, `{"changes": [], "next": "ses_moved"}`, `{"changes": [{"session": "ses_moved", "path": "native", "from_path_ended": true}]}`,
		`{"changes": [` + strings.Replace(row, "ses_moved", "", 1) + `]}`, `{"changes": [` + strings.Replace(row, newLink, "short", 1) + `]}`,
	} {
		s.answer = answer
		var unanswered *sessionmove.Unanswered
		if page, _, err := operator.Changed(testwait.Context(t), moved); page != nil || !errors.As(err, &unanswered) {
			t.Errorf("the page %s gave %+v, %v", answer, page, err)
		}
	}
}

func TestTheSignInOverHTTP(t *testing.T) {
	t.Parallel()
	s := &service{status: http.StatusOK, answer: fmt.Sprintf(`{"path": "native", "link": %q, "program_paths": ["legacy", "native"], "offered": true,
		"changes": [{%s, "from_path_ends": "2026-12-31T10:14:12Z", "from_path_ended": true}]}`, newLink, changed)}
	signIn, file := signInAt(t, s)
	change := sessionmove.Change{TransferID: transfer, Place: 1, Link: newLink, At: time.Date(2026, 12, 31, 10, 2, 12, 5e8, time.UTC), Side: native.SideNative, Ended: true}
	want := sessionmove.Path{Path: "native", Link: newLink, Programs: []native.Side{native.SideLegacy, native.SideNative}, Offered: true, Changes: []sessionmove.Change{change}}
	if got, err := signIn.Read(testwait.Context(t), moved); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the read gave %+v, %v", got, err)
	}
	s.answer = `{"path": "none", "program_paths": null, "offered": false, "changes": []}`
	if got, err := signIn.Read(testwait.Context(t), moved); err != nil || !reflect.DeepEqual(got, sessionmove.Path{Path: "none"}) {
		t.Errorf("the read of a session without a path gave %+v, %v", got, err)
	}
	if err := os.WriteFile(file, []byte("token-two"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.answer = fmt.Sprintf(`{"path": "native", "change": {%s}, "from_path_ends": "2026-12-31T10:14:12Z", "from_path_ended": false}`, changed)
	change.Ended = false
	if got, err := signIn.Change(testwait.Context(t), moved, sessionmove.Request{TransferID: transfer, To: native.SideNative, After: link}); err != nil || got != (sessionmove.Answer{Path: "native", Change: change}) {
		t.Errorf("the change gave %+v, %v", got, err)
	}
	for i, want := range []string{"GET Bearer token-one", "GET Bearer token-one", "PUT Bearer token-two"} {
		if asked := s.asked[i]; asked.Method+" "+asked.Header.Get("Authorization") != want || asked.URL.Path != "/v1/nats/sessions/ses_moved/path" {
			t.Errorf("request %d was %s %s with %s", i, asked.Method, asked.URL, asked.Header.Get("Authorization"))
		}
	}
	var sent map[string]string
	if err := json.Unmarshal([]byte(s.bodies[2]), &sent); err != nil || !reflect.DeepEqual(sent, map[string]string{"transfer": transfer, "from": "legacy", "to": "native", "after": link}) {
		t.Errorf("the request held %s, %v", s.bodies[2], err)
	}
}

func TestTheSignInRefusesOrDoesNotAnswer(t *testing.T) {
	t.Parallel()
	refused := func(code, path string) error { return &sessionmove.Refused{Code: code, Path: path} }
	later := func(code string, closed bool, again time.Duration) error {
		return &sessionmove.Unanswered{Code: code, Closed: closed, Again: again}
	}
	for _, tc := range []struct {
		name    string
		service service
		want    error
	}{
		{"another path", service{status: 409, answer: `{"error": "other_path", "message": "secret words", "path": "legacy"}`}, refused("other_path", "legacy")},
		{"a link in place of its words", service{status: 409, answer: `{"error": "` + link + `", "code": "` + link + `", "path": "` + link + `", "change": {"link": "` + link + `"}}`}, refused("http_409", "")},
		{"no right", service{status: 403, answer: `{"error": "not_operator", "message": "secret words"}`}, refused("not_operator", "")},
		{"a word of a later release", service{status: 409, answer: `{"error": "after_lunch", "path": "sideways"}`}, refused("after_lunch", "")},
		{"the general form", service{status: 401, answer: `{"error": "secret words", "code": "UNAUTHENTICATED"}`}, refused("UNAUTHENTICATED", "")},
		{"a refusal without a word", service{status: 404, answer: `secret words`}, refused("http_404", "")},
		{"another address", service{status: 302, header: map[string]string{"Location": "/elsewhere"}}, refused("http_302", "")},
		{"too many requests", service{status: 429, header: map[string]string{"Retry-After": "7"}, answer: `{"code": "RATE_LIMITED"}`}, later("RATE_LIMITED", false, 7*time.Second)},
		{"closed", service{status: 503, header: map[string]string{"Retry-After": "5"}, answer: `{"error": "try_again"}`}, later(sessionmove.TryAgain, true, 5*time.Second)},
		{"broken", service{status: 502, answer: "secret words"}, later("http_502", false, 0)},
		{"no JSON", service{status: 200, answer: "secret words"}, later("", false, 0)},
		{"another answer", service{status: 200, answer: `{"path": "sideways"}`}, later("", false, 0)},
		{"a change without a link", service{status: 200, answer: strings.Replace(fmt.Sprintf(`{"path": "native", "offered": true, "changes": [{%s, "from_path_ended": true}], "change": {%s}, "from_path_ended": true}`, changed, changed), newLink, "", 2)}, later("", false, 0)},
		{"a change without its end", service{status: 200, answer: fmt.Sprintf(`{"path": "native", "offered": true, "changes": [{%s}], "change": {%s}}`, changed, changed)}, later("", false, 0)},
		{"too long", service{status: 200, answer: `{"path": "none", "offered": true, "changes": [], "more": "` + strings.Repeat("x", 1<<20) + `"}`}, later("", false, 0)},
	} {
		signIn, _ := signInAt(t, &tc.service)
		_, read := signIn.Read(testwait.Context(t), moved)
		_, changes := signIn.Change(testwait.Context(t), moved, sessionmove.Request{TransferID: transfer, To: native.SideNative, After: link})
		for _, got := range []error{read, changes} {
			var unanswered *sessionmove.Unanswered
			if errors.As(got, &unanswered) && strings.Contains(got.Error(), "secret words") {
				t.Errorf("%s: the error holds the answer's text: %v", tc.name, got)
			}
			if unanswered != nil {
				got = later(unanswered.Code, unanswered.Closed, unanswered.Again)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: got %#v, want %#v", tc.name, got, tc.want)
			}
		}
	}
	signIn, file := signInAt(t, &service{})
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	var unanswered *sessionmove.Unanswered
	if _, err := signIn.Read(testwait.Context(t), moved); !errors.As(err, &unanswered) {
		t.Errorf("without a token the read gave %v", err)
	}
}

func TestTheTokenGoesToNoOtherAddress(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "http://sign-in.example.test", "sign-in.example.test", "https://name:word@sign-in.example.test", "https://sign-in.example.test?a=b"} {
		if _, err := live.NewSignIn(base, nil); err == nil {
			t.Errorf("%q was taken", base)
		}
	}
}
