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
// listener's in namespace envoy, each on its node, each hub pod's nats container mounting its
// store's claim of class standard-rwo, a pd-balanced disk of 2Ti, and each node's zone, with the
// class build-nosandbox-c4d, the machine type machines names for it, c4d-highmem-32 where it names
// none, with that type's family, a 256 GB hyperdisk-balanced boot disk, its ephemeral storage on
// local SSD where localSSD says so, and the creation time created names for it, none where it
// names none.
type productionTestKubectl struct {
	natsImage string
	zones     map[string]string
	machines  map[string]string
	localSSD  map[string]bool
	created   map[string]time.Time
	reads     [][]string
}

func (k *productionTestKubectl) run(_ context.Context, _ []byte, args ...string) ([]byte, error) {
	k.reads = append(k.reads, args)
	pod := func(name, node string, volumes string, containers ...string) string {
		return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"nodeName":%q,"volumes":[%s],"containers":[%s]}}`, name, node, volumes, strings.Join(containers, ","))
	}
	container := func(name, image string, mounts ...string) string {
		return fmt.Sprintf(`{"name":%q,"image":%q,"volumeMounts":[%s]}`, name, image, strings.Join(mounts, ","))
	}
	hub := func(name, node string, containers ...string) string {
		return pod(name, node, `{"name":"config","configMap":{"name":"envoy-nats-config"}},{"name":"envoy-nats-js","persistentVolumeClaim":{"claimName":"envoy-nats-js-`+name+`"}}`,
			append(containers, container("nats", k.natsImage, `{"name":"config","mountPath":"/etc/nats-config"}`, `{"name":"envoy-nats-js","mountPath":"/data"}`))...)
	}
	switch {
	case slices.Equal(args, []string{"-n", "envoy", "get", "pods", "-l", productionNATSSelector, "-o", "json"}):
		return []byte(`{"items":[` +
			hub("envoy-nats-1", "node-b", container("reloader", "mirror.gcr.io/natsio/nats-server-config-reloader:0.24.0", `{"name":"config","mountPath":"/etc/nats-config"}`)) + "," +
			hub("envoy-nats-0", "node-c") + "," +
			hub("envoy-nats-2", "node-a") + `]}`), nil
	case slices.Equal(args, []string{"-n", "envoy", "get", "pods", "-l", productionListenerSelector, "-o", "json"}):
		return []byte(`{"items":[` + pod("envoy-listener-67bf74d8c9-tb4fd", "node-l", "", container("listener", "ghcr.io/x/envoy@sha256:00")) + `]}`), nil
	case len(args) == 7 && args[0] == "-n" && args[1] == "envoy" && args[2] == "get" && args[3] == "pvc" && strings.HasPrefix(args[4], "envoy-nats-js-envoy-nats-"):
		return []byte(`{"metadata":{"name":"` + args[4] + `"},"spec":{"storageClassName":"standard-rwo"},"status":{"capacity":{"storage":"2Ti"}}}`), nil
	case slices.Equal(args, []string{"get", "storageclass", "standard-rwo", "-o", "json"}):
		return []byte(`{"metadata":{"name":"standard-rwo"},"provisioner":"pd.csi.storage.gke.io","parameters":{"type":"pd-balanced"}}`), nil
	case len(args) == 5 && args[0] == "get" && args[1] == "node" && args[3] == "-o" && args[4] == "json":
		zone, ok := k.zones[args[2]]
		if !ok {
			return nil, fmt.Errorf("node %s not found", args[2])
		}
		machine, ok := k.machines[args[2]]
		if !ok {
			machine = "c4d-highmem-32"
		}
		var created, localSSD string
		if at, ok := k.created[args[2]]; ok {
			created = fmt.Sprintf(`"creationTimestamp":%q,`, at.Format(time.RFC3339))
		}
		if k.localSSD[args[2]] {
			localSSD = `,"cloud.google.com/gke-ephemeral-storage-local-ssd":"true"`
		}
		family, _, _ := strings.Cut(machine, "-")
		return fmt.Appendf(nil, `{"metadata":{%s"labels":{"topology.kubernetes.io/zone":%q,"cloud.google.com/compute-class":"build-nosandbox-c4d","cloud.google.com/machine-family":%q,`+
			`"node.kubernetes.io/instance-type":%q,"cloud.google.com/gke-boot-disk":"hyperdisk-balanced","cloud.google.com/gke-boot-disk-size":"256"%s}},`+
			`"status":{"capacity":{"cpu":"32","ephemeral-storage":"259853860Ki"}}}`,
			created, zone, family, machine, localSSD), nil
	}
	return nil, fmt.Errorf("kubectl %v: not a read of production", args)
}

// The issue pod reads production's spread as itself: each hub NATS pod, in server order, with its
// node, its node's zone, the version of the NATS image its nats container runs and the claim of its
// store with the claim's class and capacity and the class's disk, and each listener pod with its
// node and zone. A run is checked against it: its NATS version must be the one each hub server
// serves, and each difference is refused by name.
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
		if s := got.Store; s == nil || *s != (ProductionStore{Claim: "envoy-nats-js-" + want.pod, StorageClass: "standard-rwo", Capacity: "2Ti", Provisioner: "pd.csi.storage.gke.io", DiskType: "pd-balanced"}) {
			t.Errorf("production NATS pod %s's store is %+v, want its claim of class standard-rwo, a pd-balanced disk of 2Ti", want.pod, s)
		}
	}
	if l := spread.Listeners[0]; l.Store != nil {
		t.Errorf("the production listener has a store %+v", l.Store)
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
