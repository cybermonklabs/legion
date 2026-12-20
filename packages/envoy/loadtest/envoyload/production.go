package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Production's hub and listener, as the issue pod reads them as itself: the clustered hub's NATS
// StatefulSet and the listener's Deployment in namespace envoy of the cluster the pod runs in. A
// native run's NATS servers stand in the zones of the hub's, server by server, and its fan-out
// replicas, whose containers share the driver's pod, in the listeners' zones, the nearest stand-in
// for fan-out's own; and the run's NATS version is the one the hub serves.
const (
	productionNamespace        = "envoy"
	productionNATSSelector     = "app.kubernetes.io/name=nats,app.kubernetes.io/component=nats"
	productionListenerSelector = "app=envoy-listener"
	// productionNATSContainer is the container of a hub pod that runs nats-server.
	productionNATSContainer = "nats"
	// productionObject is the launcher's reading of production, under the run's cluster folder.
	productionObject = "production.json"
	zoneLabel        = "topology.kubernetes.io/zone"
)

// ProductionSpread is production's hub and listener as one read saw them: each hub NATS pod in
// server order, with its node, its node's zone, and the image its nats container runs with that
// image's version, and each listener pod with its node and zone.
type ProductionSpread struct {
	ReadAt    time.Time       `json:"read_at"`
	Namespace string          `json:"namespace"`
	NATS      []ProductionPod `json:"nats"`
	Listeners []ProductionPod `json:"listeners"`
}

// ProductionPod is one production pod; Image and Version are a hub pod's alone.
type ProductionPod struct {
	Pod     string `json:"pod"`
	Node    string `json:"node"`
	Zone    string `json:"zone"`
	Image   string `json:"image,omitempty"`
	Version string `json:"version,omitempty"`
}

// ReadProductionSpread reads production's spread through kubectl, the issue pod's own, which
// reaches the cluster it runs in as the pod. A hub pod whose nats container's image names no
// version tag is refused: the run could not check its version against it.
func ReadProductionSpread(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error)) (ProductionSpread, error) {
	spread := ProductionSpread{ReadAt: time.Now().UTC(), Namespace: productionNamespace}
	zones := map[string]string{}
	read := func(selector string, nats bool) ([]ProductionPod, error) {
		out, err := kubectl(ctx, nil, "-n", productionNamespace, "get", "pods", "-l", selector, "-o", "json")
		if err != nil {
			return nil, fmt.Errorf("production: read the pods of %s: %w", selector, err)
		}
		type container struct {
			Name  string `json:"name"`
			Image string `json:"image"`
		}
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					NodeName   string      `json:"nodeName"`
					Containers []container `json:"containers"`
				} `json:"spec"`
			} `json:"items"`
		}
		if err := json.Unmarshal(out, &list); err != nil {
			return nil, fmt.Errorf("production: the pods of %s: %w", selector, err)
		}
		var pods []ProductionPod
		for _, item := range list.Items {
			pod := ProductionPod{Pod: item.Metadata.Name, Node: item.Spec.NodeName}
			if pod.Node == "" {
				return nil, fmt.Errorf("production: pod %s runs on no node", pod.Pod)
			}
			if _, ok := zones[pod.Node]; !ok {
				zone, err := nodeZone(ctx, kubectl, pod.Node)
				if err != nil {
					return nil, err
				}
				zones[pod.Node] = zone
			}
			pod.Zone = zones[pod.Node]
			if nats {
				i := slices.IndexFunc(item.Spec.Containers, func(c container) bool { return c.Name == productionNATSContainer })
				if i < 0 {
					return nil, fmt.Errorf("production: hub pod %s has no container %s", pod.Pod, productionNATSContainer)
				}
				pod.Image = item.Spec.Containers[i].Image
				if pod.Version = imageVersion(pod.Image); pod.Version == "" {
					return nil, fmt.Errorf("production: hub pod %s runs %s, whose tag names no version", pod.Pod, pod.Image)
				}
			}
			pods = append(pods, pod)
		}
		slices.SortFunc(pods, func(a, b ProductionPod) int { return strings.Compare(a.Pod, b.Pod) })
		return pods, nil
	}
	var err error
	if spread.NATS, err = read(productionNATSSelector, true); err != nil {
		return spread, err
	}
	if spread.Listeners, err = read(productionListenerSelector, false); err != nil {
		return spread, err
	}
	if len(spread.NATS) != len(jobServers) || len(spread.Listeners) == 0 {
		return spread, fmt.Errorf("production: the hub has %d NATS pods and the listener %d, want %d and at least 1", len(spread.NATS), len(spread.Listeners), len(jobServers))
	}
	return spread, nil
}

// nodeZone is the zone label of node.
func nodeZone(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), node string) (string, error) {
	out, err := kubectl(ctx, nil, "get", "node", node, "-o", "json")
	if err != nil {
		return "", fmt.Errorf("read node %s: %w", node, err)
	}
	var n struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(out, &n); err != nil || n.Metadata.Labels[zoneLabel] == "" {
		return "", fmt.Errorf("node %s has no %s label (%v)", node, zoneLabel, err)
	}
	return n.Metadata.Labels[zoneLabel], nil
}

// imageVersion is the release version an image reference's tag names, as nats:2.15.4-alpine names
// 2.15.4; "" where its tag names none.
func imageVersion(image string) string {
	name, _, _ := strings.Cut(image, "@")
	slash := strings.LastIndexByte(name, '/')
	colon := strings.LastIndexByte(name, ':')
	if colon <= slash {
		return ""
	}
	version, _, _ := strings.Cut(name[colon+1:], "-")
	version = strings.TrimPrefix(version, "v")
	if !natsVersionPattern.MatchString(version) {
		return ""
	}
	return version
}

// natsZones is each hub server's zone, in server order.
func (p ProductionSpread) natsZones() []string {
	zones := make([]string, len(p.NATS))
	for i, pod := range p.NATS {
		zones[i] = pod.Zone
	}
	return zones
}

// listenerZones is each zone a listener pod runs in, sorted, once each.
func (p ProductionSpread) listenerZones() []string {
	var zones []string
	for _, pod := range p.Listeners {
		if !slices.Contains(zones, pod.Zone) {
			zones = append(zones, pod.Zone)
		}
	}
	slices.Sort(zones)
	return zones
}

// versionCheck refuses a run whose NATS version is not the one each hub server serves.
func (p ProductionSpread) versionCheck(version string) error {
	var errs []error
	for _, pod := range p.NATS {
		if strings.TrimPrefix(pod.Version, "v") != strings.TrimPrefix(version, "v") {
			errs = append(errs, fmt.Errorf("production's %s serves nats-server %s, and the run runs %s", pod.Pod, pod.Version, version))
		}
	}
	if len(p.NATS) == 0 {
		errs = append(errs, errors.New("the reading of production holds no hub NATS server"))
	}
	return errors.Join(errs...)
}

// check refuses a rig that does not stand as production does: a run whose NATS version is not the
// one each hub server serves (versionCheck), a NATS Job whose zone is not its hub server's, and a
// replicas' Job whose zones are not the listeners'.
func (p ProductionSpread) check(version string, natsZones, replicaZones []string) error {
	errs := []error{p.versionCheck(version)}
	for i, server := range jobServers {
		switch {
		case i >= len(natsZones) || i >= len(p.NATS):
			errs = append(errs, fmt.Errorf("the run's %s has no zone beside production's", server))
		case natsZones[i] != p.NATS[i].Zone:
			errs = append(errs, fmt.Errorf("the run's %s stands in %s, and production's %s in %s", server, natsZones[i], p.NATS[i].Pod, p.NATS[i].Zone))
		}
	}
	sorted := slices.Sorted(slices.Values(replicaZones))
	if !slices.Equal(slices.Compact(sorted), p.listenerZones()) {
		errs = append(errs, fmt.Errorf("the run's replicas stand in %v, and production's listener pods in %v", replicaZones, p.listenerZones()))
	}
	return errors.Join(errs...)
}
