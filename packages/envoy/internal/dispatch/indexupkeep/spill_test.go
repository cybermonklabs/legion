package indexupkeep

import (
	"log/slog"
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheSpillCheckLogsWhenTheGraphOutgrowsTheBuildMemory holds Spill and its line to the build
// memory of 44GB, 47,244,640,256 bytes, at 6,940 bytes per element: a graph of 6,807,585 elements,
// 47,244,639,900 bytes, fits and logs nothing, and one of 6,807,586, 47,244,646,840 bytes, spills
// and logs one warning that carries the table, the index, the population, the bytes per element,
// the expected bytes and the memory bytes. An empty graph fits, and a population too large to
// count in bytes spills at the largest count rather than wrapping round to a small one.
func TestTheSpillCheckLogsWhenTheGraphOutgrowsTheBuildMemory(t *testing.T) {
	t.Parallel()
	memory, err := ParseMemory("44GB")
	if err != nil || memory != 47_244_640_256 {
		t.Fatalf("ParseMemory(44GB) = %d, %v, want 47244640256", memory, err)
	}
	for _, row := range []struct {
		population float64
		expected   int64
		spills     bool
	}{
		{6_807_585, 47_244_639_900, false},
		{6_807_586, 47_244_646_840, true},
		{0, 0, false},
		{1e300, math.MaxInt64, true},
	} {
		if expected, spills := Spill(row.population, DefaultBytesPerElement, memory); expected != row.expected || spills != row.spills {
			t.Errorf("Spill(%g, %d, %d) = %d, %t, want %d, %t", row.population, DefaultBytesPerElement, memory, expected, spills, row.expected, row.spills)
		}
	}

	var logs logtest.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	if warnSpill(log, "public.embeddings", "public.embeddings_cosine", 6_807_585, DefaultBytesPerElement, memory) {
		t.Error("warnSpill answered that a graph of 6,807,585 elements spills")
	}
	if logged := logs.String(); logged != "" {
		t.Errorf("a graph that fits logged %q, want nothing", logged)
	}
	if !warnSpill(log, "public.embeddings", "public.embeddings_cosine", 6_807_586, DefaultBytesPerElement, memory) {
		t.Error("warnSpill answered that a graph of 6,807,586 elements fits")
	}
	line := strings.TrimSpace(logs.Lines(`msg="` + LineSpill + `"`))
	if got, _ := horizontest.Field(line, "level"); got != "WARN" {
		t.Errorf("the spill line's level is %q, want WARN:\n%s", got, logs.String())
	}
	for key, want := range map[string]string{
		"table":             "public.embeddings",
		"index":             "public.embeddings_cosine",
		"population":        "6807586",
		"bytes_per_element": "6940",
		"expected_bytes":    "47244646840",
		"memory_bytes":      "47244640256",
	} {
		if got, ok := horizontest.Field(line, key); !ok || got != want {
			t.Errorf("the spill line's %s is %q, want %q:\n%s", key, got, want, logs.String())
		}
	}
}
