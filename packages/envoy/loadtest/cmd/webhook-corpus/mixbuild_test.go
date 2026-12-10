package main

import (
	"bytes"
	"encoding/json"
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
