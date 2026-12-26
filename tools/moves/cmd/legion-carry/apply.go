package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

func apply(ctx context.Context, dir, id, onto string, kindOnly bool, stdout io.Writer, sourceOrigin string) (err error) {
	ctx, stopBridge := tsbridge.With(ctx)
	defer func() {
		if stopErr := stopBridge(); stopErr != nil {
			err = errors.Join(err, stopErr)
		}
	}()
	co, err := vcs.Detect(ctx, dir)
	if err != nil {
		return err
	}
	retry := "legion-carry -C " + vcs.ShellQuoted(co.Root()) + " apply"
	if kindOnly {
		retry += " --kind-only"
	}
	if sourceOrigin != "" {
		retry += " --source-origin " + vcs.ShellQuoted(sourceOrigin)
	}
	retry += " " + vcs.ShellQuoted(id)
	if onto != "" {
		retry += " " + vcs.ShellQuoted(onto)
	}
	ctx = refuse.WithRetry(ctx, retry)
	if err := co.Refuse(ctx); err != nil {
		return err
	}
	head, err := co.Head(ctx)
	if err != nil {
		return err
	}
	r := co.Repo()
	loaded, err := manifest.Read(ctx, r, head, id)
	if err != nil {
		return err
	}
	if kindOnly {
		loaded.Patches, loaded.BazelFormat = nil, false
	}
	source := transform.SourceInput{}
	if len(loaded.ReplacementSources) > 0 && sourceOrigin == "" {
		return &refuse.Refusal{Kind: "source-origin-required", Subject: id,
			Reason: "this map requires an explicit replacement source origin",
			Next:   retry + " --source-origin <immutable-commit-or-tree>"}
	}
	if sourceOrigin != "" {
		if len(loaded.ReplacementSources) == 0 {
			return &refuse.Refusal{Kind: "bad-source-origin", Subject: id, Reason: "this map declares no replacement_sources",
				Next: "run apply without --source-origin"}
		}
		source, err = transform.ResolveSourceInput(ctx, r, transform.SourceInput{Origin: sourceOrigin}, loaded.Manifest)
		if err != nil {
			return &refuse.Refusal{Kind: "bad-source-origin", Subject: sourceOrigin, Reason: err.Error(),
				Next: "name an immutable commit or tree that this checkout holds"}
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: SOURCE ORIGIN: map %s uses tree %s\n", id, source.Origin)
	}
	target := head
	if onto != "" {
		if _, target, err = co.Heads(ctx, onto); err != nil {
			return err
		}
	}
	if target != head {
		base, err := r.SingleMergeBase(ctx, head, target)
		if err != nil {
			return err
		}
		if err := check.CheckRegeneratesTrees(ctx, r, head, base, loaded, transform.SourceInput{Origin: base}); err != nil {
			var mismatch *check.RegenerationMismatch
			if !errors.As(err, &mismatch) {
				return err
			}
			return &refuse.Refusal{
				Kind:    "unverified-move-head",
				Subject: id,
				Reason:  mismatch.Error(),
				Next:    "make sure the branch contains only the move and its map before applying it onto a new base",
			}
		}
	}
	tree, err := transform.Rejoin(ctx, r, target+"^{tree}", loaded.Manifest)
	if err != nil {
		return err
	}
	if tree, err = transform.Apply(ctx, r, tree, loaded.Manifest, source); err != nil {
		return err
	}
	if err := stopBridge(); err != nil {
		return err
	}
	if target == head {
		if err := co.WriteTree(ctx, tree); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "legion-carry: APPLIED: map %s to %s, left uncommitted\nNext: %s\n", id, gitx.Short(head), co.Next(vcs.Applied, vcs.Merge{}))
		return nil
	}
	if tree, err = withRegistryDir(ctx, r, tree, head, loaded.Dir); err != nil {
		return err
	}
	merge := vcs.Merge{Tree: tree, Head: head, Upstream: target, Target: onto}
	if err := co.WriteClean(ctx, merge, true); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "legion-carry: APPLIED: map %s to %s (%s), left as the merge of it into %s, parents %s then %s\nNext: %s\n",
		id, onto, gitx.Short(target), gitx.Short(head), gitx.Short(head), gitx.Short(target), co.Next(vcs.Staged, merge))
	return nil
}

func withRegistryDir(ctx context.Context, r *gitx.Repo, tree, head, dir string) (string, error) {
	dir += "/"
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
