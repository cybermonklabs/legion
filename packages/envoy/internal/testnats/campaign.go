//go:build odatrace && unix

package testnats

import (
	"fmt"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// Campaigning has each running member campaign its leaderless groups (Server.MeasureCampaign) at
// once and then every second, until the stop it returns is called. A group a member recovers at its
// start waits out its election timeout, 4 to 9 s, before its first vote. A campaign's timeout is
// 100 to 800 ms, so each campaign ends before the next tick could reset it. Stop may be called
// more than once.
func (c *Cluster) Campaigning() (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			for _, server := range c.Servers {
				if srv := server.natsServer(); srv != nil {
					srv.MeasureCampaign()
				}
			}
			select {
			case <-done:
				return
			case <-tick.C:
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(done)
		<-stopped
	})
}

func (c *Cluster) MoveMetaLeader(t testing.TB, i int) {
	t.Helper()
	target := c.Servers[i].natsServer()
	if target == nil {
		t.Fatalf("member %s is not running, so it cannot lead the meta group", c.Name(i))
	}
	preferred := target.NodeName()
	until(t, boundOf(t), fmt.Sprintf("member %s to lead the JetStream meta group", c.Name(i)), func() (string, bool) {
		leader := c.MetaLeader()
		switch {
		case leader == i:
			return "it leads", true
		case leader < 0:
			return "no running member leads the meta group", false
		}
		srv := c.Servers[leader].natsServer()
		if srv == nil {
			return fmt.Sprintf("the meta leader %s stopped", c.Name(leader)), false
		}
		if err := srv.MeasureStepDownMeta(preferred); err != nil {
			return fmt.Sprintf("the meta leader %s did not step down: %v", c.Name(leader), err), false
		}
		return fmt.Sprintf("the meta leader %s stepped down for %s", c.Name(leader), c.Name(i)), false
	})
	c.AwaitReady(t)
}

func (c *Cluster) ObserveFollowers(t testing.TB, stream, consumer string) []string {
	t.Helper()
	var observed []string
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil || srv.JetStreamIsConsumerLeader(natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, consumer) {
			continue
		}
		if !srv.MeasureObserveConsumer(natsserver.DEFAULT_GLOBAL_ACCOUNT, stream, consumer) {
			t.Fatalf("member %s holds no copy of consumer %s on %s to observe, or leads it", c.Name(i), consumer, stream)
		}
		observed = append(observed, c.Name(i))
	}
	return observed
}
