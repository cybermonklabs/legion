package advisorystore

import (
	"maps"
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
		t.Skipf("%s is unset: the records come from the test binaries that run with it set", RecordEnv)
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
	for _, c := range g.Cycles() {
		t.Errorf("the lock order has a cycle:\n%s", c)
	}
}

func TestEveryRecordedEdgeFollowsThePublishedOrder(t *testing.T) {
	t.Parallel()
	g := recordedGraph(t)
	problems := g.Inversions(Order)
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) != 0 {
		if order, ok := g.TopologicalOrder(Order); ok {
			t.Logf("an order the records follow, closest to Order: %q", order)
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
	cycles := g.Cycles()
	if len(cycles) != 1 {
		t.Fatalf("the planted inversion gives %d cycles, want 1: %v", len(cycles), cycles)
	}
	text := cycles[0].String()
	for _, want := range []string{IssueRank.Name, SpecTerms.Name, "writeA", "writeB"} {
		if !strings.Contains(text, want) {
			t.Errorf("the cycle does not name %s:\n%s", want, text)
		}
	}
	if len(g.Inversions([]string{IssueRank.Name, SpecTerms.Name})) != 1 {
		t.Errorf("an order of the two rows does not find the one edge that runs against it: %v", g.Inversions([]string{IssueRank.Name, SpecTerms.Name}))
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
	if cycles := g.Cycles(); len(cycles) != 1 {
		t.Errorf("a statement over two rows gives %d cycles, want the one between them", len(cycles))
	}
}

// A created mark is provenance alone: a take of a key that its transaction creates is a take of
// the key's row, so it closes the same cycle as an ordinary take of the row, whether the created
// take is the one held or the one taken after it, and the records keep the class they recorded.
func TestACreatedTakeIsATakeOfItsRow(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		row, other *Row
		want       []string
	}{
		{&OwnerIssue, &OwnerProject, []string{"owner-lock/issue", "owner-lock/project"}},
		{&OwnerArtifact, &OwnerProject, []string{"owner-lock/artifact", "owner-lock/project"}},
		{&DocumentRoom, &IssueRank, []string{"document-room", "issue-rank"}},
	} {
		created := pair.row.Name + createdSuffix
		for _, c := range []struct {
			endpoint string
			records  []Record
		}{
			{"held", []Record{
				took("api/planted.go:10 writeA", []string{created}, pair.other.Name),
				took("api/planted.go:20 writeB", []string{pair.other.Name}, pair.row.Name),
			}},
			{"taken", []Record{
				took("api/planted.go:10 writeA", []string{pair.other.Name}, created),
				took("api/planted.go:20 writeB", []string{pair.row.Name}, pair.other.Name),
			}},
		} {
			t.Run(created+" "+c.endpoint, func(t *testing.T) {
				t.Parallel()
				cycles := NewGraph(c.records).Cycles()
				if len(cycles) != 1 {
					t.Fatalf("a %s take of %s gives %d cycles with an ordinary take of the row, want the one between %v: %v", c.endpoint, created, len(cycles), pair.want, cycles)
				}
				classes := slices.Sorted(slices.Values(cycles[0].Classes))
				if !slices.Equal(classes, pair.want) {
					t.Errorf("the cycle runs through %v, want %v", classes, pair.want)
				}
				text := cycles[0].String()
				for _, site := range []string{"writeA", "writeB"} {
					if !strings.Contains(text, site) {
						t.Errorf("the cycle does not name %s:\n%s", site, text)
					}
				}
				recorded := c.records[0].Takes[0].Class
				if c.endpoint == "held" {
					recorded = c.records[0].Held[0].Class
				}
				if recorded != created {
					t.Errorf("the graph rewrote the recorded class %q as %q", created, recorded)
				}
			})
		}
	}
}

// A try never waits, so it adds no edge into what it took; what it took orders the blocking takes
// after it in its transaction, as any held class does.
func TestATryOrdersOnlyTheTakesAfterIt(t *testing.T) {
	t.Parallel()
	tried := took("api/planted.go:10 tryRank", []string{OwnerIssue.Name}, IssueRank.Name)
	tried.Tried = true
	g := NewGraph([]Record{
		tried,
		took("api/planted.go:11 afterTheTry", []string{IssueRank.Name, OwnerIssue.Name}, PriorityRank.Name),
		took("api/planted.go:20 writeB", []string{IssueRank.Name}, OwnerIssue.Name),
	})
	want := []Edge{{IssueRank.Name, OwnerIssue.Name}, {IssueRank.Name, PriorityRank.Name}, {OwnerIssue.Name, PriorityRank.Name}}
	got := slices.SortedFunc(maps.Keys(g), func(a, b Edge) int { return strings.Compare(a.String(), b.String()) })
	if !slices.Equal(got, want) {
		t.Fatalf("a try and the takes around it give the edges %v, want %v", got, want)
	}
	if cycles := g.Cycles(); len(cycles) != 0 {
		t.Errorf("a try closed a cycle: %v", cycles)
	}
}

// The graph names each class by its row, so the order places each row of the registry once and
// no other class.
func TestTheOrderPlacesEachRowOnce(t *testing.T) {
	t.Parallel()
	placed := map[string]int{}
	for _, class := range Order {
		placed[class]++
	}
	for _, row := range Rows {
		if placed[row.Name] != 1 {
			t.Errorf("Order places %s %d times, want once", row.Name, placed[row.Name])
		}
		delete(placed, row.Name)
	}
	for class := range placed {
		t.Errorf("Order places %s, which is no row of the registry", class)
	}
}

// A write takes a document's room before its spec root's terms: the order check passes that order
// and fails the other.
func TestTheOrderPutsADocumentRoomBeforeSpecTerms(t *testing.T) {
	t.Parallel()
	roomFirst := NewGraph([]Record{took("docs/planted.go:10 carryApproval", []string{DocumentRoom.Name}, SpecTerms.Name)})
	if problems := roomFirst.Inversions(Order); len(problems) != 0 {
		t.Errorf("a take of %s under %s runs against the order: %v", SpecTerms.Name, DocumentRoom.Name, problems)
	}
	termsFirst := NewGraph([]Record{took("api/planted.go:20 reopen", []string{SpecTerms.Name}, DocumentRoom.Name)})
	if problems := termsFirst.Inversions(Order); len(problems) != 1 {
		t.Errorf("a take of %s under %s gives %d problems, want the one edge against the order: %v", DocumentRoom.Name, SpecTerms.Name, len(problems), problems)
	}
}
