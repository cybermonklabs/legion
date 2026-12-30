//go:build measure

package refs

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type measuredPlan struct {
	Plan struct {
		Hit  float64 `json:"Shared Hit Blocks"`
		Read float64 `json:"Shared Read Blocks"`
		Rows float64 `json:"Actual Rows"`
	} `json:"Plan"`
	Planning  float64 `json:"Planning Time"`
	Execution float64 `json:"Execution Time"`
}

func TestMeasureNodeEdges(t *testing.T) {
	ctx := context.Background()
	opened, err := store.Open(ctx, os.Getenv("MEASURE_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	explain := func(statement, id string) (measuredPlan, string) {
		t.Helper()
		var encoded []byte
		if err := opened.Pool.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement, id).Scan(&encoded); err != nil {
			t.Fatalf("%v\n%s", err, statement)
		}
		var plans []measuredPlan
		if err := json.Unmarshal(encoded, &plans); err != nil {
			t.Fatal(err)
		}
		return plans[0], string(encoded)
	}
	reads := slices.Clone(nodeEdgesReads)
	for _, kind := range []string{"block", "comment_block"} {
		reads = append(reads, nodeEdgesRead{"from", kind, nil}, nodeEdgesRead{"to", kind, nil})
	}
	for _, read := range reads {
		for _, order := range []string{"count(*) desc", "md5(" + read.end + "_id)"} {
			limited, cancel := context.WithTimeout(ctx, 5*time.Minute)
			ids := texts(t, limited, opened.Pool, `select `+read.end+`_id from graph_edges where `+read.end+`_kind = $1 and `+read.end+`_id is not null
				group by `+read.end+`_id order by `+order+`, `+read.end+`_id limit 4`, read.kind)
			cancel()
			for _, id := range ids {
				explain(read.viewed(), id)
				explain(read.keyed(), id)
				viewed, _ := explain(read.viewed(), id)
				keyed, text := explain(read.keyed(), id)
				worse := ""
				if keyed.Plan.Hit+keyed.Plan.Read > 1.2*(viewed.Plan.Hit+viewed.Plan.Read)+10 {
					worse = "WORSE"
				}
				t.Logf("%-4s %-13s %-20.20s rows %6.0f  view %8.2f ms %7.0f pages plan %5.1f ms | nodeEdges %8.2f ms %7.0f pages plan %5.1f ms %s", read.end, read.kind, order,
					keyed.Plan.Rows, viewed.Execution, viewed.Plan.Hit+viewed.Plan.Read, viewed.Planning, keyed.Execution, keyed.Plan.Hit+keyed.Plan.Read, keyed.Planning, worse)
				if worse != "" {
					t.Logf("%s", text)
				}
			}
		}
	}
}
