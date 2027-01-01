package podview

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sync/errgroup"
)

const (
	ownerExporterName   = "pod-owner-metrics"
	ownerExporter       = `,namespace="` + ownerExporterName + `",job="` + ownerExporterName + `"`
	exporterHealthLabel = "podview_exporter_health"
	bindingFailureTTL   = 15 * time.Second
)

var (
	podName       = regexp.MustCompile(`^[a-z0-9]([-.a-z0-9]*[a-z0-9])?$`)
	ownerHandle   = regexp.MustCompile(`^[a-zA-Z0-9]([A-Za-z0-9_.-]*[a-zA-Z0-9])?$`)
	fanSessionKey = regexp.MustCompile(`^[a-z0-9-]{1,16}$`)
)

// Binding locates a pod using the recorded session on its Sandbox, not the listener's host.
// Owner is an email only when the Sandbox and the pod both attest the same owner handle.
type Binding struct {
	Pod string
	Location
	Owner string
}

// Bindings returns a read-only snapshot keyed by the exact recorded session id. A refresh that
// fails cannot authorize reads from an expired snapshot.
func (r *Reader) Bindings(ctx context.Context) (map[string]Binding, error) {
	if len(r.cfg.Locations) == 0 {
		return nil, ErrNoLocations
	}
	if kept, err, fresh := r.cachedBindings(); fresh {
		return kept, err
	}
	result := r.bindingRefresh.DoChan("", func() (any, error) {
		if kept, err, fresh := r.cachedBindings(); fresh {
			return kept, err
		}
		return r.refreshBindings()
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case fresh := <-result:
		if fresh.Err != nil {
			return nil, fresh.Err
		}
		return fresh.Val.(map[string]Binding), nil
	}
}

// StoredBindings answers Bindings from memory. It starts no read, joins none and stands behind no lock, so false says to ask
// Bindings, also where the last read failed.
func (r *Reader) StoredBindings() (map[string]Binding, bool) {
	if !r.seriesMu.TryLock() {
		return nil, false
	}
	defer r.seriesMu.Unlock()
	if kept, err, fresh := r.freshBindings(); fresh && err == nil {
		return kept, true
	}
	return nil, false
}

func (r *Reader) cachedBindings() (map[string]Binding, error, bool) {
	r.seriesMu.Lock()
	defer r.seriesMu.Unlock()
	return r.freshBindings()
}

// freshBindings is the last answer, and whether it still serves. Its caller holds seriesMu.
func (r *Reader) freshBindings() (map[string]Binding, error, bool) {
	if r.bindingsAt.IsZero() {
		return nil, nil, false
	}
	ttl := SeriesTTL
	if r.bindingsErr != nil {
		ttl = bindingFailureTTL
	}
	return r.bindings, r.bindingsErr, r.now().Sub(r.bindingsAt) < ttl
}

func (r *Reader) refreshBindings() (map[string]Binding, error) {
	now := r.now()
	ctx, cancel := context.WithTimeout(r.lifetime, SeriesTimeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(ctx)
	var sandboxes, pods []promSample
	group.Go(func() error {
		var err error
		query := r.currentOwnerSeries("kube_customresource_sandbox_info", `,recorded_omp_session!=""`) +
			` or label_replace(` + r.freshOwnerExporter() + `, "` + exporterHealthLabel + `", "1", "job", ".+")`
		sandboxes, err = r.instantQuery(groupCtx, query, now)
		if err == nil {
			err = r.checkOwnerExporter(sandboxes)
		}
		return err
	})
	if r.cfg.PersonDomain != "" {
		group.Go(func() error {
			var err error
			pods, err = r.instantQuery(groupCtx, r.currentOwnerSeries("kube_pod_labels", `,label_agent_session_owner!=""`), now)
			return err
		})
	}
	err := group.Wait()
	var bindings map[string]Binding
	if err == nil {
		bindings = r.recordedBindings(sandboxes, pods)
	} else {
		now = r.now()
	}
	r.seriesMu.Lock()
	r.bindings, r.bindingsErr, r.bindingsAt = bindings, err, now
	r.seriesMu.Unlock()
	return bindings, err
}
func (r *Reader) freshOwnerExporter() string {
	up := `up{project_id=` + strconv.Quote(r.cfg.Project) + ownerExporter + `}`
	return `((` + up + ` == 1) and (timestamp(` + up + `) > time() - 90))`
}

func (r *Reader) checkOwnerExporter(samples []promSample) error {
	healthy := make(map[string]bool, len(r.cfg.Locations))
	for _, sample := range samples {
		labels := sample.metric
		if labels[exporterHealthLabel] == "1" && sample.value == 1 && labels["project_id"] == r.cfg.Project &&
			labels["namespace"] == ownerExporterName && labels["job"] == ownerExporterName {
			healthy[labels["cluster"]] = true
		}
	}
	for _, at := range r.cfg.Locations {
		if !healthy[at.Cluster] {
			return fmt.Errorf("the pod owner exporter has no fresh successful scrape in cluster %q", at.Cluster)
		}
	}
	return nil
}

func (r *Reader) currentOwnerSeries(metric, extra string) string {
	project := `project_id=` + strconv.Quote(r.cfg.Project)
	selectors := make([]string, 0, len(r.cfg.Locations))
	up := `up{` + project + ownerExporter + `}`
	fresh := ` == on (project_id, location, cluster, namespace, job, instance) group_left() ` +
		`((timestamp(` + up + `) > time() - 90) and (` + up + ` == 1))`
	// Applying timestamp to a union yields the evaluation time instead of the scrape time.
	for _, at := range r.cfg.Locations {
		selector := metric + `{` + project + ownerExporter + `,cluster=` + strconv.Quote(at.Cluster) +
			`,exported_namespace=` + strconv.Quote(at.Namespace) + extra + `}`
		selectors = append(selectors, `(`+selector+` and (timestamp(`+selector+`)`+fresh+`))`)
	}
	return strings.Join(selectors, " or ")
}

func (r *Reader) recordedBindings(sandboxes, pods []promSample) map[string]Binding {
	allowed := make(map[Location]bool, len(r.cfg.Locations))
	for _, at := range r.cfg.Locations {
		allowed[at] = true
	}
	locator := func(sample promSample) (podAt, bool) {
		labels := sample.metric
		key := podAt{pod: labels["pod"], location: Location{Cluster: labels["cluster"], Namespace: labels["exported_namespace"]}}
		return key, sample.value == 1 && labels["project_id"] == r.cfg.Project && labels["namespace"] == ownerExporterName &&
			labels["job"] == ownerExporterName && allowed[key.location] && podName.MatchString(key.pod)
	}
	owners := make(map[podAt]string, len(pods))
	for _, sample := range pods {
		key, ok := locator(sample)
		if !ok {
			continue
		}
		owner := sample.metric["label_agent_session_owner"]
		if previous, seen := owners[key]; seen && previous != owner {
			owner = ""
		}
		owners[key] = owner
	}

	bindings := make(map[string]Binding, len(sandboxes))
	claimed := make(map[podAt]string, len(sandboxes))
	ambiguous := make(map[string]bool)
	for _, sample := range sandboxes {
		key, ok := locator(sample)
		id := recordedSessionID(sample.metric["recorded_omp_session"])
		if !ok || id == "" {
			continue
		}
		if other, seen := claimed[key]; seen && other != id {
			ambiguous[other], ambiguous[id] = true, true
		} else {
			claimed[key] = id
		}
		binding := Binding{Pod: key.pod, Location: key.location}
		if owner := owners[key]; owner == sample.metric["label_owner"] && ownerHandle.MatchString(owner) && r.cfg.PersonDomain != "" {
			binding.Owner = strings.ToLower(owner) + "@" + r.cfg.PersonDomain
		}
		if previous, seen := bindings[id]; seen && previous != binding {
			ambiguous[id] = true
		} else {
			bindings[id] = binding
		}
	}
	for id := range ambiguous {
		delete(bindings, id)
	}
	return bindings
}

// A standing fan records "id key"; the key names its launcher slot, not a session.
func recordedSessionID(annotation string) string {
	id, key, keyed := strings.Cut(annotation, " ")
	if strings.ContainsFunc(id, unicode.IsSpace) || keyed && !fanSessionKey.MatchString(key) {
		return ""
	}
	return id
}
