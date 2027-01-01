//go:build testhooks

package docs

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func joinedNamedVersion(ctx context.Context, tx pgx.Tx, service *Service, artifactID string) error {
	written, err := service.NamedVersion(ctx, artifactID, "After the edit", editingSession)
	if err != nil {
		return err
	}
	return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
}

func storedToken(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	var token *string
	if err := service.store.Pool.QueryRow(t.Context(), "select document_token from artifact_versions where artifact_id = $1 order by number desc limit 1", artifactID).Scan(&token); err != nil {
		t.Fatalf("read the version's token: %v", err)
	}
	if token == nil {
		t.Fatal("the version stores no token")
	}
	return *token
}

func TestTheVersionOfAnEditStoresTheTokenOfItsDocument(t *testing.T) {
	t.Parallel()
	const plain = "Intro.\n\nBody text.\n\n- kept\n- too\n"
	linked := strings.Repeat("[![](i)](https://u.com/"+strings.Repeat("a", 9_900)+")\n\n", 104)
	prose := strings.TrimSpace(strings.Repeat("word ", 6_000))
	replace := func(find, with string) model.EditOp { return model.EditOp{Op: "replace", Find: find, With: with} }
	for _, row := range []struct {
		name, markdown string
		edits          [][]model.EditOp
		comment        string
	}{
		{name: "one edit", markdown: plain, edits: [][]model.EditOp{{replace("Body", "Changed")}}},
		{name: "two edits", markdown: plain, edits: [][]model.EditOp{{replace("Body", "Changed")}, {{Op: "insert", After: "Intro.", Markdown: "Added."}}}},
		{name: "an edit, then one that changes nothing", markdown: plain, edits: [][]model.EditOp{{replace("Body", "Changed")}, {replace("Changed", "Changed")}}},
		{name: "an edit, then a comment's mark", markdown: plain, edits: [][]model.EditOp{{replace("Body", "Changed")}}, comment: "Changed"},
		{name: "an edit beside an ask", markdown: plain + "\n:::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n", edits: [][]model.EditOp{{replace("Body", "Changed")}}},
		{name: "an edit that fits without the links of its images", markdown: linked + "Before.\n", edits: [][]model.EditOp{{{Op: "insert", After: "end", Markdown: prose}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, row.markdown)
			settleCurrentGeneration(t, service, artifactID)

			if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				for _, ops := range row.edits {
					if _, err := service.ApplyOps(ctx, artifactID, ops, editingSession, nil); err != nil {
						return err
					}
				}
				if row.comment != "" {
					if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: editingSession}, row.comment, nil); err != nil {
						return err
					}
				}
				return joinedNamedVersion(ctx, tx, service, artifactID)
			}); err != nil {
				t.Fatalf("the edit and its version: %v", err)
			}

			want, err := nodeToken(liveTree(t, service, artifactID))
			if err != nil {
				t.Fatal(err)
			}
			if got := storedToken(t, service, artifactID); got != want {
				t.Errorf("the version stores the token %s, want its document's, %s", got, want)
			}
		})
	}
}

//nolint:paralleltest // it counts the tokens that the whole process makes (pmdoc.CountTokensForTest).
func TestAnEditAndItsVersionMakeTheDocumentsTokenOnce(t *testing.T) {
	for _, row := range []struct {
		name  string
		guard func(*testing.T, *pmdoc.Node) *model.EditPrecondition
		made  int
	}{
		{"without a guard", func(*testing.T, *pmdoc.Node) *model.EditPrecondition { return nil }, 1},
		{"under a guard that names the block", func(t *testing.T, tree *pmdoc.Node) *model.EditPrecondition {
			token, err := nodeToken(tree.Children[1])
			if err != nil {
				t.Fatal(err)
			}
			return &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: tree.Children[1].ID(), Token: token}}}
		}, 2},
		{"under a guard that names the document", func(t *testing.T, tree *pmdoc.Node) *model.EditPrecondition {
			token, err := nodeToken(tree)
			if err != nil {
				t.Fatal(err)
			}
			return &model.EditPrecondition{Document: token}
		}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, "Intro.\n\nBody text.\n\n- kept\n- too\n")
			settleCurrentGeneration(t, service, artifactID)
			guard := row.guard(t, liveTree(t, service, artifactID))
			made := 0
			testcleanup.Add(t, pmdoc.CountTokensForTest(func(int) { made++ }))

			if err := joinedCommit(t, service, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Body", With: "Changed"}}, editingSession, guard); err != nil {
					return err
				}
				return joinedNamedVersion(ctx, tx, service, artifactID)
			}); err != nil {
				t.Fatalf("the edit and its version: %v", err)
			}

			if made != row.made {
				t.Errorf("the edit and its version made %d tokens, want %d", made, row.made)
			}
		})
	}
}

//nolint:paralleltest // it counts the tokens that the whole process makes (pmdoc.CountTokensForTest).
func TestACallUsesTheTokenThatItsGuardMade(t *testing.T) {
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Intro.\n\nBody text.\n")
	settleCurrentGeneration(t, service, artifactID)
	tree := liveTree(t, service, artifactID)
	document, err := nodeToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	block, err := nodeToken(tree.Children[1])
	if err != nil {
		t.Fatal(err)
	}
	ofDocument := model.EditPrecondition{Document: document}
	ofBlock := model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: tree.Children[1].ID(), Token: block}}}
	replace := []model.EditOp{{Op: "replace", Find: "Body", With: "Changed"}}
	nothing := []model.EditOp{{Op: "replace", Find: "Body", With: "Body"}}
	ofAnotherBlock := model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: tree.Children[1].ID(), Token: "sha256:another"}}}
	var mismatches []model.EditPreconditionMismatch
	orRefusal := func(token string, err error) (string, error) {
		var refused *ErrPreconditionFailed
		if errors.As(err, &refused) {
			mismatches = refused.Mismatches
			return refused.CurrentDocument, nil
		}
		return token, err
	}
	preview := func(guard model.EditPrecondition) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			_, _, token, err := service.PreviewEdit(ctx, artifactID, replace, guard)
			return orRefusal(token, err)
		}
	}
	apply := func(ops []model.EditOp, guard model.EditPrecondition) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			outcome, err := service.ApplyOps(ctx, artifactID, ops, editingSession, &guard)
			if outcome.Changed {
				return "", errors.New("the edit changed its document")
			}
			return orRefusal(outcome.Token, err)
		}
	}
	anotherBlock := []model.EditPreconditionMismatch{{Scope: "block", BlockID: tree.Children[1].ID(), Expected: "sha256:another", Current: &block}}
	for _, row := range []struct {
		name       string
		call       func(context.Context) (string, error)
		made       int
		mismatched []model.EditPreconditionMismatch
	}{
		{"a preview under a guard that names the document", preview(ofDocument), 1, nil},
		{"a preview under a guard that names a block", preview(ofBlock), 1, nil},
		{"no operations under a guard that names the document", apply(nil, ofDocument), 1, nil},
		{"no operations under a guard that names a block", apply(nil, ofBlock), 1, nil},
		{"an edit that changes nothing, under a guard that names the document", apply(nothing, ofDocument), 2, nil},
		{"an edit that changes nothing, under a guard that names a block", apply(nothing, ofBlock), 2, nil},
		{"an edit of a reviewed document, under a guard that names the document", func(ctx context.Context) (string, error) {
			return apply(nothing, ofDocument)(WithReviewedDocument(ctx, document))
		}, 2, nil},
		{"an edit refused by its guard on the document", apply(replace, model.EditPrecondition{Document: "sha256:another"}), 1, []model.EditPreconditionMismatch{
			{Scope: "document", Expected: "sha256:another", Current: &document},
		}},
		{"a preview refused by its guard on a block", preview(ofAnotherBlock), 1, anotherBlock},
		{"no operations, refused by their guard on a block", apply(nil, ofAnotherBlock), 1, anotherBlock},
	} {
		t.Run(row.name, func(t *testing.T) {
			made, token := 0, ""
			mismatches = nil
			testcleanup.Add(t, pmdoc.CountTokensForTest(func(int) { made++ }))

			if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) (err error) {
				token, err = row.call(ctx)
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if token != document {
				t.Errorf("the call answers the token %q, want its document's, %q", token, document)
			}
			if !reflect.DeepEqual(mismatches, row.mismatched) {
				t.Errorf("the guard refuses the call over %+v, want %+v", mismatches, row.mismatched)
			}
			if made != row.made {
				t.Errorf("the call made %d tokens, want %d", made, row.made)
			}
		})
	}
}

//nolint:paralleltest // it counts the tokens that the whole process makes (pmdoc.CountTokensForTest).
func TestABlockInsideAnotherNamedOneIsWrittenOnceForTheirTokens(t *testing.T) {
	tree, err := parseInput("- one\n- two\n\nAlone.\n\nNot named.\n")
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	valid, err := pmdoc.ValidateDocument(tree, "the test")
	if err != nil {
		t.Fatal(err)
	}
	list, alone := tree.Children[0], tree.Children[1]
	want := map[string]string{}
	for _, block := range []*pmdoc.Node{list, list.Children[1], list.Children[1].Children[0], alone} {
		if want[block.ID()], err = nodeToken(block); err != nil {
			t.Fatal(err)
		}
	}
	made := 0
	testcleanup.Add(t, pmdoc.CountTokensForTest(func(int) { made++ }))

	got, err := blockTokens(valid, append(slices.Collect(maps.Keys(want)), "no-such-block")...)

	if err != nil || !maps.Equal(got, want) {
		t.Errorf("the named blocks have the tokens %v, %v, want %v", got, err, want)
	}
	if made != 2 {
		t.Errorf("the tokens of a list, of two blocks in it and of a paragraph took %d writings, want 2", made)
	}
}
