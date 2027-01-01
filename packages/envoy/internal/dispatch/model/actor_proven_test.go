package model

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A stored actor says whether the credential proved it, and the mark survives the trip through
// the jsonb column every actor lives in. Only a proven actor writes the key: a claimed actor and
// a row written before the mark read the same, as not proven, so a reader never has to tell an
// old row from a claimed one. Recorded drops the request's credential and keeps the mark, which
// is a fact of the record.
func TestAnActorsProvenMarkRoundTripsAndIsWrittenOnlyWhenTrue(t *testing.T) {
	owner := "alice@example.com"
	for _, tc := range []struct {
		name  string
		actor Actor
		json  string
	}{
		{
			"a session its credential proved",
			Actor{Kind: "session", ID: "ses_1", Owner: &owner, Proven: true},
			`{"kind":"session","id":"ses_1","owner":"alice@example.com","proven":true}`,
		},
		{
			"a session a request only named",
			Actor{Kind: "session", ID: "ses_1", Owner: &owner},
			`{"kind":"session","id":"ses_1","owner":"alice@example.com"}`,
		},
		{
			"a person whose agent's session its credential proved",
			Actor{Kind: "user", ID: owner, Proven: true, Act: &ActorAct{Session: "ses_1", SessionProven: true, Scopes: []string{ScopePerson}}},
			`{"kind":"user","id":"alice@example.com","act":{"session":"ses_1","session_proven":true,"scopes":["person"]},"proven":true}`,
		},
		{
			"a person whose agent named its own session",
			Actor{Kind: "user", ID: owner, Proven: true, Act: &ActorAct{Session: "ses_1", TokenID: "tok_1"}},
			`{"kind":"user","id":"alice@example.com","act":{"session":"ses_1","token_id":"tok_1"},"proven":true}`,
		},
		{
			"a person whose command-bar run acted with a personal token",
			Actor{Kind: "user", ID: owner, Proven: true, Act: &ActorAct{
				TokenID: "tok_1", Scopes: []string{ScopePerson}, Agent: ActAgentCommandBar, Run: "run-1",
			}},
			`{"kind":"user","id":"alice@example.com","act":{"token_id":"tok_1","scopes":["person"],"agent":"command-bar","run":"run-1"},"proven":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.actor)
			if err != nil {
				t.Fatalf("encode %+v: %v", tc.actor, err)
			}
			if string(encoded) != tc.json {
				t.Fatalf("encoded = %s, want %s", encoded, tc.json)
			}
			var decoded Actor
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("decode %s: %v", encoded, err)
			}
			if !reflect.DeepEqual(decoded, tc.actor) {
				t.Fatalf("decoded = %+v, want %+v", decoded, tc.actor)
			}
		})
	}

	var before Actor
	if err := json.Unmarshal([]byte(`{"kind":"session","id":"ses_1"}`), &before); err != nil {
		t.Fatalf("decode a row written before the mark: %v", err)
	}
	if before.Proven {
		t.Fatalf("a row written before the mark decodes as proven: %+v", before)
	}

	proven := Actor{Kind: "session", ID: "ses_1", Proven: true, Credential: &Credential{Session: "ses_1"}}
	if recorded := proven.Recorded(); recorded.Credential != nil || !recorded.Proven {
		t.Fatalf("Recorded() = %+v, want the credential dropped and the mark kept", recorded)
	}
}

func TestAnActorAfterOthersNamesThePersonBehindEachOfThem(t *testing.T) {
	service := Actor{Kind: "system", ID: "service"}
	alice, bob := Actor{Kind: "user", ID: "Alice@example.com"}, "bob@example.com"
	for _, tc := range []struct {
		name   string
		causes []Actor
		want   string
	}{
		{name: "nobody"},
		{"a person", []Actor{alice}, "alice@example.com"},
		{"an agent of a person", []Actor{{Kind: "session", ID: "ses_1", Owner: &bob}}, "bob@example.com"},
		{"an agent of nobody known", []Actor{{Kind: "session", ID: "ses_1"}}, ""},
		{"a service of its own accord", []Actor{service}, ""},
		{"a service after two people", []Actor{service.After(alice, Actor{Kind: "session", ID: "ses_1", Owner: &bob})}, "alice@example.com,bob@example.com"},
		{"two writes of one person", []Actor{{Kind: "user", ID: bob}, alice, {Kind: "session", ID: "ses_1", Owner: &bob}}, "alice@example.com,bob@example.com"},
	} {
		got := service.After(tc.causes...)
		if got.CausedBy != tc.want {
			t.Errorf("after %s the actor names %q, want %q", tc.name, got.CausedBy, tc.want)
		}
		if encoded, err := json.Marshal(got); err != nil || string(encoded) != `{"kind":"system","id":"service"}` {
			t.Errorf("after %s the author is stored as %s (%v), want it to name the service alone", tc.name, encoded, err)
		}
	}

	if got := alice.After(Actor{Kind: "user", ID: bob}, alice); got.CausedBy != bob {
		t.Errorf("after a write of both, alice names %q beside her, want %q", got.CausedBy, bob)
	}
	if got := service.After(alice).After(Actor{Kind: "user", ID: bob}); got.CausedBy != "alice@example.com,bob@example.com" {
		t.Errorf("after one person and then another the actor names %q, want both", got.CausedBy)
	}
}
