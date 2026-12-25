package nativeclient_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell3PositionConfirmationCountsStayOnSessionLoop(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{})
	release := make(chan struct{})
	conflict := make(chan struct{}, 1)
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), func(cfg *nativeclient.SessionConfig) {
		cfg.OnCount = func(c nativeclient.Count) {
			switch c.Reason {
			case nativeclient.CountControlRefused:
				close(entered)
				<-release
			case nativeclient.CountPositionConflict:
				conflict <- struct{}{}
			}
		}
	}, nil)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	n := contextID(t, "scope-n")
	floor := positionAt(n, 7, 7)
	b := &fakeBucket{}
	b.put(t, *floor)
	b.staleReads = []nativeclient.PositionRead{{Position: floor, Revision: 0}}
	r.mu.Lock()
	r.buckets[n] = b
	r.mu.Unlock()
	r.inject(&nats.Msg{Subject: controlSubject(), Data: []byte(`{"v":1,"type":"replay"}`)})
	testwait.Receive(t, "loop count callback held", entered)
	moved := make(chan error, 1)
	go func() {
		_, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
		moved <- err
	}()
	testwait.Until(t, "position conflict reaches serialized count or next confirmation", func() (int, bool) { n := len(b.taken()); return n, n >= 4 || len(conflict) > 0 })
	if len(conflict) != 0 {
		t.Fatal("position confirmation called OnCount concurrently with the session loop's callback")
	}
	close(release)
	testwait.Receive(t, "serialized position conflict", conflict)
	if err := testwait.Receive(t, "scope change", moved); err != nil {
		t.Fatal(err)
	}
}
