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

type statisticsMissing struct{ observer, member string }

func (e statisticsMissing) Error() string {
	if e.observer == e.member {
		return "member " + e.member + " holds no JetStream statistics in its own record"
	}
	return fmt.Sprintf("member %s holds no JetStream statistics of member %s: none of %s's STATSZ has reached it since the route between them registered", e.observer, e.member, e.member)
}

type peerRecord struct {
	offline    bool
	statistics bool
}

func peerRecords(srv *natsserver.Server) (map[string]peerRecord, error) {
	nodes, err := nodeToInfo(srv)
	if err != nil {
		return nil, err
	}
	return recordsIn(nodes)
}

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

func nodeToInfo(srv *natsserver.Server) (*sync.Map, error) {
	field := reflect.ValueOf(srv).Elem().FieldByName("nodeToInfo")
	if !field.IsValid() || field.Type() != reflect.TypeFor[sync.Map]() {
		return nil, errors.New("nats-server's Server holds no nodeToInfo sync.Map, the record of the members its meta leader places copies by (nats-server v2.15.1 server/server.go:391-412)")
	}
	return (*sync.Map)(unsafe.Pointer(field.UnsafeAddr())), nil
}
