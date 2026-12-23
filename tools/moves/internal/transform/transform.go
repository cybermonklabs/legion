// Package transform applies a move's map to a git tree: one Transformer per map kind, each
// registered by its own file's init, so a kind is added without editing this file.
package transform

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// Transformer applies one map to tree and returns the transformed tree. It writes objects into
// the store and nothing else, and returns a *refuse.Refusal for a tree it will not transform.
type Transformer func(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error)

var transformers = map[manifest.Kind]Transformer{}

// Register makes t the transform of kind k. It panics when k already has one: two files claiming
// one kind is a build defect, not a runtime choice.
func Register(k manifest.Kind, t Transformer) {
	if _, dup := transformers[k]; dup {
		panic(fmt.Sprintf("transform: kind %s is registered twice", k))
	}
	transformers[k] = t
}

// Apply returns tree after the kind transform, then the map's patches, then, where the map sets
// bazel_format, the Bazel files formatted (formatBazel). Outside a carry's head-side context a
// patch conflict is a refusal, so apply and map tests never accept one. A carried head that
// holds a patch conflict gets no bazel_format: Bazel would read the conflicted files, so the
// carry leaves the formatting to its author (PatchCarry.FormatPending).
func Apply(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	out, err := applyKind(ctx, r, tree, m)
	if err == nil && len(m.Patches) > 0 {
		out, err = applyPatches(ctx, r, out, m)
	}
	if err != nil || !m.BazelFormat || headFormatPending(ctx, m.ID) {
		return out, err
	}
	return formatBazel(ctx, r, tree, out, m)
}

func applyKind(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	t, ok := transformers[m.Kind]
	if !ok {
		return "", &refuse.Refusal{
			Kind:    "unsupported-kind",
			Subject: m.ID,
			Reason:  fmt.Sprintf("the move is a %s, and this legion-carry has no %s transform", m.Kind, m.Kind),
			Next:    "build legion-carry again from origin/main, which has the transform of every kind a merged move names (tools/moves/README.md, \"Build `legion-carry`\"), and run it again",
		}
	}
	return t(ctx, r, tree, m)
}

// composeError identifies the map that could not be applied while retaining its cause.
type composeError struct {
	m   manifest.Manifest
	err error
}

func (e *composeError) Error() string { return fmt.Sprintf("map %s: %v", e.m.ID, e.err) }

func (e *composeError) Unwrap() error { return e.err }

// FailedMap returns the map whose transform failed within a Compose call.
func FailedMap(err error) (manifest.Manifest, bool) {
	var failed *composeError
	if errors.As(err, &failed) {
		return failed.m, true
	}
	return manifest.Manifest{}, false
}

// Compose applies each map of ms to tree in order, the first map first, and returns the result.
func Compose(ctx context.Context, r *gitx.Repo, tree string, ms []manifest.Loaded) (string, error) {
	tracked, _ := ctx.Value(splitEntriesKey{}).(SplitEntries)
	for _, m := range ms {
		if err := checkLaterPatchMap(ctx, r, tree, "", m.ID); err != nil {
			return "", err
		}
		next, err := Apply(ctx, r, tree, m.Manifest)
		if err == nil {
			err = tracked.invalidateChangedPaths(ctx, r, tree, next, m.Manifest)
			if err == nil {
				err = checkLaterPatchMap(ctx, r, tree, next, m.ID)
			}
		}
		if err != nil {
			return "", &composeError{m: m.Manifest, err: err}
		}
		tree = next
	}
	return tree, nil
}
