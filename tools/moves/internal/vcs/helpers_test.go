package vcs_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/vcs"
)

func rev(t *testing.T, dir, spec string) string {
	t.Helper()
	ctx := testrepo.Context(context.Background())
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

func cleanMerge(t *testing.T, h history) vcs.Merge {
	t.Helper()
	ctx := testrepo.Context(context.Background())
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
	return vcs.Merge{Tree: tree, Head: h.head, Upstream: h.upstream, Target: "main"}
}

func conflictOf(t *testing.T, co vcs.Checkout, h history) vcs.Merge {
	t.Helper()
	ctx := testrepo.Context(context.Background())
	result, err := co.Repo().MergeTree(ctx, h.base, h.upstream, h.head)
	if err != nil {
		t.Fatal(err)
	}
	if result.Clean {
		t.Fatal("the history merges clean, so it gives no conflict")
	}
	return vcs.Merge{
		Tree:     result.Tree,
		Head:     h.head,
		Upstream: h.upstream,
		Target:   "main",
		Stages:   result.Stages,
	}
}
