package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

// apply applies the map id, read from the checkout's head H, to the tree of onto (H where onto is
// empty). Onto H, the result is written as uncommitted changes. Onto another commit (main), the
// map's registry directory is kept from H and the result is left as the merge of onto into H,
// parents [H, onto], for the author to commit: a move taking main forward.
func apply(ctx context.Context, dir, id, onto string, stdout io.Writer) error {
	if dir == "" {
		dir = "."
	}
	co, err := vcs.Detect(ctx, dir)
	if err != nil {
		return err
	}
	if err := co.Refuse(ctx); err != nil {
		return err
	}
	head, err := co.Head(ctx)
	if err != nil {
		return err
	}
	r := co.Repo()
	m, err := manifest.Read(ctx, r, head, id)
	if err != nil {
		return err
	}
	target := head
	if onto != "" {
		if _, target, err = co.Heads(ctx, onto); err != nil {
			return err
		}
	}
	tree, err := transform.Apply(ctx, r, target+"^{tree}", m)
	if err != nil {
		return err
	}
	if target == head {
		if err := co.WriteTree(ctx, tree); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: APPLIED: map %s to %s, left uncommitted\nNext: %s\n", id, short(head), co.Next(vcs.Applied, nil))
		return nil
	}
	if tree, err = withRegistryDir(ctx, r, tree, head, id); err != nil {
		return err
	}
	if err := co.WriteClean(ctx, tree, head, target, true); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "legion-carry: APPLIED: map %s to %s (%s), left as the merge of it into %s, parents %s then %s\nNext: %s\n",
		id, onto, short(target), short(head), short(head), short(target), co.Next(vcs.Staged, nil))
	return nil
}

// withRegistryDir is tree with the map id's registry directory exactly as head holds it.
func withRegistryDir(ctx context.Context, r *gitx.Repo, tree, head, id string) (string, error) {
	dir := manifest.RegistryDir + "/" + id + "/"
	headEntries, err := r.LsTree(ctx, head+"^{tree}")
	if err != nil {
		return "", err
	}
	treeEntries, err := r.LsTree(ctx, tree)
	if err != nil {
		return "", err
	}
	var edits []gitx.Edit
	for _, e := range treeEntries {
		if strings.HasPrefix(e.Path, dir) {
			edits = append(edits, gitx.Edit{Path: e.Path, Delete: true})
		}
	}
	for _, e := range headEntries {
		if strings.HasPrefix(e.Path, dir) {
			edits = append(edits, gitx.Edit{Path: e.Path, Mode: e.Mode, OID: e.OID})
		}
	}
	return r.EditTree(ctx, tree, edits)
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
