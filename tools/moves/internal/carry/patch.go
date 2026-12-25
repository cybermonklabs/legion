package carry

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/vcs"
)

func patchLaterMapRefusal(ctx context.Context, co vcs.Checkout, base, head, upstream, target string, o Options, conflict *transform.PatchLaterMap) error {
	parent, err := moveParent(ctx, co.Repo(), base, upstream, conflict.Later)
	if err != nil {
		return err
	}
	ids, err := manifest.RegistryIDs(ctx, co.Repo(), parent)
	if err != nil {
		return err
	}
	refusal := &refuse.Refusal{Kind: "patch-conflict-later-map", Subject: refuse.Path(conflict.Path),
		Reason: fmt.Sprintf("map %s leaves a head patch conflict that later map %s changes on the base or head side", conflict.Earlier, conflict.Later)}
	_ = ids
	refusal.Next = twoStepCarry(co.Root(), parent, o)
	return refusal
}
