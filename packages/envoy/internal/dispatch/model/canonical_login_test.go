package model

import "testing"

// The stored form of a login is trimmed with its ASCII letters lowered and nothing else folded.
// Unicode lowers U+212A KELVIN SIGN to k, so a Unicode fold would make "\u212aate@example.com"
// compare equal to kate@example.com wherever two logins are compared, as the check that only an
// answer's own author may change it does.
func TestCanonicalLoginLowersASCIILettersAlone(t *testing.T) {
	for _, tc := range []struct{ name, login, want string }{
		{"white space is trimmed and ASCII capitals lowered", "  Kate@Example.com\n", "kate@example.com"},
		{"a Kelvin sign is not the k of another login", "\u212aate@example.com", "\u212aate@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanonicalLogin(tc.login); got != tc.want {
				t.Fatalf("CanonicalLogin(%q) = %q, want %q", tc.login, got, tc.want)
			}
		})
	}
}

func TestActorPersonNamesOnlyAUserOrASessionsOwner(t *testing.T) {
	t.Parallel()
	owner := "  Owner@Example.com\n"
	empty := " \n"
	for _, tc := range []struct {
		name  string
		actor Actor
		want  string
	}{
		{"user", Actor{Kind: "user", ID: " User@Example.com ", Owner: &owner}, "user@example.com"},
		{"session owner", Actor{Kind: "session", ID: "agent", Owner: &owner}, "owner@example.com"},
		{"session without owner", Actor{Kind: "session", ID: "agent"}, ""},
		{"empty owner", Actor{Kind: "session", ID: "agent", Owner: &empty}, ""},
		{"empty user", Actor{Kind: "user", ID: " \n"}, ""},
		{"other kind with owner", Actor{Kind: "service", ID: "service", Owner: &owner}, ""},
		{"unknown kind", Actor{ID: "User@Example.com", Owner: &owner}, ""},
		{"no Unicode folding", Actor{Kind: "user", ID: "\u212Aate@Example.com"}, "\u212Aate@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ActorPerson(tc.actor); got != tc.want {
				t.Fatalf("ActorPerson(%+v) = %q, want %q", tc.actor, got, tc.want)
			}
		})
	}
}
