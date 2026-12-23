package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func onlySettings(sql string) bool {
	for part := range strings.SplitSeq(sql, "; ") {
		if !strings.HasPrefix(strings.TrimSpace(part), "set local ") {
			return false
		}
	}
	return true
}

func workMemAt(seen []backendStatement, at int, pooled string) string {
	const set, reset = "set local work_mem = ", "set local work_mem to default"
	pid := seen[at].pid
	for earlier := at - 1; earlier >= 0; earlier-- {
		if seen[earlier].pid != pid {
			continue
		}
		if searchTransactionBegins(seen[earlier].sql) {
			return pooled
		}
		parts := strings.Split(seen[earlier].sql, "; ")
		for index := len(parts) - 1; index >= 0; index-- {
			switch part := strings.TrimSpace(parts[index]); {
			case part == reset:
				return pooled
			case strings.HasPrefix(part, set):
				return strings.Trim(strings.TrimPrefix(part, set), "'")
			}
		}
	}
	return pooled
}

const (
	searchCountName = "the capped count"
	searchPageName  = "the page statement"
	searchReadName  = "the bm25 read"
)

func searchStatementNames(kinds searchKinds) map[string]string {
	statements := kinds.statements()
	names := map[string]string{}
	for path := range searchBM25Paths {
		for _, read := range []string{statements.bm25Read[path], statements.bm25ReadSeveral[path], statements.bm25ReadUntil[path], statements.bm25ReadSeveralUntil[path]} {
			names[read] = searchReadName
		}
	}
	for _, count := range []string{statements.bm25Count, statements.bm25CountSeveral, statements.bm25CountUntil, statements.bm25CountSeveralUntil} {
		if count != "" {
			names[count] = searchCountName
		}
	}
	for _, page := range []string{statements.keyword, statements.keywordSeveral, statements.keywordUntil, statements.keywordSeveralUntil,
		statements.meaningEvery, statements.meaningScoped, statements.meaningJoined, statements.meaningSeveral,
		statements.meaningSeveralJoined, statements.meaningJoinedUntil, statements.meaningSeveralJoinedUntil} {
		names[page] = searchPageName
	}
	return names
}

func countWorkMemFaults(seen []backendStatement, check int, names map[string]string, countAt, pooled string) []string {
	pid := seen[check].pid
	begin := check
	for begin >= 0 && (seen[begin].pid != pid || !searchTransactionBegins(seen[begin].sql)) {
		begin--
	}
	end := check
	for end < len(seen) && (seen[end].pid != pid || !searchTransactionEnds(seen[end].sql)) {
		end++
	}
	if begin < 0 || end == len(seen) {
		return []string{fmt.Sprintf("the trace holds no whole transaction around position %d (begin at %d, end at %d)", check, begin, end)}
	}
	var faults []string
	counts, pages := 0, 0
	for at := begin + 1; at < end; at++ {
		if seen[at].pid != pid || onlySettings(seen[at].sql) {
			continue
		}
		name, named := names[seen[at].sql]
		if !named {
			name = fmt.Sprintf("%.60q", strings.TrimSpace(seen[at].sql))
		}
		got, want := workMemAt(seen, at, pooled), pooled
		switch name {
		case searchCountName:
			counts++
			want = countAt
		case searchPageName:
			pages++
		}
		if got != want {
			faults = append(faults, fmt.Sprintf("%s ran at work_mem %s, want %s", name, got, want))
		}
	}
	want := 0
	if countAt != "" {
		want = 1
	}
	if counts != want {
		faults = append(faults, fmt.Sprintf("%s ran %d times, want %d", searchCountName, counts, want))
	}
	if pages == 0 {
		faults = append(faults, searchPageName+" did not run")
	}
	if got := workMemAt(seen, end, pooled); got != pooled {
		faults = append(faults, fmt.Sprintf("the transaction ended at work_mem %s, want %s", got, pooled))
	}
	return faults
}

func searchTransactionAt(seen []backendStatement, mark int) int {
	for at := mark; at < len(seen); at++ {
		if strings.Contains(seen[at].sql, searchClientConnectionCheck) {
			return at
		}
	}
	return -1
}

// A search of the present that names a project, or several, runs its capped count at
// searchCountWorkMemSize of work_mem, so the count's bitmap of the GIN index stays exact, and every
// other statement of its transaction, the bm25 read and the page statement among them, at the
// server's default; the transaction is back at the default after the count. A search of every
// project runs its count at the default, and a search at a cut, which counts in its own statement,
// and a related-item check keep the default throughout.
//
// It reads two ways. Measured: `show work_mem` inside each transaction of the present a search
// opens, after its begin, after its bm25 read and after its count (countBM25), which is where its
// page statement runs. Traced: each search, keyword and meaning, runs through its runner on a pool
// whose tracer records every statement, a batch's too (backendStatements), and the work_mem each
// statement ran at is read from the `set local` statements before it (countWorkMemFaults). The
// control plants #10155's scope, 16 MB for the whole transaction with the count inside the page
// statement, and both readings must see it.
func TestOnlyTheCappedCountOfAScopedSearchReadsAtSixteenMegabytesOfWorkMem(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{searchCountWorkMem, searchCountWorkMemReset} {
		if !strings.HasPrefix(setting, "set local work_mem ") {
			t.Fatalf("%q is no `set local work_mem`, which ends with its transaction", setting)
		}
	}
	trace := &backendStatements{}
	handler, database, deps := newTestServer(t, testServerOptions{tracer: trace, embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "ORRERY", "Orrery calibration", "The orrery drifts by a degree.")
	createInteractionIssue(t, handler, "ASTROLABE", "Astrolabe beside the orrery", "The astrolabe sits by the orrery.")
	ctx := context.Background()
	drainSearchItems(t, ctx, database)
	showWorkMem := func(t *testing.T, q queryer, where string) string {
		t.Helper()
		var memory string
		if err := q.QueryRow(ctx, `show work_mem`).Scan(&memory); err != nil {
			t.Fatalf("show work_mem %s: %v", where, err)
		}
		return memory
	}
	pooled := showWorkMem(t, database.Pool, "before any search")
	if pooled == searchCountWorkMemSize {
		t.Fatalf("work_mem = %q on the pool, want a default other than a scoped count's, or this test reads nothing", pooled)
	}
	served := directServer(deps)
	cut := databaseCut(t, database)
	atCut := asof.WithCut(ctx, cut)
	search := func(project string, projects ...string) searchParameters {
		return searchParameters{text: "orrery", project: project, projects: projects, limit: searchDefaultLimit,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	}
	oneProject, severalProjects, everyProject := search("ORRERY"), search("", "ORRERY", "ASTROLABE"), search("")
	cutOfOneProject := search("ORRERY")
	cutOfOneProject.versions = &store.TextVersions{Cut: cut.Time()}
	names := searchStatementNames(0)
	atCutTexts := []string{searchAsOfQuery(*cutOfOneProject.versions, cutOfOneProject.ranksFirstAtACut(), 0)}
	for _, filled := range []bool{false, true} {
		statement, _ := meaningStatementAtACut(cutOfOneProject, filled)
		atCutTexts = append(atCutTexts, statement)
	}
	for _, text := range atCutTexts {
		bound, err := asof.Bind(text, cut)
		if err != nil {
			t.Fatalf("bind a statement at a cut to its cut: %v", err)
		}
		names[bound] = searchPageName
	}

	for _, row := range []struct {
		name       string
		ctx        context.Context
		parameters searchParameters
		meaning    bool
		countAt    string
	}{
		{"keyword search of the present of one project", ctx, oneProject, false, searchCountWorkMemSize},
		{"meaning search of the present of one project", ctx, oneProject, true, searchCountWorkMemSize},
		{"keyword search of the present of several projects", ctx, severalProjects, false, searchCountWorkMemSize},
		{"meaning search of the present of several projects", ctx, severalProjects, true, searchCountWorkMemSize},
		{"keyword search of the present of every project", ctx, everyProject, false, pooled},
		{"meaning search of the present of every project", ctx, everyProject, true, pooled},
		{"keyword search at a cut", atCut, cutOfOneProject, false, ""},
		{"meaning search at a cut", atCut, cutOfOneProject, true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.parameters.versions == nil {
				begin := served.beginKeywordRead
				if row.meaning {
					begin = served.beginMeaningRead
				}
				tx, err := begin(row.ctx, row.parameters, searchStatementBound)
				if err != nil {
					t.Fatalf("begin the search's transaction: %v", err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if memory := showWorkMem(t, tx, "after the begin"); memory != pooled {
					t.Errorf("work_mem = %q after the transaction's begin, want the default %s", memory, pooled)
				}
				read, err := readBM25(ctx, tx, row.parameters, searchStatementBound)
				if err != nil {
					t.Fatalf("run the bm25 read: %v", err)
				}
				if memory := showWorkMem(t, tx, "after the bm25 read"); memory != pooled {
					t.Errorf("work_mem = %q after the bm25 read, want the default %s", memory, pooled)
				}
				if read, err = countBM25(ctx, tx, row.parameters, read); err != nil {
					t.Fatalf("run the capped count: %v", err)
				}
				if read.matched == nil {
					t.Errorf("countBM25 ran no count statement for a search of the present with every index built")
				}
				if memory := showWorkMem(t, tx, "after the capped count"); memory != pooled {
					t.Errorf("work_mem = %q after the capped count, where the page statement runs, want the default %s", memory, pooled)
				}
			}
			mark := len(trace.statements())
			searchCtx := withHeldViewer(row.ctx, everyProjectViewer)
			var err error
			if row.meaning {
				_, err = served.runMeaningSearch(searchCtx, row.parameters, readyEmbedding(queryVector()))
			} else {
				_, err = served.runKeywordSearch(searchCtx, row.parameters, searchStatementBound)
			}
			if err != nil {
				t.Fatalf("run the search: %v", err)
			}
			seen := trace.statements()
			check := searchTransactionAt(seen, mark)
			if check < 0 {
				t.Fatalf("the trace holds no search transaction after position %d", mark)
			}
			if faults := countWorkMemFaults(seen, check, names, row.countAt, pooled); len(faults) > 0 {
				t.Errorf("the search's transaction: %s", strings.Join(faults, "; "))
			}
		})
	}

	t.Run("related-item check", func(t *testing.T) {
		tx, err := served.beginMeaningScan(ctx)
		if err != nil {
			t.Fatalf("begin the related-item check's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "inside the related-item check"); memory != pooled {
			t.Errorf("work_mem = %q in the related-item check's transaction, want the default %s", memory, pooled)
		}
	})

	t.Run("control: 16 MB for the whole transaction", func(t *testing.T) {
		mark := len(trace.statements())
		tx, err := served.beginSearchScan(ctx, append(oneProject.readScan(searchKeywordScan), searchCountWorkMem), searchStatementBound)
		if err != nil {
			t.Fatalf("begin the transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if memory := showWorkMem(t, tx, "after the planted begin"); memory != searchCountWorkMemSize {
			t.Fatalf("work_mem = %q after the planted begin, want %s: the measured reading cannot see the old scope", memory, searchCountWorkMemSize)
		}
		read, err := readBM25(ctx, tx, oneProject, searchStatementBound)
		if err != nil {
			t.Fatalf("run the bm25 read: %v", err)
		}
		page := inStatementCount(t, oneProject.statements().keyword, oneProject, false)
		rows, err := tx.Query(ctx, page, searchBM25StatementArguments(searchQueryArguments(ctx, oneProject), read)...)
		if err != nil {
			t.Fatalf("run the page statement with its count inside: %v", err)
		}
		if _, err := scanSearchRows(rows, oneProject.text, oneProject.limit, oneProject.offset, false); err != nil {
			t.Fatalf("read the page statement with its count inside: %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll the transaction back: %v", err)
		}
		seen := trace.statements()
		controlNames := maps.Clone(names)
		controlNames[page] = searchPageName
		faults := countWorkMemFaults(seen, searchTransactionAt(seen, mark), controlNames, searchCountWorkMemSize, pooled)
		for _, want := range []string{
			searchReadName + " ran at work_mem " + searchCountWorkMemSize + ", want " + pooled,
			searchPageName + " ran at work_mem " + searchCountWorkMemSize + ", want " + pooled,
			searchCountName + " ran 0 times, want 1",
		} {
			if !slices.Contains(faults, want) {
				t.Errorf("the traced reading of the old scope names %q, want %q among them", faults, want)
			}
		}
	})
}
