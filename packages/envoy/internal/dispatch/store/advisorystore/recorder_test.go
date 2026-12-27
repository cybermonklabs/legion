package advisorystore

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The recorder writes each take with what its connection holds at that moment, as the tracer
// keeps it: a rollback to a savepoint ends the holds taken after it, and the call site is the
// write's own.
//
//nolint:paralleltest // it turns on the process's lock-order recorder (recordInto), which writes every traced take of the test binary into the records it reads.
func TestTheRecorderWritesEachTakeWithWhatItsConnectionHolds(t *testing.T) {
	pool := testPool(t, false)
	dir := recordInto(t)

	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	must(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = LockSpecTerms("ACME-1").Exec(ctx, tx)
	must(t, err)
	_, err = tx.Exec(ctx, "savepoint sp_1")
	must(t, err)
	_, err = LockIssueRank("ACME").Exec(ctx, tx)
	must(t, err)
	_, err = tx.Exec(ctx, "rollback to savepoint sp_1")
	must(t, err)
	_, err = LockPersonMarks("alice", Exclusive).Exec(ctx, tx)
	must(t, err)
	must(t, tx.Commit(ctx))
	stopRecording()

	records, binaries, err := ReadRecords(dir)
	must(t, err)
	if len(binaries) != 1 {
		t.Fatalf("the records name the binaries %v, want this test binary alone", binaries)
	}
	type line struct {
		takes, held []string
	}
	var got []line
	for _, r := range records {
		var l line
		for _, taken := range r.Takes {
			l.takes = append(l.takes, taken.Class)
			if !strings.Contains(taken.Site, "store/advisorystore/recorder_test.go:") {
				t.Errorf("%s was taken at %q, want this test's own line", taken.Class, taken.Site)
			}
		}
		for _, held := range r.Held {
			l.held = append(l.held, held.Class)
		}
		got = append(got, l)
	}
	want := []line{
		{takes: []string{SpecTerms.Name}},
		{takes: []string{IssueRank.Name}, held: []string{SpecTerms.Name}},
		{takes: []string{PersonMarks.Name}, held: []string{SpecTerms.Name}},
	}
	if !slices.EqualFunc(got, want, func(a, b line) bool {
		return slices.Equal(a.takes, b.takes) && slices.Equal(a.held, b.held)
	}) {
		t.Fatalf("the records read %+v, want %+v", got, want)
	}
}

//nolint:paralleltest // the recorder is process-global.
func TestCreatedMarksKeepRecordedBlockingCycles(t *testing.T) {
	for _, row := range []struct {
		take Take
		mark func(context.Context) context.Context
	}{
		{OwnerWrite("issue:GRAPH-1"), func(ctx context.Context) context.Context { return CreatedOwner(ctx, "issue:GRAPH-1") }},
		{OwnerWrite("artifact:graph-document"), func(ctx context.Context) context.Context { return CreatedOwner(ctx, "artifact:graph-document") }},
		{LockDocumentRoom("graph-room", Exclusive, Transaction), func(ctx context.Context) context.Context { return CreatedRoom(ctx, "graph-room") }},
	} {
		for _, endpoint := range []string{"held", "taken"} {
			t.Run(row.take.row.Name+"/"+endpoint, func(t *testing.T) {
				pool := testPool(t, false)
				dir := recordInto(t)
				for _, reverse := range []bool{false, true} {
					ctx := t.Context()
					if reverse == (endpoint == "held") {
						ctx = row.mark(ctx)
					}
					tx, err := pool.Begin(ctx)
					must(t, err)
					t.Cleanup(func() { _ = tx.Rollback(ctx) })
					if reverse {
						_, err = row.take.Exec(ctx, tx)
						must(t, err)
						_, err = LockIssueRank("GRAPH").Exec(ctx, tx)
						must(t, err)
					} else {
						_, err = LockIssueRank("GRAPH").Exec(ctx, tx)
						must(t, err)
						_, err = row.take.Exec(ctx, tx)
						must(t, err)
					}
					must(t, tx.Commit(ctx))
				}
				stopRecording()
				records, _, err := ReadRecords(dir)
				must(t, err)
				wantSites := map[Edge]EdgeSite{}
				marked := false
				sites := map[string]map[string]bool{row.take.row.Name: {}, IssueRank.Name: {}}
				for _, record := range records {
					for _, took := range record.Takes {
						if classSites := sites[strings.TrimSuffix(took.Class, createdSuffix)]; classSites != nil {
							if strings.TrimSpace(took.Site) == "" {
								t.Errorf("recorded take of %s has no call site", took.Class)
							}
							classSites[took.Site] = true
						}
					}
					for _, held := range record.Held {
						for _, took := range record.Takes {
							marked = marked || (endpoint == "held" && held.Class == row.take.row.Name+createdSuffix) ||
								(endpoint == "taken" && took.Class == row.take.row.Name+createdSuffix)
							if held.Site == "" || took.Site == "" || held.Site == took.Site {
								t.Errorf("dependency %s -> %s needs distinct nonempty call sites: %q -> %q", held.Class, took.Class, held.Site, took.Site)
							}
							edge := Edge{strings.TrimSuffix(held.Class, createdSuffix), strings.TrimSuffix(took.Class, createdSuffix)}
							wantSites[edge] = EdgeSite{Held: held.Site, Took: took.Site}
						}
					}
				}
				for class, classSites := range sites {
					if len(classSites) != 2 {
						t.Errorf("the two acquisition orders of %s need distinct call sites: %v", class, classSites)
					}
				}
				if !marked || len(wantSites) != 2 {
					t.Fatalf("the recorder did not exercise the created %s endpoint: %+v", endpoint, records)
				}
				graph := NewGraph(records)
				for edge, site := range wantSites {
					if !slices.Equal(graph[edge], []EdgeSite{site}) {
						t.Errorf("recorded dependency %s lost its sites: %v, want %v", edge, graph[edge], site)
					}
				}
				cycles := graph.Cycles(exemptEdges())
				if len(cycles) != 1 {
					t.Fatalf("the recorded created %s disconnected the ordinary-row cycle: %v", endpoint, cycles)
				}
				t.Logf("recorded cycle: %s", cycles[0])
				for index, edge := range cycles[0].Edges {
					if !slices.Equal(cycles[0].Sites[index], []EdgeSite{wantSites[edge]}) {
						t.Errorf("cycle dependency %s reports sites %v, want %v", edge, cycles[0].Sites[index], wantSites[edge])
					}
				}
				classes := slices.Clone(cycles[0].Classes)
				slices.Sort(classes)
				want := []string{row.take.row.Name, IssueRank.Name}
				slices.Sort(want)
				if !slices.Equal(classes, want) {
					t.Errorf("recorded cycle names %v, want %v", classes, want)
				}
			})
		}
	}
}

func recordInto(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	recorder.mu.Lock()
	wasOn, wasDir := recorder.on.Load(), recorder.dir
	recorder.mu.Unlock()
	startRecording(dir)
	t.Cleanup(func() {
		stopRecording()
		if wasOn {
			startRecording(wasDir)
		}
	})
	return dir
}
