package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestLandSelectionWaitsForRetargetedUpperLayer(t *testing.T) {
	bottom := stackBottom(readyPull(30, 2))
	top := stackedOn(readyPull(31, 1), bottom)
	for _, mode := range []string{mergebot.ModePrint, mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			in := botInput([]mergewindow.PullRequest{bottom, top}, 4)
			in.Mode = mode
			group := mergebot.Build(in)
			if mode != mergebot.ModeLand {
				if !slices.Equal(botMembers(group), []int{30, 31}) {
					t.Fatalf("%s members = %v", mode, botMembers(group))
				}
				return
			}
			if !slices.Equal(botMembers(group), []int{30}) || len(group.LeftOut) != 1 || string(group.LeftOut[0].Reason) != "stacked_waits_for_retarget" {
				t.Fatalf("land group = %+v", group)
			}
			retargeted := top
			retargeted.BaseRef = botBranch
			in = botInput([]mergewindow.PullRequest{retargeted}, 4)
			in.Mode = mergebot.ModeLand
			group = mergebot.Build(in)
			if !slices.Equal(botMembers(group), []int{31}) || len(group.LeftOut) != 0 {
				t.Fatalf("retargeted group = %+v", group)
			}
		})
	}
}
