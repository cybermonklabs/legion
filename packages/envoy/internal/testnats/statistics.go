//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// statisticsHeld reports a running member that holds no JetStream statistics of a running member,
// its own included, or holds it offline, or nil when none does, reading each running member's
// records with read: nats-server's own (peerRecords) for AwaitReady. metaReady requires it, so when
// AwaitReady returns, whichever member leads the meta group can place a stream's copies on every
// running member; AwaitReady's settled routes keep that so for a later create, raise or restore,
// except after a drop of every pool connection between two members.
//
// nats-server v2.15.1's meta leader places a stream's copies, and places one on a member only
// while it holds that member's JetStream configuration and statistics: a member without them it
// discards as offline (server/jetstream_cluster.go:10763-10767, server/server.go:407-412), and
// with too few members left it refuses the create or the raise, "no suitable peers for placement,
// peer offline". A member's statistics reach the others in its STATSZ (server/events.go:1776-1803),
// which it sends 250 ms after its start, then at twice the last interval up to 10 s
// (server/events.go:1122-1153); the registration of a route between two members records none
// (server/route.go:2372-2389). The meta leader's count of online peers, JetStreamClusterPeers
// (server/jetstream_cluster.go:947-974), reads that leader's record alone, so the leader can hold
// every member's statistics while another still lacks a peer's.
// A meta group that elects that member can refuse a create or raise.
func (c *Cluster) statisticsHeld(read func(*natsserver.Server) (map[string]peerRecord, error)) error {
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
		records, err := read(srv)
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
				return statisticsMissing{observer: c.Name(i), member: name}
			}
		}
	}
	return nil
}

// statisticsMissing is statisticsHeld's refusal of a running member, observer, whose record of a
// running member, member, its own included, holds no JetStream statistics. It is a comparable
// value, so a caller tells which record was refused by the pair it names rather than by its text.
type statisticsMissing struct{ observer, member string }

func (e statisticsMissing) Error() string {
	if e.observer == e.member {
		return "member " + e.member + " holds no JetStream statistics in its own record"
	}
	return fmt.Sprintf("member %s holds no JetStream statistics of member %s: none of %s's STATSZ has reached it since the route between them registered", e.observer, e.member, e.member)
}

// peerRecord is what a member holds of one member, its own record included: whether it holds that
// member offline, and whether it holds that member's JetStream configuration and statistics.
type peerRecord struct {
	offline    bool
	statistics bool
}

// peerRecords is srv's record of each member it knows, by server name (nodeToInfo, recordsIn).
func peerRecords(srv *natsserver.Server) (map[string]peerRecord, error) {
	nodes, err := nodeToInfo(srv)
	if err != nil {
		return nil, err
	}
	return recordsIn(nodes)
}

// recordsIn is the record of each member nodes holds, by server name: whether it holds that
// member offline, and whether it holds both that member's JetStream configuration and its
// statistics, the two its meta leader places a copy by (server/server.go:407-412). A record
// without the name, offline, cfg and stats fields is its error, naming them.
func recordsIn(nodes *sync.Map) (map[string]peerRecord, error) {
	var err error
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
