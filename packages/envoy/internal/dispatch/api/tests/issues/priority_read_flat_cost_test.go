//go:build !race && testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func requireHeavyPrioritiesFixture(t *testing.T, what string) {
	t.Helper()
	if os.Getenv("DISPATCH_PRIORITIES_HEAVY") != "1" {
		t.Skipf("DISPATCH_PRIORITIES_HEAVY=1 is required for %s, which a build Job runs", what)
	}
}

const flatCostSmallGrowth = 400

// TestThePrioritiesReadCostDoesNotGrowWithTheIssues measures the shared buffers of the four route
// forms on the small fixture the read's writers are held on (seedSmallPriorityWriteFixture), then
// on the same database with flatCostSmallGrowth nonmember issues per issue more, none of which
// advances a priority, over the stored membership (requireFlatCost).
func TestThePrioritiesReadCostDoesNotGrowWithTheIssues(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedSmallPriorityWriteFixture(t, handler, database)
	database = withJITOff(t, database)
	requireFlatCost(t, database, database, flatCostSmallGrowth)
}

// TestThePrioritiesReadCostDoesNotGrowWithTheIssuesOfTheCorpus measures the same on the corpus of
// production's counts and on a second copy of it with nine extra issues per original issue.
func TestThePrioritiesReadCostDoesNotGrowWithTheIssuesOfTheCorpus(t *testing.T) {
	t.Parallel()
	requireHeavyPrioritiesFixture(t, "a fixture grown to ten times its issues")
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.Hold(t)
	requireFlatCost(t, corpus.database, seedPrioritiesReadCorpus(t).database, 9)
}

// requireFlatCost reads small, grows large by extraPerIssue nonmember issues for each issue small
// holds, and fails where the large fixture does not hold exactly small's member pairs, where an
// answer's bytes change, or where a form's shared buffers grow by more than 10%. Small and large may
// be one database, read before and after it grows.
func requireFlatCost(t *testing.T, small, large *store.Store, extraPerIssue int) {
	t.Helper()
	smallIssues, smallPairs := flatCostCensus(t, small)
	vacuumFlatCostFixture(t, small)
	before := readFlatCostState(t, small)
	growFlatCostFixture(t, large, extraPerIssue*smallIssues)
	for _, form := range readFlatCostState(t, large) {
		t.Logf("c-flat-cost: before-vacuum: form=%s buffers=%.1f", form.name, form.reading.total)
		logFlatCostHeapFetches(t, form, "before-vacuum")
	}
	vacuumFlatCostFixture(t, large)
	largeIssues, largePairs := flatCostCensus(t, large)
	t.Logf("c-flat-cost: census: small_issues=%d large_issues=%d small_pairs=%d large_pairs=%d", smallIssues, largeIssues, len(smallPairs), len(largePairs))
	if largeIssues < 10*smallIssues {
		t.Errorf("large fixture has %d issues, want at least %d", largeIssues, 10*smallIssues)
	}
	if !slices.Equal(smallPairs, largePairs) {
		t.Error("the large fixture does not hold exactly the small fixture's member pairs")
	}
	after := readFlatCostState(t, large)
	for i, form := range before {
		grown := after[i]
		logFlatCostHeapFetches(t, grown, "after-vacuum")
		ratio := grown.reading.total / form.reading.total
		t.Logf("c-flat-cost: reading: form=%s small=%.1f large=%.1f ratio=%.4f", form.name, form.reading.total, grown.reading.total, ratio)
		logFlatCostParts(t, form.name, form.reading.parts, grown.reading.parts)
		if !bytes.Equal(form.answer, grown.answer) {
			t.Errorf("%s answer bytes changed after adding nonmember issues: %s", form.name, apitest.BodyDifference(string(form.answer), string(grown.answer)))
		}
		if ratio > 1.10 {
			t.Errorf("%s shared buffers grew by %.2f%%, want at most 10%%", form.name, 100*(ratio-1))
		}
	}
}

type flatCostPair struct{ issue, priority string }

func flatCostCensus(t *testing.T, database *store.Store) (int, []flatCostPair) {
	t.Helper()
	raw := prioritytest.ReadRawRows(t, database.Pool)
	members := prioritytest.ExpectedMembers(raw)
	pairs := make([]flatCostPair, len(members))
	for i, member := range members {
		pairs[i] = flatCostPair{member.IssueKey, member.PriorityID}
	}
	slices.SortFunc(pairs, func(a, b flatCostPair) int {
		return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.priority, b.priority))
	})
	return len(raw.Issues), pairs
}

func growFlatCostFixture(t *testing.T, database *store.Store, extra int) {
	t.Helper()
	var added int64
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		result, err := tx.Exec(t.Context(), `
		with project as (
			select key, greatest(next_number, coalesce((
				select max(i.number) + 1 from issues i where i.project_key = p.key
			), 1)) as first_number
			from projects p where visibility = 'public' order by key collate "C" limit 1
		), reserve as (
			update projects p set next_number = project.first_number + $1::int
			from project where p.key = project.key returning p.key, project.first_number
		), extra as (
			select p.key as project, p.first_number + n as number,
				case when n % 4 <> 0 then p.key || '-' || (p.first_number + n - n % 4) end as parent,
				(array['todo', 'triage', 'backlog', 'icebox', 'done'])[n % 5 + 1] as status,
				now() - interval '9 days' as created_at
			from reserve p cross join generate_series(0, $1 - 1) n
		), added as (
			insert into issues (key, project_key, number, title, status, parent_key, created_by,
				created_at, updated_at, closed_at, rank, last_seq, last_event_at, last_event_at_seq)
			select project || '-' || number, project, number, 'Unrelated work item ' || number,
				status, parent, $2::jsonb, created_at, created_at,
				case when status = 'done' then created_at end,
				lpad(number::text, 8, '0') || '/' || md5(project || '-' || number), 1, created_at, 1
			from extra order by number
			returning key, project_key, number, title, status, parent_key, rank, created_at
		)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		select key, 1, 'issue.created', $2::jsonb, jsonb_build_object(
			'key', key, 'project', project_key, 'number', number, 'title', title, 'status', status,
			'parent', parent_key, 'rank', rank, 'last_seq', 1
		), false, created_at, created_at
		from added
	`, extra, apitest.SeededWriter)
		added = result.RowsAffected()
		return err
	}); err != nil {
		t.Fatalf("add the unrelated issues and their creation events: %v", err)
	}
	if added != int64(extra) {
		t.Fatalf("added %d unrelated creation events, want %d", added, extra)
	}
}

func vacuumFlatCostFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze) issues, events, asks, priority_tuples, priority_nodes, priority_members`); err != nil {
		t.Fatalf("vacuum the tables the priorities read: %v", err)
	}
}

type flatCostForm struct {
	name    string
	answer  []byte
	reading flatCostReading
}

func readFlatCostState(t *testing.T, database *store.Store) []flatCostForm {
	t.Helper()
	served := newPrioritiesReadServer(t, database, prioritiesReadPlans[0])
	out := make([]flatCostForm, len(prioritytest.RouteForms))
	for i, form := range prioritytest.RouteForms {
		warm, request := served.warmUncounted(t, form.Target)
		stored := storedPrioritiesText(form.Summary)
		if !slices.ContainsFunc(request.own, func(s prioritiesReadStatement) bool { return s.Sql == stored }) {
			t.Fatalf("%s sends no statement over the stored membership and its fields", form.Name)
		}
		answer := warm.Body.Bytes()
		reading := measureFlatCostReads(t, served, func() []prioritiesReadStatement {
			response, sent, _ := served.counted(t, form.Target)
			if !bytes.Equal(answer, response.Body.Bytes()) {
				t.Fatalf("%s answer changed between warm and measured reads: %s", form.Name, apitest.BodyDifference(string(answer), response.Body.String()))
			}
			return prioritiesReadStatements(sent)
		})
		out[i] = flatCostForm{name: form.Name, answer: answer, reading: reading}
	}
	return out
}

type flatCostReading struct {
	total float64
	parts map[string]float64
	scans []prioritiesIndexOnlyScan
}

func measureFlatCostReads(t *testing.T, served prioritiesReadServer, read func() []prioritiesReadStatement) flatCostReading {
	t.Helper()
	const runs = 20
	var totals [runs]float64
	var scans []prioritiesIndexOnlyScan
	parts := make(map[string][]float64)
	for run := range totals {
		for i, statement := range read() {
			plan := served.explain(t, statement)
			if run == 0 {
				scans = append(scans, plan.indexOnlyScans...)
			}
			name := fmt.Sprintf("%d %s", i+1, statement.name)
			add := func(part string, buffers float64) {
				if parts[part] == nil {
					parts[part] = make([]float64, runs)
				}
				parts[part][run] += buffers
			}
			totals[run] += plan.buffers()
			add(name, plan.buffers())
			for j, part := range plan.parts {
				add(fmt.Sprintf("%s / %d %s", name, j+1, part.name), part.buffers)
			}
		}
	}
	medians := make(map[string]float64, len(parts))
	for part, buffers := range parts {
		medians[part] = flatCostMedian(buffers)
	}
	return flatCostReading{total: flatCostMedian(totals[:]), parts: medians, scans: scans}
}

func flatCostMedian(buffers []float64) float64 {
	slices.Sort(buffers)
	mid := len(buffers) / 2
	return (buffers[mid-1] + buffers[mid]) / 2
}

func logFlatCostHeapFetches(t *testing.T, form flatCostForm, state string) {
	t.Helper()
	for _, scan := range form.reading.scans {
		t.Logf("c-flat-cost: heap-fetches: form=%s state=%s part=%q index=%s heap_fetches=%d",
			form.name, state, scan.part, scan.index, scan.heapFetches)
	}
}

func logFlatCostParts(t *testing.T, form string, small, large map[string]float64) {
	t.Helper()
	parts := maps.Clone(small)
	maps.Copy(parts, large)
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		t.Logf("c-flat-cost: part: form=%s part=%q small=%.1f large=%.1f", form, part, small[part], large[part])
	}
}
