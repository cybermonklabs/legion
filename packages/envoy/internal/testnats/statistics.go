//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// AwaitStatistics waits until every running member holds the JetStream statistics of every running
// member, its own included, and holds none of them offline (statisticsHeld), until the end of a
// wait on a server's own fact (testDeadline). AwaitReady calls it after the reply routes are in
// place, and a test may also call it directly before a step that creates or raises a stream or a
// bucket to more than one copy, so the step's placement does not depend on which member leads the
// meta group when it lands.
//
// nats-server v2.15.1's meta leader places a stream's copies, and places one on a member only
// while it holds that member's JetStream configuration and statistics: a member without them it
// discards as offline (server/jetstream_cluster.go:10763-10767, server/server.go:407-412), and
// with too few members left it refuses the create or the raise, "no suitable peers for placement,
// peer offline". A member's statistics reach the others in its STATSZ (server/events.go:1776-1803),
// which it sends 250 ms after its start, then at twice the last interval up to 10 s
// (server/events.go:1122-1153); the registration of a route between two members records none
// (server/route.go:2372-2389). metaReady reads the meta leader's record alone, through
// JetStreamClusterPeers (server/jetstream_cluster.go:947-974), so without this wait another member
// may still hold none of a peer's statistics when AwaitReady returns (in CI, 26 of 672 fresh
// three-member clusters had such a member then, each for up to 850 ms), and a meta group that
// elects that member in the meantime refuses a three-copy create or raise.
func (c *Cluster) AwaitStatistics(t testing.TB) {
	t.Helper()
	until(t, boundOf(t), "every running member to hold every running member's JetStream statistics", func() (error, bool) {
		err := c.statisticsHeld()
		return err, err == nil
	})
}

// statisticsHeld reports a running member that holds no JetStream statistics of a running member,
// or holds it offline, or nil when none does.
func (c *Cluster) statisticsHeld() error {
	var running []string
	for i, server := range c.Servers {
		if server.running() {
			running = append(running, c.Name(i))
		}
	}
	for i, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		records, err := peerRecords(srv)
		if err != nil {
			return fmt.Errorf("member %s: %w", c.Name(i), err)
		}
		for _, name := range running {
			record, ok := records[name]
			switch {
			case !ok:
				return fmt.Errorf("member %s holds no record of member %s", c.Name(i), name)
			case record.offline:
				return fmt.Errorf("member %s holds member %s offline", c.Name(i), name)
			case !record.statistics:
				return fmt.Errorf("member %s holds no JetStream statistics of member %s: none of %s's STATSZ has reached it since the route between them registered", c.Name(i), name, name)
			}
		}
	}
	return nil
}

// peerRecord is what a member holds of one member, its own record included: whether it holds that
// member offline, and whether it holds that member's JetStream configuration and statistics.
type peerRecord struct {
	offline    bool
	statistics bool
}

// peerRecords is srv's record of each member it knows, by server name (nodeToInfo). A record
// without the name, offline, cfg and stats fields is its error, naming them.
func peerRecords(srv *natsserver.Server) (map[string]peerRecord, error) {
	nodes, err := nodeToInfo(srv)
	if err != nil {
		return nil, err
	}
	records := map[string]peerRecord{}
	nodes.Range(func(_, value any) bool {
		node := reflect.ValueOf(value)
		if node.Kind() != reflect.Struct {
			err = fmt.Errorf("nats-server's nodeToInfo holds a %T, not the nodeInfo its meta leader places copies by (nats-server v2.15.1 server/server.go:391-412)", value)
			return false
		}
		name, offline, config, stats := node.FieldByName("name"), node.FieldByName("offline"), node.FieldByName("cfg"), node.FieldByName("stats")
		if name.Kind() != reflect.String || offline.Kind() != reflect.Bool || config.Kind() != reflect.Pointer || stats.Kind() != reflect.Pointer {
			err = fmt.Errorf("nats-server's %T holds no name, offline, cfg and stats, the fields its meta leader places copies by (nats-server v2.15.1 server/server.go:391-412)", value)
			return false
		}
		records[name.String()] = peerRecord{offline: offline.Bool(), statistics: !config.IsNil() && !stats.IsNil()}
		return true
	})
	return records, err
}

// nodeToInfo is nats-server's record of each member srv knows (server/server.go:391-412,
// v2.15.1), the record its meta leader places copies by. nats-server does not export it, so it is
// read through reflect, as connLockOf reads nats.go's connection lock; a nats-server whose Server
// holds no such field is its error, naming it.
func nodeToInfo(srv *natsserver.Server) (*sync.Map, error) {
	field := reflect.ValueOf(srv).Elem().FieldByName("nodeToInfo")
	if !field.IsValid() || field.Type() != reflect.TypeFor[sync.Map]() {
		return nil, errors.New("nats-server's Server holds no nodeToInfo sync.Map, the record of the members its meta leader places copies by (nats-server v2.15.1 server/server.go:391-412)")
	}
	return (*sync.Map)(unsafe.Pointer(field.UnsafeAddr())), nil
}
