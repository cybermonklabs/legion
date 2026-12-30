package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type ruleWarmupCluster struct {
	*fakeCampaignCluster
	look    campaignWarmupLook
	touches int
}

func (k *ruleWarmupCluster) Warmup(context.Context, string) (campaignWarmupLook, error) {
	return k.look, nil
}
func (k *ruleWarmupCluster) EndWarmup(context.Context, string) error {
	k.touches++
	k.look.EndFile = true
	return nil
}

func TestWarmupUsesReadDecayAndStableCPUForEveryShape(t *testing.T) {
	t.Parallel()
	var fixture struct {
		StartedAt time.Time `json:"started_at"`
		CPU       []float64 `json:"cpu_percent"`
		Reads     []float64 `json:"read_ops_per_s"`
	}
	b, err := os.ReadFile("testdata/run-minutes/warmup.json")
	if err != nil || json.Unmarshal(b, &fixture) != nil {
		t.Fatalf("stored minutes: %v", err)
	}
	for _, shape := range []string{"ep-32-cache", "alone-32", "prod-32"} {
		for _, control := range []string{"stored", "reads never fall", "CPU changes", "missing minute"} {
			t.Run(shape+"/"+control, func(t *testing.T) {
				t.Parallel()
				start := fixture.StartedAt
				now := start.Add(40 * time.Minute)
				points := func(metric string) []cloudsqlPoint {
					var out []cloudsqlPoint
					for i := 1; i <= 40; i++ {
						if control == "missing minute" && i == 25 {
							continue
						}
						value := fixture.Reads[i] * 60
						if metric == cloudsqlCPUMetric {
							value = fixture.CPU[i] / 100
						}
						if control == "reads never fall" && metric != cloudsqlCPUMetric {
							value = 726 * 60
						}
						if control == "CPU changes" && metric == cloudsqlCPUMetric {
							value = float64(i) / 100
						}
						out = append(out, cloudsqlPoint{At: start.Add(time.Duration(i) * time.Minute), Value: value})
					}
					return out
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					metric := cloudsqlDiskReadOpsMetric
					aligner := cloudsqlAlignSum
					if strings.Contains(r.URL.Query().Get("filter"), cloudsqlCPUMetric) {
						metric, aligner = cloudsqlCPUMetric, cloudsqlAlignMean
					}
					if r.URL.Query().Get("filter") != cloudsqlFilter(metric, "example-project:example-instance") || r.URL.Query().Get("aggregation.perSeriesAligner") != aligner {
						t.Errorf("wrong warm-up series: %s", r.URL)
						http.Error(w, "wrong metric", 400)
						return
					}
					_, _ = io.WriteString(w, cloudsqlSeriesAnswer(metric, metric != cloudsqlCPUMetric, "", points(metric)...))
				}))
				defer srv.Close()
				dir := t.TempDir()
				table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
				if err != nil {
					t.Fatal(err)
				}
				k := &ruleWarmupCluster{look: campaignWarmupLook{Step: "shape", Instance: "example-instance", StartedAt: start}}
				j := &campaignJob{Name: "example-run", Shape: shape}
				c := &campaign{dir: dir, table: table, st: &campaignState{Config: campaignConfig{Project: "example-project", Warmup: campaignDuration(30 * time.Minute)}, Jobs: []*campaignJob{j}},
					kube: k, records: testRecordsOf(t, dir, "example"), monitoring: srv.URL, tokens: cloudsqlTestTokens, now: func() time.Time { return now }, out: io.Discard}
				if _, err := c.followWarmup(t.Context(), j); err != nil {
					t.Fatal(err)
				}
				if control != "stored" {
					if k.touches != 0 {
						t.Fatalf("%s ended warm-up: %+v", control, j.Warmup)
					}
					k.look.EndedAt, k.look.EndedBy = start.Add(2*time.Hour), warmupEndedByBound
					now = k.look.EndedAt
					if _, err := c.followWarmup(t.Context(), j); err != nil {
						t.Fatal(err)
					}
					if j.Warmup == nil || j.Warmup.EndedBy != warmupLimit || !strings.Contains(j.Warmup.text(), "not settled") {
						t.Fatalf("limit: %+v", j.Warmup)
					}
					return
				}
				if k.touches != 1 || j.Warmup == nil || j.Warmup.SettledAt == nil || !j.Warmup.SettledAt.Before(start.Add(42*time.Minute)) || j.Warmup.SettledAt.Before(start.Add(30*time.Minute)) {
					t.Fatalf("stored warm-up: touches %d, %+v; want its first settled minute before 10:20Z", k.touches, j.Warmup)
				}
				b, _ := json.Marshal(j.Warmup)
				for _, key := range []string{"read_mean", "read_peak", "cpu_mean", "cpu_previous_mean", "minutes", "read_minutes"} {
					if !strings.Contains(string(b), key) {
						t.Errorf("warm-up keeps no %s: %s", key, b)
					}
				}
				if _, err := c.followWarmup(t.Context(), j); err != nil || k.touches != 1 {
					t.Fatalf("second look: %d touches, %v", k.touches, err)
				}
			})
		}
	}
}

func TestWarmupFileGivesReplayAndNeighbourOneEnd(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 29, 9, 38, 36, 0, time.UTC)
	file := filepath.Join(t.TempDir(), "warmup-done")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	touched := start.Add(31 * time.Minute)
	if err := os.Chtimes(file, touched, touched); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	replay := newWarmupGate(start, 30*time.Minute, 2*time.Hour, file, 10*time.Second, true)
	neighbour := newWarmupGate(start.Add(-3*time.Second), 30*time.Minute, 2*time.Hour, file, 10*time.Second, true)
	if a, b := replay.byFile(start, info), neighbour.byFile(start.Add(-3*time.Second), info); !a.Equal(b) {
		t.Fatalf("replay %s, neighbour %s", a, b)
	}
	control := newWarmupGate(start, 30*time.Minute, 30*time.Minute, "", 10*time.Second, true)
	if end, _ := control.ended(); !end.Equal(time.Date(2026, 12, 29, 10, 9, 0, 0, time.UTC)) {
		t.Fatalf("1.2-times drive reused measured warm-up end: %s", end)
	}
}

func TestWarmupRunnerEndFileIsNotRetouched(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "kubectl")
	body := fmt.Sprintf(`#!/usr/bin/env bash
shift 2
if [ "$1" = get ]; then echo runner-pod; exit; fi
exec sh -c "${8//\/work\//%s/work/}"
`, root)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := filepath.Join(root, "work", "steps", "shape")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	if err := k.EndWarmup(t.Context(), "example-run"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(path, "warmup-done")
	old := time.Date(2026, 12, 29, 10, 8, 0, 0, time.UTC)
	if err := os.Chtimes(file, old, old); err != nil {
		t.Fatal(err)
	}
	if err := k.EndWarmup(t.Context(), "example-run"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("end file moved: %v, %v", info, err)
	}
}
