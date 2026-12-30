package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestADecisionsTieIsSignedByWhoDecidedIt: a reader sees the tie from a decision to its decider by the project of the
// credential that signed it, and the version that states the tie can have another first author. A tie that somebody else
// signed says nothing of the decider's project, so the version's first author signs it again.
//
// Control: drop link.writer in assertedLink and the first author signs each tie. Keep the actor of every stored tie in
// decide, and the last case is signed by the editor of the first version.
func TestADecisionsTieIsSignedByWhoDecidedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	project := "HUSH"
	decider := model.Actor{Kind: "session", ID: "decider", Project: &project}
	first, last := model.Actor{Kind: "user", ID: "first"}, model.Actor{Kind: "user", ID: "last"}
	for _, signed := range []struct {
		name, slug string
		stored     *model.Actor
		want       model.Actor
	}{
		{"by the decider", "DECIDER", nil, decider},
		{"by another", "OTHER", &first, last},
	} {
		t.Run(signed.name, func(t *testing.T) {
			t.Parallel()
			d := newParentDocument(t, parentDatabase(t), signed.slug, "decided")
			index := func(number int, version typedVersion, writer model.Actor) {
				t.Helper()
				record := d.writeVersion(t, number, version.markdown, writer)
				commitIndex(t, d.database.Pool, func(tx pgx.Tx) (graphstore.Uncaused, error) {
					facts, err := versionFacts(ctx, tx, d.artifact, number, version, writerSources(tx, d.artifact, decider))
					if err != nil {
						return graphstore.Uncaused{}, err
					}
					_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, d.artifact, number, record.at,
						version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, facts)
					return write, err
				}, record.event)
			}
			signer := func() model.Actor {
				t.Helper()
				var who model.Actor
				if err := d.database.Pool.QueryRow(ctx, `select who from graph_tuples
					where from_kind = 'block' and from_id = $1 and kind = $2 and to_id = $3 and asserted order by seq desc limit 1`,
					d.address("d1"), graphstore.TupleDecidedBy, decider.ID).Scan(&who); err != nil {
					t.Fatalf("read who signed the decision's tie: %v", err)
				}
				return who
			}
			decided := renderTypedVersion(t, ":::decision{#d1}\nWe chose REST.\n:::\n")
			index(1, decided, first)
			if who := signer(); !reflect.DeepEqual(who, decider) {
				t.Fatalf("the first version's tie is signed by %+v, want %+v", who, decider)
			}
			if signed.stored != nil {
				if err := pgx.BeginFunc(context.WithoutCancel(ctx), d.database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `update graph_tuples set who = $2 where from_id = $1 and kind = 'decided_by'`, d.address("d1"), signed.stored)
					return err
				}); err != nil {
					t.Fatalf("sign the stored tie as another: %v", err)
				}
			}
			index(2, renderTypedVersion(t, "Nothing is decided.\n"), first)
			index(3, decided, last)
			if who := signer(); !reflect.DeepEqual(who, signed.want) {
				t.Errorf("the tie stated again is signed by %+v, want %+v", who, signed.want)
			}
		})
	}
}
