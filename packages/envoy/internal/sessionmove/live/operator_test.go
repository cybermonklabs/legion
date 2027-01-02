package live_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/internal/sessionmove/live"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func operatorAt(t *testing.T, s *service) live.Operator {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("token-one"), 0o600); err != nil {
		t.Fatal(err)
	}
	operator, err := live.NewOperator(server.URL, natscred.ServiceFile(file, "--token-file"))
	if err != nil {
		t.Fatal(err)
	}
	return operator
}

func TestTheOperatorsRequestsOverHTTP(t *testing.T) {
	t.Parallel()
	const odd = "example.session:1/a"
	s := &service{status: http.StatusOK, answer: `{"session":"` + odd + `","path":"ended","ended_at":"2026-12-31T10:02:12Z"}`}
	operator, at := operatorAt(t, s), time.Date(2026, 12, 31, 10, 2, 12, 0, time.UTC)
	if since, err := operator.EndSession(testwait.Context(t), odd, `an example "reason"`); err != nil || !since.Equal(at) {
		t.Errorf("the end gave %s, %v; want %s", since, err, at)
	}
	s.answer = `{"ended":false,"changed_at":"2026-12-31T10:02:12Z","changed_by":"example-operator"}`
	if by, changed, err := operator.ResumeOldPath(testwait.Context(t)); err != nil || by != "example-operator" || !changed.Equal(at) {
		t.Errorf("the old path taken back gave %q, %s, %v", by, changed, err)
	}
	s.answer = `{"ended":false}`
	if by, changed, err := operator.ResumeOldPath(testwait.Context(t)); err != nil || by != "" || !changed.IsZero() {
		t.Errorf("an old path that never ended gave %q, %s, %v", by, changed, err)
	}
	for i, want := range []string{
		`POST /v1/nats/sessions/example.session:1%2Fa/end {"reason":"an example \"reason\""}`,
		`PUT /v1/nats/old-path {"ended":false}`,
	} {
		asked := s.asked[i]
		if got := asked.Method + " " + asked.URL.EscapedPath() + " " + s.bodies[i]; got != want || asked.Header.Get("Authorization") != "Bearer token-one" {
			t.Errorf("request %d was %s with %s, want %s", i, got, asked.Header.Get("Authorization"), want)
		}
	}
}

func TestAnAnswerThatDoesNotSayItIsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{
		`{}`,
		`{"session":"ses_other","path":"ended","ended_at":"2026-12-31T10:02:12Z","ended":true}`,
		`{"session":"ses_moved","path":"native","ended_at":"2026-12-31T10:02:12Z","ended":null}`,
		`{"session":"ses_moved","path":"ended"}`,
	} {
		operator := operatorAt(t, &service{status: http.StatusOK, answer: answer})
		since, ends := operator.EndSession(testwait.Context(t), moved, "an example reason")
		_, _, resumes := operator.ResumeOldPath(testwait.Context(t))
		for call, err := range map[string]error{"the end of a session": ends, "the old path taken back": resumes} {
			if _, is := err.(*sessionmove.Unanswered); !is {
				t.Errorf("%s with the answer %s gave %s, %v; want no answer", call, answer, since, err)
			}
		}
	}
	operator := operatorAt(t, &service{status: http.StatusConflict, answer: `{"error":"other_path","message":"secret words","path":"native"}`})
	if _, err := operator.EndSession(testwait.Context(t), moved, "an example reason"); !reflect.DeepEqual(err, &sessionmove.Refused{Code: "other_path", Path: "native"}) {
		t.Errorf("a refused end gave %v", err)
	}
}
