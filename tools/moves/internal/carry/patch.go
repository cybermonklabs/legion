package carry

import (
	"context"
	"fmt"
	"slices"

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
		Reason: fmt.Sprintf("a patch conflict is changed by a later transform")}
	if !slices.Contains(ids, conflict.Earlier) {
		refusal.Next = fmt.Sprintf("%s does not separate the transforms, so merge by hand: %s", gitx.Short(parent),
			co.Next(vcs.ByHand, vcs.Merge{Head: head, Upstream: upstream, Target: target}))
	} else {
		refusal.Next = twoStepCarry(co.Root(), parent, o)
	}
	return refusal
}
