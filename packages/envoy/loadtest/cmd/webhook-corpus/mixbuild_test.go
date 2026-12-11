package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	noActionRead   = "testdata/prometheus/no-action-label.json"
	withActionRead = "testdata/prometheus/with-action-label.json"
)

// The mix builder refuses a traffic read whose series carry no action label, as a listener that
// serves route, event and hook alone answers, naming the label and a series that lacks it, and
// writes no mix. The same read with an action on each series of an event that has one builds a
// mix whose shares and histogram are the read's.
func TestTheMixBuilderRefusesAReadWithNoActionLabel(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "mix.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{"mix", "-read", noActionRead, "-reading", "a test read", "-out", out}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), `no "action" label`) || !strings.Contains(stderr.String(), `event="check_run"`) {
		t.Errorf("exit %d, want 1 and a refusal naming the action label and a series without it; stderr:\n%s", code, stderr.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("a refused read wrote %s (stat: %v)", out, err)
	}

	b, err := os.ReadFile(noActionRead)
	if err != nil {
		t.Fatal(err)
	}
	var read map[string]any
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	actions := map[string]string{"check_run": "completed", "pull_request": "opened", "event_callback": "reaction_added"}
	for _, sample := range read["data"].(map[string]any)["result"].([]any) {
		metric := sample.(map[string]any)["metric"].(map[string]any)
		if action, ok := actions[metric["event"].(string)]; ok {
			metric["action"] = action
		}
	}
	labelled, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	readPath := filepath.Join(t.TempDir(), "read.json")
	if err := os.WriteFile(readPath, labelled, 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"mix", "-read", readPath, "-reading", "a test read", "-out", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("the labelled read: exit %d: %s", code, stderr.String())
	}
	mix, err := readMix(out)
	if err != nil {
		t.Fatal(err)
	}
	if mix.Provisional || mix.Reading != "a test read" {
		t.Errorf("the built mix is provisional %v and names the reading %q", mix.Provisional, mix.Reading)
	}
	total := 8386.0 + 282 + 206 + 3
	want := map[pairKey]float64{
		{"github", "check_run", "completed"}:          8386 / total,
		{"github", "pull_request", "opened"}:          282 / total,
		{"github", "push", ""}:                        206 / total,
		{"slack", "event_callback", "reaction_added"}: 3 / total,
	}
	if len(mix.Pairs) != len(want) {
		t.Errorf("the mix holds %d pairs, want %d", len(mix.Pairs), len(want))
	}
	for _, p := range mix.Pairs {
		key := pairKey{p.Route, p.Event, p.Action}
		if math.Abs(p.Share-want[key]) > 1e-9 {
			t.Errorf("%s: share %v, want %v", key, p.Share, want[key])
		}
	}
	for _, r := range mix.Routes {
		if r.Route != "github" {
			continue
		}
		if got, want := r.BodyBytes[1], (bucket{LE: 16384, Share: (5210 + 12 + 180) / (8386.0 + 282 + 206)}); got.LE != want.LE || math.Abs(got.Share-want.Share) > 1e-9 {
			t.Errorf("github's second bucket %+v, want %+v", got, want)
		}
	}
}

// Exclusion uses the complete pinned tree, not the locally vendored derivation schemas.
// The excluded pair spans two hooks; retained shares and histograms omit both hooks' counts.
func TestTheMixBuilderExcludesPairsWithoutAnUpstreamSchema(t *testing.T) {
	t.Parallel()
	type row struct {
		route, event, action, hook string
		counts                     [4]int
	}
	rows := []row{
		{"github", "check_run", "completed", "1", [4]int{12, 48, 60, 60}},
		{"github", "workflow_job", "completed", "2", [4]int{3, 21, 30, 30}},
		{"github", "issues", "status_changed", "3", [4]int{20, 20, 20, 20}},
		{"github", "issues", "status_changed", "4", [4]int{30, 30, 30, 30}},
		{"slack", "event_callback", "reaction_added", "5", [4]int{8, 10, 10, 10}},
	}
	bounds := []string{"1024", "2048", "4096", "+Inf"}
	var samples []any
	for _, row := range rows {
		for i, bound := range bounds {
			samples = append(samples, map[string]any{
				"metric": map[string]string{
					"route": row.route, "event": row.event, "action": row.action, "hook": row.hook, "le": bound,
				},
				"value": []any{1796601600, fmt.Sprint(row.counts[i])},
			})
		}
	}
	// This bound exists only for the excluded pair and must not enter a retained histogram.
	samples = append(samples, map[string]any{
		"metric": map[string]string{
			"route": "github", "event": "issues", "action": "status_changed", "hook": "3", "le": "512",
		},
		"value": []any{1796601600, "20"},
	})
	read, err := json.Marshal(map[string]any{
		"status": "success", "data": map[string]any{"resultType": "vector", "result": samples},
	})
	if err != nil {
		t.Fatal(err)
	}
	mix, err := buildMix(read, "synthetic-schema-coverage.json", "a hand-written schema-coverage test read")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := encodeMix(mix)
	if err != nil {
		t.Fatal(err)
	}
	mix, err = parseMix(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(mix.Excluded) != 1 {
		t.Fatalf("excluded pairs: %+v, want only issues status_changed", mix.Excluded)
	}
	excluded := mix.Excluded[0]
	if excluded.Route != "github" || excluded.Event != "issues" || excluded.Action != "status_changed" ||
		math.Abs(excluded.Share-50.0/150) > 1e-12 || !strings.Contains(excluded.Reason, octokitCommit) ||
		!strings.Contains(excluded.Reason, "no schema") {
		t.Errorf("excluded pair: %+v, want issues status_changed, 50/150 of the original read and the pinned schema reason", excluded)
	}
	wantPairs := map[pairKey]float64{
		{"github", "check_run", "completed"}:          0.6,
		{"github", "workflow_job", "completed"}:       0.3,
		{"slack", "event_callback", "reaction_added"}: 0.1,
	}
	if len(mix.Pairs) != len(wantPairs) {
		t.Fatalf("retained pairs: %+v, want %+v", mix.Pairs, wantPairs)
	}
	for _, pair := range mix.Pairs {
		key := pairKey{pair.Route, pair.Event, pair.Action}
		want, exists := wantPairs[key]
		if !exists || math.Abs(pair.Share-want) > 1e-12 {
			t.Errorf("retained %s: share %g, want %g (present %v)", key, pair.Share, want, exists)
		}
	}
	wantRoutes := map[string][]bucket{
		"github": {{1024, 15.0 / 90}, {2048, 69.0 / 90}, {4096, 1}},
		"slack":  {{1024, 0.8}, {2048, 1}, {4096, 1}},
	}
	if len(mix.Routes) != len(wantRoutes) {
		t.Fatalf("retained routes: %+v, want github and slack", mix.Routes)
	}
	for _, route := range mix.Routes {
		want := wantRoutes[route.Route]
		if len(route.BodyBytes) != len(want) {
			t.Fatalf("%s histogram: %+v, want %+v", route.Route, route.BodyBytes, want)
		}
		for i, got := range route.BodyBytes {
			if got.LE != want[i].LE || math.Abs(got.Share-want[i].Share) > 1e-12 {
				t.Errorf("%s bucket %d: %+v, want %+v", route.Route, i, got, want[i])
			}
		}
	}
}
