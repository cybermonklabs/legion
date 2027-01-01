#!/usr/bin/env bash
# people-replies-lost.sh COMMIT: how long nobody receives after the holder stops answering with its connection still open, as after a lost node, on a server with the ping times of the hub
set -uo pipefail
export GOMAXPROCS=8
x=$(mktemp -d)
git worktree add -q --detach "$x/older" "$1" || exit 1
go -C "$x/older/packages/envoy" build -tags testhooks -o "$x/older-listener" ./cmd/listener; rc=$?
printf 'REPLIES_OLDER_BUILD_EXIT %d of %s\n' "$rc" "$(git -C "$x/older" rev-parse HEAD)"; [ "$rc" = 0 ] || exit 1
export OLDER_LISTENER="$x/older-listener"
cat > packages/envoy/cmd/listener/zz_replies_lost_test.go <<'GO'
package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheGapAfterALostHolder(t *testing.T) {
	this, older := cmdtest.Build(t, "envoy-listener"), os.Getenv("OLDER_LISTENER")
	for _, row := range []struct{ name, from, to string }{{"older-to-older", older, older}, {"older-to-this", older, this}, {"this-to-this", this, this}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			machine := "lost-" + row.name
			_, uri := testnats.StartConfig(t, "jetstream {}\nping_interval: \"20s\"\nping_max: 2\n", []string{"-js"}, true)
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
					subject := fmt.Sprintf("notifications.team.lost-%d", n)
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
			if err := first.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Cmd.Process.Signal(syscall.SIGCONT) })
			lost := time.Now()
			mark, err := publisher.JS().Publish("notifications.team.lost-mark", marshalListenerEnvelope(t, listenerTestEnvelope("notifications.team.lost-mark", "mark-"+row.name)))
			if err != nil {
				t.Fatal(err)
			}
			at := testwait.Until(t, "the next listener to acknowledge a message stored after the loss", func() (*natsgo.ConsumerInfo, bool) {
				info := read()
				return info, info.AckFloor.Stream >= mark.Sequence
			})
			t.Logf("REPLIES_LOST %s: a message stored after the loss was acknowledged %s after it, at %s", row.name, time.Since(lost).Round(100*time.Millisecond), at.Config.DeliverSubject)
			for _, line := range []string{"receiving beside it", "waiting for its binding to end", "durable push binding ended", "durable receiving", "durable moved"} {
				for log := range strings.SplitSeq(next.Output.String(), "\n") {
					if strings.Contains(log, line) {
						t.Logf("REPLIES_LOST %s log %.420s", row.name, log)
					}
				}
			}
			close(stop)
			storing.Wait()
		})
	}
}
GO
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 25m -run '^TestTheGapAfterALostHolder$' ./cmd/listener/ > "$x/l.log" 2>&1; l=$?
grep -hE 'REPLIES_LOST|^ *--- |^(ok|FAIL|panic)|zz_replies_lost_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:' "$x/l.log" | cut -c1-420
echo "REPLIES_LOST_EXIT $l"; exit $l
