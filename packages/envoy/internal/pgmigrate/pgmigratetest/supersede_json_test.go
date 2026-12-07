package pgmigratetest

import "testing"

// An assertion's expected value is the answer's JSON value exactly, and a probe's expected value
// matches an answer that holds each member it declares, at every depth: neither ever reads a number
// through a float64, and neither takes a missing member for null or an empty object for any object.
func TestSupersedeJSONComparesAsACaseDeclares(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		match            bool
		expected, actual string
		agree            bool
	}{
		{"a probe's objects in an ordered array may hold undeclared members", true,
			`[{"id": "w1", "label": "first"}, {"id": "w2"}]`, `[{"id": "w1", "label": "first", "written_at": "2026-12-07T00:00:00Z"}, {"id": "w2", "uses": 3}]`, true},
		{"a probe's array keeps its order", true, `[{"id": "w1"}, {"id": "w2"}]`, `[{"id": "w2"}, {"id": "w1"}]`, false},
		{"a probe's array keeps its length", true, `[{"id": "w1"}]`, `[{"id": "w1"}, {"id": "w2"}]`, false},
		{"a probe's answer may be a scalar", true, `"first"`, `"first"`, true},
		{"an assertion's object holds no undeclared member", false, `{"id": "w1"}`, `{"id": "w1", "label": "first"}`, false},
		{"an empty object matches the empty object", true, `{"controller": {}}`, `{"controller": {}}`, true},
		{"an empty object matches no other object", true, `{"controller": {}}`, `{"controller": {"session": "s1"}}`, false},
		{"an empty object at the root matches no other object", true, `{}`, `{"session": "s1"}`, false},
		{"a member written null is held to null", true, `{"revision": null}`, `{"revision": null}`, true},
		{"a missing member is no member written null", true, `{"revision": null}`, `{}`, false},
		{"null is no zero", true, `{"revision": null}`, `{"revision": 0}`, false},
		{"a number is its exact decimal value, whatever its spelling", false, `[100, 0.0015, 0, 1e400]`, `[1E+2, 15e-4, -0.0, 10e399]`, true},
		{"a number above 2^53 keeps its last digit", true, `{"uses": 9007199254740993}`, `{"uses": 9007199254740992}`, false},
		{"a fraction keeps its last digit", false, `0.30000000000000004`, `0.3`, false},
		{"a tiny number is not zero", false, `1e-400`, `0`, false},
		{"a sign is kept", false, `-1`, `1`, false},
		{"a number is no string", false, `1`, `"1"`, false},
		{"a boolean is no string", true, `{"done": true}`, `{"done": "true"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			compare, how := SupersedeJSONEqual, "SupersedeJSONEqual"
			if tc.match {
				compare, how = SupersedeJSONMatch, "SupersedeJSONMatch"
			}
			err := compare([]byte(tc.expected), []byte(tc.actual))
			if tc.agree && err != nil {
				t.Errorf("%s(%s, %s) = %v, want agreement", how, tc.expected, tc.actual, err)
			}
			if !tc.agree && err == nil {
				t.Errorf("%s(%s, %s) agrees, want a difference", how, tc.expected, tc.actual)
			}
			if err != nil {
				t.Logf("%s: %v", how, err)
			}
		})
	}
}

// An answer that is no one JSON value, or holds a second, matches nothing.
func TestSupersedeJSONRefusesAnAnswerThatIsNoOneValue(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{``, `{"id": "w1"`, `{"id": "w1"} {"id": "w2"}`} {
		if err := SupersedeJSONMatch([]byte(`{"id": "w1"}`), []byte(answer)); err == nil {
			t.Errorf("SupersedeJSONMatch matches the answer %q, which is no one JSON value", answer)
		}
	}
}
