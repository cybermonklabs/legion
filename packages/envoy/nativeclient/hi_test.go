package nativeclient_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func hi(t *testing.T, f func(t *testing.T)) { synctest.Test(t, f) }

func hiTrace(r *rig, role nativeclient.Role, from time.Time) string {
	var b strings.Builder
	r.svc.with(func() {
		for _, q := range r.svc.requests {
			if q.Verb != native.HeartbeatVerb && q.Role == role && !q.At.Before(from) && q.At.Sub(from) < 5*time.Minute {
				fmt.Fprintf(&b, "%.1f %s%s ", q.At.Sub(from).Seconds(), q.Verb, map[string]string{native.RoleClaimModeHard: "!", native.RoleClaimModeSoft: ""}[q.claim.Mode])
			}
		}
	})
	b.WriteString("| ")
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	for _, w := range r.host.words {
		if w.Role == role && !w.At.Before(from) {
			fmt.Fprintf(&b, "%.1f %s ", w.At.Sub(from).Seconds(), w.Kind)
		}
	}
	return b.String()
}

func hiHolds(l lease) bool {
	return l.session == mySession && l.process == myProcess && !l.free && !l.handedBack
}

func hiKeeps(*given) *nativeclient.Answer { return nil }

func hiUnavailable(verb string, wait time.Duration) *treatment {
	return &treatment{answer: unavailable(verb, wait)}
}
