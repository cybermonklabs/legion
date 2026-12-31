package followers

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadQuestion(t *testing.T) {
	t.Parallel()
	const head = `{"v":1,"requester":{"sees":"public","projects":["OPEN"]},`
	for _, row := range []struct{ name, text, code string }{
		{"a topic", head + `"topic":"notifications.dispatch.issue.OPEN-1"}`, ""},
		{"no JSON", `followers`, RefusedBadRequest},
		{"text after the question", head + `"topic":"a.b"} {}`, RefusedBadRequest},
		{"an unknown member", head + `"topic":"a.b","ses_a":4}`, RefusedBadRequest},
		{"another version", strings.Replace(head, `"v":1`, `"v":2`, 1) + `"topic":"a.b"}`, RefusedBadRequest},
		{"no topic", `{"v":1,"requester":{"sees":"all"}}`, RefusedBadRequest},
		{"no requester", `{"v":1,"topic":"a.b"}`, RefusedBadRequest},
		{"a requester of an unknown kind", `{"v":1,"requester":{"sees":"some"},"topic":"a.b"}`, RefusedBadRequest},
		{"a wildcard for a topic", head + `"topic":"notifications.dispatch.issue.*"}`, RefusedBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, refusal := readQuestion([]byte(row.text))
			code := ""
			if refusal != nil {
				code = refusal.Code
			}
			if code != row.code {
				t.Fatalf("the question reads with refusal %q (%+v), want %q", code, refusal, row.code)
			}
			if refusal != nil && (refusal.Reason == "" || strings.Contains(refusal.Reason, "ses_")) {
				t.Fatalf("the reason %q quotes the question, or is empty", refusal.Reason)
			}
		})
	}
}

func TestAPrivateListsAgeIsTheGreaterOfTwoClocks(t *testing.T) {
	t.Parallel()
	start := Instant{Wall: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC), Monotonic: time.Hour}
	for _, row := range []struct {
		name            string
		wall, monotonic time.Duration
		want            string
	}{
		{"60 seconds on both", time.Minute, time.Minute, ""},
		{"longer on both", time.Minute + 1, time.Minute + 1, IncompletePrivateListStale},
		{"a machine that slept, so its monotonic clock stood", time.Minute + 1, time.Second, IncompletePrivateListStale},
		{"a wall clock set back", -time.Hour, time.Minute + 1, IncompletePrivateListStale},
		{"a wall clock set back within the minute", -time.Hour, time.Second, ""},
	} {
		now := Instant{Wall: start.Wall.Add(row.wall), Monotonic: start.Monotonic + row.monotonic}
		if got := (PrivateList{Readable: true, Synced: true, ReadStart: start}).doubt(now); got != row.want {
			t.Errorf("%s: doubt %q, want %q", row.name, got, row.want)
		}
	}
	before := Now()
	time.Sleep(time.Millisecond)
	if after := Now(); !after.Wall.After(before.Wall) || after.Monotonic <= before.Monotonic {
		t.Errorf("Now went from %+v to %+v, want both clocks to move", before, after)
	}
}

func TestMissingNamesEachSliceWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	if got := Missing(nil); !slices.Equal(got, []int{0, 1, 2, 3, 4, 5, 6, 7}) {
		t.Errorf("without an answer the result lacks %v, want each slice", got)
	}
	answers := []Answer{{Refusal: &Refusal{Code: RefusedAnswerTooLarge}}, {Slice: 3}, {Slice: 3}, {Slice: 7}}
	if got := Missing(answers); !slices.Equal(got, []int{0, 1, 2, 4, 5, 6}) {
		t.Errorf("a refusal, slice 3 twice and slice 7: the result lacks %v, want [0 1 2 4 5 6]", got)
	}
}
