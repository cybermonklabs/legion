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
				// A failed read is a failed send: it counts toward CISendLimit and starts no run.
				if len(d.bases) != 0 || got.State != mergebot.TreeCISending || got.CISends != 1 || got.CIRun != 0 {
					t.Fatalf("unreadable base did not count as one failed send: row=%+v bases=%v", got, d.bases)
				}
			} else if len(d.bases) != 1 || d.bases[0] != "main-base" {
				t.Fatalf("dispatch used parent or wrong base: bases=%v", d.bases)
			}
		})
	}
}

// A merge-base read GitHub keeps failing ends the check at CISendLimit with "CI could not be
// started", as a refused start does, so GitHub's check timeout never decides it.
func TestMergeBotGroupCheckUnreadableMergeBaseEndsAtTheSendLimit(t *testing.T) {
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.bot.CIMode = "dispatch"
	h.bot.TreeGitHub = &mergeBaseReads{TreeCheckReads: h.gh, err: errors.New("comparison unavailable")}
	d := &captureBaseDispatch{}
	h.bot.StagingDispatch = d
	c := mergebot.TreeCheck{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Kind: mergebot.TreeKindMergeGroup, HeadSHA: groupCommit,
		HeadRef: groupRef, BaseSHA: "parent-group", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCIIntended, CheckRun: 501}
	if ok, err := h.st.StartTreeCheck(t.Context(), c); err != nil || !ok {
		t.Fatalf("insert: %t %v", ok, err)
	}
	h.step()
	h.step()
	if got := h.row(); got.CISends != 1 {
		t.Fatalf("a failed read did not count as exactly one send within DispatchGrace: row=%+v", got)
	}
	for range mergebot.CISendLimit {
		h.exec(`update merge_bot_tree_checks set sending_at=now()-interval '6 minutes' where kind='merge_group'`)
		h.step()
	}
	got := h.row()
	if len(d.bases) != 0 || got.CISends != mergebot.CISendLimit || got.State != mergebot.TreeDone || got.Conclusion != "failure" || got.CIRun != 0 {
		t.Fatalf("unreadable merge base did not end at the send limit: row=%+v bases=%v", got, d.bases)
	}
	if len(h.w.completionTitles) != 1 || h.w.completionTitles[0] != "CI could not be started on this merge group" {
		t.Fatalf("titles=%v", h.w.completionTitles)
	}
}
