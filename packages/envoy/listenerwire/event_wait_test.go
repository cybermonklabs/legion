package listenerwire

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEventWaitQueryCarriesEveryPart(t *testing.T) {
	since := time.Date(2026, 12, 31, 23, 0, 0, 123456789, time.UTC)
	wait := EventWait{
		Subject:  "notifications.github.example.repo.pr.42",
		Match:    []EventField{{Path: "head_sha", Value: "abc"}, {Path: "action", Value: "a=b"}},
		Contains: []EventField{{Path: "body", Value: "legion-key: 0123"}},
		Since:    since,
		Timeout:  90 * time.Second,
		Deadline: since.Add(time.Minute),
	}
	got := EventWaitQuery(wait.Query())
	if !reflect.DeepEqual(got, wait) {
		t.Fatalf("EventWaitQuery(Query()) = %+v, want %+v", got, wait)
	}
	if problem := got.Problem(); problem != "" {
		t.Fatalf("a valid wait reads as invalid: %s", problem)
	}
}

func TestEventWaitProblemRefusesWhatNoWaitCanAnswer(t *testing.T) {
	since := time.Now()
	valid := EventWait{Subject: "notifications.github.example.repo.pr.42", Since: since, Timeout: time.Minute}
	for _, test := range []struct {
		name  string
		alter func(*EventWait)
		bad   bool
	}{
		{"one literal subject", func(*EventWait) {}, false},
		{"a repository wildcard", func(w *EventWait) { w.Subject = "notifications.github.example.*.*.*.comment" }, false},
		{"every GitHub subject", func(w *EventWait) { w.Subject = "notifications.github.>" }, false},
		{"a field of each kind", func(w *EventWait) {
			w.Match = []EventField{{Path: "check_run.head_sha", Value: ""}}
			w.Contains = []EventField{{Path: "body", Value: "key"}}
		}, false},
		{"a CI event and its action", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.check_run.completed" }, false},
		{"every CI event", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.>" }, false},
		{"any CI event's completion", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.*.completed" }, false},
		{"Envoy's repair lane of the ci kind", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.repair" }, true},
		{"Envoy's receipt lane of the ci kind", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.receipt" }, true},
		{"one wildcard token after ci", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.*" }, true},
		{"a CI event with no action", func(w *EventWait) { w.Subject = "notifications.github.example.repo.ci.check_run" }, true},
		{"a Dispatch subject", func(w *EventWait) { w.Subject = "notifications.dispatch.issues.42" }, true},
		{"GitHub's lane with no kind", func(w *EventWait) { w.Subject = "notifications.github" }, true},
		{"an empty token", func(w *EventWait) { w.Subject = "notifications.github.example..pr" }, true},
		{"a trailing dot", func(w *EventWait) { w.Subject = "notifications.github.example.repo." }, true},
		{"a wildcard inside a token", func(w *EventWait) { w.Subject = "notifications.github.example.repo.pr*" }, true},
		{"a tail wildcard before the end", func(w *EventWait) { w.Subject = "notifications.github.>.pr" }, true},
		{"a space", func(w *EventWait) { w.Subject = "notifications.github.example.repo pr" }, true},
		{"a subject past its bound", func(w *EventWait) { w.Subject = "notifications.github." + strings.Repeat("a", 600) }, true},
		{"no since", func(w *EventWait) { w.Since = time.Time{} }, true},
		{"no timeout", func(w *EventWait) { w.Timeout = 0 }, true},
		{"a timeout past a day", func(w *EventWait) { w.Timeout = 24*time.Hour + time.Second }, true},
		{"a field with no path", func(w *EventWait) { w.Match = []EventField{{Value: "x"}} }, true},
		{"a path with an empty key", func(w *EventWait) { w.Match = []EventField{{Path: "a..b", Value: "x"}} }, true},
		{"a contains with no text", func(w *EventWait) { w.Contains = []EventField{{Path: "body"}} }, true},
		{"too many fields", func(w *EventWait) {
			for range 17 {
				w.Match = append(w.Match, EventField{Path: "n", Value: "1"})
			}
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			wait := valid
			test.alter(&wait)
			if problem := wait.Problem(); (problem != "") != test.bad {
				t.Fatalf("Problem() = %q, want a problem: %v", problem, test.bad)
			}
		})
	}
}

func TestEventWaitQueryRefusesAMalformedField(t *testing.T) {
	values := EventWait{Subject: "notifications.github.example.repo.pr.42", Since: time.Now(), Timeout: time.Minute}.Query()
	values.Add("match", "no-equals-sign")
	if problem := EventWaitQuery(values).Problem(); problem == "" {
		t.Fatal("a match with no = reads as valid")
	}
	values = EventWait{Subject: "notifications.github.example.repo.pr.42", Since: time.Now(), Timeout: time.Minute}.Query()
	values.Set("since", "yesterday")
	if problem := EventWaitQuery(values).Problem(); problem == "" {
		t.Fatal("an unreadable since reads as valid")
	}
	values = url.Values{"subject": {"notifications.github.example.repo.pr.42"}, "since": {time.Now().Format(time.RFC3339Nano)}, "timeout": {"1m"}, "deadline": {"soon"}}
	if problem := EventWaitQuery(values).Problem(); problem == "" {
		t.Fatal("an unreadable deadline reads as valid")
	}
}

func TestEventWaitMatchesEveryNamedField(t *testing.T) {
	const subject = "notifications.github.example.repo.pr.42.comment"
	envelope := Envelope{
		Source:  "github",
		Topic:   subject,
		Payload: `{"number":"42","head_sha":"abc","run":{"id":7,"done":true,"name":null},"body":"looks good <!-- legion-key: 0123456789abcdef -->"}`,
	}
	for _, test := range []struct {
		name  string
		wait  EventWait
		alter func(*Envelope)
		want  bool
	}{
		{"the subject alone", EventWait{Subject: subject}, nil, true},
		{"every named field", EventWait{Subject: subject, Match: []EventField{{"number", "42"}, {"head_sha", "abc"}}}, nil, true},
		{"one field differs", EventWait{Subject: subject, Match: []EventField{{"number", "42"}, {"head_sha", "abd"}}}, nil, false},
		{"a field the payload lacks", EventWait{Subject: subject, Match: []EventField{{"action", "created"}}}, nil, false},
		{"a nested number", EventWait{Subject: subject, Match: []EventField{{"run.id", "7"}}}, nil, true},
		{"a nested boolean", EventWait{Subject: subject, Match: []EventField{{"run.done", "true"}}}, nil, true},
		{"a null never matches", EventWait{Subject: subject, Match: []EventField{{"run.name", ""}}}, nil, false},
		{"an object never matches", EventWait{Subject: subject, Match: []EventField{{"run", ""}}}, nil, false},
		{"a path through a string", EventWait{Subject: subject, Match: []EventField{{"number.x", "42"}}}, nil, false},
		{"text the field holds", EventWait{Subject: subject, Contains: []EventField{{"body", "legion-key: 0123456789abcdef"}}}, nil, true},
		{"text the field lacks", EventWait{Subject: subject, Contains: []EventField{{"body", "legion-key: fedcba9876543210"}}}, nil, false},
		{"text in a number", EventWait{Subject: subject, Contains: []EventField{{"run.id", "7"}}}, nil, false},
		{"a wildcard subject", EventWait{Subject: "notifications.github.example.*.*.*.comment", Contains: []EventField{{"body", "legion-key"}}}, nil, true},
		{"a tail wildcard", EventWait{Subject: "notifications.github.example.>"}, nil, true},
		{"another subject", EventWait{Subject: "notifications.github.example.repo.pr.43.comment"}, nil, false},
		{"a longer subject than the pattern", EventWait{Subject: "notifications.github.example.repo.pr.42"}, nil, false},
		{"another source", EventWait{Subject: subject}, func(e *Envelope) { e.Source = "agent" }, false},
		{"a payload that is no JSON", EventWait{Subject: subject, Match: []EventField{{"number", "42"}}}, func(e *Envelope) { e.Payload = "42" }, false},
		{"a payload with trailing text", EventWait{Subject: subject, Match: []EventField{{"number", "42"}}}, func(e *Envelope) { e.Payload += "{}" }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := envelope
			if test.alter != nil {
				test.alter(&candidate)
			}
			if got := test.wait.Matches(candidate); got != test.want {
				t.Fatalf("Matches() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestParseEventFieldSplitsAtTheFirstEqualsSign(t *testing.T) {
	field, ok := ParseEventField("display_title=run a=b")
	if !ok || field != (EventField{Path: "display_title", Value: "run a=b"}) || field.String() != "display_title=run a=b" {
		t.Fatalf("ParseEventField = %+v, %v", field, ok)
	}
	if _, ok := ParseEventField("display_title"); ok {
		t.Fatal("a field with no = parses")
	}
}
