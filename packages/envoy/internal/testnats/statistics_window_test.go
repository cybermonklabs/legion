//go:build unix

package testnats

import (
	"reflect"
	"strings"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// A member's record can lose its JetStream statistics after AwaitReady has returned: a route's
// registration that is the only connection to its remote stores the remote's record with none
// (server/route.go:2371-2389, v2.15.1), and only that member's next STATSZ, which comes up to 10 s
// later, puts them back. The meta leader then refuses a three-copy create, "no suitable peers for
// placement, peer offline". A row that creates such a stream later in its run calls AwaitReady
// again right before the create, as the callout cluster row does, since AwaitReady waits until
// every running member holds every running member's statistics (statisticsHeld).
//
// Each row starts a cluster, waits for it to be ready, and takes a non-leader member's statistics
// out of the records that hold them, as such a registration does (clearStatistics). Without the
// check, on the meta leader with the routes frozen, so no STATSZ can put them back before the
// create, the create is refused. With the check, AwaitReady waits for the member's next STATSZ and
// the create that follows is placed on all three members.
func TestAThreeCopyCreateAfterAMembersStatisticsWentMissingIsPlacedOnlyOnceAwaitReadyHasSeenThemBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		check bool
	}{{"without the check", false}, {"with the check", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster := StartCluster(t, 3)
			leader := cluster.MetaLeader()
			if leader < 0 {
				t.Fatal("no member leads the JetStream meta group once the cluster is ready")
			}
			member := cluster.Name((leader + 1) % len(cluster.Servers))
			conn := Connect(t, cluster.Servers[leader].URL())
			config := natsgo.StreamConfig{Name: "THREE", Subjects: []string{"window.three"}, Replicas: 3}
			if !row.check {
				thaw := cluster.FreezeRoutes(t)
				defer thaw()
				clearStatistics(t, cluster.Servers[leader].natsServer(), member)
				js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
				if err != nil {
					t.Fatalf("open JetStream: %v", err)
				}
				_, err = js.AddStream(&config)
				if err == nil || !strings.Contains(err.Error(), "no suitable peers for placement") {
					t.Fatalf("the create with %s's statistics gone from the meta leader's record answered %v, want the refusal %q", member, err, "no suitable peers for placement")
				}
				return
			}
			for _, server := range cluster.Servers {
				clearStatistics(t, server.natsServer(), member)
			}
			cluster.AwaitReady(t)
			CreateStreamOn(t, conn, config)
			js, err := conn.JetStream(MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			if copies := Copies(AwaitSettledStream(t, js, "THREE").Cluster); copies != 3 {
				t.Fatalf("the create made after AwaitReady holds %d copies, want 3", copies)
			}
		})
	}
}

// clearStatistics takes member's JetStream configuration and statistics out of srv's record of it,
// as a route's registration that is the only connection to member stores that record
// (server/route.go:2371-2389, v2.15.1): the record stays, online, and holds neither until member's
// next STATSZ. nats-server exports neither the record nor its fields, so the record is copied and
// changed through reflect and unsafe, as nodeToInfo reads it through reflect.
func clearStatistics(t testing.TB, srv *natsserver.Server, member string) {
	t.Helper()
	nodes, err := nodeToInfo(srv)
	if err != nil {
		t.Fatal(err)
	}
	cleared := false
	nodes.Range(func(key, value any) bool {
		record := reflect.ValueOf(value)
		if record.Kind() != reflect.Struct || record.FieldByName("name").String() != member {
			return true
		}
		changed := reflect.New(record.Type()).Elem()
		changed.Set(record)
		for _, name := range []string{"cfg", "stats"} {
			field := changed.FieldByName(name)
			if !field.IsValid() {
				t.Fatalf("nats-server's record of a member has no field %s", name)
			}
			reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.Zero(field.Type()))
		}
		nodes.Store(key, changed.Interface())
		cleared = true
		return false
	})
	if !cleared {
		t.Fatalf("member %s holds no record of member %s", srv.Name(), member)
	}
	records, err := peerRecords(srv)
	if err != nil {
		t.Fatal(err)
	}
	if records[member].statistics {
		t.Fatalf("member %s still holds %s's statistics after they were taken out", srv.Name(), member)
	}
}
