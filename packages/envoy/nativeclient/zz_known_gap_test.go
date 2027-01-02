package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// The holder has heard of a gap and its host has it. Every later start of a role service pushes for that gap once more. The host hears nothing new.
func TestZZAGapThatTheHostHasComesNotAgainWithARestart(t *testing.T) {
	playReal(t, func(t *testing.T, r *realRig) {
		svc := r.real
		svc.world.Private("SECRET", rolelease.No)
		svc.sendFrom(reviewer, "hidden", "SECRET")
		svc.world.Pass(rolelease.CopyAge - time.Minute)
		r.start(t)
		after(10 * time.Minute)
		wantTexts(t, r.rig, reviewer, "gap")
		reads := func() (n int) {
			for _, c := range svc.calls {
				if c.verb == native.RoleCallVerbCatchup {
					n++
				}
			}
			return n
		}
		pushes := func() int { return len(svc.world.Pushes()) }
		for i := range 5 {
			readsBefore, pushesBefore := reads(), pushes()
			svc.startsEngine()
			after(time.Hour)
			t.Logf("ZZL start %d: %d pushes, %d reads, the host has %q", i+1, pushes()-pushesBefore, reads()-readsBefore, r.host.texts(reviewer))
		}
		wantTexts(t, r.rig, reviewer, "gap")
		svc.sendFrom(reviewer, "hidden too", "SECRET")
		svc.world.Pass(rolelease.CopyAge)
		after(10 * time.Minute)
		wantTexts(t, r.rig, reviewer, "gap", "gap")
	}, reviewer)
}
