package mergebot_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type rvFailingStack struct{ *landingGitHub }

func (f rvFailingStack) StackMerge(context.Context, string, int, string) (mergebot.StackMerge, error) {
	return mergebot.StackMerge{Status: mergebot.StackMergeFailed, Message: "Merge conflict"}, nil
}

func rvJournal(t *testing.T, r *stagingRig) []string {
	t.Helper()
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range rows {
		out = append(out, a.Action+"/"+a.RefusedKind+"/"+a.Layers[len(a.Layers)-1].Commit)
	}
	return out
}

func TestRVGitHubLandsRecordOnMovedMain_OneLayerStackFails(t *testing.T) {
	for _, one := range []bool{false, true} {
		t.Run(map[bool]string{false: "two_layers_control", true: "one_layer"}[one], func(t *testing.T) {
			r, g := newLandingRig(t, 2, 3)
			withLandingGit(r, g, nil)
			g.stacks[2] = []int{2}
			if one {
				g.stacks[2] = []int{2}
				g.baseOf = map[int]string{3: "old-head-2"}
			}
			r.b.Writes = rvFailingStack{g}
			for range 20 {
				r.step(t)
			}
			t.Logf("after 20 steps: merges=%v landed=%v failure=%q departures=%+v", g.merges(), landed(t, r), landingFailure(t, r), departures(t, r, r.first(t).ID))
			if !landed(t, r) {
				t.Errorf("the landing is still open after 20 steps")
			}
		})
	}
}

func TestRVGitHubLandsRecordOnMovedMain_MergedAfterARefusal(t *testing.T) {
	for _, tc := range []struct {
		name         string
		calls, reads int
	}{{"first_refusal_second_read", 1, 2}, {"first_refusal_third_read", 1, 3}, {"second_refusal_second_read", 2, 2}, {"second_refusal_third_read", 2, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			g.refuse[4] = "Merge already in progress"
			reads := 0
			g.onPullRead = func(number int) {
				n := 0
				for _, c := range g.calls {
					if c == "merge #4 head-4" {
						n++
					}
				}
				if number != 4 || g.pulls[4].merged || n != tc.calls {
					return
				}
				if reads++; reads == tc.reads {
					g.apply(4)
				}
			}
			for range 20 {
				r.step(t)
				if r.first(t).EndedAt.IsZero() {
					moveMergeCallEndsBack(t, r, 16)
				}
			}
			open, err := r.s.UnsettledMerges(t.Context(), stagingRepo)
			if err != nil {
				t.Fatal(err)
			}
			var bad []string
			for _, line := range strings.Split(r.logs.String(), "\n") {
				if strings.Contains(line, "different subject") {
					bad = append(bad, line)
				}
			}
			journal := rvJournal(t, r)
			squash := 0
			for _, row := range journal {
				if strings.HasSuffix(row, "/"+g.pulls[4].mergeCommit) {
					squash++
				}
			}
			t.Logf("merges=%v landed=%v failure=%q departures=%+v journal=%v unsettled=%d errors=%d", g.merges(), landed(t, r), landingFailure(t, r), departures(t, r, r.first(t).ID), journal, len(open), len(bad))
			if len(bad) > 0 {
				t.Errorf("the sweep fails at each pass: %s", bad[len(bad)-1])
			}
			if squash != 1 {
				t.Errorf("%d journal rows hold #4's squash %s, want one", squash, g.pulls[4].mergeCommit)
			}
			if _, left := departures(t, r, r.first(t).ID)[4]; left {
				t.Errorf("#4 merged at its tested head and is recorded as a departure")
			}
			if len(open) != 0 {
				t.Errorf("%d merge rows are not settled", len(open))
			}
			_ = slices.Clone(bad)
		})
	}
}
