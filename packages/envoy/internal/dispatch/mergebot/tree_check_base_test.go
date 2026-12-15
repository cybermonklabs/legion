package mergebot_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type mergeBaseReads struct {
	mergebot.TreeCheckReads
	base string
	err  error
}

func (r *mergeBaseReads) MergeBase(context.Context, string, string) (string, error) {
	return r.base, r.err
}

type captureBaseDispatch struct {
	mergebot.StagingDispatch
	bases []string
}

func (d *captureBaseDispatch) Start(_ context.Context, _, _, base, _ string) (int64, error) {
	d.bases = append(d.bases, base)
	return 700, nil
}

func TestMergeBotGroupDispatchUsesMergeBaseNotParentGroup(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "reads main merge base"},
		{name: "unreadable merge base", err: errors.New("comparison unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			h.bot.CIMode = "dispatch"
			h.bot.TreeGitHub = &mergeBaseReads{TreeCheckReads: h.gh, base: "main-base", err: tc.err}
			d := &captureBaseDispatch{}
			h.bot.StagingDispatch = d
			id := uuid.Must(uuid.NewV7())
			c := mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: mergebot.TreeKindMergeGroup, HeadSHA: groupCommit,
				HeadRef: groupRef, BaseSHA: "parent-group", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCIIntended, CheckRun: 501}
			if ok, err := h.st.StartTreeCheck(t.Context(), c); err != nil || !ok {
				t.Fatalf("insert: %t %v", ok, err)
			}
			h.step()
			got := h.row()
			if tc.err != nil {
				if len(d.bases) != 0 || got.State != mergebot.TreeCIIntended || got.CISends != 0 {
					t.Fatalf("unreadable base consumed send or dispatched: row=%+v bases=%v", got, d.bases)
				}
			} else if len(d.bases) != 1 || d.bases[0] != "main-base" {
				t.Fatalf("dispatch used parent or wrong base: bases=%v", d.bases)
			}
		})
	}
}
