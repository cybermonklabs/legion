//go:build testhooks

package search_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func writeFilteredBaseBefore(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) error {
	t.Helper()
	ctx := context.Background()
	type thread struct{ triage, backlog string }
	threads := map[string]thread{}
	for _, project := range []string{filteredFar, filteredNear, filteredHidden} {
		triage := apitest.CreateInteractionIssue(t, handler, project, "Filtered triage thread of "+project, "").Key
		backlog := apitest.CreateSearchIssue(t, handler, project, "Filtered backlog thread of "+project, "")
		apitest.SetIssueStatus(t, handler, backlog, filteredStatus)
		threads[project] = thread{triage: triage, backlog: backlog}
	}
	testserver.SeedMember(t, database, deps, filteredAuthor, "full", "")
	var failingComments, failingDocuments, deletedComments, deletedDocuments, live []string
	distances := map[string]int{}
	for _, seed := range filteredSeeds() {
		issue, login := threads[seed.project].backlog, filteredAuthor
		switch seed.role {
		case filteredFailing:
			issue, login = threads[seed.project].triage, "alice"
		case filteredHiddenRole:
			login = "alice"
		}
		comment := apitest.SearchComment(t, handler, issue, login, filteredCommentText(seed.hamming, seed.similarity))
		document := filteredUpload(t, handler, issue, login, filteredDocumentName(seed.project, seed.hamming, seed.similarity),
			filteredDocumentText(seed.hamming, seed.similarity))
		switch {
		case seed.deleted:
			deletedComments, deletedDocuments = append(deletedComments, comment), append(deletedDocuments, document)
		case seed.role == filteredFailing:
			failingComments, failingDocuments = append(failingComments, comment), append(failingDocuments, document)
		}
		if !seed.deleted {
			live = append(live, comment, document)
			distances[comment], distances[document] = seed.hamming, seed.hamming
		}
	}
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	for _, comment := range deletedComments {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, filteredAuthor)
	}
	for _, document := range deletedDocuments {
		apitest.MarkDeleted(t, database, document, 1)
	}
	facts.ExecItems(t, database.Pool,
		`update comments set created_at = $2, edited_at = null where id = any($1::uuid[])`, failingComments, filteredOld)
	apitest.SeedExec(t, database, "the failing documents written long ago",
		`update document_search set created_at = $2 where artifact_id = any($1::uuid[])`, failingDocuments, filteredOld)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.WindowOwedOwners(t, deps)
	apitest.ProcessAllPending(t, database, filteredEmbedder{})
	apitest.DrainSearchItems(t, ctx, database)
	buildWalkTwinGraphs(t, database, filteredFar, filteredNear, filteredHidden)
	testserver.MakeProjectPrivate(t, database, deps, filteredHidden)
	if err := checkFilteredFirstSearch(ctx, database, distances, []string{filteredFar, filteredNear}, []int{filteredDepth, filteredDepth + 1}); err != nil {
		return err
	}
	markMeaningVectorGraphsResident(t, database)
	seeded := slices.Concat(live, deletedComments, deletedDocuments)
	return checkFilteredBase(ctx, database, live, seeded)
}

var (
	scratchUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	scratchTime = regexp.MustCompile(`20(2[6-9]|3[0-9])-[0-9]{2}-[0-9]{2}[T ][0-9:.]+(\+00(:00)?|Z)?`)
)

var (
	scratchNumber   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
	scratchInputs   = regexp.MustCompile(`[0-9]{10}\.[0-9]+|:[0-9]{3,}:`)
	scratchEventID  = []string{"source_event", "event_id", "caused_by", "last_event_id"}
	scratchPutAside = []string{"id", "seq", "xid", "writer", "revision", "written", "slot", "touched", "doc_update_row", "read_ms", "keyword_ms", "meaning_ms", "total_ms", "graph_oid", "graph_filenode", "partition_oid", "partition_filenode"}
)

func scratchAside(table, column, text string, events map[string]string) string {
	switch {
	case table == "public.doc_updates" && column == "update":
		return "<document bytes>"
	case table == "public.search_coverage_issues" && column == "inputs":
		return scratchInputs.ReplaceAllString(scratchInputs.ReplaceAllString(text, ":<number>:"), ":<number>:")
	case !scratchNumber.MatchString(text):
		return text
	case slices.Contains(scratchEventID, column), column == "id" && strings.HasPrefix(table, "public.event_delivery_"):
		if event, held := events[text]; held {
			return "<" + event + ">"
		}
		return "<no event>"
	case slices.Contains(scratchPutAside, column):
		return "<number>"
	}
	return text
}

type scratchBase struct {
	name string
	rows map[string]map[string][]string
	n    map[string]int
}

func scratchRead(t *testing.T, name string, database *store.Store) scratchBase {
	t.Helper()
	ctx := t.Context()
	labels := map[string]string{}
	rows, err := database.Pool.Query(ctx, `select id::text, 'comment of '||issue_key||' '||body from comments
		union all select id::text, 'document '||coalesce(issue_key, '')||' '||name from artifacts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id, label string
		if err := rows.Scan(&id, &label); err != nil {
			t.Fatal(err)
		}
		labels[id] = label
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plain := func(value string) string {
		return scratchTime.ReplaceAllString(scratchUUID.ReplaceAllStringFunc(value, func(id string) string {
			if label, held := labels[id]; held {
				return "<" + label + ">"
			}
			return "<uuid>"
		}), "<now>")
	}
	events := map[string]string{}
	eventRows, err := database.Pool.Query(ctx, `select id::text, (to_jsonb(e) - 'id' - 'caused_by' - 'seq')::text from events e`)
	if err != nil {
		t.Fatal(err)
	}
	for eventRows.Next() {
		var id, event string
		if err := eventRows.Scan(&id, &event); err != nil {
			t.Fatal(err)
		}
		events[id] = fmt.Sprintf("event %x", sha256.Sum256([]byte(plain(event))))[:30]
	}
	eventRows.Close()
	if err := eventRows.Err(); err != nil {
		t.Fatal(err)
	}
	var tables []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(format('%I.%I', n.nspname, c.relname) order by 1)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema', 'pg_toast') and n.nspname not like 'pg_temp%'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	base := scratchBase{name: name, rows: map[string]map[string][]string{}, n: map[string]int{}}
	for _, table := range tables {
		read, err := database.Pool.Query(ctx, `select e.key, e.value, x.at from (select row_number() over () as at, to_jsonb(r) as r from `+table+` r) x cross join lateral jsonb_each_text(x.r) e`)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		columns := map[string][]string{}
		whole := map[int64][]string{}
		for read.Next() {
			var column string
			var value *string
			var at int64
			if err := read.Scan(&column, &value, &at); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			text := "null"
			if value != nil {
				text = scratchAside(table, column, plain(*value), events)
			}
			columns[column] = append(columns[column], text)
			whole[at] = append(whole[at], column+"="+text)
		}
		read.Close()
		if err := read.Err(); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		for _, parts := range whole {
			slices.Sort(parts)
			columns["(the whole row)"] = append(columns["(the whole row)"], strings.Join(parts, " | "))
		}
		base.rows[table], base.n[table] = columns, len(whole)
	}
	return base
}

func scratchDiffer(a, b scratchBase) map[string]string {
	out := map[string]string{}
	tables := maps.Clone(a.n)
	maps.Copy(tables, b.n)
	for table := range tables {
		if a.n[table] != b.n[table] {
			out[table+" ROWS"] = fmt.Sprintf("%s has %d rows, %s has %d", a.name, a.n[table], b.name, b.n[table])
		}
		columns := map[string]bool{}
		for column := range a.rows[table] {
			columns[column] = true
		}
		for column := range b.rows[table] {
			columns[column] = true
		}
		for column := range columns {
			x, y := slices.Sorted(slices.Values(a.rows[table][column])), slices.Sorted(slices.Values(b.rows[table][column]))
			if slices.Equal(x, y) {
				continue
			}
			at := 0
			for at < len(x) && at < len(y) && x[at] == y[at] {
				at++
			}
			one := func(v []string) string {
				if at < len(v) {
					return v[at][:min(len(v[at]), 120)]
				}
				return "(none)"
			}
			out[table+" "+column] = fmt.Sprintf("%q against %q", one(x), one(y))
		}
	}
	return out
}

func compareFilteredBases(t *testing.T) bool {
	type filler func(t testing.TB, handler http.Handler, database *store.Store, deps core.Deps, served *api.ServerForTest) error
	write := func(name string, fill filler, then func(database *store.Store)) scratchBase {
		database := storetest.Open(t)
		options := filteredServerOptions(t, database)
		options.SearchItemsWorkerRuns = false
		handler, deps, served, stop := testserver.NewStoppableTestServer(t, options)
		err := fill(t, handler, database, deps, served)
		stop()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		read := scratchRead(t, name, database)
		if then != nil {
			then(database)
		}
		return read
	}
	var beforeA, beforeB, afterA, wrong scratchBase
	var sides sync.WaitGroup
	sides.Go(func() { beforeA = write("before, first", writeFilteredBaseBefore, nil) })
	sides.Go(func() { beforeB = write("before, second", writeFilteredBaseBefore, nil) })
	sides.Go(func() {
		afterA = write("after", writeFilteredBase, func(database *store.Store) {
			if _, err := database.Pool.Exec(t.Context(), `update search_items set name = 'changed' where (kind, id) = (select kind, id from search_items where kind = 'comment' order by id limit 1)`); err != nil {
				t.Errorf("change one value of one row: %v", err)
			}
			wrong = scratchRead(t, "after, with one value of one row changed", database)
		})
	})
	sides.Wait()
	if t.Failed() {
		t.FailNow()
	}
	tables, rows := 0, 0
	for table, n := range afterA.n {
		if n > 0 {
			tables++
			rows += n
			fmt.Fprintf(os.Stderr, "COMPARE rows %s %d %d %d\n", table, beforeA.n[table], beforeB.n[table], n)
		}
	}
	fmt.Fprintf(os.Stderr, "COMPARE total %d tables with rows, %d rows, of %d tables\n", tables, rows, len(afterA.n))
	same := scratchDiffer(beforeA, beforeB)
	changed := scratchDiffer(beforeA, afterA)
	for _, key := range slices.Sorted(maps.Keys(same)) {
		fmt.Fprintf(os.Stderr, "COMPARE before-before %s: %s\n", key, same[key])
	}
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		word := "before-after"
		if _, held := same[key]; !held {
			word = "ONLY-AFTER"
		}
		fmt.Fprintf(os.Stderr, "COMPARE %s %s: %s\n", word, key, changed[key])
	}
	for key, what := range scratchDiffer(afterA, wrong) {
		fmt.Fprintf(os.Stderr, "COMPARE control, one value of one row changed: %s: %s\n", key, what)
	}
	_ = time.Now
	return true
}
