package nativeclient_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleservice"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/nativeclient"
)

func (s *realService) setsMailboxBack(texts ...string) {
	s.t.Helper()
	s.world.Mail.Lose()
	s.group(func(g *roleservice.Group) { g.RestoredAt = time.Now() })
	s.startsEngine()
	for _, text := range texts {
		s.send(reviewer, text)
	}
}

func TestRealServiceAMailboxIsSetBackUnderASessionThatHasReadFurther(t *testing.T) {
	old, news := []string{"one", "two", "three"}, readingTexts(1, 8)
	for name, answers := range map[string]func(*given) *nativeclient.Answer{
		"the host has handled what it had": handles,
		"the host works on what it had":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				for _, text := range old {
					r.real.send(reviewer, text)
				}
				r.host.answers = answers
				r.start(t)
				after(10 * time.Second)
				wantTexts(t, r.rig, reviewer, old...)
				r.real.setsMailboxBack(news...)
				after(time.Second)
				for range 10 {
					for _, g := range r.host.open(reviewer) {
						r.host.answer(g, nativeclient.Handled)
					}
					after(20 * time.Second)
				}
				wantTexts(t, r.rig, reviewer, slices.Concat(old, []string{"gap"}, news)...)
				r.wantAllRead(t, reviewer)
			}, reviewer)
		})
	}
}

// TestRealServiceTheConnectionBreaksBetweenARestoreAndItsRead holds a limit in its last two runs: on a new connection a
// gap that the host has not saved waits for its old place, since no page tells a restore from a message that expired.
// The two or sixteen old messages had the numbers that the new ones begin with, so that place is behind the second or
// behind the last new one.
func TestRealServiceTheConnectionBreaksBetweenARestoreAndItsRead(t *testing.T) {
	for _, run := range []struct {
		name    string
		old     int
		answers func(*given) *nativeclient.Answer
		want    []string
	}{
		{"the host works on the gap", 2, func(g *given) *nativeclient.Answer {
			if g.Text == "gap" {
				return nil
			}
			return &nativeclient.Handled
		}, []string{"gap", "1", "2", "3"}},
		{"the host has put the gap off", 2, func(g *given) *nativeclient.Answer {
			if g.Text == "gap" {
				return &nativeclient.NotNow
			}
			return &nativeclient.Handled
		}, []string{"gap", "1", "2", "gap", "3"}},
		{"the host has no room for the gap", 16, nil, []string{"1", "2", "3", "gap"}},
	} {
		t.Run(run.name, func(t *testing.T) {
			playReal(t, func(t *testing.T, r *realRig) {
				var old []string
				for _, number := range readingTexts(1, run.old) {
					old = append(old, "old "+number)
					r.real.send(reviewer, "old "+number)
				}
				isLost := false
				r.real.treat = func(c *realCall, _ int) *realTreatment {
					return &realTreatment{loseAnswer: isLost && c.verb == native.RoleCallVerbCatchup && strings.Contains(c.body, `"after":0`)}
				}
				r.host.answers = run.answers
				r.start(t)
				after(10 * time.Second)
				wantTexts(t, r.rig, reviewer, old...)
				isLost = true
				r.real.setsMailboxBack("1", "2", "3")
				after(time.Second)
				isLost = false
				r.real.breaks()
				hostAnswers(r.rig, handles)
				after(3 * time.Second)
				for _, g := range r.host.open(reviewer) {
					r.host.answer(g, nativeclient.Handled)
				}
				after(time.Minute)
				wantTexts(t, r.rig, reviewer, slices.Concat(old, run.want)...)
				r.wantAllRead(t, reviewer)
			}, reviewer)
		})
	}
}
