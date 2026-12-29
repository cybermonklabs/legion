package main

import (
	"strings"
	"testing"
)

func TestSharedRunSamplerNeedsThePinnedImageAndExactSource(t *testing.T) {
	t.Parallel()
	good := outboxSamplerReading{Schema: 1, API: "outbox.OldestOwed", Commit: strings.Repeat("a", 40), ExpectedCommit: strings.Repeat("a", 40), Image: "example/sampler@sha256:" + strings.Repeat("b", 64), CheckedAt: winStart}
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
	} {
		t.Run(c.name, func(t *testing.T) {
			r := good
			if c.change != nil {
				c.change(&r)
			}
			m := outboxSamplerMeasure(&r)
			if m.State != c.want || (c.want == measureUnmeasured && m.Value != nil) {
				t.Fatalf("sampler source proof = %+v, want %s", m, c.want)
			}
		})
	}
	if m := outboxSamplerMeasure(nil); m.State != measureUnmeasured || m.Value != nil {
		t.Fatalf("missing separate sampler proof = %+v", m)
	}
}
