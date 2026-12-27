package testnats

import (
	"fmt"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// SaysOf is what each server of c holds of stream and of its consumer now, "" for every one of either:
// its state, its leader and its replicas, asked of the servers in this process and not over a
// connection, for a failure whose request got no answer. A server that does not report within ten
// seconds is named as such.
func (c *Cluster) SaysOf(stream, consumer string) string {
	var out strings.Builder
	for _, s := range c.Servers {
		said := make(chan string, 1)
		go func() { said <- s.saysOf(stream, consumer) }()
		select {
		case says := <-said:
			fmt.Fprintf(&out, "server %s: %s\n", s.Name(), says)
		case <-time.After(10 * time.Second):
			fmt.Fprintf(&out, "server %s: no report within 10s\n", s.Name())
		}
	}
	return out.String()
}

func (s *Server) saysOf(stream, consumer string) string {
	srv := s.natsServer()
	if srv == nil {
		return "stopped, or not in this process"
	}
	js, err := srv.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true, Consumer: true})
	if err != nil {
		return "no JetStream report: " + err.Error()
	}
	var held []string
	for _, account := range js.AccountDetails {
		for _, st := range account.Streams {
			if stream != "" && st.Name != stream {
				continue
			}
			held = append(held, fmt.Sprintf("stream %s of %s to sequence %d, %s", st.Name, account.Name, st.State.LastSeq, saysOfCluster(st.Cluster)))
			for _, info := range st.Consumer {
				if consumer != "" && info.Name != consumer {
					continue
				}
				held = append(held, fmt.Sprintf("its consumer %s delivered to %d, %d pending, %d unacknowledged, %d pulls waiting, %s",
					info.Name, info.Delivered.Stream, info.NumPending, info.NumAckPending, info.NumWaiting, saysOfCluster(info.Cluster)))
			}
		}
	}
	if len(held) == 0 {
		return "holds neither"
	}
	return strings.Join(held, "; ")
}

func saysOfCluster(c *natsserver.ClusterInfo) string {
	if c == nil {
		return "no replica group"
	}
	if c.Leader == "" {
		return "no leader"
	}
	var peers []string
	for _, p := range c.Replicas {
		peers = append(peers, fmt.Sprintf("%s current=%t offline=%t lag=%d", p.Name, p.Current, p.Offline, p.Lag))
	}
	return fmt.Sprintf("leader %s, replicas [%s]", c.Leader, strings.Join(peers, ", "))
}
