package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedSourceNode(kind, id string, parties []string) graphstore.Node {
	if kind == "message" {
		return graphstore.MessageNode(id, "", parties, copiedProjectActor, time.Now().UTC())
	}
	node, _ := graphstore.CommentFacts(nil, id, copiedProjectActor, time.Now().UTC(), graphstore.NoEvent, "", "", "", parties)
	return node
}

func testCopiedTupleSourceNodes(t *testing.T) {
	for _, ownerKind := range []string{"message", "comment"} {
		for _, writer := range []string{"write", "arms", "uncaused arms", "scope fill"} {
			t.Run(ownerKind+"/"+writer, func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.Open(t))
				w.project("ACME")
				id := "00000000-0000-4000-8000-000000000101"
				w.exec(`insert into messages (id, author, body, target, source_project)
					values ($1::uuid, '{"kind":"user","id":"alice"}', 'A source-scoped conversation', 'session:acme', 'ACME')`, id)
				if writer == "scope fill" {
					copiedProjectNode(t, w, copiedSourceNode(ownerKind, id, nil))
				}
				seqs := map[int64]string{}
				for _, end := range []string{"message_block", "comment_block", "ask_block"} {
					seq := copiedProjectTuple(t, w, end, ownerKind+"/"+id+"/extra#b", end, ownerKind+"/"+id+"/extra#b")
					want := ""
					if end == "message_block" {
						want = "ACME"
					}
					seqs[seq] = want
				}
				if ownerKind == "message" {
					seqs[copiedProjectTuple(t, w, "message", id, "message", id)] = "ACME"
				}
				for seq, want := range seqs {
					if got := w.text(`select from_source_rule_project from graph_tuples where seq=$1`, seq); got != want {
						t.Fatalf("tuple before its party scope holds source fact %q, want %q", got, want)
					}
					if got := w.number(`select count(*) from graph_tuples where seq=$1 and (from_rule_project is not null or to_rule_project is not null)`, seq); got != 0 {
						t.Fatal("tuple before its party scope holds a primary project")
					}
				}
				node := copiedSourceNode(ownerKind, id, []string{graphstore.PartyPerson("alice")})
				tx := copiedProjectTx(t, w.database)
				defer tx.Rollback(context.Background())
				var err error
				switch writer {
				case "write":
					err = graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
				case "scope fill":
					_, err = graphstore.FillScopes(t.Context(), tx, []graphstore.Scope{{Kind: ownerKind, ID: id, Parties: node.Parties}})
				case "arms":
					var sql string
					var args []any
					sql, args, err = graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
					if err == nil {
						_, err = tx.Exec(t.Context(), `with `+sql+` select 1`, args...)
					}
				case "uncaused arms":
					var sql string
					var args []any
					var held graphstore.Uncaused
					sql, args, held, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
					if err == nil {
						_, err = tx.Exec(t.Context(), `with `+sql+` select 1`, args...)
					}
					if err == nil {
						err = graphstore.Caused(t.Context(), tx, held, graphstore.NoEvent)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				copiedProjectCommit(t, tx)
				for seq, want := range seqs {
					if got := w.text(`select from_source_rule_project from graph_tuples where seq=$1`, seq); got != want {
						t.Errorf("tuple %d source copy=%q, want %q", seq, got, want)
					}
					if got := w.text(`select to_source_rule_project from graph_tuples where seq=$1`, seq); got != want {
						t.Errorf("tuple %d target source copy=%q, want %q", seq, got, want)
					}
					if got := w.number(`select count(*) from graph_tuples where seq=$1 and (from_rule_project is not null or to_rule_project is not null)`, seq); got != 0 {
						t.Error("a source project replaced the tuple's party ownership")
					}
				}
			})
		}
	}
	t.Run("party_fill_against_a_message_block_tuple", func(t *testing.T) {
		t.Parallel()
		for _, fillFirst := range []bool{false, true} {
			t.Run(fmt.Sprint(fillFirst), func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.Open(t))
				w.project("ACME")
				id := "00000000-0000-4000-8000-000000000102"
				w.exec(`insert into messages(id, author, body, target, source_project) values ($1::uuid, '{"kind":"user","id":"alice"}', 'A source', 'session:acme', 'ACME')`, id)
				copiedProjectNode(t, w, copiedSourceNode("message", id, nil))
				fill, tuple := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
				defer fill.Rollback(context.Background())
				defer tuple.Rollback(context.Background())
				fillNode := func() error {
					_, err := graphstore.FillScopes(t.Context(), fill, []graphstore.Scope{{Kind: "message", ID: id, Parties: []string{graphstore.PartyPerson("alice")}}})
					return err
				}
				insert := func() (int64, error) {
					var seq int64
					err := tuple.QueryRow(t.Context(), `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
						values ('message_block',$1,'mentions','value','literal',now(),'{}',0,true) returning seq`, "message/"+id+"#b").Scan(&seq)
					return seq, err
				}
				var seq int64
				if fillFirst {
					if err := fillNode(); err != nil {
						t.Fatal(err)
					}
					var err error
					seq, err = insert()
					if err != nil {
						t.Fatal(err)
					}
					copiedProjectCommit(t, tuple)
					copiedProjectCommit(t, fill)
					if got := w.text(`select from_source_rule_project from graph_tuples where seq=$1`, seq); got != "ACME" {
						t.Fatalf("the held owner changed the message source fact: %q", got)
					}
					w.run(w.fill(7))
				} else {
					var err error
					seq, err = insert()
					if err != nil {
						t.Fatal(err)
					}
					pid := fill.Conn().PgConn().PID()
					finished := make(chan error, 1)
					go func() {
						err := fillNode()
						if err == nil {
							err = fill.Commit(t.Context())
						}
						finished <- err
					}()
					if err, early := storetest.WaitForQueuedBehind(t, tuple, pid, finished); early {
						t.Fatalf("party fill did not wait for its tuple reader: %v", err)
					}
					copiedProjectCommit(t, tuple)
					if err := testwait.Receive(t, "the party fill after the tuple", finished); err != nil {
						t.Fatal(err)
					}
				}
				if got := w.text(`select from_source_rule_project from graph_tuples where seq=$1`, seq); got != "ACME" {
					t.Fatalf("source project=%q after repair", got)
				}
			})
		}
	})
}
