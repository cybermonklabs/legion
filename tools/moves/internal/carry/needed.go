package carry

import (
	"context"
	"slices"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

func neededMoves(ctx context.Context, r *gitx.Repo, base, head string, moves []manifest.Loaded) (needed []manifest.Loaded, leftOut []string, err error) {
	edited, err := r.DiffPaths(ctx, base, head)
	if err != nil {
		return nil, nil, err
	}
	apply := make([]bool, len(moves))
	sharesPath := func(m manifest.Loaded) bool {
		for i, other := range moves {
			if apply[i] && manifest.MaySharePath(pathsOf(m), pathsOf(other)) {
				return true
			}
		}
		return false
	}
	for i, m := range moves {
		if !dependsOnItsPathsAlone(m) || sharesPath(m) {
			apply[i] = true
			continue
		}
		touched, err := manifest.Select(ctx, r, pathsOf(m), edited)
		if err != nil {
			return nil, nil, err
		}
		apply[i] = len(touched) > 0
	}
	for i, m := range slices.Backward(moves) {
		apply[i] = apply[i] || sharesPath(m)
	}
	for i, m := range moves {
		if apply[i] {
			needed = append(needed, m)
		} else {
			leftOut = append(leftOut, m.ID)
		}
	}
	return needed, leftOut, nil
}

func dependsOnItsPathsAlone(m manifest.Loaded) bool {
	return m.Kind == manifest.FileSplit && !m.BazelFormat && !m.BiomeFormat && len(m.Settle) == 0
}

func pathsOf(m manifest.Loaded) []string {
	return slices.Concat(m.Sources, m.Destinations, m.Writes)
}
