package graphstore

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestOnlyASessionTheServerProvedEarnsAnAlias(t *testing.T) {
	at := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	owner := "Carol"
	for _, test := range []struct {
		name    string
		actor   model.Actor
		aliases []string
		nodes   []string
	}{
		{
			name:    "a broker-issued token's session, acting as its person",
			actor:   model.Actor{Kind: "user", ID: "carol", Act: &model.ActorAct{Session: "s-proved", Scopes: model.Scopes}},
			aliases: []string{"s-proved>carol"},
			nodes:   []string{"person/carol"},
		},
		{
			name: "a personal token's claimed session, acting as its person",
			actor: model.Actor{Kind: "user", ID: "carol", Act: &model.ActorAct{
				Session: "s-claimed", TokenID: "token-1", TokenName: "laptop", Scopes: model.Scopes,
			}},
			nodes: []string{"person/carol"},
		},
		{
			name: "a session the broker proved a person's, writing as itself",
			actor: model.Actor{Kind: "session", ID: "s-own", Owner: &owner,
				Act: &model.ActorAct{Session: "s-own", Scopes: model.Scopes}},
			aliases: []string{"s-own>carol"},
			nodes:   []string{"session/s-own", "person/carol"},
		},
		{
			name: "a proven delegated subject keeps its own owner alias",
			actor: model.Actor{Kind: "session", ID: "s-delegated", Proven: true, Owner: &owner,
				Act: &model.ActorAct{Session: "legion-daemon:ACME", SessionProven: true}},
			aliases: []string{"s-delegated>carol"},
			nodes:   []string{"session/s-delegated", "person/carol"},
		},
		{
			name:  "a proven owned session without an act keeps no owner alias",
			actor: model.Actor{Kind: "session", ID: "s-no-act", Proven: true, Owner: &owner},
			nodes: []string{"session/s-no-act"},
		},
		{
			name: "a proven owned session with an unproven foreign act earns no owner alias",
			actor: model.Actor{Kind: "session", ID: "s-unproven-act", Proven: true, Owner: &owner,
				Act: &model.ActorAct{Session: "legion-daemon:ACME"}},
			nodes: []string{"session/s-unproven-act"},
		},
		{
			name: "a body-named subject with a foreign act proves no owner",
			actor: model.Actor{Kind: "session", ID: "s-unproven", Owner: &owner,
				Act: &model.ActorAct{Session: "legion-daemon:ACME", SessionProven: true}},
			nodes: []string{"session/s-unproven"},
		},
		{
			name: "a proven service subject invents no owner",
			actor: model.Actor{Kind: "session", ID: "s-service", Proven: true,
				Act: &model.ActorAct{Session: "legion-daemon:ACME", SessionProven: true}},
			nodes: []string{"session/s-service"},
		},
		{
			name:  "a session a body named, on a token that names its owner",
			actor: model.Actor{Kind: "session", ID: "s-named", Owner: &owner},
			nodes: []string{"session/s-named"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			nodes, tuples, named := AuthorFacts("comment", "c-1", test.actor, at, 9420001)
			if !named {
				t.Fatalf("AuthorFacts names nobody for %+v", test.actor)
			}
			var gotNodes, gotAliases []string
			for _, node := range nodes {
				gotNodes = append(gotNodes, node.Kind+"/"+node.ID)
			}
			for _, tuple := range tuples {
				if tuple.Kind == TupleAliasOf {
					gotAliases = append(gotAliases, tuple.FromID+">"+tuple.ToID)
				}
			}
			if !slices.Equal(gotNodes, test.nodes) {
				t.Errorf("the write's nodes are %v, want %v", gotNodes, test.nodes)
			}
			if !slices.Equal(gotAliases, test.aliases) {
				t.Errorf("the write's aliases are %v, want %v", gotAliases, test.aliases)
			}
		})
	}
}
