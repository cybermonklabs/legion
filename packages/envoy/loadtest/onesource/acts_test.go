package onesource_test

import (
	"bytes"
	"context"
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
