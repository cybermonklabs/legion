package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func without(builds []build, name string) []build {
	return slices.DeleteFunc(slices.Clone(builds), func(b build) bool { return b.Name == name })
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestEveryServerThatHoldsTheStreamMustBeAmongTheMonitoredOnes(t *testing.T) {
	t.Parallel()
	cluster, builds := monitoredCluster(t)
	nc := testnats.Connect(t, cluster.URL())
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: "PLACED", Subjects: []string{"placed.>"}, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	info := testwait.Until(t, "stream PLACED to have a leader and 2 replicas", func() (*jetstream.StreamInfo, bool) {
		info, err := streamInfo(testwait.Context(t), js, "PLACED")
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
