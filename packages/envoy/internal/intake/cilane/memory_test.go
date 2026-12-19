package cilane

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func measuredProjection(t testing.TB, fn projectionFunc, body []byte) ([]byte, uint64) {
	t.Helper()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	payload, _, _, _, err := fn(WorkflowJob, proofGUID, body)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(body)
	return payload, after.TotalAlloc - before.TotalAlloc
}

func TestAnOversizedLabelsArrayIsStreamedNotRetained(t *testing.T) {
	// Not parallel: runtime.MemStats.TotalAlloc includes every goroutine in this process.
	// Negative control: change this one line to retainedProject; every row must fail its allocation bound.
	projectUnderMeasurement := project
	const target = 25 << 20
	for _, row := range []struct {
		name    string
		members func() string
	}{
		{"million_short_labels", func() string {
			return `"id":1,"labels":[` + strings.Repeat(`"abcdefghijklmnopqrstuv",`, 1<<20) + `null]`
		}},
		{"four_multi_MiB_labels", func() string {
			label := `"` + strings.Repeat("a", target/4) + `"`
			return `"id":1,"labels":[` + strings.Join([]string{label, label, label, label}, ",") + `]`
		}},
		{"retained_text", func() string { return `"id":1,"runner_name":"` + strings.Repeat("a", target) + `"` }},
		{"retained_action", func() string { return `"id":1` }},
		{"unused_containers", func() string {
			return `"status":"before","unused":[` + strings.Repeat(`{"key":["unused",null,1,true]},`, target/len(`{"key":["unused",null,1,true]},`)) + `null],"id":1,"runner_name":"after"`
		}},
		{"unused_escaped_members", func() string {
			unused := `"\u0064iscard":{},`
			return strings.Repeat(unused, target/len(unused)) + `"id":1`
		}},
		{"unused_huge_key", func() string { return `"` + strings.Repeat("a", target) + `":null,"id":1` }},
	} {
		t.Run(row.name, func(t *testing.T) {
			action := `"completed"`
			if row.name == "retained_action" {
				action = `"` + strings.Repeat("a", target) + `"`
			}
			body := generatedBody(WorkflowJob, action, row.members())
			got, allocated := measuredProjection(t, projectUnderMeasurement, body)
			want, oldAllocated := measuredProjection(t, retainedProject, body)
			if !bytes.Equal(got, want) {
				t.Fatal("the oversized projection differs from the retained implementation")
			}
			limit := uint64(len(got)) + (1 << 20) + (64 << 10)
			t.Logf("%s: body=%d output=%d new_TotalAlloc=%d old_TotalAlloc=%d limit=%d", row.name, len(body), len(got), allocated, oldAllocated, limit)
			if allocated > limit {
				t.Errorf("TotalAlloc=%d > output + 1 MiB + 64 KiB=%d", allocated, limit)
			}
			if oldAllocated <= limit {
				t.Errorf("the retained control did not exceed the allocation limit: %d <= %d", oldAllocated, limit)
			}
			runtime.KeepAlive(got)
			runtime.KeepAlive(want)
		})
	}
}
