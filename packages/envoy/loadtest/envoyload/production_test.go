package envoyload

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// productionTestKubectl answers the issue pod's reads of production: the hub's NATS pods and the
// listener's in namespace envoy, each on its node, and each node's zone, with the timing class, the
// machine type machines names for it, c4d-highmem-96-lssd where it names none, and the creation
// time created names for it, none where it names none.
type productionTestKubectl struct {
	natsImage string
	zones     map[string]string
	machines  map[string]string
	created   map[string]time.Time
	reads     [][]string
}

func (k *productionTestKubectl) run(_ context.Context, _ []byte, args ...string) ([]byte, error) {
	k.reads = append(k.reads, args)
	pod := func(name, node string, containers ...string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"nodeName":%q,"containers":[%s]}}`, name, node, strings.Join(containers, ","))
	}
	container := func(name, image string) string { return fmt.Sprintf(`{"name":%q,"image":%q}`, name, image) }
	switch {
	case slices.Equal(args, []string{"-n", "envoy", "get", "pods", "-l", productionNATSSelector, "-o", "json"}):
		return []byte(`{"items":[` +
			pod("envoy-nats-1", "node-b", container("reloader", "mirror.gcr.io/natsio/nats-server-config-reloader:0.24.0"), container("nats", k.natsImage)) + "," +
			pod("envoy-nats-0", "node-c", container("nats", k.natsImage)) + "," +
			pod("envoy-nats-2", "node-a", container("nats", k.natsImage)) + `]}`), nil
	case slices.Equal(args, []string{"-n", "envoy", "get", "pods", "-l", productionListenerSelector, "-o", "json"}):
		return []byte(`{"items":[` + pod("envoy-listener-67bf74d8c9-tb4fd", "node-l", container("listener", "ghcr.io/x/envoy@sha256:00")) + `]}`), nil
	case len(args) == 5 && args[0] == "get" && args[1] == "node" && args[3] == "-o" && args[4] == "json":
		zone, ok := k.zones[args[2]]
		if !ok {
			return nil, fmt.Errorf("node %s not found", args[2])
		}
		machine, ok := k.machines[args[2]]
		if !ok {
			machine = "c4d-highmem-96-lssd"
		}
		var created string
		if at, ok := k.created[args[2]]; ok {
			created = fmt.Sprintf(`"creationTimestamp":%q,`, at.Format(time.RFC3339))
		}
		return fmt.Appendf(nil, `{"metadata":{%s"labels":{"topology.kubernetes.io/zone":%q,"cloud.google.com/compute-class":"build-timing-c4d","node.kubernetes.io/instance-type":%q}}}`, created, zone, machine), nil
	}
	return nil, fmt.Errorf("kubectl %v: not a read of production", args)
}

// The issue pod reads production's spread as itself: each hub NATS pod, in server order, with its
// node, its node's zone and the version of the NATS image its nats container runs, and each
// listener pod with its node and zone. A run is checked against it: its NATS version must be the
// one each hub server serves, and each difference is refused by name.
func TestTheProductionSpreadIsReadAndTheRunsVersionCheckedAgainstIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	image := "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:" + strings.Repeat("fa", 32)
	kubectl := &productionTestKubectl{natsImage: image, zones: map[string]string{"node-a": "us-west1-a", "node-b": "us-west1-b", "node-c": "us-west1-c", "node-l": "us-west1-b"}}
	spread, err := ReadProductionSpread(ctx, kubectl.run)
	if err != nil {
		t.Fatal(err)
	}
	if spread.Namespace != "envoy" || len(spread.NATS) != 3 || len(spread.Listeners) != 1 || spread.ReadAt.IsZero() {
		t.Fatalf("the spread is %+v", spread)
	}
	for i, want := range []struct{ pod, zone string }{{"envoy-nats-0", "us-west1-c"}, {"envoy-nats-1", "us-west1-b"}, {"envoy-nats-2", "us-west1-a"}} {
		got := spread.NATS[i]
		if got.Pod != want.pod || got.Zone != want.zone || got.Version != "2.15.4" || got.Image != image {
			t.Errorf("production NATS pod %d is %+v, want %s in %s running 2.15.4", i, got, want.pod, want.zone)
		}
	}
	if l := spread.Listeners[0]; l.Pod != "envoy-listener-67bf74d8c9-tb4fd" || l.Node != "node-l" || l.Zone != "us-west1-b" {
		t.Errorf("the production listener is %+v", l)
	}
	if err := spread.versionCheck("2.15.4"); err != nil {
		t.Errorf("a run of production's version is refused: %v", err)
	}
	if err := spread.versionCheck("2.15.3"); err == nil || !strings.Contains(err.Error(), "2.15.3") || !strings.Contains(err.Error(), "envoy-nats-1") {
		t.Errorf("a run of 2.15.3 answers %v, want a refusal naming it and each hub server", err)
	}

	untagged := &productionTestKubectl{natsImage: "mirror.gcr.io/library/nats@sha256:" + strings.Repeat("fa", 32), zones: kubectl.zones}
	if _, err := ReadProductionSpread(ctx, untagged.run); err == nil || !strings.Contains(err.Error(), "names no version") {
		t.Errorf("a hub pod whose image names no version answers %v, want a refusal naming it", err)
	}
}
