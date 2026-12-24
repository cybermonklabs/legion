package podview

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

type podSeries struct {
	at                       time.Time
	phase                    string
	restarts                 *int64
	restarted, waiting       bool
	killedForMemory, evicted bool
	cpu, cpuLimit            *float64
	memory, memoryLimit      *float64
	disk, diskLimit          *float64
}

func (p podSeries) reading(session Session, project string) Reading {
	reading := Reading{
		SessionID: session.ID, Pod: session.Pod,
		Project: project, Cluster: session.Cluster, Namespace: session.Namespace,
		State:    p.state(),
		Restarts: p.restarts,
		CPUCores: p.cpu, CPULimitCores: p.cpuLimit,
		MemoryBytes: p.memory, MemoryLimit: p.memoryLimit,
		DiskBytes: p.disk, DiskLimit: p.diskLimit,
		MeasuredAt: p.at,
	}
	reading.LogsURL = logsURL(project, session.Cluster, session.Namespace, session.Pod)
	return reading
}

func (p podSeries) state() State {
	switch {
	case p.evicted:
		return StateEvicted
	case p.killedForMemory:
		return StateKilledForMemory
	case p.waiting || p.restarted:
		return StateRestarting
	}
	switch p.phase {
	case "Running":
		return StateRunning
	case "Pending":
		return StatePending
	case "Succeeded", "Failed":
		return StateEnded
	}
	return StateUnknown
}

// seriesRead is one instant query of the reads readSeries makes, the labels its answer names the
// pod and its place by, and what it sets of a pod from each series it answers. Kubernetes' system
// metrics write pod_name, cluster_name and namespace_name; kube-state-metrics pod, cluster and
// namespace; the pod-owner exporter's container info pod, cluster and exported_namespace; the
// eviction counters pod, cluster_name and namespace.
type seriesRead struct {
	query                   string
	pod, cluster, namespace string
	set                     func(*podSeries, promSample)
}

type podAt struct {
	pod      string
	location Location
}

func (r *Reader) readSeries(ctx context.Context, location Location, pods []string, now time.Time) (map[string]podSeries, error) {
	match := alternatives(pods)
	project := `project_id=` + strconv.Quote(r.cfg.Project)
	cluster, namespace := strconv.Quote(location.Cluster), strconv.Quote(location.Namespace)
	held := func(clusterLabel, namespaceLabel string) string {
		return `,` + project + `,` + clusterLabel + `=` + cluster + `,` + namespaceLabel + `=` + namespace
	}
	system := func(metric, extra string) string {
		return metric + `{pod_name=~` + match + held("cluster_name", "namespace_name") + extra + `}`
	}
	state := func(metric string) string {
		return metric + `{pod=~` + match + held("cluster", "namespace") + `}`
	}
	const systemBy = `project_id, cluster_name, namespace_name, pod_name`
	usage := func(expression string) string { return `sum by (` + systemBy + `) (` + expression + `)` }
	number := func(target func(*podSeries) **float64) func(*podSeries, promSample) {
		return func(p *podSeries, sample promSample) {
			value := sample.value
			*target(p) = &value
		}
	}
	volume := ""
	if r.cfg.DiskVolume != "" {
		volume = `,volume_name=` + strconv.Quote(r.cfg.DiskVolume)
	}
	claims := func(metric string) string {
		return usage(`max by (` + systemBy + `, volume_name, persistentvolumeclaim_name) (` +
			system(metric, `,persistentvolumeclaim_name!=""`+volume) + `)`)
	}
	systemRead := func(query string, set func(*podSeries, promSample)) seriesRead {
		return seriesRead{query: query, pod: "pod_name", cluster: "cluster_name", namespace: "namespace_name", set: set}
	}
	reads := []seriesRead{
		{query: `max by (project_id, cluster, namespace, pod, phase) (` + state("kube_pod_status_phase") + ` == 1)`,
			pod: "pod", cluster: "cluster", namespace: "namespace",
			set: func(p *podSeries, sample promSample) { p.phase = sample.metric["phase"] }},
		{query: `count by (project_id, cluster, namespace, pod) (` + state("kube_pod_container_status_waiting_reason") + ` == 1)`,
			pod: "pod", cluster: "cluster", namespace: "namespace",
			set: func(p *podSeries, _ promSample) { p.waiting = true }},
		systemRead(usage(system("kubernetes_io:container_restart_count", "")), func(p *podSeries, sample promSample) {
			restarts := int64(math.Round(sample.value))
			p.restarts = &restarts
		}),
		systemRead(usage(`increase(`+system("kubernetes_io:container_restart_count", "")+`[`+restartWindow+`])`)+` > 0`,
			func(p *podSeries, _ promSample) { p.restarted = true }),
		systemRead(usage(`rate(`+system("kubernetes_io:container_cpu_core_usage_time", "")+`[`+rateWindow+`])`),
			number(func(p *podSeries) **float64 { return &p.cpu })),
		systemRead(usage(system("kubernetes_io:container_cpu_limit_cores", "")),
			number(func(p *podSeries) **float64 { return &p.cpuLimit })),
		systemRead(usage(system("kubernetes_io:container_memory_used_bytes", `,memory_type="non-evictable"`)),
			number(func(p *podSeries) **float64 { return &p.memory })),
		systemRead(usage(system("kubernetes_io:container_memory_limit_bytes", "")),
			number(func(p *podSeries) **float64 { return &p.memoryLimit })),
		systemRead(claims("kubernetes_io:pod_volume_used_bytes"), number(func(p *podSeries) **float64 { return &p.disk })),
		systemRead(claims("kubernetes_io:pod_volume_total_bytes"), number(func(p *podSeries) **float64 { return &p.diskLimit })),
	}
	if len(r.cfg.Evictions) > 0 {
		counted := make([]string, 0, 2*len(r.cfg.Evictions))
		const byEvictedPod = `sum by (project_id, cluster_name, namespace, pod) `
		for _, name := range r.cfg.Evictions {
			watch := `sum_over_time(` + name + `{pod=~` + match + held("cluster_name", "namespace") + `}[` + endWindow + `])`
			kubelet := `sum_over_time(` + system(name, "") + `[` + endWindow + `])`
			kubelet = `label_replace(label_replace(` + kubelet +
				`, "pod", "$1", "pod_name", "(.+)"), "namespace", "$1", "namespace_name", "(.+)")`
			counted = append(counted, `(`+byEvictedPod+`(`+watch+`) > 0)`, `(`+byEvictedPod+`(`+kubelet+`) > 0)`)
		}
		reads = append(reads, seriesRead{query: strings.Join(counted, " or "), pod: "pod", cluster: "cluster_name", namespace: "namespace",
			set: func(p *podSeries, _ promSample) { p.evicted = true }})
	}
	if r.cfg.OOMKills != "" {
		// The kills name a container by its runtime id; kube_pod_container_info ties that id, which
		// it writes with its runtime's scheme, to the pod. A restarted container has a new id, so an
		// older kill names no container the pod runs now unless the series of its last hour holds it.
		containers := `label_replace(last_over_time(kube_pod_container_info{pod=~` + match + held("cluster", "exported_namespace") +
			ownerExporter + `}[` + endWindow + `]), "container_id", "$1", "container_id", "[a-z]+://(.+)")`
		kills := `sum by (container_id) (sum_over_time(` + r.cfg.OOMKills + `{` + project + `,cluster_name=` + cluster + `}[` + endWindow + `])) > 0`
		reads = append(reads, seriesRead{query: `count by (project_id, cluster, exported_namespace, pod) (` + containers +
			` and on (container_id) (` + kills + `))`, pod: "pod", cluster: "cluster", namespace: "exported_namespace",
			set: func(p *podSeries, _ promSample) { p.killedForMemory = true }})
	}

	answers := make([][]promSample, len(reads))
	group, groupCtx := errgroup.WithContext(ctx)
	for index, read := range reads {
		group.Go(func() error {
			samples, err := r.instantQuery(groupCtx, read.query, now)
			answers[index] = samples
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	series := make(map[string]podSeries, len(pods))
	for _, pod := range pods {
		series[pod] = podSeries{at: now}
	}
	for index, read := range reads {
		for _, sample := range answers[index] {
			labels := sample.metric
			pod := labels[read.pod]
			kept, asked := series[pod]
			if !asked || labels["project_id"] != r.cfg.Project ||
				labels[read.cluster] != location.Cluster || labels[read.namespace] != location.Namespace {
				continue
			}
			read.set(&kept, sample)
			series[pod] = kept
		}
	}
	return series, nil
}

// alternatives is a quoted PromQL regular expression matching exactly one of values.
func alternatives(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = regexp.QuoteMeta(value)
	}
	return strconv.Quote(strings.Join(quoted, "|"))
}

type promSample struct {
	metric map[string]string
	value  float64
}

func (r *Reader) instantQuery(ctx context.Context, query string, at time.Time) ([]promSample, error) {
	endpoint := r.cfg.MonitoringAPI + "/v1/projects/" + url.PathEscape(r.cfg.Project) +
		"/location/global/prometheus/api/v1/query"
	form := url.Values{"query": {query}, "time": {strconv.FormatFloat(float64(at.UnixMilli())/1000, 'f', 3, 64)}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build the series query: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("query the pods' series: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("read the pods' series: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("query the pods' series: %s: %s", response.Status, shorten(body))
	}
	var answer struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("decode the pods' series: %w", err)
	}
	if answer.Status != "success" || answer.Data.ResultType != "vector" {
		return nil, fmt.Errorf("query the pods' series: status %q, result %q: %s", answer.Status, answer.Data.ResultType, shorten(body))
	}
	samples := make([]promSample, 0, len(answer.Data.Result))
	for _, result := range answer.Data.Result {
		text, ok := result.Value[1].(string)
		if !ok {
			return nil, fmt.Errorf("decode the pods' series: a sample's value is %v, not a string", result.Value[1])
		}
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("decode the pods' series: %w", err)
		}
		if math.IsNaN(value) || math.IsInf(value, 0) {
			continue
		}
		samples = append(samples, promSample{metric: result.Metric, value: value})
	}
	return samples, nil
}

func shorten(body []byte) string {
	text := strings.Join(strings.Fields(string(body)), " ")
	if len(text) > 300 {
		return text[:300] + "…"
	}
	return text
}

// escapeConsole writes text as the Cloud console reads a value in its address.
func escapeConsole(text string) string {
	return strings.ReplaceAll(url.QueryEscape(text), "+", "%20")
}
