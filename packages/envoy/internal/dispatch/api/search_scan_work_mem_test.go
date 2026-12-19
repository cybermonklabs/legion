package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// onlySettings is whether sql holds nothing but `set local` commands, joined with "; " as
// beginSearchScan and readBM25 join theirs: such a statement plans nothing that work_mem bounds.
func onlySettings(sql string) bool {
	for part := range strings.SplitSeq(sql, "; ") {
		if !strings.HasPrefix(strings.TrimSpace(part), "set local ") {
			return false
		}
	}
	return true
}

// workMemAt is the work_mem the statement at position at of seen ran at, read from the trace:
// what the last `set local work_mem` its backend ran before it in the same transaction set, and
// pooled, the server's default, where that was `set local work_mem to default` or none ran since
// the transaction began. A statement of several commands joined with "; " sets what its last
// such command sets.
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

// The names countWorkMemFaults gives the statements of a search's transaction it reads, and
// boundLeftBetween the check of the read's candidates a search by meaning makes before its page.
const (
	searchCountName = "the capped count"
	searchPageName  = "the page statement"
	searchReadName  = "the bm25 read"
	searchKeptName  = "the check of the read's candidates"
)

// searchStatementNames names each text a search of the present of kinds runs after its settings:
// each form of its bm25 read, of its capped count and of its page statement.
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

// countWorkMemFaults is each way the search transaction in seen fails to run its capped count, and
// that alone, at countAt, and every other statement, the page statement among them, at pooled, the
// server's default, and to end at pooled: none where it does. The transaction is the one whose
// backend ran the statement at position check; names names its statements (searchStatementNames),
// and countAt "" is a search with no count statement of its own, which runs none. Each statement's
// work_mem is read from the trace (workMemAt); a statement of `set local` commands alone runs no
// plan and is not read. page says the transaction runs the page statement: a transaction that should
// and did not is a fault, so a trace that missed the search fails rather than passing on nothing,
// and so is one that should not and did.
func countWorkMemFaults(seen []backendStatement, check int, names map[string]string, countAt, pooled string, page bool) []string {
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
	if page != (pages > 0) {
		faults = append(faults, fmt.Sprintf("%s ran %d times, want it to run %t", searchPageName, pages, page))
	}
	if got := workMemAt(seen, end, pooled); got != pooled {
		faults = append(faults, fmt.Sprintf("the transaction ended at work_mem %s, want %s", got, pooled))
	}
	return faults
}

// searchTransactionAt is the position in seen, from mark on, of the first statement that set the
// connection check every search scan sets (searchClientConnectionCheck), which only a search's own
// transaction sends, or -1 where none did.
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
// page statement runs, and the work_mem the count statement ran at in the trace. Traced: each
// search, keyword and meaning, runs through its runner on a pool whose tracer records every
// statement, a batch's too (backendStatements), and the work_mem each statement ran at is read from
// the `set local` statements before it (countWorkMemFaults). A keyword read of these two issues
// holds every match, a complete read, after which the runner's keyword search runs the count of the
// read's own candidates (searchBM25OwnCountSQL), which reads them by key at the server's default,
// in place of the capped count. The control plants #10155's scope, 16 MB for the whole transaction
// with the count inside the page statement, and both readings must see it.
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
	// The store sends a statement at a cut with the cut written into it (asof.Bind), so the trace
	// holds that text.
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
				mark := len(trace.statements())
				if err := begin(row.ctx, row.parameters, searchStatementBound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
					if memory := showWorkMem(t, tx, "after the begin"); memory != pooled {
						t.Errorf("work_mem = %q after the transaction's begin, want the default %s", memory, pooled)
					}
					read, err := readBM25(ctx, tx, row.parameters, deadline)
					if err != nil {
						return fmt.Errorf("run the bm25 read: %w", err)
					}
					if memory := showWorkMem(t, tx, "after the bm25 read"); memory != pooled {
						t.Errorf("work_mem = %q after the bm25 read, want the default %s", memory, pooled)
					}
					if read, err = countBM25(ctx, tx, row.parameters, read, deadline, true); err != nil {
						return fmt.Errorf("run the capped count: %w", err)
					}
					if read.matched == nil {
						t.Errorf("countBM25 ran no count statement for a search of the present with every index built")
					}
					if memory := showWorkMem(t, tx, "after the capped count"); memory != pooled {
						t.Errorf("work_mem = %q after the capped count, where the page statement runs, want the default %s", memory, pooled)
					}
					return nil
				}); err != nil {
					t.Fatalf("run the search's transaction: %v", err)
				}
				seen, counts := trace.statements(), 0
				for at := mark; at < len(seen); at++ {
					if names[seen[at].sql] != searchCountName {
						continue
					}
					counts++
					if got := workMemAt(seen, at, pooled); got != row.countAt {
						t.Errorf("the capped count ran at work_mem %s, want %s", got, row.countAt)
					}
				}
				if counts != 1 {
					t.Errorf("the trace holds %d capped counts of the search's transaction, want 1", counts)
				}
			}
			mark := len(trace.statements())
			var err error
			if row.meaning {
				_, err = served.runMeaningSearch(row.ctx, row.parameters, readyEmbedding(queryVector()))
			} else {
				_, err = served.runKeywordSearch(row.ctx, row.parameters, searchStatementBound)
			}
			if err != nil {
				t.Fatalf("run the search: %v", err)
			}
			seen := trace.statements()
			check := searchTransactionAt(seen, mark)
			if check < 0 {
				t.Fatalf("the trace holds no search transaction after position %d", mark)
			}
			countAt := row.countAt
			if !row.meaning {
				countAt = ""
			}
			// A search by meaning of the present ranks its page in a transaction of its own after its
			// read's (runMeaningSearch), which runs no count.
			split := row.meaning && row.parameters.versions == nil
			faults := countWorkMemFaults(seen, check, names, countAt, pooled, !split)
			if split {
				page := searchTransactionAt(seen, check+1)
				if page < 0 {
					t.Fatalf("the trace holds no transaction of the search's page after its read's at position %d", check)
				}
				faults = append(faults, countWorkMemFaults(seen, page, names, "", pooled, true)...)
			}
			if len(faults) > 0 {
				t.Errorf("the search's transactions: %s", strings.Join(faults, "; "))
			}
		})
	}

	t.Run("related-item check", func(t *testing.T) {
		if err := served.beginMeaningScan(ctx, func(ctx context.Context, tx pgx.Tx, _ time.Time) error {
			if memory := showWorkMem(t, tx, "inside the related-item check"); memory != pooled {
				t.Errorf("work_mem = %q in the related-item check's transaction, want the default %s", memory, pooled)
			}
			return nil
		}); err != nil {
			t.Fatalf("run the related-item check's transaction: %v", err)
		}
	})

	// The control: #10155's scope, the 16 MB set with the transaction's settings and the count
	// inside the page statement (inStatementCount), as the keyword search of one project ran it.
	// Both readings must see the page statement and the bm25 read at 16 MB.
	t.Run("control: 16 MB for the whole transaction", func(t *testing.T) {
		mark := len(trace.statements())
		page := inStatementCount(t, oneProject.statements().keyword, oneProject, false)
		if err := served.beginSearchScan(ctx, append(oneProject.readScan(searchKeywordScan), searchCountWorkMem), searchStatementBound, func(ctx context.Context, tx pgx.Tx, deadline time.Time) error {
			if memory := showWorkMem(t, tx, "after the planted begin"); memory != searchCountWorkMemSize {
				t.Fatalf("work_mem = %q after the planted begin, want %s: the measured reading cannot see the old scope", memory, searchCountWorkMemSize)
			}
			read, err := readBM25(ctx, tx, oneProject, deadline)
			if err != nil {
				return fmt.Errorf("run the bm25 read: %w", err)
			}
			rows, err := tx.Query(ctx, page, searchBM25StatementArguments(searchQueryArguments(ctx, oneProject), read)...)
			if err != nil {
				return fmt.Errorf("run the page statement with its count inside: %w", err)
			}
			if _, err := scanSearchRows(rows, oneProject.text, oneProject.limit, oneProject.offset, false); err != nil {
				return fmt.Errorf("read the page statement with its count inside: %w", err)
			}
			return nil
		}); err != nil {
			t.Fatalf("run the planted transaction: %v", err)
		}
		seen := trace.statements()
		controlNames := maps.Clone(names)
		controlNames[page] = searchPageName
		faults := countWorkMemFaults(seen, searchTransactionAt(seen, mark), controlNames, searchCountWorkMemSize, pooled, true)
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
