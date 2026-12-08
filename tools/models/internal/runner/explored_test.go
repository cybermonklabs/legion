package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func TestSimulationRowsAndFaultsCarryExploredSamplesAndSeconds(t *testing.T) {
	for _, text := range []string{simOK, "[ok] No violation found (3ms).\nreached was observed in 1 trace(s) out of 17 explored\n"} {
		s, m := searchFixture(t)
		m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "broken", Kind: "violate"}}
		f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
		f.Violates, f.Stage = "mutex", "simulate"
		m.Faults = []manifest.Fault{f}
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "git" {
				return checker.Capture(ctx, c)
			}
			return checker.Output{Text: text, Elapsed: new(500 * time.Millisecond)}
		}
		s.runSearchForTest(t, *m, []string{"simulate"})
		if len(s.results.Rows) != 4 {
			t.Fatal(s.results.Rows)
		}
		want := uint64(100)
		if strings.Contains(text, "17 explored") {
			want = 17
		}
		for _, row := range s.results.Rows {
			data, err := json.Marshal(row.Verdict)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Unit     string
				Explored *uint64
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Unit != "samples" || got.Explored == nil || *got.Explored != want || row.Elapsed == nil || *row.Elapsed != 500*time.Millisecond {
				t.Fatalf("row=%+v verdict=%s", row, data)
			}
		}
	}
}
