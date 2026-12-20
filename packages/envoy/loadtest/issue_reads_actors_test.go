package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

// signatureRows are actors as production stores them and the signature census.sql's actor_sig
// computes of each (the facts contract, dispatch://INFRA-7290/artifact/facts-contract-md, §1): the
// contract's two examples, an actor holding every
// other kind of value, an empty object, and JSON null.
var signatureRows = []struct {
	name, actor, signature string
}{
	{"a session (the contract's first example)",
		`{"id":"ses_0f0e","kind":"session","owner":"someone","origin":{"cwd":"/work/x","host":"laptop","machine":"m-1","session_title":"Planner"}}`,
		`{"id":"string","kind":"session","owner":"string","origin":{"cwd":"string","host":"string","machine":"string","session_title":"string"}}`},
	{"a person acting through a token (the contract's second example)",
		`{"id":"someone","act":{"scopes":["read","write","admin"],"session":"ses_1","token_id":"tok_1","token_name":"laptop"},"kind":"user","proven":true}`,
		`{"id":"string","act":{"scopes":3,"session":"string","token_id":"string","token_name":"string"},"kind":"user","proven":"boolean"}`},
	{"every other kind of value",
		`{"kind":"service","service":null,"labels":["a","b"],"weight":2.5,"nested":{"deep":{"x":1},"list":[],"none":null,"flag":false,"n":3},"empty":{}}`,
		`{"kind":"service","service":"null","labels":2,"weight":"number","nested":{"deep":"object","list":0,"none":"null","flag":"boolean","n":"number"},"empty":{}}`},
	{"an empty object", `{}`, `{}`},
	{"JSON null", `null`, `null`},
}

func decodeJSON[T any](t *testing.T, text string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return v
}

// TestAnActorsSignatureIsTheOneTheCensusComputes holds actorSignature to census.sql's actor_sig
// on each of signatureRows: its keys, kind's value, a nested object's keys to their type names or
// array lengths, an array to its length, any other value to its type name, an empty object to an
// empty signature and JSON null to the nil signature.
func TestAnActorsSignatureIsTheOneTheCensusComputes(t *testing.T) {
	t.Parallel()
	for _, row := range signatureRows {
		got, want := actorSignature(decodeJSON[any](t, row.actor)), decodeJSON[signature](t, row.signature)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the signature of %s is %v, want %s", row.name, row.actor, got, row.signature)
		}
	}
}

// TestAnActorMadeOfASignatureHasThatSignature holds materialiseActor to the signatures of
// signatureRows: the actor of each and a number has that signature, before and after it is
// written as JSON, and the same number gives the same actor; the contract's two examples give an
// actor of placeholders alone (a session's id session-<n>, another's actor-<n>, owner an address,
// each scope its own); and an authors list gives an actor of each author, null for null.
func TestAnActorMadeOfASignatureHasThatSignature(t *testing.T) {
	t.Parallel()
	for _, row := range signatureRows {
		s := decodeJSON[signature](t, row.signature)
		a := materialiseActor(s, 7)
		if got := actorSignature(a); !reflect.DeepEqual(got, s) {
			t.Errorf("%s: the actor %v of %s has the signature %v", row.name, a, row.signature, got)
		}
		written, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		if got := actorSignature(decodeJSON[any](t, string(written))); !reflect.DeepEqual(got, s) {
			t.Errorf("%s: the actor of %s written as %s has the signature %v", row.name, row.signature, written, got)
		}
		if again := materialiseActor(s, 7); !reflect.DeepEqual(again, a) {
			t.Errorf("%s: the actor of %s and 7 is %v and then %v", row.name, row.signature, a, again)
		}
	}
	for _, row := range []struct{ signature, actor string }{
		{signatureRows[0].signature,
			`{"id":"session-7","kind":"session","owner":"owner-7@example.com","origin":{"cwd":"cwd-7","host":"host-7","machine":"machine-7","session_title":"session_title-7"}}`},
		{signatureRows[1].signature,
			`{"id":"actor-7","act":{"scopes":["scope-1","scope-2","scope-3"],"session":"session-7","token_id":"token_id-7","token_name":"token_name-7"},"kind":"user","proven":true}`},
	} {
		if got, want := materialiseActor(decodeJSON[signature](t, row.signature), 7), decodeJSON[actor](t, row.actor); !reflect.DeepEqual(got, want) {
			t.Errorf("the actor of %s and 7 is %v, want %s", row.signature, got, row.actor)
		}
	}
	number := 0
	next := func() int { number++; return number }
	authors := authorsSignature{decodeJSON[signature](t, signatureRows[0].signature), decodeJSON[signature](t, signatureRows[1].signature), nil}
	made := materialiseAuthors(authors, next)
	if len(made) != len(authors) || number != 2 {
		t.Fatalf("the authors of %v are %v, numbered to %d; want an actor of each, two numbered", authors, made, number)
	}
	for i := range authors {
		if got := actorSignature(made[i]); !reflect.DeepEqual(got, authors[i]) {
			t.Errorf("author %d of %v has the signature %v", i, authors, got)
		}
	}
	for _, row := range []struct {
		authors authorsSignature
		want    string
	}{{nil, "null"}, {authorsSignature{}, "[]"}} {
		if written, err := json.Marshal(materialiseAuthors(row.authors, next)); err != nil || string(written) != row.want {
			t.Errorf("the authors of %#v are written %s, %v; want %s", row.authors, written, err, row.want)
		}
	}
}
