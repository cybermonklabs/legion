package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func zzCosts(raw json.RawMessage) string {
	var root map[string]any
	_ = json.Unmarshal(raw, &root)
	var out []string
	var walk func(node map[string]any, above []map[string]any)
	walk = func(node map[string]any, above []map[string]any) {
		if node["Relation Name"] == "embeddings" {
			var chain []string
			for at := len(above) - 1; at >= 0 && len(chain) < 6; at-- {
				chain = append(chain, fmt.Sprintf("%v %.0f..%.0f (%.0f)", above[at]["Node Type"], above[at]["Startup Cost"], above[at]["Total Cost"], above[at]["Plan Rows"]))
			}
			out = append(out, fmt.Sprintf("%v %v %.0f..%.0f (%.0f) < %s", node["Alias"], node["Index Name"], node["Startup Cost"], node["Total Cost"], node["Plan Rows"], strings.Join(chain, " < ")))
		}
		kids, _ := node["Plans"].([]any)
		for _, kid := range kids {
			walk(kid.(map[string]any), append(above[:len(above):len(above)], node))
		}
	}
	walk(root, nil)
	return strings.Join(out, "\n    ")
}

func TestZZExplore(t *testing.T) {
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	database, cut := built.database, built.cut
	at := store.TextVersions{Cut: cut.Time()}
	parameters := searchParameters{text: searchAtCutQuery, project: built.project, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	args := searchMeaningQueryArguments(asof.WithCut(t.Context(), cut), parameters, queryVector(), (&fakeEmbedder{}).Identity())
	statements := map[string]string{"head": searchAsOfMeaningScopedQuery(at, true, 0), "main": cutMainMeaningQuery(at, true, meaningOneProject)}
	var indexes string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(format('%s %s pages %s valid', c.relname, c.relpages, i.indisvalid), '; ') from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = 'public.embeddings'::regclass`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	fmt.Println("ZZX indexes", indexes)
	for _, rows := range []int{0, 100_000, 3_000_000, 100_000_000} {
		if rows > 0 {
			if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', 'issues',
				'relpages', greatest(pg_relation_size('public.issues') / current_setting('block_size')::bigint, 1)::integer, 'reltuples', %d::real, 'relallvisible', 0::integer)`, rows)); err != nil {
				t.Fatal(err)
			}
		}
		for _, name := range []string{"main", "head"} {
			bound, err := asof.Bind(statements[name], cut)
			if err != nil {
				t.Fatal(err)
			}
			for _, setting := range []string{"on", "off"} {
				scan := append(append([]string{}, searchMeaningScan...), "set local enable_sort = "+setting)
				plan := explainSearch(t, database, explaintest.Statement{SQL: bound, Args: args}, scan, "costs", "search at the cut", 1)
				fmt.Printf("ZZX %d issues | %s | sort %s\n    %s\n", rows, name, setting, zzCosts(plan))
			}
		}
	}
}
