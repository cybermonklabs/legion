package nativeclient_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The host hands a role back while its first claim has no answer yet. The held that comes then is given up as
// the host asked: by a hand-back.
func TestHi18AHandBackBeforeTheFirstAnswer(t *testing.T) {
	for _, late := range []time.Duration{3 * time.Second, 30 * time.Second} {
		t.Run(late.String(), func(t *testing.T) {
			hi(t, func(t *testing.T) {
				r := newRig(t, reviewer)
				r.svc.treat = func(q request, n int) *treatment {
					if q.Verb == native.RoleCallVerbClaim && n == 1 {
						return &treatment{delay: late}
					}
					return nil
				}
				r.start(t)
				after(time.Second)
				r.HandBack(reviewer)
				after(3 * time.Minute)
				releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
				t.Logf("%d releases, lease %+v", len(releases), r.svc.leases[reviewer])
				for _, q := range releases {
					t.Logf("released at %s by %q", q.At, q.release.Mode)
					if q.release.Mode != native.RoleReleaseModeHandBack {
						t.Errorf("the host handed the role back, and it goes by %q", q.release.Mode)
					}
				}
			})
		})
	}
}

// The host lets a role go and asks for it again at once, while its claim waits for its repeat.
func TestHi19AClaimAfterALongWait(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		dead := true
		r.svc.treat = func(q request, n int) *treatment {
			if q.Verb == native.RoleCallVerbClaim && dead {
				return &treatment{loseRequest: true}
			}
			return nil
		}
		r.start(t)
		after(20 * time.Minute)
		r.svc.with(func() { dead = false })
		at := time.Now()
		r.Release(reviewer)
		_ = r.Claim(reviewer, false)
		after(6 * time.Minute)
		for _, q := range r.svc.sent(native.RoleCallVerbClaim, reviewer) {
			if q.At.After(at) || q.At.Equal(at) {
				t.Logf("the next claim goes %s after the host asked", q.At.Sub(at))
				if q.At.Sub(at) > 10*time.Second {
					t.Errorf("the claim that the host asked for waits %s", q.At.Sub(at))
				}
				return
			}
		}
		t.Error("no claim went out")
	})
}

// The host lets a role go while there is no connection.
func TestHi20AReleaseWithoutAConnection(t *testing.T) {
	hi(t, func(t *testing.T) {
		r := newRig(t, reviewer)
		r.start(t)
		after(time.Second)
		r.svc.lose(nil)
		r.HandBack(reviewer)
		after(time.Minute)
		releases := r.svc.sent(native.RoleCallVerbRelease, reviewer)
		if len(releases) != 1 || releases[0].release.Mode != native.RoleReleaseModeHandBack {
			t.Errorf("%d releases: %+v", len(releases), releases)
		}
	})
}
