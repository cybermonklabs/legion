package transform

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/refuse"
)

type Transformer func(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error)

var transformers = map[manifest.Kind]Transformer{}

func Register(k manifest.Kind, t Transformer) {
	if _, dup := transformers[k]; dup {
		panic(fmt.Sprintf("transform: kind %s is registered twice", k))
	}
	transformers[k] = t
}

func Apply(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	out, err := applyKind(ctx, r, tree, m)
	if err == nil && len(m.Patches) > 0 {
		out, err = applyPatches(ctx, r, out, m)
	}
	if err != nil {
		return out, err
	}
	if (m.BazelFormat || m.BiomeFormat) && headFormatPending(ctx, m.ID) {
		return out, nil
	}
	if m.BazelFormat {
		if out, err = formatBazel(ctx, r, tree, out, m); err != nil {
			return out, err
		}
	}
	if m.BiomeFormat {
		if out, err = formatBiome(ctx, r, tree, out, m); err != nil {
			return out, err
		}
	}
	return out, nil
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

type composeError struct {
	m   manifest.Manifest
	err error
}

func (e *composeError) Error() string { return fmt.Sprintf("map %s: %v", e.m.ID, e.err) }

func (e *composeError) Unwrap() error { return e.err }

func FailedMap(err error) (manifest.Manifest, bool) {
	var failed *composeError
	if errors.As(err, &failed) {
		return failed.m, true
	}
	return manifest.Manifest{}, false
}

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
