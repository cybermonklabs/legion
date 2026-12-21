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
// native run's NATS version is the one the hub serves; the record keeps the rest of the reading,
// each pod's node and zone, beside the run's own pod, which holds every server in one zone.
const (
	productionNamespace        = "envoy"
	productionNATSSelector     = "app.kubernetes.io/name=nats,app.kubernetes.io/component=nats"
	productionListenerSelector = "app=envoy-listener"
	// productionNATSContainer is the container of a hub pod that runs nats-server.
	productionNATSContainer = "nats"
	// productionObject is the launcher's reading of production, under the run's cluster folder.
	productionObject = "production.json"
)

// The labels of a node the launcher and the production reading read: its zone, the compute class
// that made it, its machine family and type, its boot disk's type and size in GB, and whether its
// ephemeral storage is on local SSD.
const (
	zoneLabel              = "topology.kubernetes.io/zone"
	computeClassLabel      = "cloud.google.com/compute-class"
	machineFamilyLabel     = "cloud.google.com/machine-family"
	machineTypeLabel       = "node.kubernetes.io/instance-type"
	bootDiskLabel          = "cloud.google.com/gke-boot-disk"
	bootDiskSizeLabel      = "cloud.google.com/gke-boot-disk-size"
	ephemeralLocalSSDLabel = "cloud.google.com/gke-ephemeral-storage-local-ssd"
)

// ProductionSpread is production's hub and listener as one read saw them: each hub NATS pod in
// server order, with its node, its node's zone, the image its nats container runs with that
// image's version, and its JetStream store's disk, and each listener pod with its node and zone.
type ProductionSpread struct {
	ReadAt    time.Time       `json:"read_at"`
	Namespace string          `json:"namespace"`
	NATS      []ProductionPod `json:"nats"`
	Listeners []ProductionPod `json:"listeners"`
}

// ProductionPod is one production pod; Image, Version and Store are a hub pod's alone.
type ProductionPod struct {
	Pod     string           `json:"pod"`
	Node    string           `json:"node"`
	Zone    string           `json:"zone"`
	Image   string           `json:"image,omitempty"`
	Version string           `json:"version,omitempty"`
	Store   *ProductionStore `json:"store,omitempty"`
}

// ProductionStore is a hub pod's JetStream store as production holds it: the claim of the one
// persistent volume its nats container mounts, the claim's storage class and capacity, and that
// class's provisioner and disk type (its parameters' type), each "" where its object names none.
type ProductionStore struct {
	Claim        string `json:"claim"`
	StorageClass string `json:"storage_class"`
	Capacity     string `json:"capacity"`
	Provisioner  string `json:"provisioner"`
	DiskType     string `json:"disk_type"`
}

// ReadProductionSpread reads production's spread through kubectl, the issue pod's own, which
// reaches the cluster it runs in as the pod. A hub pod whose nats container's image names no
// version tag is refused: the run could not check its version against it; so is one whose nats
// container mounts other than one persistent volume, its store.
func ReadProductionSpread(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error)) (ProductionSpread, error) {
	spread := ProductionSpread{ReadAt: time.Now().UTC(), Namespace: productionNamespace}
	zones := map[string]string{}
	classes := map[string]ProductionStore{}
	read := func(selector string, nats bool) ([]ProductionPod, error) {
		out, err := kubectl(ctx, nil, "-n", productionNamespace, "get", "pods", "-l", selector, "-o", "json")
		if err != nil {
			return nil, fmt.Errorf("production: read the pods of %s: %w", selector, err)
		}
		type container struct {
			Name         string `json:"name"`
			Image        string `json:"image"`
			VolumeMounts []struct {
				Name string `json:"name"`
			} `json:"volumeMounts"`
		}
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					NodeName   string      `json:"nodeName"`
					Containers []container `json:"containers"`
					Volumes    []struct {
						Name                  string `json:"name"`
						PersistentVolumeClaim *struct {
							ClaimName string `json:"claimName"`
						} `json:"persistentVolumeClaim"`
					} `json:"volumes"`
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
				n, err := readNode(ctx, kubectl, pod.Node)
				if err != nil {
					return nil, err
				}
				if n.Labels[zoneLabel] == "" {
					return nil, fmt.Errorf("production: node %s has no %s label", pod.Node, zoneLabel)
				}
				zones[pod.Node] = n.Labels[zoneLabel]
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
				var claims []string
				for _, m := range item.Spec.Containers[i].VolumeMounts {
					for _, v := range item.Spec.Volumes {
						if v.Name == m.Name && v.PersistentVolumeClaim != nil {
							claims = append(claims, v.PersistentVolumeClaim.ClaimName)
						}
					}
				}
				if len(claims) != 1 {
					return nil, fmt.Errorf("production: hub pod %s's container %s mounts the persistent volumes %v, not one store", pod.Pod, productionNATSContainer, claims)
				}
				if pod.Store, err = readProductionStore(ctx, kubectl, claims[0], classes); err != nil {
					return nil, err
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

// readProductionStore reads the claim of a hub pod's store in production's namespace and the
// claim's storage class, which classes holds once read.
func readProductionStore(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), claim string, classes map[string]ProductionStore) (*ProductionStore, error) {
	out, err := kubectl(ctx, nil, "-n", productionNamespace, "get", "pvc", claim, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("production: read the claim %s: %w", claim, err)
	}
	var pvc struct {
		Spec struct {
			StorageClassName string `json:"storageClassName"`
		} `json:"spec"`
		Status struct {
			Capacity struct {
				Storage string `json:"storage"`
			} `json:"capacity"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &pvc); err != nil {
		return nil, fmt.Errorf("production: the claim %s: %w", claim, err)
	}
	store := ProductionStore{Claim: claim, StorageClass: pvc.Spec.StorageClassName, Capacity: pvc.Status.Capacity.Storage}
	if store.StorageClass == "" {
		return &store, nil
	}
	class, ok := classes[store.StorageClass]
	if !ok {
		out, err := kubectl(ctx, nil, "get", "storageclass", store.StorageClass, "-o", "json")
		if err != nil {
			return nil, fmt.Errorf("production: read the storage class %s: %w", store.StorageClass, err)
		}
		var sc struct {
			Provisioner string `json:"provisioner"`
			Parameters  struct {
				Type string `json:"type"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(out, &sc); err != nil {
			return nil, fmt.Errorf("production: the storage class %s: %w", store.StorageClass, err)
		}
		class = ProductionStore{Provisioner: sc.Provisioner, DiskType: sc.Parameters.Type}
		classes[store.StorageClass] = class
	}
	store.Provisioner, store.DiskType = class.Provisioner, class.DiskType
	return &store, nil
}

// kubeNode is a node as read: its labels, when it was created, zero where it names no time, and its
// ephemeral storage's capacity.
type kubeNode struct {
	Labels           map[string]string
	CreatedAt        time.Time
	EphemeralStorage string
}

// readNode reads node through kubectl.
func readNode(ctx context.Context, kubectl func(context.Context, []byte, ...string) ([]byte, error), node string) (kubeNode, error) {
	out, err := kubectl(ctx, nil, "get", "node", node, "-o", "json")
	if err != nil {
		return kubeNode{}, fmt.Errorf("read node %s: %w", node, err)
	}
	var n struct {
		Metadata struct {
			Labels            map[string]string `json:"labels"`
			CreationTimestamp time.Time         `json:"creationTimestamp"`
		} `json:"metadata"`
		Status struct {
			Capacity map[string]string `json:"capacity"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &n); err != nil {
		return kubeNode{}, fmt.Errorf("node %s: %w", node, err)
	}
	return kubeNode{Labels: n.Metadata.Labels, CreatedAt: n.Metadata.CreationTimestamp, EphemeralStorage: n.Status.Capacity["ephemeral-storage"]}, nil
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
