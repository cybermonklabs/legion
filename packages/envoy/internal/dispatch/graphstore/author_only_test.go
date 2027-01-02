package graphstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheStoreRefusesAuthorOnAKindItDoesNotAdmit(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedSupertags(t, ctx, database, authorOnlyTestKind)
	at := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	who := model.Actor{Kind: "user", ID: "alice"}
	reserved := func(kind, id string) Node {
		return Node{
			Type: NodeType{kind: kind, supertag: kind}, ID: id, Visibility: VisibilityAuthor, State: StateLive,
			MadeAt: at, MadeBy: who, SourceEvent: NoEvent,
		}
	}
	if got := AuthorOnlyKinds(); len(got) != 1 || got[0] != authorOnlyTestKind {
		t.Fatalf("the store admits %v, want the test kind this package hands it and no other", got)
	}

	writers := []struct {
		name  string
		write func(context.Context, pgx.Tx, Node) error
	}{
		{"Write", func(ctx context.Context, tx pgx.Tx, node Node) error {
			return Write(ctx, tx, []Node{node}, nil)
		}},
		{"PlanUncaused and QueueNodes", func(ctx context.Context, tx pgx.Tx, node Node) error {
			write := PlanUncaused([]Node{node}, nil)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				QueueNodes(b, write)
				return nil
			}); err != nil {
				return err
			}
			return Caused(ctx, tx, write, NoEvent)
		}},
		{"WriteArms", func(ctx context.Context, tx pgx.Tx, node Node) error {
			arms, params, err := WriteArms(1, []Node{node}, nil, nil)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "with "+arms+" select 1", params...)
			return err
		}},
	}
	restating := func(node Node) Node {
		node.Restates = true
		return node
	}
	for _, refused := range []struct {
		name string
		node Node
		kind string
	}{
		{"a comment", reserved(KindComment, "11111111-1111-4111-8111-111111111111"), KindComment},
		{"a comment its writer restates", restating(reserved(KindComment, "22222222-2222-4111-8111-222222222222")), KindComment},
		{"an issue", reserved(KindIssue, "CORE-1"), KindIssue},
		{"a person", reserved(KindPerson, "alice"), KindPerson},
		{"a block of a document", reserved(blockKind, "CORE-1/spec#first"), blockKind},
		{"a finding of a lens", reserved(blockKind, KindLens+"/33333333-3333-4111-8111-333333333333#first"), KindLensBlock},
		{"a lens, which no registry here flags", reserved(KindLens, "44444444-4444-4111-8111-444444444444"), KindLens},
		{"a lens kind", reserved(KindLensKind, "graphstore-test-kind"), KindLensKind},
	} {
		for _, writer := range writers {
			t.Run(writer.name+", "+refused.name, func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer tx.Rollback(ctx)
				err = writer.write(ctx, tx, refused.node)
				requireVisibilityNotAdmitted(t, err, refused.kind)
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("the transaction of the refused write does not commit, so the write sent a statement: %v", err)
				}
				requireNoNode(t, ctx, database, refused.node.Type.Kind(), refused.node.ID)
			})
		}
	}

	t.Run("a node of the admitted kind, reserved for its author", func(t *testing.T) {
		node := reserved(authorOnlyTestKind, "admitted")
		writeNode(t, ctx, database, node)
		held, found, err := ReadNode[authorOnlyTestAttributes](ctx, database.Pool, node.Type.Kind(), node.ID)
		if err != nil || !found || held.Visibility != VisibilityAuthor {
			t.Fatalf("the admitted kind's node reads %+v (found %t, %v), want it reserved for its author", held, found, err)
		}
	})
	t.Run("a node of a kind not admitted, project-visible", func(t *testing.T) {
		node := reserved(KindComment, "55555555-5555-4111-8111-555555555555")
		node.Visibility = VisibilityProject
		writeNode(t, ctx, database, node)
		held, found, err := ReadNode[NoAttributes](ctx, database.Pool, node.Type.Kind(), node.ID)
		if err != nil || !found || held.Visibility != VisibilityProject {
			t.Fatalf("the project comment reads %+v (found %t, %v), want it written", held, found, err)
		}
	})
	t.Run("CheckVisibilityAdmitted, the rule a writer that keeps a thing out of the store asks", func(t *testing.T) {
		requireVisibilityNotAdmitted(t, CheckVisibilityAdmitted(KindComment, "c1", VisibilityAuthor), KindComment)
		for _, admitted := range []struct{ kind, id, visibility string }{
			{KindComment, "c1", VisibilityProject},
			{KindComment, "c1", ""},
			{authorOnlyTestKind, "t1", VisibilityAuthor},
		} {
			if err := CheckVisibilityAdmitted(admitted.kind, admitted.id, admitted.visibility); err != nil {
				t.Errorf("CheckVisibilityAdmitted(%q, %q, %q) = %v, want none", admitted.kind, admitted.id, admitted.visibility, err)
			}
		}
	})
}

func TestTheKindOfAPartIsABlockInTheLinksAndHasItsOwnNameInTheFacts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const id = "33333333-3333-4111-8111-333333333333"
	for _, node := range []struct{ fact, id, stored string }{
		{KindLensBlock, FindingID(id, "first"), blockKind},
		{"ask_block", "ask/" + id + "#question", blockKind},
		{"comment_block", "comment/" + id + "#b1", blockKind},
		{"message_block", "message/" + id + "#b1", "message_block"},
		{blockKind, "CORE-1/spec#first", blockKind},
		{blockKind, "ask-list/spec#first", blockKind},
		{KindAsk, id, KindAsk},
		{KindArtifact, "lens/spec", KindArtifact},
	} {
		if got := StoredLinkKind(node.fact); got != node.stored {
			t.Errorf("StoredLinkKind(%q) = %q, want %q", node.fact, got, node.stored)
		}
		var stored, fact string
		if err := database.Pool.QueryRow(t.Context(), `select `+StoredLinkKindSQL("$1::text")+`, `+FactKindSQL("$2::text", "$3::text"),
			node.fact, node.stored, node.id).Scan(&stored, &fact); err != nil {
			t.Fatalf("read the kinds of %s %s: %v", node.fact, node.id, err)
		}
		if stored != node.stored || fact != node.fact {
			t.Errorf("%s %s is a %q in the links and back a %q in the facts, want %q and %q", node.fact, node.id, stored, fact, node.stored, node.fact)
		}
	}
}

func TestABlocksAddressKindIsReadOffItsID(t *testing.T) {
	database := storetest.Open(t)
	const lens = "33333333-3333-4111-8111-333333333333"
	finding := FindingID(lens, "first")
	if finding != KindLens+"/"+lens+"#first" {
		t.Fatalf("FindingID(%q, %q) = %q, want lens/<uuid>#<block id>", lens, "first", finding)
	}
	if gotLens, gotBlock, ok := ParseFindingID(finding); !ok || gotLens != lens || gotBlock != "first" {
		t.Errorf("ParseFindingID(%q) = %q, %q, %t; want %q, %q, true", finding, gotLens, gotBlock, ok, lens, "first")
	}
	for _, node := range []struct{ kind, id, want string }{
		{blockKind, finding, KindLensBlock},
		{blockKind, "CORE-1/spec#first", blockKind},
		{blockKind, "comment/33333333-3333-4111-8111-333333333333#b1", blockKind},
		{KindLens, "33333333-3333-4111-8111-333333333333", KindLens},
		{KindComment, "lens/33333333", KindComment},
	} {
		if got := AddressKind(node.kind, node.id); got != node.want {
			t.Errorf("AddressKind(%q, %q) = %q, want %q", node.kind, node.id, got, node.want)
		}
		var got string
		var findingSQL bool
		if err := database.Pool.QueryRow(context.Background(), `select `+AddressKindSQL("$1::text", "$2::text")+`, `+FindingIDSQL("$2::text"),
			node.kind, node.id).Scan(&got, &findingSQL); err != nil {
			t.Fatalf("read the address kind of %s %s in SQL: %v", node.kind, node.id, err)
		}
		if got != node.want {
			t.Errorf("AddressKindSQL of %q, %q = %q, want %q", node.kind, node.id, got, node.want)
		}
		if node.kind == blockKind {
			_, _, parsed := ParseFindingID(node.id)
			if want := node.want == KindLensBlock; parsed != want || findingSQL != want {
				t.Errorf("the block %q is a finding's to ParseFindingID (%t) and to FindingIDSQL (%t), want %t", node.id, parsed, findingSQL, want)
			}
		}
	}
}

func requireVisibilityNotAdmitted(t *testing.T, err error, kind string) {
	t.Helper()
	if !errors.Is(err, ErrVisibilityNotAdmitted) {
		t.Fatalf("the write answered %v, want ErrVisibilityNotAdmitted", err)
	}
	var refusal *VisibilityNotAdmittedError
	if !errors.As(err, &refusal) {
		t.Fatalf("the write answered %v, which is no VisibilityNotAdmittedError", err)
	}
	if refusal.Kind != kind {
		t.Errorf("the refusal names the kind %q, want %q", refusal.Kind, kind)
	}
	if !graphstoretest.NamesAsAWord(refusal.Error(), kind) {
		t.Errorf("the refusal reads %q, which does not name the kind %s", refusal.Error(), kind)
	}
}
