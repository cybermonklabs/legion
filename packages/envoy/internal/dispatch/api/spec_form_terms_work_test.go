package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireLinearCount(t *testing.T, sizes []int, counts []uint64) {
	t.Helper()
	if counts[0] == 0 || counts[1] < counts[0] {
		t.Fatalf("the walk of %d units counted %d statements and the walk of %d counted %d, so their growth says nothing",
			sizes[0], counts[0], sizes[1], counts[1])
	}
	grows := float64(counts[1]) / float64(counts[0])
	t.Logf("%d units: %d statements; %d units: %d statements; %.2f times", sizes[0], counts[0], sizes[1], counts[1], grows)
	if grows >= levelTwoWorkGrowth {
		t.Errorf("the work grew %.2f times, from %d statements for %d units to %d for %d, want less than %d times",
			grows, counts[0], sizes[0], counts[1], sizes[1], levelTwoWorkGrowth)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheWalksOfTheListGrowInProportionToWhatTheyRead(t *testing.T) {
	t.Parallel()
	var binary string
	if !raceEnabled {
		binary = countedWalkBinary(t)
	}
	for _, row := range termListWalks() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sizes := []int{row.n, 4 * row.n}
			found := []int{row.walk(t, sizes[0])(), row.walk(t, sizes[1])()}
			if found[0] == 0 || found[1] == 0 {
				t.Fatalf("the walk found %v at %v units, so this row reads nothing", found, sizes)
			}
			if raceEnabled {
				t.Logf("the walk found %v at %v units; the race build counts no work, the plain run does", found, sizes)
				return
			}
			requireLinearCount(t, sizes, []uint64{
				countedWalk(t, binary, row.name, sizes[0], found[0]),
				countedWalk(t, binary, row.name, sizes[1], found[1]),
			})
		})
	}
}

func seedTwoDocumentLists(t *testing.T, sizes []int) (*store.Store, []string) {
	t.Helper()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentClock: clocktest.New(time.Now())})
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

// If this test fails because it is brittle, delete it.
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
	counts := make([]uint64, len(sizes))
	rootList := strings.Join(roots, ",")
	for i, n := range sizes {
		counts[i] = countedWalk(t, binary, twoDocumentsWalk, n, listed[i],
			countedWalkDBEnv+"="+db.Pool.Config().ConnString(), countedWalkRootsEnv+"="+rootList, countedWalkRootEnv+"="+roots[i+1])
	}
	requireLinearCount(t, sizes, counts)
}
