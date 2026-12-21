//go:build unix

package testnats

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unsafe"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
)

// A member's record can lose its JetStream statistics after AwaitReady has returned: a route's
// registration that is the only pool connection to its remote stores the remote's record with none
// (server/route.go:2371-2389, v2.15.1), and only that member's next STATSZ, which comes up to 10 s
// later, puts them back. The meta leader then refuses a three-copy create, "no suitable peers for
// placement, peer offline". AwaitReady waits until every running member holds every running
// member's statistics (statisticsHeld), so a test calls it after a step that stops, starts,
// restarts, reloads or lame-ducks a member, before such a create.
//
// Each row starts a cluster, waits for it to be ready, and takes a non-leader member's statistics
// out of every member's record of it, the member's own included (clearStatistics). A registration
// clears only the other members' records; clearing the member's own as well makes that record a
// witness, since only the member's STATSZ fills it again. Without the check, the create is made at
// once, and its answer is judged only when no member's record of the member holds statistics once
// the create has answered: then the window held for the whole create, and the create is refused. A
// STATSZ of the member's that reached a member meanwhile leaves that create proving nothing either
// way, and the row clears again and makes a create of another name. With the check, AwaitReady
// waits for the member's next STATSZ, and the create that follows is placed on all three members.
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
				js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
				if err != nil {
					t.Fatalf("open JetStream: %v", err)
				}
				const want = "no suitable peers for placement, peer offline"
				var skipped []string
				for attempt := 1; attempt <= windowAttempts; attempt++ {
					for _, server := range cluster.Servers {
						clearStatistics(t, server.natsServer(), member)
					}
					name := fmt.Sprintf("THREE%d", attempt)
					_, err := js.AddStream(&natsgo.StreamConfig{Name: name, Subjects: []string{"window." + name}, Replicas: 3})
					if !statisticsMissingEverywhere(t, cluster, member) {
						skipped = append(skipped, fmt.Sprintf("%s: %v", name, err))
						continue
					}
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("the create made while no member held %s's statistics answered %v, want the refusal %q", member, err, want)
					}
					return
				}
				t.Fatalf("a STATSZ of %s's reached a member during each of %d creates, so none was made while no member held its statistics; their answers: %s", member, windowAttempts, strings.Join(skipped, "; "))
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
// as a route's registration that is the only pool connection to member stores that record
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
}

// windowAttempts bounds the creates the row without the check makes before one is made while no
// member holds the member's statistics: a member sends a STATSZ 250 ms after its start, then at
// twice the last interval up to 10 s (server/events.go:1121-1153), and a create takes
// milliseconds, so nearly every first create is one.
const windowAttempts = 20

// statisticsMissingEverywhere reports whether no running member's record of member holds its
// statistics: a record that held none when it was cleared still holds none, since only a STATSZ
// of member's puts them back.
func statisticsMissingEverywhere(t testing.TB, c *Cluster, member string) bool {
	t.Helper()
	for _, server := range c.Servers {
		srv := server.natsServer()
		if srv == nil {
			continue
		}
		records, err := peerRecords(srv)
		if err != nil {
			t.Fatal(err)
		}
		if records[member].statistics {
			return false
		}
	}
	return true
}
