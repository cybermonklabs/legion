package onesource_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

func whoAnswers(t *testing.T, answer string) *onesource.Acts {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"ask": {"edited_at": null}}`)
			return
		}
		_, _ = io.WriteString(w, `{"answer": `+answer+`}`)
	}))
	t.Cleanup(server.Close)
	return &onesource.Acts{Client: onesource.NewClient(server.URL, "a token", &signin.People{}), Person: "one@example.test"}
}

func TestAnAnswerCountsOnlyWithItsTimeAndTheSessionThatGaveIt(t *testing.T) {
	t.Parallel()
	for _, one := range []struct {
		name, answer string
		agent, good  bool
	}{
		{"by a person", `{"at": "2027-01-01T00:00:00Z", "act": {}}`, false, true},
		{"by a session", `{"at": "2027-01-01T00:00:00Z", "act": {"session": "values-kept-answers"}}`, true, true},
		{"no time", `{"act": {}}`, false, false},
		{"another session", `{"at": "2027-01-01T00:00:00Z", "act": {"session": "another"}}`, true, false},
		{"a session's answer that names none", `{"at": "2027-01-01T00:00:00Z", "act": {}}`, true, false},
		{"a person's answer that names a session", `{"at": "2027-01-01T00:00:00Z", "act": {"session": "values-kept-answers"}}`, false, false},
		{"no answer", `null`, false, false},
	} {
		acts := whoAnswers(t, one.answer)
		err := onesource.GiveAnswer(context.Background(), acts, keptAsk, "First", one.agent)
		given, counted := acts.Answered()[keptAsk]
		if (err == nil) != one.good || counted != one.good {
			t.Errorf("%s: %v, and it counts: %v; want %v", one.name, err, counted, one.good)
		}
		if one.good && (given.Selected != "First" || given.At == "" || (given.Session != "") != one.agent) {
			t.Errorf("%s: it counts as %+v", one.name, given)
		}
	}
}

func TestNoSessionFollowsOneQuestionMoreOftenThanProductionShows(t *testing.T) {
	t.Parallel()
	asked, facts, last := 0, map[string]int{}, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			asked++
			_, _ = fmt.Fprintf(w, `{"id": "00000000-0000-4000-8000-%012d"}`, asked)
			return
		}
		last = r.Method + " " + r.URL.Path
		facts[r.URL.Path]++
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	acts := &onesource.Acts{Client: onesource.NewClient(server.URL, "a token", &signin.People{}), Issue: "KEPT-1", Changed: [2]string{"an old question"}}
	round := onesource.FollowsInTurn(acts)
	for range 40 {
		if err := round(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	questions, sessions := map[string]bool{}, map[string]bool{}
	for path, n := range facts {
		if n > 32 {
			t.Errorf("%s got %d facts; want at most 32", path, n)
		}
		question, session, _ := strings.Cut(path, "/followers/")
		questions[question], sessions[session] = true, true
	}
	if asked != 2 || len(questions) != 3 || len(sessions) != 3 || len(facts) != 3 || !strings.HasPrefix(last, "DELETE ") {
		t.Errorf("40 rounds made %d questions, with %d sessions, and ended with %s: %v", asked, len(sessions), last, facts)
	}
}

func TestActsThatBrokeOffAreAFaultOfTheMigration(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]bool{"none broke": false, "one broke": true} {
		acts := &onesource.Acts{}
		if breaks {
			if err := onesource.Breaks(context.Background(), acts, func() error { time.Sleep(50 * time.Millisecond); return nil }); err != nil {
				t.Fatal(err)
			}
		}
		if got := len(acts.Broken()) > 0; got != breaks {
			t.Errorf("%s: the acts say %v", name, acts.Broken())
		}
		var log bytes.Buffer
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&log, time.Now)}}
		var want []onesource.Word
		if breaks {
			want = []onesource.Word{"acts through the older build stopped at a failure"}
		}
		if got := onesource.WrongRun(k, acts); !slices.Equal(got, want) || strings.Contains(log.String(), "it broke") != breaks {
			t.Errorf("%s: wrong are %q; want %q; the log is %s", name, got, want, log.String())
		}
	}
}
