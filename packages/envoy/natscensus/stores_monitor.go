package natscensus

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"time"
)

const (
	storesWait        = 30 * time.Second
	storesAnswerBound = 64 << 20
)

// ReadMonitoredStores asks the monitoring port of each server about its JetStream, all servers at the same
// time, and gives what FindStoredReaders reads, in the order of servers. It signs in nowhere. Each request
// waits wait, 30 seconds where it is 0: a server writes every consumer that it has into one answer.
//
// It refuses a server that has no address, does not answer, answers with an error or with more than 64 MiB, or
// is not ready before the answer and after it: a server lists only some of its streams while it starts and
// while it ends. Beside a refusal it gives the answers of the other servers.
func ReadMonitoredStores(ctx context.Context, servers []MonitoredServer, wait time.Duration) ([]JSZ, error) {
	if len(servers) == 0 {
		return nil, ErrNoServer
	}
	if wait < 0 {
		return nil, fmt.Errorf("natscensus: a wait of %s", wait)
	}
	data, errs := make([][]byte, len(servers)), make([]error, len(servers))
	eachMonitor(servers, cmp.Or(wait, storesWait), storesAnswerBound, func(i int, m monitor) { data[i], errs[i] = m.jetStream(ctx) })
	answers := make([]JSZ, 0, len(servers))
	for i, server := range servers {
		if errs[i] == nil {
			answers = append(answers, JSZ{Server: server.Name, Data: data[i]})
		}
	}
	return answers, refusalOf(errs)
}

func (m monitor) jetStream(ctx context.Context) ([]byte, error) {
	if err := m.ready(ctx); err != nil {
		return nil, err
	}
	data, err := m.get(ctx, "/jsz", url.Values{
		"accounts": {"true"}, "streams": {"true"}, "consumers": {"true"}, "direct-consumers": {"true"}, "config": {"true"},
	})
	if err != nil {
		return nil, err
	}
	return data, m.ready(ctx)
}
