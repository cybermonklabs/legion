package graphcensus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheCensusNamesAnAuthorAsTheWriterDoes(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	owner := func(login string) *string { return &login }
	for _, actor := range []model.Actor{
		{Kind: "user", ID: "Alice"},
		{Kind: "user", ID: "Kelvin\u212a"},
		{Kind: "user", ID: "\u0130stanbul"},
		{Kind: "user", ID: "\u00a0bob@example.com\t"},
		{Kind: "user", ID: "\u3000Carol\u3000"},
		{Kind: "token", Owner: owner(" Dana\u00a0")},
		{Kind: "session", ID: "Session-1"},
	} {
		kind, id, named := graphstore.AuthorOf(actor)
		if !named {
			t.Fatalf("graphstore.AuthorOf names nobody for %+v, so this row proves nothing", actor)
		}
		want := kind + ":" + id
		stored, err := json.Marshal(actor)
		if err != nil {
			t.Fatalf("encode %+v: %v", actor, err)
		}
		var got string
		if err := database.Pool.QueryRow(ctx, `select `+authorParty("actor.value")+` from (select $1::jsonb as value) as actor`,
			string(stored)).Scan(&got); err != nil {
			t.Fatalf("name the author of %s in SQL: %v", stored, err)
		}
		if got != want {
			t.Errorf("the census names the author of %s as %q, and the writer names it %q", stored, got, want)
		}
	}
}
