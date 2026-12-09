//go:build unix

package testnats

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// The JetStream meta group is not ready (metaReady) while any running member's record of any
// running member, its own included, lacks that member's JetStream statistics, so whichever member
// leads once AwaitReady returns can place a copy on every running member. Each row is one such
// record of the running cluster, n² of them for its n members, and withholds that record's
// statistics from the cluster's reads (statisticsMask) until the row restores it, whatever reaches
// the observer meanwhile. Once the meta group's Raft state is ready, metaReady must refuse naming
// that record, and a nil fails the row at once. The row then restores the statistics, and AwaitReady
// must return with the observer's own record of the member online and holding its statistics.
func TestTheClustersStatisticsAreHeldOnceEveryMemberHoldsEveryMembersStatistics(t *testing.T) {
	t.Parallel()
	cluster := StartCluster(t, 3)
	mask := &statisticsMask{}
	cluster.readRecords = mask.read
	pairs := make([]recordPair, 0, len(cluster.Servers)*len(cluster.Servers))
	for i, observer := range cluster.Servers {
		if !observer.running() {
			continue
		}
		for j, member := range cluster.Servers {
			if member.running() {
				pairs = append(pairs, recordPair{observer: cluster.Name(i), member: cluster.Name(j)})
			}
		}
	}
	if len(pairs) != 9 {
		t.Fatalf("the running members hold %d records of each other (%v), want 9: each of the three members' record of each, its own included", len(pairs), pairs)
	}
	for _, pair := range pairs {
		t.Run(pair.observer+"'s record of "+pair.member, func(t *testing.T) {
			want := statisticsMissing{observer: pair.observer, member: pair.member}
			mask.withhold(pair)
			refusal := until(t, boundOf(t), "metaReady to refuse "+pair.observer+"'s record of "+pair.member+", with its statistics withheld, or to answer nil", func() (error, bool) {
				err := cluster.metaReady()
				return err, err == nil || err == want
			})
			if refusal == nil {
				t.Fatalf("with statistics withheld from %s's record of %s, metaReady = nil, want %q", pair.observer, pair.member, want)
			}

			mask.restore()
			cluster.AwaitReady(t)
			srv := cluster.Servers[cluster.Member(pair.observer)].natsServer()
			if srv == nil {
				t.Fatalf("after AwaitReady, member %s is stopped", pair.observer)
			}
			records, err := peerRecords(srv)
			if err != nil {
				t.Fatal(err)
			}
			if record, ok := records[pair.member]; !ok || !record.statistics || record.offline {
				t.Fatalf("after AwaitReady, %s's record of %s is %+v (present %t), want its statistics, online", pair.observer, pair.member, record, ok)
			}
		})
	}
}

// recordPair names one running member's record of one running member: the observer's record of
// the member, the observer's record of itself among them.
type recordPair struct{ observer, member string }

// statisticsMask is a Cluster's readRecords for a test. Each read is the member's own records,
// read afresh (peerRecords), except that it withholds statistics from one selected record until
// restore, whatever STATSZ the observer has had. It names the observer by its server name, not by
// its *natsserver.Server, since AwaitReady can restart a mute member as a server of its own.
// Before withhold it withholds nothing.
type statisticsMask struct {
	withheld atomic.Pointer[recordPair]
}

// withhold withholds the statistics of pair's record from every read until restore.
func (m *statisticsMask) withhold(pair recordPair) { m.withheld.Store(&pair) }

// restore restores the members' own records for every read.
func (m *statisticsMask) restore() { m.withheld.Store(nil) }

// read is srv's records (peerRecords), with statistics withheld from the selected record when srv
// is its observer and has a record of its member.
func (m *statisticsMask) read(srv *natsserver.Server) (map[string]peerRecord, error) {
	records, err := peerRecords(srv)
	if err != nil {
		return records, err
	}
	if withheld := m.withheld.Load(); withheld != nil && srv.Name() == withheld.observer {
		if record, ok := records[withheld.member]; ok {
			record.statistics = false
			records[withheld.member] = record
		}
	}
	return records, nil
}

// A record holds a member's JetStream statistics only while it holds both that member's JetStream
// configuration and its statistics, the two nats-server's meta leader places a copy by
// (nodeInfo.selectable, server/server.go:407-412, v2.15.1), and holds the member offline apart
// from both; a value that is no struct, or a struct without the name, offline, cfg and stats
// fields, is recordsIn's error. Each row reads a map of its own that holds its one stand-in record.
func TestARecordHoldsStatisticsOnlyWithItsConfigurationAndItsStatistics(t *testing.T) {
	t.Parallel()
	// nodeInfo stands in for nats-server's nodeInfo (server/server.go:391-412, v2.15.1) with the
	// fields recordsIn reads, of the same names and types.
	type nodeInfo struct {
		name    string
		offline bool
		cfg     *natsserver.JetStreamConfig
		stats   *natsserver.JetStreamStats
	}
	for _, row := range []struct {
		name   string
		record any
		want   peerRecord
		err    string
	}{
		{name: "its configuration and its statistics", record: nodeInfo{name: "n2", cfg: &natsserver.JetStreamConfig{}, stats: &natsserver.JetStreamStats{}}, want: peerRecord{statistics: true}},
		{name: "its statistics with no configuration", record: nodeInfo{name: "n2", stats: &natsserver.JetStreamStats{}}},
		{name: "its configuration with no statistics", record: nodeInfo{name: "n2", cfg: &natsserver.JetStreamConfig{}}},
		{name: "neither its configuration nor its statistics", record: nodeInfo{name: "n2"}},
		{name: "offline with its configuration and its statistics", record: nodeInfo{name: "n2", offline: true, cfg: &natsserver.JetStreamConfig{}, stats: &natsserver.JetStreamStats{}}, want: peerRecord{offline: true, statistics: true}},
		{name: "a struct with no cfg and stats fields", record: struct {
			name    string
			offline bool
		}{name: "n2"}, err: "holds no name, offline, cfg and stats"},
		{name: "no struct", record: "n2", err: "nodeToInfo holds a string, not the nodeInfo"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var nodes sync.Map
			nodes.Store("n2", row.record)
			records, err := recordsIn(&nodes)
			if row.err != "" {
				if err == nil || !strings.Contains(err.Error(), row.err) {
					t.Fatalf("recordsIn of %#v = %+v, %v, want an error holding %q", row.record, records, err, row.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if record, ok := records["n2"]; !ok || record != row.want || len(records) != 1 {
				t.Fatalf("recordsIn of %#v = %+v, want n2's record %+v alone", row.record, records, row.want)
			}
		})
	}
}
