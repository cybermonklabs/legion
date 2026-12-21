package envoyload

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// productionRTTTestSpread is a hub of three NATS pods, one in each zone.
var productionRTTTestSpread = ProductionSpread{NATS: []ProductionPod{
	{Pod: "envoy-nats-0", Zone: "us-west1-a"}, {Pod: "envoy-nats-1", Zone: "us-west1-c"}, {Pod: "envoy-nats-2", Zone: "us-west1-b"}}}

// productionRTTTestLinks are the medians Cloud Monitoring answers of each hub pod's flows by the
// zone at their other end, with a flow within a pod's own zone, which is no route link.
func productionRTTTestLinks() []promSample {
	sample := func(pod, zone string, ms float64) promSample {
		return promSample{Metric: map[string]string{"pod_name": pod, "remote_zone": zone}, Value: ms}
	}
	return []promSample{
		sample("envoy-nats-1", "us-west1-a", 0.507), sample("envoy-nats-0", "us-west1-b", 0.536), sample("envoy-nats-0", "us-west1-a", 0.9),
		sample("envoy-nats-0", "us-west1-c", 0.542), sample("envoy-nats-1", "us-west1-b", 0.512), sample("envoy-nats-2", "us-west1-a", 0.506),
		sample("envoy-nats-2", "us-west1-c", 0.507),
	}
}

// Production's route round trip is read per ordered link of its hub: the median, over the last
// day, of the round trips GKE measures on the TCP flows from one hub NATS pod to the hub pod in
// another zone, read in the cluster's project as Cloud Monitoring's PromQL answers it. The rig's
// nats-<n> stands for envoy-nats-<n>, and the reading says so. A read that lacks a link, or holds
// no positive round trip of one, a hub with two pods in one zone, and a refused query are no
// reading.
func TestProductionsRouteRoundTripIsReadForEachLinkOfTheHub(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var asked string
	query := func(samples []promSample) func(context.Context, string) ([]promSample, error) {
		return func(_ context.Context, promql string) ([]promSample, error) {
			asked = promql
			return samples, nil
		}
	}
	got, err := ReadProductionRouteRTT(ctx, query(productionRTTTestLinks()), productionRTTTestSpread)
	if err != nil {
		t.Fatal(err)
	}
	if got.Metric != "networking.googleapis.com/pod_flow/rtt" || got.Window != "1d" || got.ReadAt.IsZero() || got.Query != asked {
		t.Errorf("the reading is %+v, want the pod-flow round trip over a day and the query it asked", got)
	}
	if want := map[string]string{"nats-0": "envoy-nats-0", "nats-1": "envoy-nats-1", "nats-2": "envoy-nats-2"}; !reflect.DeepEqual(got.Servers, want) {
		t.Errorf("the reading maps the rig's servers as %v, want %v", got.Servers, want)
	}
	link := func(from, to, toZone string, ms float64) ProductionRouteLink {
		return ProductionRouteLink{From: "nats-" + from, To: "nats-" + to, FromPod: "envoy-nats-" + from, ToPod: "envoy-nats-" + to, ToZone: toZone, RoundTripMS: ms}
	}
	want := []ProductionRouteLink{link("0", "1", "us-west1-c", 0.542), link("0", "2", "us-west1-b", 0.536), link("1", "0", "us-west1-a", 0.507),
		link("1", "2", "us-west1-b", 0.512), link("2", "0", "us-west1-a", 0.506), link("2", "1", "us-west1-c", 0.507)}
	if !reflect.DeepEqual(got.Links, want) {
		t.Errorf("the links are %+v, want %+v", got.Links, want)
	}
	for _, part := range []string{"histogram_quantile(0.5,", "sum by (pod_name, remote_zone, le)", "networking_googleapis_com:pod_flow_rtt_bucket", `namespace_name="envoy"`,
		`pod_name=~"envoy-nats-[0-9]+"`, `remote_namespace="envoy"`, `remote_workload="envoy-nats"`, "[1d]"} {
		if !strings.Contains(asked, part) {
			t.Errorf("the query %s holds no %s", asked, part)
		}
	}
	lacking := productionRTTTestLinks()[:5]
	zero := productionRTTTestLinks()
	zero[0].Value = 0
	for name, samples := range map[string][]promSample{"no answer": nil, "a missing link": lacking, "a zero round trip": zero} {
		if _, err := ReadProductionRouteRTT(ctx, query(samples), productionRTTTestSpread); err == nil || !strings.Contains(err.Error(), "no reading") {
			t.Errorf("%s reads %v, want a refusal saying it is no reading", name, err)
		}
	}
	shared := ProductionSpread{NATS: []ProductionPod{{Pod: "envoy-nats-0", Zone: "us-west1-a"}, {Pod: "envoy-nats-1", Zone: "us-west1-a"}, {Pod: "envoy-nats-2", Zone: "us-west1-b"}}}
	if _, err := ReadProductionRouteRTT(ctx, query(productionRTTTestLinks()), shared); err == nil || !strings.Contains(err.Error(), "both stand in us-west1-a") {
		t.Errorf("a hub with two pods in one zone reads %v, want a refusal", err)
	}
	failed := func(context.Context, string) ([]promSample, error) { return nil, errors.New("403 Forbidden") }
	if _, err := ReadProductionRouteRTT(ctx, failed, productionRTTTestSpread); err == nil || !strings.Contains(err.Error(), "403 Forbidden") {
		t.Errorf("a refused query reads %v, want the refusal", err)
	}
}

// The PromQL client asks Cloud Monitoring's Prometheus API of a project with a bearer token and
// reads its vector, each sample's labels and value; an answer that is no success is its error.
func TestThePromQLClientReadsAVector(t *testing.T) {
	t.Parallel()
	var path, query, auth string
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		path, query, auth = r.URL.Path, r.URL.Query().Get("query"), r.Header.Get("Authorization")
		if query == "bad" {
			rw.WriteHeader(http.StatusBadRequest)
			_, _ = rw.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error"}`))
			return
		}
		_, _ = rw.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"pod_name":"envoy-nats-0"},"value":[1797798990.288,"0.51"]}]}}`))
	}))
	t.Cleanup(server.Close)
	client := promQLClient{BaseURL: server.URL, Project: "project-1", Tokens: staticTokens("token-1")}
	samples, err := client.Query(context.Background(), "up")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/projects/project-1/location/global/prometheus/api/v1/query" || query != "up" || auth != "Bearer token-1" {
		t.Errorf("the client asked %s?query=%s with %q", path, query, auth)
	}
	if want := []promSample{{Metric: map[string]string{"pod_name": "envoy-nats-0"}, Value: 0.51}}; !reflect.DeepEqual(samples, want) {
		t.Errorf("the vector is %+v, want %+v", samples, want)
	}
	if _, err := client.Query(context.Background(), "bad"); err == nil || !strings.Contains(err.Error(), "parse error") {
		t.Errorf("a refused query answers %v, want its error", err)
	}
}
