package graphstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var badParties = []string{"session:a b", "session:a\tb", "session:a\u00a0b", " session:a", ""}

func TestPartiesValueRefusesAPartyThatHoldsWhiteSpace(t *testing.T) {
	at := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	for _, party := range badParties {
		if value, err := PartiesValue([]string{PartySession("ok"), party}); !errors.Is(err, ErrBadParty) {
			t.Errorf("PartiesValue of %q answered %q, %v, want ErrBadParty", party, value, err)
		}
		node := MessageNode("m-bad", "", []string{party}, who, at)
		if _, _, err := WriteArms(1, []Node{node}, nil, nil); !errors.Is(err, ErrBadParty) {
			t.Errorf("WriteArms of a node between %q answered %v, want ErrBadParty", party, err)
		}
	}
	if value, err := PartiesValue([]string{PartySession("s-2"), party(KindPerson, "bob"), PartySession("s-2")}); err != nil || value != "person:bob session:s-2" {
		t.Errorf("PartiesValue of good parties answered %q, %v, want %q", value, err, "person:bob session:s-2")
	}
}

func TestAWriteBetweenAPartyThatHoldsWhiteSpaceWritesNothing(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	bad := MessageNode("44444444-4444-4444-8444-000000000001", "", []string{PartySession("a b")}, who, at)
	for name, write := range map[string]func(pgx.Tx) error{
		"Write": func(tx pgx.Tx) error { return Write(ctx, tx, []Node{bad}, nil) },
		"QueueNodes": func(tx pgx.Tx) error {
			write := PlanUncaused([]Node{bad}, nil)
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				QueueNodes(b, write)
				return nil
			})
		},
		"FillScopes": func(tx pgx.Tx) error {
			_, err := FillScopes(ctx, tx, []Scope{{Kind: KindMessage, ID: bad.ID, Parties: bad.Parties}})
			return err
		},
	} {
		if err := pgx.BeginFunc(ctx, database.Pool, write); !errors.Is(err, ErrBadParty) {
			t.Errorf("%s of a node between %v answered %v, want ErrBadParty", name, bad.Parties, err)
		}
	}
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where id = $1`, bad.ID).Scan(&held); err != nil || held != 0 {
		t.Errorf("the store holds %d row(s) of the refused node (%v), want none", held, err)
	}
}
