//go:build testhooks

package search_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const searchFunctionBefore = `create or replace function public.artifact_version_search(p_search tsvector) returns tsvector
language sql immutable parallel safe as $$
  select $1
$$`

// TestMeasureTheFunctionOverUnfoldedVersions measures and asserts nothing. It is not part of the change.
func TestMeasureTheFunctionOverUnfoldedVersions(t *testing.T) {
	w := newSearchAtCutWorld(t, "COST", "Stow the anchor", "The anchor notes.")
	random := rand.New(rand.NewPCG(1, 2))
	words := func(count int) string {
		var text strings.Builder
		for index := range count {
			if index%12 == 11 {
				text.WriteString("\n\n")
			}
			fmt.Fprintf(&text, "w%d ", int(random.ExpFloat64()*900))
		}
		return text.String()
	}
	for document := range 200 {
		name := fmt.Sprintf("cost-%d.md", document)
		first := "# Cost\n\nThe marlinspike lies aft.\n\n" + words(2500)
		id := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name, first).ID
		saveVersions(t, w.database, id, 2, 4, func(number int) string { return first + fmt.Sprintf("\n\nTurn %d.\n", number) })
	}
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	rows, err := w.database.Pool.Query(t.Context(), `select id::text from artifacts where name like 'cost-%'`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		saveVersions(t, w.database, id, 5, 5, func(int) string { return "# Cost\n\nThe belaying pin.\n" })
	}
	w.Fill(t, cut)
	apitest.SeedExec(t, w.database, "analyze", `analyze`)
	var now string
	if err := w.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.artifact_version_search(tsvector)'::regprocedure)`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	const scan = `select count(*) from artifact_versions v where artifact_version_search(v.search) @@ 'marlinspik & w7'::tsquery`
	plan := func(name string) {
		rows, err := w.database.Pool.Query(t.Context(), `explain (analyze, buffers, verbose) `+scan)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("PLAN %s\n%s", name, strings.Join(lines, "\n"))
	}
	forms := []struct{ name, definition string }{{"before", searchFunctionBefore}, {"after", now}}
	took := map[string][]time.Duration{}
	for turn := range 40 {
		for offset := range forms {
			form := forms[(turn+offset)%len(forms)]
			apitest.SeedExec(t, w.database, "use the function "+form.name, form.definition)
			if turn == 0 {
				plan(form.name)
			}
			for what, run := range map[string]func(){
				"scan": func() {
					var count int
					if err := w.database.Pool.QueryRow(t.Context(), scan).Scan(&count); err != nil {
						t.Fatal(err)
					}
				},
				"search":  func() { w.searchAt(t, apitest.Keywords("marlinspike w7"), cut) },
				"missing": func() { w.searchAt(t, apitest.Keywords("barnacle"), cut) },
			} {
				run()
				began := time.Now()
				run()
				took[what+" "+form.name] = append(took[what+" "+form.name], time.Since(began))
			}
		}
	}
	for _, what := range []string{"scan", "search", "missing"} {
		for _, form := range forms {
			times := took[what+" "+form.name]
			slices.Sort(times)
			t.Logf("MEASURED %s with the function %s: median %v, lowest %v, highest %v of %d", what, form.name, times[len(times)/2], times[0], times[len(times)-1], len(times))
		}
	}
}
