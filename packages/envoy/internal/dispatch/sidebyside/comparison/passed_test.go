package comparison

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// Every field that is not held equal is named with its rule and its place, and one that differs, or that both
// sides hold alike, is not.
func TestEachFieldThatWasNotHeldEqualIsNamed(t *testing.T) {
	t.Parallel()
	c := onePlainRequest()
	c.SetRequest("POST /notes", 0)
	left := jsonAnswer(201, `{"notes":[{"id":"`+firstID+`","made":"2026-12-27T10:00:00.5Z","took_ms":3,"text":"one"}],"took_ms":4}`)
	right := jsonAnswer(201, `{"notes":[{"id":"`+secondID+`","made":"2026-12-27T10:00:02.5Z","took_ms":3,"text":"two"}],"took_ms":5}`)
	left.Header, right.Header = http.Header{"Date": {"a"}, "Vary": {"Cookie"}}, http.Header{"Date": {"b"}, "Vary": {"Cookie"}}
	namedOnly(t, answered(t, c, 0, left, right), "body /notes/0/text")
	shapes := map[string]Table{"notes": {Name: "notes", Key: []string{"id"}}}
	wrote := func(id string) []Change {
		return []Change{{Table: "notes", Op: "INSERT", New: row("id", id, "text", "one")}}
	}
	namedOnly(t, stored(c, 0, shapes, wrote(firstID), wrote(secondID)))
	const route = "POST /notes"
	want := []Passed{
		{Why: leftOutMembers["/took_ms"], LeftOut: true, Place: "body /took_ms", Route: route, Count: 1},
		{Why: leftOutHeaders["Date"], LeftOut: true, Place: "header Date", Route: route, Count: 1},
		{Rule: aGeneratedID.Name, Why: aGeneratedID.Why, Place: "body /notes/*/id", Route: route, Count: 1},
		{Rule: aGeneratedID.Name, Why: aGeneratedID.Why, Place: "table notes column id", Table: "notes", Route: route, Count: 1},
		{Rule: aTime.Name, Why: aTime.Why, Place: "body /notes/*/made", Route: route, Count: 1},
	}
	slices.SortFunc(want, Passed.Order)
	if got := c.Passed(); !slices.Equal(got, want) {
		t.Errorf("passed\n%+v, want\n%+v", got, want)
	}
}

func TestATimeInAnotherFormIsADifference(t *testing.T) {
	t.Parallel()
	const text = `{"made":"2026-12-27T10:00:00.5Z"}`
	for name, tc := range map[string]struct {
		right string
		want  []string
	}{
		"fewer digits, the last a zero cut": {`{"made":"2026-12-27T10:00:02.25Z"}`, nil},
		"the zeros kept":                    {`{"made":"2026-12-27T10:00:02.500000Z"}`, []string{"body /made"}},
		"no fraction, since it is zero":     {`{"made":"2026-12-27T10:00:02Z"}`, nil},
		"an offset":                         {`{"made":"2026-12-27T10:00:02.5+00:00"}`, []string{"body /made"}},
		"the same moment by another offset": {`{"made":"2026-12-27T10:00:00.5+00:00"}`, []string{"body /made"}},
		"a space for the T":                 {`{"made":"2026-12-27 10:00:02.5Z"}`, []string{"body /made"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, answered(t, onePlainRequest(), 0, jsonAnswer(200, text), jsonAnswer(200, tc.right)), tc.want...)
		})
	}
}

// The boot is no request, so no span of it says how far apart two later times may lie.
func TestATimePastTheRunWrittenAtTheBootMustBeEqual(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{"locks": {Name: "locks", Key: []string{"name"}}}
	until := func(at time.Time) []Change {
		return []Change{{Table: "locks", Op: "INSERT", New: row("name", "sweep", "until", at.Format(time.RFC3339Nano))}}
	}
	c := onePlainRequest()
	c.SetBootWindow(Base, Window{runStart.Add(-time.Minute), runStart.Add(-50 * time.Second)})
	c.SetBootWindow(Head, Window{runStart.Add(-time.Minute), runStart.Add(-50 * time.Second)})
	later := runStart.Add(time.Hour + 500*time.Millisecond)
	namedOnly(t, stored(c, AtBoot, shapes, until(later), until(later)))
	namedOnly(t, stored(c, AtBoot, shapes, until(later), until(later.Add(time.Second))), "table locks column until")
}

func TestHowABodyIsWrittenIsCompared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, left, right, want string }{
		{"the order of its members", `{"a":1,"b":2}`, `{"b":2,"a":1}`, "body (the order of its members)"},
		{"a member's order", `{"of":{"a":1,"b":2}}`, `{"of":{"b":2,"a":1}}`, "body /of (the order of its members)"},
		{"its white space", `{"a":1}`, `{"a": 1}`, "body (its white space)"},
		{"a line at its end", "{\"a\":1}\n", `{"a":1}`, "body (its white space)"},
		{"a member twice", `{"a":1}`, `{"a":1,"a":1}`, "body /a (how many times it stands)"},
		{"an escape", `{"a":"<"}`, `{"a":"\u003c"}`, "body /a (how its text is written)"},
		{"a member's name", `{"a<":1}`, `{"a\u003c":1}`, "body /a< (how its name is written)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			namedOnly(t, answered(t, onePlainRequest(), 0, jsonAnswer(200, tc.left), jsonAnswer(200, tc.right)), tc.want)
		})
	}
}

func TestAnUpdateOfAnotherRowIsNamedByTheKeyItHadBefore(t *testing.T) {
	t.Parallel()
	shapes := map[string]Table{"slugs": {Name: "slugs", Key: []string{"slug"}}}
	renamed := func(from string) []Change {
		return []Change{{Table: "slugs", Op: "UPDATE", Old: row("slug", from, "of", "a"), New: row("slug", "plan", "of", "a")}}
	}
	namedOnly(t, stored(onePlainRequest(), 0, shapes, renamed("draft"), renamed("draft")))
	namedOnly(t, stored(onePlainRequest(), 0, shapes, renamed("draft"), renamed("notes")), "table slugs column slug before the update")
	paired := onePlainRequest()
	namedOnly(t, stored(paired, 0, shapes, renamed(firstID), renamed(secondID)))
	if passed := paired.Passed(); len(passed) != 1 || passed[0].Rule != aGeneratedID.Name || passed[0].Place != "table slugs column slug before the update" {
		t.Errorf("a key of another id is named as %+v, want the generated id of the key before the update", passed)
	}
}
