package graphstore

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// SameWriter and SameWriterSQL are one rule: for each pair of the node's writer and a later
// writer, PostgreSQL and Go give the same answer, and it is the one the rule states. The same
// proven session or the same token is the same writer; so is the same person with nothing acting
// for her on either side; a session, a token or a run that acts for a person is not that person.
func TestSameWriterAndSameWriterSQLTellTheNodesWriterApartAlike(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	session := func(id string, proven bool) model.Actor {
		return model.Actor{Kind: "session", ID: id, Proven: proven}
	}
	person := func(login string, act *model.ActorAct) model.Actor {
		return model.Actor{Kind: "user", ID: login, Act: act}
	}
	broker := func(id string, proven bool) *model.ActorAct {
		return &model.ActorAct{Session: id, SessionProven: proven}
	}
	token := func(id string) *model.ActorAct { return &model.ActorAct{TokenID: id} }
	bar := func(run string) *model.ActorAct { return &model.ActorAct{Agent: "pi", Run: run} }
	for _, row := range []struct {
		name            string
		written, writer model.Actor
		want            bool
	}{
		{"one proven session", session("ses_writer01", true), session("ses_writer01", true), true},
		{"two proven sessions", session("ses_writer01", true), session("ses_writer02", true), false},
		{"one session that proves nothing", session("ses_writer01", false), session("ses_writer01", false), false},
		{"one person at the browser", person("alice", nil), person("alice", nil), true},
		{"one person at the browser, with an empty act", person("alice", &model.ActorAct{}), person("alice", nil), true},
		{"two people at the browser", person("alice", nil), person("bob", nil), false},
		{"one login in two cases at the browser", person("alice", nil), person("Alice", nil), false},
		{"no login at the browser", person("", nil), person("", nil), false},
		{"a person at the browser, then her token", person("alice", nil), person("alice", token("tok_alice01")), false},
		{"her token, then the person at the browser", person("alice", token("tok_alice01")), person("alice", nil), false},
		{"one token", person("alice", token("tok_alice01")), person("alice", token("tok_alice01")), true},
		{"two tokens of one person", person("alice", token("tok_alice01")), person("alice", token("tok_alice02")), false},
		{"one proven session acting for her", person("alice", broker("ses_writer03", true)), person("alice", broker("ses_writer03", true)), true},
		{"a person at the browser, then a proven session acting for her", person("alice", nil), person("alice", broker("ses_writer03", true)), false},
		{"one session that proves nothing, acting for her", person("alice", broker("ses_writer03", false)), person("alice", broker("ses_writer03", false)), false},
		{"a person at the browser, then a session that proves nothing acting for her", person("alice", nil), person("alice", broker("ses_writer03", false)), false},
		{"one run of her command bar", person("alice", bar("run_alice01")), person("alice", bar("run_alice01")), false},
		{"a person at the browser, then a run of her command bar", person("alice", nil), person("alice", bar("run_alice01")), false},
		{"a run of her command bar, then the person at the browser", person("alice", bar("run_alice01")), person("alice", nil), false},
		{"one act that holds only scopes", person("alice", &model.ActorAct{Scopes: []string{"read"}}), person("alice", &model.ActorAct{Scopes: []string{"read"}}), false},
		{"a person at the browser, then an act that holds only scopes", person("alice", nil), person("alice", &model.ActorAct{Scopes: []string{"read"}}), false},
	} {
		written, err := json.Marshal(row.written)
		if err != nil {
			t.Fatalf("%s: encode the node's writer: %v", row.name, err)
		}
		writer, err := json.Marshal(row.writer)
		if err != nil {
			t.Fatalf("%s: encode the later writer: %v", row.name, err)
		}
		var stored bool
		if err := database.Pool.QueryRow(ctx,
			`select coalesce(`+SameWriterSQL("$1::jsonb", "$2::jsonb")+`, false)`, written, writer).Scan(&stored); err != nil {
			t.Fatalf("%s: SameWriterSQL: %v", row.name, err)
		}
		if got := SameWriter(row.written, row.writer); got != row.want || stored != row.want {
			t.Errorf("%s: SameWriter %t, SameWriterSQL %t, want %t", row.name, got, stored, row.want)
		}
	}
}
