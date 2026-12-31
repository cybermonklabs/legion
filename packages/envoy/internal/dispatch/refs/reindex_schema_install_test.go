//go:build testhooks

package refs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A re-index of a comment that an install overtakes after it planned writes nothing and leaves the
// comment owed; the next re-index indexes it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets the package's afterReindexPlan.
func TestAReindexAnInstallOvertakesLeavesTheTextOwed(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)
		returning id::text
	`, ":::callout{#c1}\nThe plan: dispatch://CORE-1/plan.\n:::\n").Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	listed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil || len(listed) != 1 || listed[0].ID != comment {
		t.Fatalf("owed = %#v (%v), want the comment alone", listed, err)
	}
	installed := installOnceAfterPlan(t)
	if indexed, err := ReindexOwed(ctx, database.Pool, listed[0], testOrigins); err != nil || indexed || !*installed {
		t.Fatalf("a re-index an install overtook = %v (%v), installed %t; want it left owed with no failure", indexed, err, *installed)
	}
	if owed := formsOwed(t, database.Pool); !slices.Equal(owed, []string{"comment " + comment}) {
		t.Fatalf("the forms queue holds %v, want the comment still owed", owed)
	}
	if edges := edgesFrom(t, database.Pool, "comment", comment); len(edges) != 0 {
		t.Fatalf("the refused re-index wrote %v, want nothing", edges)
	}
	if indexed, err := ReindexOwed(ctx, database.Pool, listed[0], testOrigins); err != nil || !indexed {
		t.Fatalf("the next re-index = %v (%v), want the comment indexed", indexed, err)
	}
	if edges := edgesFrom(t, database.Pool, "comment", comment); !slices.Equal(edges, []string{"issue CORE-1"}) {
		t.Errorf("after the next re-index the comment's edges are %v, want the plan's issue", edges)
	}
}

func installOnceAfterPlan(t *testing.T) *bool {
	t.Helper()
	installed := new(bool)
	afterReindexPlan = func() {
		if !*installed {
			*installed = true
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install the schema that makes a callout's kind creatable: %v", err)
			}
		}
	}
	t.Cleanup(func() { afterReindexPlan = nil })
	return installed
}

// An item-block index of a comment that an install overtakes writes nothing and leaves the comment
// owed; the next index indexes it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets the package's afterReindexPlan.
func TestAnItemBlockIndexAnInstallOvertakesLeavesTheItemOwed(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database := storetest.Open(t)
	ctx := context.Background()
	fixture, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture's transaction: %v", err)
	}
	createReferenceProject(t, fixture, "CORE")
	createReferenceIssue(t, fixture, "CORE-1", "CORE")
	if err := fixture.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, markedItems[0].insert).Scan(&id); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	installed := installOnceAfterPlan(t)
	if indexed, err := IndexOwedItemBlocks(ctx, database.Pool, OwedItemBlock{Kind: ItemComment, ID: id}, testOrigins); err != nil || indexed || !*installed {
		t.Fatalf("an item-block index an install overtook = %v (%v), installed %t; want it left owed with no failure", indexed, err, *installed)
	}
	indexOwedItem(t, database, ItemComment, id, "the index an install overtook")
}

// A scope re-index of a comment that an install overtakes writes nothing and answers
// ErrSchemaOvertaken, so its caller keeps the scope owed; the next one re-indexes it.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and it sets the package's afterReindexPlan.
func TestAScopeReindexAnInstallOvertakesLeavesTheSourceForItsNextPass(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsGrammarIssue(t, database)
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'See #q1.')
		returning id::text
	`).Scan(&id); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	installed := installOnceAfterPlan(t)
	if indexed, err := ReindexScopeSource(ctx, database.Pool, "comment", id, testOrigins, ScopeChange{WholeBecause: "a test"}); !errors.Is(err, ErrSchemaOvertaken) || indexed || !*installed {
		t.Fatalf("a scope re-index an install overtook = %v (%v), installed %t; want it left for its next pass with %v", indexed, err, *installed, ErrSchemaOvertaken)
	}
	if indexed, err := ReindexScopeSource(ctx, database.Pool, "comment", id, testOrigins, ScopeChange{WholeBecause: "a test"}); err != nil || !indexed {
		t.Fatalf("the next scope re-index = %v (%v), want it re-indexed", indexed, err)
	}
}
