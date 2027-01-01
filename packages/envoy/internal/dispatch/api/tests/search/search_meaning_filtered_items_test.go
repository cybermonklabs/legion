//go:build testhooks

package search_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The filtered count pass visits none of the documents and comments that a project outside the
// search holds, and by dates alone no more items than its row limit and one, by
// TestTheReadOfAFiltersItemsVisitsNoItemOfAnotherProject's comparison, in the statements that
// searches of one project send for a status, an author and both spans of dates.
func TestTheFilteredPassVisitsNoItemOfAnotherProject(t *testing.T) {
	t.Parallel()
	w := newFilteredWorld(t)
	tracer := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer = w.clock, tracer
	_, _, _, w.served = testserver.NewRegisteredTestServer(t, options)
	const rows = 100
	w.served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
		*core.MeaningFilteredBudgetPassRowsForTest(&budget) = rows
		return budget
	}
	var reads []*itemsRead
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			tracer.take()
			if ran := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: filteredFar}); ran.err != nil {
				t.Fatalf("%s: %v", ran.what, ran.err)
			}
			sent := tracer.read(t, "/* meaning pass ").with(map[string]string{filteredAuthor: keptAuthor, filteredStatus: keptStatus}, filteredSince, keptRecent, keptRecentEnd)
			var parameters searchkit.SearchParameters
			filter.set(&parameters)
			since := time.Time{}
			if *searchkit.SearchParametersSinceForTest(&parameters) != nil {
				since = keptRecent
			}
			of := itemsReads(kind+", "+filter.name, sent, since)
			of[0].byAuthor = *searchkit.SearchParametersAuthorForTest(&parameters) != ""
			if of[0].byAuthor && kind == filteredKinds[0] {
				sent.SQL = rangeOfAuthor.ReplaceAllString(sent.SQL, "(nullif(s.project_key = $project, false) is not null) and s.kind = $kind")
				reads = append(reads, &itemsRead{name: "control: the project tested by no index", control: true, sent: sent})
			}
			if !of[0].byAuthor && *searchkit.SearchParametersStatusForTest(&parameters) == "" {
				for _, read := range of {
					read.most = rows + 1
				}
			}
			reads = append(reads, of...)
		}
	}
	requireNoItemOfAnotherProjectVisited(t, w.database, filteredKinds, filteredFar, filteredHidden, reads)
}

// The filtered count pass reads one entry more than its row limit and no other, where more items
// pass: as the server sends it, its largest read of issues or items is that many rows, at page costs
// that make a bitmap scan the planner's choice. The control is the same statement with bitmap scans
// allowed, which reads the entry of every item that passes before it returns one.
func TestTheFilteredPassReadsOneEntryPastItsRowLimit(t *testing.T) {
	t.Parallel()
	const rows, passing = 1500, 2000
	const bitmaps, costs = "set local enable_bitmapscan = ", "set local random_page_cost = 1000"
	w := newFilteredWorld(t)
	tracer := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer = w.clock, tracer
	_, _, _, w.served = testserver.NewRegisteredTestServer(t, options)
	w.served.MeaningFilteredTuning = func(_ string, budget core.MeaningFilteredBudgetForTest) core.MeaningFilteredBudgetForTest {
		*core.MeaningFilteredBudgetPassRowsForTest(&budget) = rows
		return budget
	}
	keepItemsWithoutWords(t, w.database)
	projects := map[string]string{"document": filteredFar, "comment": filteredNear}
	for _, kind := range filteredKinds {
		addItems(t, w.database, []string{kind}, projects[kind], 100_000, passing, "z", "alice", "triage", keptMadeAt)
	}
	if _, err := w.database.Pool.Exec(t.Context(), `vacuum (analyze) issues, issue_list_times, search_items, artifacts, comments`); err != nil {
		t.Fatalf("vacuum the listed tables: %v", err)
	}
	for _, kind := range filteredKinds {
		for _, filter := range filteredFilters {
			tracer.take()
			if ran := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: projects[kind]}); ran.err != nil {
				t.Fatalf("%s: %v", ran.what, ran.err)
			}
			sent := tracer.read(t, "/* meaning pass ").with(map[string]string{filteredAuthor: "alice", filteredStatus: "triage"}, filteredSince, keptMadeAt, keptNewestEnd)
			sent.settings = append([]string{costs}, sent.settings...)
			subject := "the pass of the " + kind + "s by " + filter.name
			stops := func(plan json.RawMessage) func(testing.TB) {
				return func(t testing.TB) {
					most := 0.0
					for _, read := range explaintest.ScanReads(t, plan) {
						if slices.Contains(itemsRelations, read.Relation) {
							most = max(most, read.RowsRead)
						}
					}
					if most != rows+1 {
						t.Errorf("%s reads %.0f rows in one scan, want %d, one past its row limit\n%s", subject, most, rows+1, explaintest.Outline(t, plan))
					}
				}
			}
			stops(sent.plan(t, w.database))(t)
			allowed := sent
			allowed.settings = append(slices.Clone(sent.settings), bitmaps+"on")
			plan := allowed.plan(t, w.database)
			explaintest.RequireControlFails(t, subject, "with bitmap scans allowed", "a pass that stops at its row limit from one that reads every entry", plan, stops(plan))
		}
	}
}

// Once the filtered count pass has run, each planner setting that the server turned off for it is on
// again in its transaction, which reads the windows that the pass counted.
func TestTheFilteredPassPutsBackThePlannersSettings(t *testing.T) {
	t.Parallel()
	w := newFilteredWorld(t)
	tracer := &forcedWalkTracer{}
	options := filteredServerOptions(t, w.database)
	options.Clock, options.Tracer = w.clock, tracer
	_, _, _, w.served = testserver.NewRegisteredTestServer(t, options)
	for _, kind := range filteredKinds {
		tracer.take()
		if ran := w.search(t, filteredSearchOf{kind: kind, filter: filteredFilters[0], project: filteredFar}); ran.err != nil {
			t.Fatalf("%s: %v", ran.what, ran.err)
		}
		sent := tracer.take()
		pass := slices.IndexFunc(sent, func(sent forcedWalkSent) bool { return strings.HasPrefix(sent.sql, "/* meaning pass ") })
		if pass < 0 {
			t.Fatalf("the %s search sent no count pass", kind)
		}
		before, after := sent[pass].settingsIn(sent[:pass]), sent[pass].settingsIn(sent[pass+1:])
		for _, name := range []string{"enable_bitmapscan", "enable_mergejoin", "enable_seqscan"} {
			if before[name] != "off" || after[name] != "on" {
				t.Errorf("the count of %ss runs with %s %q and leaves it %q, want it off and on again", kind, name, before[name], after[name])
			}
		}
	}
}

// Items whose document or comment is deleted or gone take none of the rows that the filtered count
// pass may count, although each index of the pass holds more of them than that before the first live
// one: a search still reads the vectors of every live item that passes, and its record names a
// complete count.
func TestItemsThatAreNotLiveTakeNoneOfTheFilteredPasssRows(t *testing.T) {
	t.Parallel()
	const rows, gone = 1000, 1100
	w := newFilteredWorld(t)
	for _, table := range []string{"search_items", "comments", "artifacts", "artifact_deletions"} {
		apitest.SeedExec(t, w.database, "write "+table+" without its triggers", `alter table `+table+` disable trigger user`)
	}
	apitest.SeedExec(t, w.database, "deleted comments", `
		insert into comments select r.* from generate_series(1, $1::int, 2) n
		  cross join (select * from comments where deleted_at is not null limit 1) c
		  cross join lateral jsonb_populate_record(c::comments, jsonb_build_object('id', md5('comment' || n)::uuid)) r`, gone)
	apitest.SeedExec(t, w.database, "deleted documents", `
		with made as (insert into artifacts select r.* from generate_series(1, $1::int, 2) n
		  cross join (select a.* from artifacts a join artifact_deletions d on d.artifact_id = a.id and d.deleted_at is not null limit 1) a
		  cross join lateral jsonb_populate_record(a::artifacts, jsonb_build_object('id', md5('document' || n)::uuid, 'slug', 'gone-' || n, 'ref_key', null)) r
		returning id)
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select m.id, d.deleted_at, d.deleted_by, 1 from made m cross join (select * from artifact_deletions where deleted_at is not null limit 1) d`, gone)
	for _, kind := range filteredKinds {
		var live []string
		for _, row := range w.rows {
			if row.kind == kind && row.project == filteredFar && row.status == filteredStatus {
				live = append(live, row.id)
			}
		}
		apitest.SeedExec(t, w.database, "the items of the deleted and the gone, older than the live ones", `
			insert into search_items select r.* from generate_series(1, $3::int) n
			  cross join (select * from search_items where kind = $1 and id = $2) s
			  cross join lateral jsonb_populate_record(s::search_items, jsonb_build_object('id', md5($1 || n)::uuid::text, 'written_at', $4::timestamptz + n * interval '1 millisecond')) r`,
			kind, live[0], gone, filteredSince)
		apitest.SeedExec(t, w.database, "the live items after them in each index", `
			with taken as (delete from search_items where kind = $1 and id = any($2::text[]) returning *) insert into search_items select * from taken`, kind, live)
	}
	eachFiltered(t, filteredFilters, []string{filteredFar, ""}, func(t *testing.T, kind string, filter filteredFilter, project string) {
		got := w.search(t, filteredSearchOf{kind: kind, filter: filter, project: project, exact: filteredAmpleRows, rows: rows})
		w.requireAnswer(t, got, w.exactCodeAnswer(kind, project, filter), "")
		requireFilteredPass(t, got, kind, core.MeaningFilteredCompleteForTest)
	})
}
