package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These rows compare the statements executed at n and 4n, not processor time, in the packages
// countedWalkPackages names: a scan inside slices.Contains costs one comparison per element, not
// one per call. The race build still runs the same inputs and checks the answers; the plain run
// measures the work.

// packageNoise is how many statements a package may run past levelTwoWorkGrowth times its count
// at the smaller size before requireLinearCount fails it: the counts of a package a walk barely
// touches move from run to run by the work the process does beside the walk (the pool's and the
// runtime's own calls into slices, sort and bytes), which the subtraction of the run that only
// builds its input does not cancel. The most measured was 77 statements, in a package the larger
// size then ran none of; a quadratic the row exists for adds hundreds of thousands.
const packageNoise = 1000

// requireLinearCount fails t when the counted work of what, at the larger of two sizes, grows
// levelTwoWorkGrowth times or more over its work at the smaller: in total, and in each counted
// package the smaller size runs, past packageNoise. Each package is judged by itself so that a
// quadratic in one package fails however much linear work the others do: regexp holds nearly all
// of a judgment's statements, and beside it a pair loop of the API grows the total by less than
// the bound. A package the smaller size never runs is judged in the total alone. A total of none at
// the smaller size fails, since a growth from nothing says nothing and a counter that sees nothing
// of the work passes any growth, and so does a larger total below the smaller, which is a counter
// that wrapped.
func requireLinearCount(t *testing.T, what string, sizes []int, counts []countedWork) {
	t.Helper()
	small, large := counts[0].total(), counts[1].total()
	if small == 0 || large < small {
		t.Fatalf("%s of %d units counted %d statements and of %d counted %d, so their growth says nothing",
			what, sizes[0], small, sizes[1], large)
	}
	grows := float64(large) / float64(small)
	t.Logf("%s: %d units: %d statements; %d units: %d statements; %.3f times", what, sizes[0], small, sizes[1], large, grows)
	if grows >= levelTwoWorkGrowth {
		t.Errorf("the work of %s grew %.3f times, from %d statements for %d units to %d for %d, want less than %d times",
			what, grows, small, sizes[0], large, sizes[1], levelTwoWorkGrowth)
	}
	for _, pkg := range slices.Sorted(maps.Keys(counts[0])) {
		small, large := counts[0][pkg], counts[1][pkg]
		grows := float64(large) / float64(small)
		t.Logf("%s, %s: %d statements; %d statements; %.3f times", what, pkg, small, large, grows)
		if large >= levelTwoWorkGrowth*small+packageNoise {
			t.Errorf("the work of %s in %s grew %.3f times, from %d statements for %d units to %d for %d, want less than %d times (or within %d statements of it)",
				what, pkg, grows, small, sizes[0], large, sizes[1], levelTwoWorkGrowth, packageNoise)
		}
	}
}

// noRows is a queryer whose every read finds no row, so that the work of a walk that reads the
// database is its own work alone.
type noRows struct{}

func (noRows) QueryRow(context.Context, string, ...any) pgx.Row { return emptyRows{} }

func (noRows) Query(context.Context, string, ...any) (pgx.Rows, error) { return emptyRows{}, nil }

func (noRows) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

// emptyRows is the answer of a read that finds no row. It has the methods that pgx.ForEachRow and
// pgx.CollectRows call; any other one is the nil pgx.Rows it holds, which panics.
type emptyRows struct{ pgx.Rows }

func (emptyRows) Close()                        {}
func (emptyRows) Err() error                    { return nil }
func (emptyRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (emptyRows) Next() bool                    { return false }
func (emptyRows) Scan(...any) error             { return pgx.ErrNoRows }

// termListWalk is one walk of the list that reads the record in memory: its name, the n of its
// smaller size, and walk, which builds its input of n units and returns the walk, which answers
// what it found.
type termListWalk struct {
	name string
	n    int
	walk func(t *testing.T, n int) func() int
}

// termListWalks are the walks of the list that read the record in memory, row by row: the unread
// list of a judgment, which each refusal and each answer gives each version of once; the documents
// of many definitions of one term, whose join order reads the moves of their issues; the parents
// of many issues, which the next step up of the history reads; and one issue that moved many times
// inside the root, whose arrival walks back each move. Each walk answers what it found.
func termListWalks() []termListWalk {
	const root = "ACME-1"
	roots := []string{root}
	return []termListWalk{
		{"the unread list of a judgment", 1_000, func(t *testing.T, n int) func() int {
			issue, rooted := "ACME-2", root
			document := specFormDocument{
				artifact: model.Artifact{ID: "judged", Name: "spec.md", IssueKey: &issue}, version: 1,
				specScope: specScope{scope: specScopeCovered, root: &rooted},
				findings: []specFormFinding{{Document: "spec.md", ArtifactID: "judged", Version: 1,
					Finding: specform.Finding{Node: "s", Kind: specform.KindStatement, Where: "spec.md version 1", Rule: "sentences"}}},
			}
			for index := range n {
				unread := fmt.Sprintf("ACME-%d", index+3)
				document.list.Unread = append(document.list.Unread, specFormUnread{
					Document: "spec.md", ArtifactID: fmt.Sprintf("unread-%d", index), Issue: unread, Version: 1,
					Line: specform.UnreadLine("spec.md", 1, unread),
				})
			}
			result := specFormResult{documents: []specFormDocument{document}}
			// The refusal holds the line of each version (its notes); the walk that the row counts is
			// the one that gives each version once, which the refusal and each answer share.
			if body := result.refusal(specform.ActRequest).body(apicode.SpecForm.Name()); !strings.Contains(body.Error, document.list.Unread[n-1].Line) {
				t.Fatalf("the refusal of %d unread versions does not name the last: %.300s", n, body.Error)
			}
			return func() int { return len(result.summary("judged").Unread) }
		}},
		{"the documents of many definitions of one term", 1_000, func(t *testing.T, n int) func() int {
			documents := make([]approvedSpecDocument, n)
			contested := map[int][]string{}
			for index := range documents {
				documents[index] = approvedSpecDocument{
					id: fmt.Sprintf("document-%d", index), name: "spec.md", issue: fmt.Sprintf("ACME-%d", index+2),
					version: 1, terms: []specform.Term{{Name: "lease", Definition: "The hold of one session on one work unit."}},
				}
				contested[index] = []string{"lease"}
			}
			return func() int {
				joins, _, err := definitionJoins(context.Background(), noRows{}, root, roots, documents, contested)
				if err != nil {
					t.Fatal(err)
				}
				return len(joins)
			}
		}},
		{"the parents of many issues", 1_000, func(_ *testing.T, n int) func() int {
			history := parentHistory{}
			keys := make([]string, n)
			for index := range keys {
				keys[index] = fmt.Sprintf("ACME-%d", index+2)
				history[keys[index]] = []parentChange{{event: int64(index + 1), parent: fmt.Sprintf("ACME-%d", n+index+2)}}
			}
			return func() int { return len(history.above(keys)) }
		}},
		{"one issue that moved many times inside the root", 4_000, func(_ *testing.T, n int) func() int {
			// ACME-2 stands outside the root; ACME-4 and ACME-5 stand under it. ACME-3 was made under
			// ACME-2, came under the root at event 11, and then moved between ACME-4 and ACME-5.
			history := parentHistory{
				"ACME-4": {{event: 1, parent: root}},
				"ACME-5": {{event: 2, parent: root}},
				"ACME-3": {{event: 10, parent: "ACME-2"}, {event: 11, parent: "ACME-4"}},
			}
			for index := range n {
				parent := map[bool]string{true: "ACME-5", false: "ACME-4"}[index%2 == 0]
				history["ACME-3"] = append(history["ACME-3"], parentChange{event: int64(index + 12), parent: parent})
			}
			return func() int {
				if event, arrived := history.arrival("ACME-3", root, roots); arrived {
					return int(event)
				}
				return 0
			}
		}},
	}
}

// Each walk of the list that reads the record in memory (termListWalks), at its n and at 4n, does
// work in proportion to what it reads. A row whose walk finds nothing at either size reads
// nothing, so it fails.
func TestTheWalksOfTheListGrowInProportionToWhatTheyRead(t *testing.T) {
	t.Parallel()
	var binary string
	if !raceEnabled {
		binary = countedWalkBinary(t)
	}
	for _, row := range termListWalks() {
		t.Run(row.name, func(t *testing.T) {
			sizes := []int{row.n, 4 * row.n}
			found := []int{row.walk(t, sizes[0])(), row.walk(t, sizes[1])()}
			if found[0] == 0 || found[1] == 0 {
				t.Fatalf("the walk found %v at %v units, so this row reads nothing", found, sizes)
			}
			if raceEnabled {
				t.Logf("the walk found %v at %v units; the race build counts no work, the plain run does", found, sizes)
				return
			}
			requireLinearCount(t, "the walk "+row.name, sizes, []countedWork{
				countedWalk(t, binary, row.name, sizes[0], found[0]),
				countedWalk(t, binary, row.name, sizes[1], found[1]),
			})
		})
	}
}

// seedTwoDocumentLists creates a root per input size and approves both documents
// through the real server. Counted children read this test's private database;
// migrations, uploads, settlement and approval are not part of the list read.
func seedTwoDocumentLists(t *testing.T, sizes []int) (*store.Store, []string) {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	roots := []string{tree.root}
	for _, size := range sizes {
		root := createFormIssue(t, tree.handler, "", fmt.Sprintf("A root of %d terms", size), "# The Spec\n\nThe design of the written account.\n")
		roots = append(roots, root.Key)
		var spec strings.Builder
		spec.WriteString("# Spec\n\n## Terms\n\n")
		for term := range size {
			fmt.Fprintf(&spec, "- **term %d**: Dispatch keeps record %d.\n", term+1, term+1)
		}
		for _, name := range []string{"first", "second"} {
			document := createFormIssue(t, tree.handler, root.Key, fmt.Sprintf("The %s document of %d terms", name, size), spec.String())
			awaitSettled(t, tree.database, document.PrimaryArtifactID)
			approveFormDocument(t, tree.handler, document.PrimaryArtifactID)
		}
	}
	return tree.database, roots
}

func readTwoDocumentList(t *testing.T, db *store.Store, roots []string, root string) int {
	t.Helper()
	form := SpecForm{roots: roots}
	approved, err := form.approvedSpecTexts(t.Context(), db.Pool, root)
	if err != nil {
		t.Fatal(err)
	}
	return len(approved.definitions)
}

// The list of a root that two documents make, each defining the same terms, is made in work in
// proportion to its terms: the read of the approved documents, the definitions of each term, the
// order in which each definition joined the list (definitionJoins) and the join order of the
// definitions of each term (orderDefinitions), each read of a root of its own.
// The parse of each document is specform's, whose own table counts it.
func TestTheListOfTwoDocumentsThatDefineTheSameTermsIsMadeInWorkInProportionToItsTerms(t *testing.T) {
	t.Parallel()
	sizes := []int{250, 4 * 250}
	db, roots := seedTwoDocumentLists(t, sizes)
	listed := []int{readTwoDocumentList(t, db, roots, roots[1]), readTwoDocumentList(t, db, roots, roots[2])}
	if listed[0] != sizes[0] || listed[1] != sizes[1] {
		t.Fatalf("the lists hold %v terms, want %v", listed, sizes)
	}
	if raceEnabled {
		t.Logf("the lists hold %v terms; the race build counts no work, the plain run does", listed)
		return
	}
	binary := countedWalkBinary(t)
	counts := make([]countedWork, len(sizes))
	rootList := strings.Join(roots, ",")
	for i, n := range sizes {
		counts[i] = countedWalk(t, binary, twoDocumentsWalk, n, listed[i],
			countedWalkDBEnv+"="+db.Pool.Config().ConnString(), countedWalkRootsEnv+"="+rootList, countedWalkRootEnv+"="+roots[i+1])
	}
	requireLinearCount(t, "the read of the list of two documents", sizes, counts)
}
