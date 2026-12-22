package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// monitoredCluster starts three servers of one cluster in this process (testnats.StartCluster, each
// at a loopback address of its own) and reads each one's /varz, as -monitors makes the program do.
func monitoredCluster(t *testing.T) (*testnats.Cluster, []build) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	builds := make([]build, len(cluster.Servers))
	for i, server := range cluster.Servers {
		b, err := readBuild(server.MonitorURL())
		if err != nil {
			t.Fatal(err)
		}
		if b.Name != cluster.Name(i) {
			t.Fatalf("member %d's /varz names server %q; want %q", i, b.Name, cluster.Name(i))
		}
		builds[i] = b
	}
	return cluster, builds
}

// without is builds less the one of the server named name, as -monitors that leave that server out.
func without(builds []build, name string) []build {
	return slices.DeleteFunc(slices.Clone(builds), func(b build) bool { return b.Name == name })
}

// The program refuses to measure when the server it connected to is none of the -monitors servers
// whose /varz it read: it would print builds that are not the one it measures.
func TestTheMeasuredServerMustBeAmongTheMonitoredOnes(t *testing.T) {
	t.Parallel()
	cluster, builds := monitoredCluster(t)
	nc := testnats.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(nc.Close)
	connected := nc.ConnectedServerName()
	if connected != cluster.Name(0) {
		t.Fatalf("connected to %q; want member 0, %q", connected, cluster.Name(0))
	}
	if err := measuredAmong(connected, without(builds, connected)); err == nil || !strings.Contains(err.Error(), `"`+connected+`"`) {
		t.Fatalf("-monitors without %s: measuredAmong = %v; want a refusal naming it", connected, err)
	}
	if err := measuredAmong(connected, builds); err != nil {
		t.Fatalf("-monitors naming every member: measuredAmong = %v; want nil", err)
	}
}

// The measured stream keeps three copies, and its leader and replicas can be servers other than
// the one the program connected to: the program refuses to measure when any of them is none of the
// -monitors servers. Leaving out a replica's server is refused as leaving out the leader's is.
func TestEveryServerThatHoldsTheStreamMustBeAmongTheMonitoredOnes(t *testing.T) {
	t.Parallel()
	cluster, builds := monitoredCluster(t)
	nc := testnats.Connect(t, cluster.URL())
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "PLACED", Subjects: []string{"placed.>"}, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	info := testwait.Until(t, "stream PLACED to have a leader and 2 replicas", func() (*nats.StreamInfo, bool) {
		info, err := js.StreamInfo("PLACED")
		return info, err == nil && hasCopies(info, 3)
	})
	leader, replica := info.Cluster.Leader, info.Cluster.Replicas[0].Name
	for _, row := range []struct {
		name     string
		monitors []build
		unnamed  string
	}{
		{"a replica's server is not among -monitors", without(builds, replica), replica},
		{"the leader's server is not among -monitors", without(builds, leader), leader},
		{"every server that holds a copy is among -monitors", builds, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := placedAmong(info, row.monitors)
			if row.unnamed == "" {
				if err != nil {
					t.Fatalf("placedAmong = %v; want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "copies on "+row.unnamed) {
				t.Fatalf("placedAmong = %v; want a refusal naming %s", err, row.unnamed)
			}
		})
	}
}

// A binary with neither a -X server.gitCommit link flag nor a vcs.revision reports no git commit in
// /varz, and the printed line says so.
func TestABuildWithoutAGitCommitSaysWhy(t *testing.T) {
	t.Parallel()
	line := build{Monitor: "http://m:8222", Name: "n", Version: "2.15.4"}.String()
	if !strings.Contains(line, "git commit none (the binary had neither a -X server.gitCommit link flag nor a vcs.revision") {
		t.Fatalf("line = %q", line)
	}
}
