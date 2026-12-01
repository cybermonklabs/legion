package vcs_test

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// rev resolves spec through git's store for dir, which in a jj workspace is jj's store.
func rev(t *testing.T, dir, spec string) string {
	t.Helper()
	ctx := context.Background()
	r, err := gitx.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.Line(ctx, "rev-parse", "--verify", spec)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// mergedTree is a tree a clean carry of h could give: U's tree with the branch's own file added.
func mergedTree(t *testing.T, h history) string {
	t.Helper()
	ctx := context.Background()
	r, err := gitx.Open(ctx, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := r.EditTree(ctx, h.upstream+"^{tree}", []gitx.Edit{
		{Path: "h.txt", Mode: "100644", OID: rev(t, h.dir, h.head+":h.txt")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// conflictOf is the carry's one merge of h with no move map, as the carry hands it to an adapter:
// U merged with the branch over the base, U first.
func conflictOf(t *testing.T, co vcs.Checkout, h history) vcs.Conflict {
	t.Helper()
	ctx := context.Background()
	result, err := co.Repo().MergeTree(ctx, h.base, h.upstream, h.head)
	if err != nil {
		t.Fatal(err)
	}
	if result.Clean {
		t.Fatal("the history merges clean, so it gives no conflict")
	}
	return vcs.Conflict{
		Tree:     result.Tree,
		Base:     rev(t, h.dir, h.base+"^{tree}"),
		Head:     h.head,
		HeadTree: rev(t, h.dir, h.head+"^{tree}"),
		Upstream: h.upstream,
		Stages:   result.Stages,
	}
}
