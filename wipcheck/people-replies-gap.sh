#!/usr/bin/env bash
# people-replies-gap.sh COMMIT: how long a listener takes to take the durable over from the listener of COMMIT, against the same between two listeners of COMMIT
set -uo pipefail
export GOMAXPROCS=8
x=$(mktemp -d)
git worktree add -q --detach "$x/older" "$1" || exit 1
go -C "$x/older/packages/envoy" build -tags testhooks -o "$x/older-listener" ./cmd/listener; rc=$?
printf 'REPLIES_OLDER_BUILD_EXIT %d of %s\n' "$rc" "$(git -C "$x/older" rev-parse HEAD)"; [ "$rc" = 0 ] || exit 1
export OLDER_LISTENER="$x/older-listener"
cat > packages/envoy/cmd/listener/zz_replies_gap_test.go <<'GO'
package main

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheGapOfATakeOver(t *testing.T) {
	this, older := cmdtest.Build(t, "envoy-listener"), os.Getenv("OLDER_LISTENER")
	for _, row := range []struct{ name, from, to string }{{"older-to-older", older, older}, {"older-to-this", older, this}, {"this-to-this", this, this}, {"this-to-older", this, older}} {
		t.Run(row.name, func(t *testing.T) {
			machine := "gap-" + row.name
			_, uri := testnats.Start(t)
			listenertest.Provision(t, uri, nil)
			publisher := connectStreamOwner(t, uri)
			read := func() *natsgo.ConsumerInfo {
				info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(machine))
				if err != nil {
					t.Fatalf("read the durable: %v", err)
				}
				return info
			}
			first := startListenerProcessAsIs(t, row.from, uri, machine)
			first.waitHealthy(t)
			stop := make(chan struct{})
			var storing sync.WaitGroup
			storing.Go(func() {
				for n := 0; ; n++ {
					subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_gap_%d", n))
					if _, err := publisher.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, fmt.Sprintf("gap-%s-%d", row.name, n)))); err != nil {
						t.Errorf("store: %v", err)
						return
					}
					select {
					case <-stop:
						return
					case <-time.After(100 * time.Millisecond):
					}
				}
			})
			next := startListenerProcessAsIs(t, row.to, uri, machine)
			testwait.Until(t, "the next listener to stand by", func() (map[string]any, bool) {
				h := next.health(t)
				return h, h["role"] == "standby"
			})
			time.Sleep(3 * time.Second)
			signalled := first.Terminate(t)
			first.WaitExit(t, "SIGTERM")
			exited := time.Now()
			last := read()
			moved := testwait.Until(t, "the next listener to be bound", func() (*natsgo.ConsumerInfo, bool) {
				info := read()
				return info, info.PushBound
			})
			bound := time.Now()
			testwait.Until(t, "the next listener to have a message sent", func() (*natsgo.ConsumerInfo, bool) {
				info := read()
				return info, info.Delivered.Consumer > last.Delivered.Consumer
			})
			sent := time.Now()
			testwait.Until(t, "the acknowledgements to pass the last delivery of the one before", func() (*natsgo.ConsumerInfo, bool) {
				info := read()
				return info, info.AckFloor.Stream > last.Delivered.Stream
			})
			t.Logf("REPLIES_GAP %s: exit %s after SIGTERM with %d unacknowledged, bound %s after the exit, a message sent %s after, acknowledged past the old deliveries %s after, at %s", row.name, exited.Sub(signalled).Round(time.Millisecond), last.NumAckPending,
				bound.Sub(exited).Round(time.Millisecond), sent.Sub(exited).Round(time.Millisecond), time.Since(exited).Round(time.Millisecond), moved.Config.DeliverSubject)
			close(stop)
			storing.Wait()
		})
	}
}
GO
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 25m -run '^TestTheGapOfATakeOver$' ./cmd/listener/ > "$x/l.log" 2>&1; l=$?
grep -hE 'REPLIES_GAP|^ *--- |^(ok|FAIL|panic)|zz_replies_gap_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:' "$x/l.log" | cut -c1-420
echo "REPLIES_GAP_EXIT $l"; exit $l
