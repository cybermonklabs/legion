package testnats

import "testing"

// subjectWithin answers as nats-server's subset match does (server.SubjectMatchesFilter in
// v2.15.4): a literal within an equal literal or a wildcard over it, a * within * or >, a > within
// > alone, and nothing past or short of the filter's tokens.
func TestSubjectWithinIsTheServersSubsetMatch(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		subject, filter string
		within          bool
	}{
		{"a.b", "a.b", true},
		{"a.b", "a.*", true},
		{"a.b", "a.>", true},
		{"a.b.c", "a.>", true},
		{"a.*", "a.*", true},
		{"a.*", "a.>", true},
		{"a.>", "a.>", true},
		{">", ">", true},
		{"a", "a.>", false},
		{"a.*", "a.b", false},
		{"a.>", "a.*", false},
		{"a.>", "a.b", false},
		{"a.b.c", "a.*", false},
		{"a.b", "a.b.c", false},
		{"a.c", "a.b", false},
		{"notifications.ci.>", "notifications.ci.octo-org.>", false},
		{"notifications.ci.octo-org.octo-repo.check_run", "notifications.>", true},
	} {
		if got := subjectWithin(test.subject, test.filter); got != test.within {
			t.Fatalf("subjectWithin(%q, %q) = %v, want %v", test.subject, test.filter, got, test.within)
		}
	}
}
