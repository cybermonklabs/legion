package carry

import (
	"context"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
)

func neededMoves(ctx context.Context, r *gitx.Repo, base, head string, moves []manifest.Loaded) (needed []manifest.Loaded, leftOut []string, err error) {
	edited, err := r.DiffPaths(ctx, base, head)
	if err != nil {
		return nil, nil, err
	}
	apply := make([]bool, len(moves))
	sharesPath := func(m manifest.Loaded, from, to int) bool {
		for i := from; i < to; i++ {
			if apply[i] && manifest.MaySharePath(m.Writes, moves[i].Writes) {
				return true
			}
		}
		return false
	}
	for i, m := range moves {
		written, err := manifest.Select(ctx, r, m.Writes, edited)
		if err != nil {
			return nil, nil, err
		}
		apply[i] = m.Kind != manifest.FileSplit || len(written) > 0 || sharesPath(m, 0, i)
	}
	for i := len(moves) - 1; i >= 0; i-- {
		apply[i] = apply[i] || sharesPath(moves[i], i+1, len(moves))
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
