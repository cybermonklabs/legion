package comparison

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func asked(from time.Duration, body string) Answer {
	got := jsonAnswer(200, body)
	got.Asked = Window{runStart.Add(from), runStart.Add(from + 10*time.Millisecond)}
	return got
}

func aged(seconds int) string {
	return fmt.Sprintf(`{"asks":[{"age_seconds":%d,"id":"a"}]}`, seconds)
}

// A server counts an age from its clock when it answers, so two sides that answer 6 s apart count two
// ages of one row. The run compares the moment each age is counted to: for a row of the seed the same
// moment, for a row the run made the same step of the run.
func TestAnAgeIsComparedByTheMomentItIsCountedTo(t *testing.T) {
	t.Parallel()
	const age = "body /asks/0/age_seconds"
	for _, tc := range []struct {
		name        string
		left, right Answer
		want        []string
	}{
		{"a seeded row's, read 6 s later", asked(4*time.Second, aged(3600)), asked(10*time.Second, aged(3606)), nil},
		{"a seeded row's, its second ended between", asked(4*time.Second, aged(3600)), asked(10*time.Second, aged(3607)), nil},
		{"a seeded row's, counted from another column", asked(4*time.Second, aged(3600)), asked(10*time.Second, aged(3546)), []string{age}},
		{"a seeded row's, two seconds past the time between the answers", asked(4*time.Second, aged(3600)), asked(10*time.Second, aged(3608)), []string{age}},
		{"a seeded row's, which the head did not count on", asked(4*time.Second, aged(3600)), asked(10*time.Second, aged(3600)), []string{age}},
		{"a row's the first request made, 2 s later on the head", asked(4*time.Second, aged(3)), asked(10*time.Second, aged(7)), nil},
		{"a row's the first request made, counted from a later one on the head", asked(4*time.Second, aged(3)), asked(10*time.Second, aged(2)), []string{age}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := onePlainRequest()
			run.SetWindow(Base, 1, Window{runStart.Add(4 * time.Second), runStart.Add(4*time.Second + 20*time.Millisecond)})
			run.SetWindow(Head, 1, Window{runStart.Add(10 * time.Second), runStart.Add(10*time.Second + 20*time.Millisecond)})
			namedOnly(t, answered(t, run, 1, tc.left, tc.right), tc.want...)
		})
	}
	t.Run("how long the oldest item has waited for its vector", func(t *testing.T) {
		t.Parallel()
		waited := func(from time.Duration, all, issue string) Answer {
			return asked(from, `{"kinds":{"issue":{"oldest_lacking_seconds":`+issue+`}},"total":{"oldest_lacking_seconds":`+all+`}}`)
		}
		namedOnly(t, answered(t, onePlainRequest(), 0, waited(0, "90", "90"), waited(2*time.Second, "92", "92")))
		namedOnly(t, answered(t, onePlainRequest(), 0, waited(0, "90", "90"), waited(2*time.Second, "92", "20")), "body /kinds/issue/oldest_lacking_seconds")
		namedOnly(t, answered(t, onePlainRequest(), 0, waited(0, "90", "null"), waited(2*time.Second, "null", "null")), "body /total/oldest_lacking_seconds")
	})
}

// An answer that states the moment it was read at (as_of) counts its ages from that moment: two sides
// asked for the asks open at one past moment count one age, however far apart they answer.
func TestAnAgeInAnAnswerReadAtAMomentIsCountedFromThatMoment(t *testing.T) {
	t.Parallel()
	cut := func(from time.Duration, seconds int) Answer {
		return asked(from, fmt.Sprintf(`{"as_of":"2026-12-27T09:59:00.25Z","asks":[{"age_seconds":%d}]}`, seconds))
	}
	namedOnly(t, answered(t, onePlainRequest(), 0, cut(0, 60), cut(2*time.Second, 60)))
	namedOnly(t, answered(t, onePlainRequest(), 0, cut(0, 60), cut(2*time.Second, 61)), "body /asks/0/age_seconds")
}

// The milliseconds left until a snippet expires are compared by the moment it expires.
func TestATimeLeftIsComparedByTheMomentItEnds(t *testing.T) {
	t.Parallel()
	left := func(from time.Duration, milliseconds string) Answer {
		got := asked(from, `{}`)
		got.Header = http.Header{"X-Dispatch-Snippet-Validity-Ms": {milliseconds}}
		return got
	}
	const header = "header X-Dispatch-Snippet-Validity-Ms"
	namedOnly(t, answered(t, onePlainRequest(), 0, left(0, "86399971"), left(2*time.Second, "86399984")))
	namedOnly(t, answered(t, onePlainRequest(), 0, left(0, "86399971"), left(2*time.Second, "86397972")))
	namedOnly(t, answered(t, onePlainRequest(), 0, left(0, "86399971"), left(2*time.Second, "3599984")), header)
	namedOnly(t, answered(t, onePlainRequest(), 0, left(0, "86399971"), left(2*time.Second, "0")), header)
}
