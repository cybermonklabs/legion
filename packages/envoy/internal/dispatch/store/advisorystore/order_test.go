package advisorystore

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const packagesEnv = "DISPATCH_LOCK_ORDER_PACKAGES"

func recordedGraph(t *testing.T) Graph {
	t.Helper()
	dir := os.Getenv(RecordEnv)
	if dir == "" {
		t.Skipf("%s is unset: the records come from the concurrent write tests run with it set, as .github/scripts/dispatch-lock-order.sh runs them", RecordEnv)
	}
	records, binaries, err := ReadRecords(dir)
	if err != nil {
		t.Fatalf("read the lock-order records of %s: %v", dir, err)
	}
	for _, binary := range strings.Fields(os.Getenv(packagesEnv)) {
		if !binaries[binary] {
			t.Errorf("%s left no record file in %s: its tests took no lock through the registry with the recorder on", binary, dir)
		}
	}
	if len(records) == 0 {
		t.Fatalf("%s holds no lock-order record", dir)
	}
	return NewGraph(records)
}

func TestTheLockOrderHasNoCycle(t *testing.T) {
	t.Parallel()
	g := recordedGraph(t)
	for _, c := range g.Cycles(exemptEdges()) {
		t.Errorf("the lock order has a cycle that KnownCycles does not hold:\n%s", c)
	}
}

func TestEveryRecordedEdgeFollowsThePublishedOrder(t *testing.T) {
	t.Parallel()
	g := recordedGraph(t)
	problems := g.Inversions(Order, exemptEdges())
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) != 0 {
		if order, ok := g.TopologicalOrder(Order, exemptEdges()); ok {
			t.Logf("an order the records follow, closest to Order: %q", order)
		}
	}
}

func TestEveryKnownCycleStillOccurs(t *testing.T) {
	t.Parallel()
	g := recordedGraph(t)
	for _, c := range KnownCycles {
		for i, from := range c.Classes {
			e := Edge{from, c.Classes[(i+1)%len(c.Classes)]}
			if _, recorded := g[e]; !recorded {
				t.Errorf("the known cycle %s no longer occurs: no record holds its edge %s, so delete its entry (%s removes it)", strings.Join(c.Classes, " -> "), e, c.RemovedBy)
			}
		}
	}
}

func took(site string, held []string, takes ...string) Record {
	r := Record{}
	for _, c := range held {
		r.Held = append(r.Held, Taken{c, site + " (held)"})
	}
	for _, c := range takes {
		r.Takes = append(r.Takes, Taken{c, site})
	}
	return r
}

// c-lock-order's negative control: two writes that take two rows in opposite orders.
func TestTheOrderGraphNamesAPlantedInversion(t *testing.T) {
	t.Parallel()
	g := NewGraph([]Record{
		took("api/planted.go:10 writeA", []string{IssueRank.Name}, SpecTerms.Name),
		took("api/planted.go:20 writeB", []string{SpecTerms.Name}, IssueRank.Name),
	})
	cycles := g.Cycles(exemptEdges())
	if len(cycles) != 1 {
		t.Fatalf("the planted inversion gives %d cycles, want 1: %v", len(cycles), cycles)
	}
	text := cycles[0].String()
	for _, want := range []string{IssueRank.Name, SpecTerms.Name, "writeA", "writeB"} {
		if !strings.Contains(text, want) {
			t.Errorf("the cycle does not name %s:\n%s", want, text)
		}
	}
	if len(g.Inversions([]string{IssueRank.Name, SpecTerms.Name}, nil)) != 1 {
		t.Errorf("an order of the two rows does not find the one edge that runs against it: %v", g.Inversions([]string{IssueRank.Name, SpecTerms.Name}, nil))
	}
}

// One statement takes its keys in the order of their hashes, so it orders its rows both ways.
func TestAStatementOverTwoRowsOrdersThemBothWays(t *testing.T) {
	t.Parallel()
	g := NewGraph([]Record{took("store/ownerlock.go LockOwnerRows", nil, OwnerArtifact.Name, OwnerIssue.Name)})
	for _, e := range []Edge{{OwnerArtifact.Name, OwnerIssue.Name}, {OwnerIssue.Name, OwnerArtifact.Name}} {
		if _, ok := g[e]; !ok {
			t.Errorf("a statement over owner-lock/artifact and owner-lock/issue gives no edge %s: %v", e, g)
		}
	}
	if cycles := g.Cycles(nil); len(cycles) != 1 {
		t.Errorf("a statement over two rows gives %d cycles, want the one between them", len(cycles))
	}
}

func TestCreatedAnnotationsKeepEveryBlockingRowEdge(t *testing.T) {
	t.Parallel()
	for _, row := range []string{OwnerIssue.Name, OwnerArtifact.Name, DocumentRoom.Name} {
		for _, endpoint := range []string{"held", "taken", "both"} {
			t.Run(row+"/"+endpoint, func(t *testing.T) {
				held, taken := row, row
				if endpoint != "taken" {
					held += createdSuffix
				}
				if endpoint != "held" {
					taken += createdSuffix
				}
				records := []Record{
					took("first", []string{IssueRank.Name}, taken),
					took("second", []string{held}, IssueRank.Name),
				}
				graph := NewGraph(records)
				for _, edge := range []Edge{{IssueRank.Name, row}, {row, IssueRank.Name}} {
					if _, found := graph[edge]; !found {
						t.Errorf("blocking dependency %s is missing: %v", edge, graph)
					}
				}
				if cycles := graph.Cycles(nil); len(cycles) != 1 {
					t.Fatalf("created provenance disconnected the row cycle: %v", cycles)
				} else if text := cycles[0].String(); !strings.Contains(text, "first") || !strings.Contains(text, "second") {
					t.Errorf("cycle lost its source sites: %s", text)
				}
				if problems := graph.Inversions([]string{IssueRank.Name, row}, nil); len(problems) != 1 {
					t.Errorf("ordinary-row order should reject exactly the reverse edge: %v", problems)
				}
				if records[0].Takes[0].Class != taken || records[1].Held[0].Class != held {
					t.Error("graph construction changed the raw provenance")
				}
			})
		}
	}
}

func TestACreatedTakeInOneStatementOrdersBothRows(t *testing.T) {
	t.Parallel()
	graph := NewGraph([]Record{took("batch", nil, OwnerArtifact.Name+createdSuffix, OwnerProject.Name)})
	for _, edge := range []Edge{{OwnerArtifact.Name, OwnerProject.Name}, {OwnerProject.Name, OwnerArtifact.Name}} {
		if _, found := graph[edge]; !found {
			t.Errorf("the multi-row statement lost dependency %s: %v", edge, graph)
		}
	}
}

func TestATryOrdersOnlyLaterBlockingTakes(t *testing.T) {
	t.Parallel()
	tried := took("try", []string{OwnerIssue.Name}, IssueRank.Name)
	tried.Tried = true
	graph := NewGraph([]Record{tried, took("later", []string{IssueRank.Name}, OwnerIssue.Name)})
	if len(graph) != 1 {
		t.Fatalf("try and later blocking take give %v, want one outgoing dependency", graph)
	}
	if _, found := graph[Edge{IssueRank.Name, OwnerIssue.Name}]; !found {
		t.Fatalf("the successful try did not order its later blocking take: %v", graph)
	}
	if cycles := graph.Cycles(nil); len(cycles) != 0 {
		t.Errorf("a nonblocking try closed a cycle: %v", cycles)
	}
}

// A cycle that KnownCycles does not hold fails; the listed one does not.
func TestAnUnlistedCycleFails(t *testing.T) {
	t.Parallel()
	listed := []Record{
		took("api/issue_create.go createIssueFrom", []string{OwnerProject.Name}, IssueRank.Name),
		took("api/issue_patch.go writeIssue", []string{IssueRank.Name}, OwnerIssue.Name),
		took("api/replies.go moveThreadReadIn", []string{OwnerIssue.Name}, OwnerProject.Name),
	}
	if cycles := NewGraph(listed).Cycles(exemptEdges()); len(cycles) != 0 {
		t.Fatalf("the cycle KnownCycles lists fails the check: %v", cycles)
	}
	unlisted := append(slices.Clone(listed),
		took("api/planted.go:10 writeA", []string{PersonMarks.Name}, SpecTerms.Name),
		took("api/planted.go:20 writeB", []string{SpecTerms.Name}, PersonMarks.Name))
	cycles := NewGraph(unlisted).Cycles(exemptEdges())
	if len(cycles) != 1 || !slices.Equal(cycles[0].Classes, []string{PersonMarks.Name, SpecTerms.Name}) {
		t.Fatalf("an unlisted cycle beside the listed one gives %v, want the one cycle %s -> %s", cycles, PersonMarks.Name, SpecTerms.Name)
	}
}
