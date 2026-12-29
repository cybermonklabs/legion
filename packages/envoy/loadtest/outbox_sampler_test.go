package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSharedRunSamplerNeedsThePinnedImageAndExactSource(t *testing.T) {
	t.Parallel()
	good := samplerProofFixture()
	for _, c := range []struct {
		name   string
		change func(*outboxSamplerReading)
		want   measureState
	}{
		{name: "pinned authoritative sampler", want: measurePass},
		{name: "different source", change: func(r *outboxSamplerReading) { r.Commit = strings.Repeat("c", 40) }, want: measureUnmeasured},
		{name: "floating image tag", change: func(r *outboxSamplerReading) { r.Image = "example/sampler:latest" }, want: measureUnmeasured},
		{name: "different API", change: func(r *outboxSamplerReading) { r.API = "custom-query" }, want: measureUnmeasured},
		{name: "missing source", change: func(r *outboxSamplerReading) { r.ExpectedCommit = "" }, want: measureUnmeasured},
		{name: "different product source", change: func(r *outboxSamplerReading) { r.ProductCommit = strings.Repeat("c", 40) }, want: measureUnmeasured},
		{name: "whole-second product ages", change: func(r *outboxSamplerReading) { r.FractionalAge = false }, want: measureUnmeasured},
		{name: "missing process capture", change: func(r *outboxSamplerReading) { r.ProductProcesses = nil }, want: measureUnmeasured},
		{name: "missing explicit key", change: func(r *outboxSamplerReading) { delete(r.ProductEnvironment, "ENVOY_SESSION_GONE_HORIZON") }, want: measureUnmeasured},
		{name: "empty differs from unset", change: func(r *outboxSamplerReading) { r.ProductEnvironment["ENVOY_SESSION_LIVE_WINDOW"] = new("") }, want: measureUnmeasured},
		{name: "nonpositive raw", change: func(r *outboxSamplerReading) { r.ProductEnvironment["ENVOY_SESSION_LIVE_WINDOW"] = new("0s") }, want: measureUnmeasured},
		{name: "malformed raw", change: func(r *outboxSamplerReading) { r.ProductEnvironment["ENVOY_SESSION_LIVE_WINDOW"] = new("tomorrow") }, want: measureUnmeasured},
		{name: "divergent pod", change: func(r *outboxSamplerReading) { p := r.ProductProcesses[0]; p.UID = "other-uid"; p.Pod = "other-pod"; p.Environment = map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": new("1h"), "ENVOY_SESSION_GONE_HORIZON": nil}; r.ProductProcesses = append(r.ProductProcesses, p) }, want: measureUnmeasured},
		{name: "different health commit", change: func(r *outboxSamplerReading) { r.ProductProcesses[0].Commit = strings.Repeat("c", 40) }, want: measureUnmeasured},
		{name: "different effective windows", change: func(r *outboxSamplerReading) { r.RuntimeConfig.EffectiveWindows.Live++ }, want: measureUnmeasured},
		{name: "missing runtime provenance", change: func(r *outboxSamplerReading) { r.RuntimeConfig = nil }, want: measureUnmeasured},
		{name: "restarted product container", change: func(r *outboxSamplerReading) { r.EndProcesses[0].ContainerID = "restarted" }, want: measureUnmeasured},
	} {
		t.Run(c.name, func(t *testing.T) {
			encoded, err := json.Marshal(good)
			if err != nil {
				t.Fatal(err)
			}
			var r outboxSamplerReading
			if err := json.Unmarshal(encoded, &r); err != nil {
				t.Fatal(err)
			}
			if c.change != nil {
				c.change(&r)
			}
			m := outboxSamplerMeasure(&r, strings.Repeat("a", 40))
			if m.State != c.want || (c.want == measureUnmeasured && m.Value != nil) {
				t.Fatalf("sampler source proof = %+v, want %s", m, c.want)
			}
		})
	}
	if m := outboxSamplerMeasure(nil, strings.Repeat("a", 40)); m.State != measureUnmeasured || m.Value != nil {
		t.Fatalf("missing separate sampler proof = %+v", m)
	}
}

func samplerProofFixture() outboxSamplerReading {
	commit := strings.Repeat("a", 40)
	environment := map[string]*string{"ENVOY_SESSION_LIVE_WINDOW": nil, "ENVOY_SESSION_GONE_HORIZON": nil}
	config := &outboxSamplerConfig{Schema: 1, API: "outbox.OldestOwed", Commit: commit, ProductCommit: commit,
		ProductEnvironment: environment, EffectiveWindows: outboxEffectiveWindows{Live: int64(5 * time.Minute), Horizon: int64(time.Hour)}}
	process := outboxProductProcess{Pod: "dispatch-1", UID: "pod-uid", ContainerID: "containerd://1", Commit: commit, Image: "example/product@sha256:" + strings.Repeat("d", 64), Environment: environment}
	return outboxSamplerReading{Schema: 1, API: "outbox.OldestOwed", Commit: commit, ExpectedCommit: commit, ProductCommit: commit, FractionalAge: true,
		Image: "example/sampler@sha256:" + strings.Repeat("b", 64), CheckedAt: winStart, ProductEnvironment: environment,
		ProductProcesses: []outboxProductProcess{process}, EndProcesses: []outboxProductProcess{process}, CheckedConfig: config, RuntimeConfig: config}
}

func TestSharedRunSamplerRuntimeChecksRawAndEffectiveProductConfiguration(t *testing.T) {
	t.Parallel()
	for _, mismatch := range []bool{false, true} {
		dir := t.TempDir()
		proof := samplerProofFixture()
		proof.RuntimeConfig = nil
		b, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, outboxSamplerFile)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		runtime := *proof.CheckedConfig
		if mismatch {
			runtime.EffectiveWindows.Live++
		}
		b, err = json.Marshal(runtime)
		if err != nil {
			t.Fatal(err)
		}
		runtimePath := filepath.Join(dir, "runtime.json")
		if err := os.WriteFile(runtimePath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		err = runOutboxSamplerProof([]string{"-file", path, "-runtime", runtimePath})
		if (err != nil) != mismatch {
			t.Fatalf("runtime mismatch=%t returned %v", mismatch, err)
		}
		if !mismatch {
			var stored outboxSamplerReading
			b, err := os.ReadFile(path)
			if err != nil || json.Unmarshal(b, &stored) != nil || outboxSamplerMeasure(&stored, stored.ProductCommit).State != measurePass {
				t.Fatalf("matching runtime provenance did not qualify: %+v, %v", stored, err)
			}
		}
	}
}
