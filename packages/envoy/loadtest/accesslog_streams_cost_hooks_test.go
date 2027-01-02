//go:build testhooks

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func postgresSamples(cores func(i int) float64) []sample {
	at := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	ticks := 0.0
	var ss []sample
	for i := range 37 {
		if i > 0 {
			ticks += cores(i-1) * 5 * clkTck
		}
		ss = append(ss, sample{At: at.Add(time.Duration(i) * 5 * time.Second), InWindow: true, CPUTicks: map[string]float64{postgresProcess: ticks}})
	}
	return ss
}

func TestTheAccessLogJudgeReportsTheStreamsCostBesideItsBudgets(t *testing.T) {
	production, err := store.ScaledPoolSizes(store.ConnectionsPerTestProcess)
	if err != nil {
		t.Fatal(err)
	}
	if production.Shared != dispatchSharedPool || store.LivePoolSize != dispatchLivePoolConnections || store.IndexBuildConnections != dispatchIndexBuildConnections {
		t.Fatalf("the server's shared pool holds %d connections beside the live pages' %d and the index builds' %d, and the report's budget %d beside %d and %d",
			production.Shared, store.LivePoolSize, store.IndexBuildConnections, dispatchSharedPool, dispatchLivePoolConnections, dispatchIndexBuildConnections)
	}
	dir := t.TempDir()
	spikePath, sustainedPath := filepath.Join(dir, "spike.json"), filepath.Join(dir, "sustained.json")
	writeFixtureJSON(t, spikePath, postgresSamples(func(i int) float64 { return map[bool]float64{true: 8, false: 1}[i == 18] }))
	writeFixtureJSON(t, sustainedPath, postgresSamples(func(i int) float64 { return map[bool]float64{true: 2, false: 1}[i >= 12 && i < 24] }))
	readSamplesOf := func(path string) []sample {
		t.Helper()
		ss, err := readSamples(path)
		if err != nil {
			t.Fatal(err)
		}
		return ss
	}
	at := time.Date(2026, 12, 3, 14, 16, 20, 0, time.UTC)
	lines := linesOf(t, heldLine(t, at, 3, 900, 1000), heldLine(t, at.Add(500*time.Millisecond), 3, 900, 1000))
	report := func(samplesPath string) (issueListReport, string) {
		t.Helper()
		rep := reportOf(t, lines, nil, nil)
		var ss []sample
		if samplesPath != "" {
			ss = readSamplesOf(samplesPath)
		}
		rep.coresFrom(ss, samplesPath != "")
		var out strings.Builder
		if err := issueListVerdict(&out, &rep, false, false, false); err != nil {
			t.Fatal(err)
		}
		return rep, out.String()
	}
	spike, spikeText := report(spikePath)
	sustained, sustainedText := report(sustainedPath)
	for _, c := range []struct {
		name          string
		cores         *postgresCores
		mean, highest float64
	}{{"a spike", spike.Cores, 215.0 / 180, 95.0 / 60}, {"a sustained minute", sustained.Cores, 240.0 / 180, 2}} {
		if c.cores == nil || c.cores.Samples != 37 || c.cores.Minutes != 3 ||
			fmt.Sprintf("%.4f %.4f", c.cores.Mean, c.cores.HighestMinute) != fmt.Sprintf("%.4f %.4f", c.mean, c.highest) {
			t.Fatalf("%s read Postgres's cores %+v, want a mean of %.4f and a highest minute of %.4f over 37 samples", c.name, c.cores, c.mean, c.highest)
		}
	}
	if spike.Cores.HighestMinute >= sustained.Cores.HighestMinute {
		t.Fatalf("a spike's highest minute %.2f is not below a sustained minute's %.2f", spike.Cores.HighestMinute, sustained.Cores.HighestMinute)
	}
	if p, q := summarizeResources(readSamplesOf(spikePath), 0, 180).CPUCoresPeak5s[postgresProcess], summarizeResources(readSamplesOf(sustainedPath), 0, 180).CPUCoresPeak5s[postgresProcess]; p != 8 || q != 2 {
		t.Fatalf("the 5-second peaks read %g and %g, want 8 for the spike and 2 for the sustained minute", p, q)
	}
	for text, rows := range map[string][]string{
		spikeText: {"| most streams held at one time | 2 | the shared pool's 34 connections by default: the log names no size |", "| longest `stream_hold_ms` | 900 | - |",
			"| Postgres cores, mean over the window | 1.19 over 37 samples | - |", "| Postgres cores, highest 1-minute mean | 1.58 over 3 whole minutes | - |"},
		sustainedText: {"| Postgres cores, mean over the window | 1.33 over 37 samples | - |", "| Postgres cores, highest 1-minute mean | 2.00 over 3 whole minutes | - |"},
	} {
		for _, row := range rows {
			if !strings.Contains(text, row) {
				t.Errorf("the report holds no row %q:\n%s", row, text)
			}
		}
	}
	if _, text := report(""); !strings.Contains(text, "| Postgres cores, mean over the window | - | - |") || !strings.Contains(text, "Postgres's cores are not known: no samples.json was given.") {
		t.Fatalf("a report with no samples.json does not say its cores are not known:\n%s", text)
	}
}
