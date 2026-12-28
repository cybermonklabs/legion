package nativeclient_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCloseWaitsForARoleThatStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.config.Rights = nativeclient.Rights{}
	var claimer atomic.Uint64
	starts, goOn := make(chan struct{}), make(chan struct{})
	r.config.Clock = clocktest.WithNow(clock.Real(), func() time.Time {
		if claimer.CompareAndSwap(goroutinetest.ID(), 0) {
			close(starts)
			<-goOn
		}
		return time.Now()
	})
	r.start(t)

	claimed, closed := make(chan error, 1), make(chan struct{})
	go func() {
		claimer.Store(goroutinetest.ID())
		claimed <- r.Claim(reviewer, false)
	}()
	testwait.Receive(t, "the start of the role's loop", starts)
	go func() {
		defer close(closed)
		r.Close()
	}()
	returned := testwait.Until(t, "Close waits or returns", func() (bool, bool) {
		select {
		case <-closed:
			return true, true
		default:
		}
		for _, id := range goroutinetest.Running("(*Session).Close(") {
			if trace, live := goroutinetest.Trace(id); live && strings.Contains(trace, "sync.(*Mutex).Lock") {
				return false, true
			}
		}
		return false, false
	})
	if returned {
		t.Error("Close returned while the loop of a role was starting")
	}
	close(goOn)
	if err := testwait.Receive(t, "the claim", claimed); err != nil {
		t.Errorf("the claim that began before Close: %v", err)
	}
	testwait.Receive(t, "Close", closed)
	if err := r.Claim(reviewer, false); err == nil {
		t.Error("a session that has ended takes a claim")
	}
}
