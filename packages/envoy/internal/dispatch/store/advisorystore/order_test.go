package advisorystore

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// packagesEnv names the test binaries (api.test, store.test, ...) that must have left a record
// file, so that a package whose tests took no lock through the registry cannot pass in silence.
const packagesEnv = "DISPATCH_LOCK_ORDER_PACKAGES"

// recordedGraph is the graph of the records that the server's concurrent write tests left in
// RecordEnv's directory (CI's //packages/envoy:dispatch_lock_order). It skips where the variable is unset.
func recordedGraph(t *testing.T) Graph {
	t.Helper()
	dir := os.Getenv(RecordEnv)
	if dir == "" {
		t.Skipf("%s is unset: the records come from the concurrent write tests run with it set, as CI's //packages/envoy:dispatch_lock_order runs them", RecordEnv)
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
	g := recordedGraph(t)
	for _, c := range g.Cycles(exemptEdges()) {
		t.Errorf("the lock order has a cycle that KnownCycles does not hold:\n%s", c)
	}
}

func TestEveryRecordedEdgeFollowsThePublishedOrder(t *testing.T) {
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

// took is one record: classes taken at site while held, each taken at site too.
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

// A create takes the owner lock of the issue it numbers, and of the document that issue owns or of
// a new document no issue owns, which no other transaction can hold yet: those takes are classes
// of their own, so a create's project-then-issue order meets no read mark's issue-then-project.
func TestTheCreatedIssueAndItsDocumentAreClassesOfTheirOwn(t *testing.T) {
	created := func(row *Row) string { return row.Name + createdSuffix }
	records := []Record{
		took("api/issue_create.go createIssueFrom", []string{OwnerProject.Name}, created(&OwnerIssue)),
		took("docs/new_document.go CreateDocument", []string{OwnerProject.Name}, created(&OwnerArtifact)),
		took("api/replies.go moveThreadReadIn", []string{OwnerIssue.Name}, OwnerProject.Name),
		took("store/ownerlock.go LockOwners over a document and its project", []string{OwnerArtifact.Name}, OwnerProject.Name),
	}
	if cycles := NewGraph(records).Cycles(nil); len(cycles) != 0 {
		t.Fatalf("the created classes give a cycle: %v", cycles)
	}
	for i := range records {
		for j := range records[i].Takes {
			records[i].Takes[j].Class = strings.TrimSuffix(records[i].Takes[j].Class, createdSuffix)
		}
	}
	if cycles := NewGraph(records).Cycles(nil); len(cycles) == 0 {
		t.Fatal("the same records with the created classes taken off give no cycle, so the annotation proves nothing")
	}
}

// A take of a created class never waits, so it adds no edge into the class: an upload that holds
// an issue's lock when it takes the room of a document it creates, and a create that holds the
// room of its new spec when it takes the rank lock, close no cycle with the board PATCH, since no
// transaction can wait for a room another one created. The same records with the room's created
// class taken off close one through the listed cycle's exempt edge.
func TestATakeOfACreatedClassClosesNoCycle(t *testing.T) {
	room := DocumentRoom.Name + createdSuffix
	records := []Record{
		took("api/artifacts.go storeArtifact", []string{OwnerIssue.Name}, room),
		took("api/issue_create.go createIssueFrom", []string{room}, IssueRank.Name),
		took("api/issue_patch.go writeIssue", []string{IssueRank.Name}, OwnerIssue.Name),
	}
	if cycles := NewGraph(records).Cycles(exemptEdges()); len(cycles) != 0 {
		t.Fatalf("takes of a created room close a cycle: %v", cycles)
	}
	for i := range records {
		for j := range records[i].Held {
			records[i].Held[j].Class = strings.TrimSuffix(records[i].Held[j].Class, createdSuffix)
		}
		for j := range records[i].Takes {
			records[i].Takes[j].Class = strings.TrimSuffix(records[i].Takes[j].Class, createdSuffix)
		}
	}
	if cycles := NewGraph(records).Cycles(exemptEdges()); len(cycles) == 0 {
		t.Fatal("the same records with the created class taken off close no cycle, so the test proves nothing")
	}
}

// A cycle that KnownCycles does not hold fails; the listed one does not.
func TestAnUnlistedCycleFails(t *testing.T) {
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

// Order gives every row one place, and the created classes of the owner rows a place each.
func TestTheOrderPlacesEveryRowOnce(t *testing.T) {
	want := map[string]bool{}
	for _, row := range Rows {
		want[row.Name] = true
	}
	for _, row := range []*Row{&OwnerIssue, &OwnerArtifact, &DocumentRoom} {
		want[row.Name+createdSuffix] = true
	}
	seen := map[string]bool{}
	for _, class := range Order {
		if seen[class] {
			t.Errorf("Order places %s twice", class)
		}
		seen[class] = true
		if !want[class] {
			t.Errorf("Order places %s, which is no row of the registry and no created class", class)
		}
	}
	for class := range want {
		if !seen[class] {
			t.Errorf("Order places no %s", class)
		}
	}
}
