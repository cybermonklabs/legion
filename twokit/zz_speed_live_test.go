//go:build natslive

package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats/ownmail/mailservices"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestSpeed(t *testing.T) {
	const topic = "notifications.dispatch.issue.ACME.>"
	e := startEnvoy(t)
	p := newReceiver(t, "speed")
	var mu sync.Mutex
	sent, got := map[string]time.Time{}, map[string]time.Duration{}
	e.startsFollowing(t, p, topic)
	p.awaits(t, "the gap of its first start", func() bool { return len(p.taken("gap")) > 0 })
	p.set(nil, func(one post) {
		mu.Lock()
		defer mu.Unlock()
		if at, is := sent[one.EventID]; is {
			got[one.EventID] = time.Since(at)
		}
	})
	burst := func(name string, n int, during func()) {
		if during != nil {
			go during()
		}
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		began := time.Now()
		for i := range n {
			<-tick.C
			text := fmt.Sprint(name, "-", i)
			mu.Lock()
			sent["e-"+text] = time.Now()
			mu.Unlock()
			e.comments(t, "ACME", text)
		}
		took := time.Since(began)
		delays := func() (all []time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			for id, d := range got {
				if strings.HasPrefix(id, "e-"+name+"-") {
					all = append(all, d)
				}
			}
			slices.Sort(all)
			return all
		}
		p.awaits(t, name, func() bool { return len(delays()) == n })
		all := delays()
		t.Logf("RESULT %s: %d messages sent in %v, median %v, p99 %v, longest %v", name, n, took.Round(time.Millisecond), all[n/2], all[n*99/100], all[n-1])
	}
	burst("steady", 600, nil)
	burst("silent", 600, func() {
		time.Sleep(3 * time.Second)
		e.stopReading()
		time.Sleep(5 * time.Second)
		_, token := testnatscallout.ServiceToken(t, readAccount, time.Now())
		e.stopReading = mailservices.Read(t, e.urls, token, clock.Real())
	})
}
