package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Production's round trip between its hub's NATS servers, each in a zone of its own: the round trip
// GKE measures on each TCP flow from one hub NATS pod to another (networking.googleapis.com's
// pod_flow/rtt, in milliseconds), which Cloud Monitoring serves through its PromQL API in the
// project of the cluster the issue pod runs in, read as the pod. The issue pod reaches neither the
// hub's monitor port nor a pod's proxy, so no /routez of production is read.
const (
	productionRouteRTTMetric = "networking.googleapis.com/pod_flow/rtt"
	productionRouteRTTWindow = "1d"
	// productionNATSWorkload is the clustered hub's NATS StatefulSet, the workload each hub pod's
	// flows name at their other end.
	productionNATSWorkload = "envoy-nats"
	// metadataProjectURL is where a pod reads the project of the cluster it runs in.
	metadataProjectURL = "http://metadata.google.internal/computeMetadata/v1/project/project-id"
	// monitoringBaseURL is Cloud Monitoring's API, whose PromQL query of a project is under
	// /v1/projects/<project>/location/global/prometheus/api/v1/query.
	monitoringBaseURL = "https://monitoring.googleapis.com"
)

// productionRouteRTTSeries is the bucket series of every flow from a hub NATS pod to another.
var productionRouteRTTSeries = fmt.Sprintf(`networking_googleapis_com:pod_flow_rtt_bucket{namespace_name=%q,pod_name=~"%s-[0-9]+",remote_namespace=%q,remote_workload=%q}`,
	productionNamespace, productionNATSWorkload, productionNamespace, productionNATSWorkload)

// ProductionRouteRTT is production's round trip on each route link of its hub as one read saw it:
// for each ordered link, the median over Window of the round trips of the flows from one hub NATS
// pod to another, which Query reads. The rig's nats-<n> stands for production's envoy-nats-<n>,
// in order (Servers), so the rig's route from nats-i to nats-j carries the reading of
// envoy-nats-i's flows to envoy-nats-j.
type ProductionRouteRTT struct {
	ReadAt  time.Time             `yaml:"read_at" json:"read_at"`
	Metric  string                `yaml:"metric" json:"metric"`
	Window  string                `yaml:"window" json:"window"`
	Query   string                `yaml:"query" json:"query"`
	Servers map[string]string     `yaml:"servers" json:"servers"`
	Links   []ProductionRouteLink `yaml:"links" json:"links"`
}

// ProductionRouteLink is one ordered link's median round trip: from the rig's server From, which
// stands for FromPod, to To, which stands for ToPod, the hub pod in ToZone.
type ProductionRouteLink struct {
	From        string  `yaml:"from" json:"from"`
	To          string  `yaml:"to" json:"to"`
	FromPod     string  `yaml:"from_pod" json:"from_pod"`
	ToPod       string  `yaml:"to_pod" json:"to_pod"`
	ToZone      string  `yaml:"to_zone" json:"to_zone"`
	RoundTripMS float64 `yaml:"round_trip_ms" json:"round_trip_ms"`
}

// link is the reading of the rig's route from server from to server to.
func (r *ProductionRouteRTT) link(from, to string) (ProductionRouteLink, bool) {
	i := slices.IndexFunc(r.Links, func(l ProductionRouteLink) bool { return l.From == from && l.To == to })
	if i < 0 {
		return ProductionRouteLink{}, false
	}
	return r.Links[i], true
}

// problem names why r is no reading a native run can add: nil, or an ordered link of the rig's
// servers with no positive round trip.
func (r *ProductionRouteRTT) problem() error {
	if r == nil {
		return errors.New("production's NATS route round trip is required for a native run, which adds each link's on its route of the cluster; the render reads it from production (ReadProductionRouteRTT)")
	}
	var missing []string
	for _, from := range jobServers {
		for _, to := range jobServers {
			if l, ok := r.link(from, to); from != to && (!ok || !(l.RoundTripMS > 0) || math.IsInf(l.RoundTripMS, 0)) {
				missing = append(missing, from+" to "+to)
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("production's NATS route round trip has no reading of a positive round trip for %s", strings.Join(missing, ", "))
	}
	return nil
}

// promSample is one sample of a PromQL instant vector: its labels and its value.
type promSample struct {
	Metric map[string]string
	Value  float64
}

// ReadProductionRouteRTT reads production's route round trip of each ordered link through query,
// a PromQL instant query of each hub pod's flows by the zone at their other end. spread is
// production's hub, whose pods stand in a zone each, so a flow's zone names the pod it reaches; the
// rig's servers stand for the hub's in order. A hub of two pods in one zone, and a read with no
// positive median of a link, are refused.
func ReadProductionRouteRTT(ctx context.Context, query func(context.Context, string) ([]promSample, error), spread ProductionSpread) (ProductionRouteRTT, error) {
	reading := ProductionRouteRTT{ReadAt: time.Now().UTC(), Metric: productionRouteRTTMetric, Window: productionRouteRTTWindow, Servers: map[string]string{},
		Query: fmt.Sprintf("histogram_quantile(0.5, sum by (pod_name, remote_zone, le) (rate(%s[%s])))", productionRouteRTTSeries, productionRouteRTTWindow)}
	if len(spread.NATS) != len(jobServers) {
		return reading, fmt.Errorf("production's route round trip: the hub has %d NATS pods, want %d", len(spread.NATS), len(jobServers))
	}
	server, zone, inZone := map[string]string{}, map[string]string{}, map[string]string{}
	for i, pod := range spread.NATS {
		if other, ok := inZone[pod.Zone]; ok {
			return reading, fmt.Errorf("production's route round trip: hub pods %s and %s both stand in %s, so a flow's zone names neither", other, pod.Pod, pod.Zone)
		}
		reading.Servers[jobServers[i]], server[pod.Pod], zone[pod.Pod], inZone[pod.Zone] = pod.Pod, jobServers[i], pod.Zone, pod.Pod
	}
	samples, err := query(ctx, reading.Query)
	if err != nil {
		return reading, fmt.Errorf("production's route round trip: %w", err)
	}
	for _, s := range samples {
		fromPod, toPod := s.Metric["pod_name"], inZone[s.Metric["remote_zone"]]
		from, to := server[fromPod], server[toPod]
		if from == "" || to == "" || from == to {
			continue
		}
		reading.Links = append(reading.Links, ProductionRouteLink{From: from, To: to, FromPod: fromPod, ToPod: toPod, ToZone: zone[toPod], RoundTripMS: s.Value})
	}
	slices.SortFunc(reading.Links, func(a, b ProductionRouteLink) int {
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.To, b.To))
	})
	if err := reading.problem(); err != nil {
		return reading, fmt.Errorf("%w: %s answered %+v", err, reading.Query, samples)
	}
	return reading, nil
}

// promQLClient asks Cloud Monitoring's PromQL API of Project (BaseURL monitoringBaseURL where
// empty), each request signed with a token of Tokens; HTTP is http.DefaultClient where nil.
type promQLClient struct {
	BaseURL string
	Project string
	Tokens  TokenSource
	HTTP    *http.Client
}

// Query is promql's instant vector; an answer that is no success is the query's error, with the
// API's own words.
func (c promQLClient) Query(ctx context.Context, promql string) ([]promSample, error) {
	token, err := c.Tokens.Token(ctx)
	if err != nil {
		return nil, err
	}
	endpoint := cmp.Or(c.BaseURL, monitoringBaseURL) + "/v1/projects/" + url.PathEscape(c.Project) + "/location/global/prometheus/api/v1/query?query=" + url.QueryEscape(promql)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := httpClientOr(c.HTTP).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var answer struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || resp.StatusCode != http.StatusOK || answer.Status != "success" {
		return nil, fmt.Errorf("PromQL query of project %s: HTTP %d: %s", c.Project, resp.StatusCode, clipMessage(body))
	}
	if answer.Data.ResultType != "vector" {
		return nil, fmt.Errorf("PromQL query of project %s answered a %s, not a vector", c.Project, answer.Data.ResultType)
	}
	samples := make([]promSample, 0, len(answer.Data.Result))
	for _, r := range answer.Data.Result {
		text, _ := r.Value[1].(string)
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("PromQL query of project %s: the sample %v holds no number: %w", c.Project, r.Value, err)
		}
		samples = append(samples, promSample{Metric: r.Metric, Value: value})
	}
	return samples, nil
}

// metadataProject is the project of the cluster the pod runs in, as its metadata server names it.
func metadataProject(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataProjectURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("the metadata server's project: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	project := strings.TrimSpace(string(body))
	if err != nil || resp.StatusCode != http.StatusOK || project == "" {
		return "", fmt.Errorf("the metadata server's project: HTTP %d: %s (%v)", resp.StatusCode, clipMessage(body), err)
	}
	return project, nil
}
