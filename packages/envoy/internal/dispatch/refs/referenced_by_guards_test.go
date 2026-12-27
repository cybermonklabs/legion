package refs

import (
	"context"
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type reservedStandingSeed struct {
	database *store.Store
	rows     []reservedStandingRow
}

type reservedStandingRow struct {
	row      referencedByArmRow
	reserved bool
}

func newReservedStandingSeed(t *testing.T) reservedStandingSeed {
	t.Helper()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	var rows []reservedStandingRow
	for at, node := range []struct {
		kind, id string
		reserved bool
	}{
		{graphstore.KindLens, "99999999-9999-4999-8999-999999999901", false},
		{graphstore.KindConstraint, "99999999-9999-4999-8999-999999999902", false},
		{graphstore.KindLens, "99999999-9999-4999-8999-999999999903", true},
		{graphstore.KindConstraint, "99999999-9999-4999-8999-999999999904", true},
	} {
		seed.storeNode(node.kind, node.id, "ACME", seed.at(1+at))
		if node.reserved {
			reserveForAuthor(t, seed.tx, node.kind, node.id)
		}
		seed.storeTuple(node.kind, node.id, graphstore.TuplePartOf, graphstore.KindIssue, "ACME-1", seed.at(1+at))
		rows = append(rows, reservedStandingRow{referencedByArmRow{graphstore.TuplePartOf, node.kind, node.id}, node.reserved})
	}
	seed.commit()
	return reservedStandingSeed{database: database, rows: rows}
}

var reservedStandingReaders = []struct {
	name   string
	reader referencedByReader
	author bool
}{
	{"alice, their author", referencedByAlice, true},
	{"bob, another full member of ACME", referencedByBob, false},
}

// A lens and a constraint of the public project's issue ACME-1, each standing on that issue by its
// part_of row, that their author alice reserved are no rows of ACME-1's pages, on either surface,
// for bob, another full member of the project, while alice's pages hold both part_of rows; a lens
// and a constraint of ACME-1 that nobody reserved are on both readers' pages.
// TestReferencedByCountLeavesOutALensAndAConstraintTheirAuthorReserved holds the count alike.
func TestReferencedByPagesLeaveOutALensAndAConstraintTheirAuthorReserved(t *testing.T) {
	t.Parallel()
	seed := newReservedStandingSeed(t)
	ctx := context.Background()
	for _, surface := range referencedBySurfaces {
		for _, read := range reservedStandingReaders {
			t.Run(string(surface)+"/"+read.name, func(t *testing.T) {
				joined, _ := joinPages(t, ctx, seed.database.Pool, read.reader.actor(), referencedByQueryFor("ACME-1", surface, read.reader), 20)
				got := map[referencedByArmRow]bool{}
				for _, edge := range joined {
					got[rowOf(edge)] = true
				}
				want := map[referencedByArmRow]bool{}
				for _, one := range seed.rows {
					if one.reserved && got[one.row] != read.author {
						t.Errorf("the pages %s joins hold the %s row of the %s %s that alice reserved: %t; want %t",
							read.name, one.row.kind, one.row.nodeKind, one.row.nodeID, got[one.row], read.author)
					}
					if read.author || !one.reserved {
						want[one.row] = true
					}
				}
				if len(joined) != len(want) || !maps.Equal(got, want) {
					t.Errorf("the pages %s joins hold %s; want the rows %v", read.name, edgeNames(joined), want)
				}
			})
		}
	}
}

// The count of ACME-1's list counts, on either surface, the part_of rows of the lens and of the
// constraint of ACME-1 that their author alice reserved for alice and not for bob, another full
// member of the public project, beside the part_of rows of the lens and of the constraint of ACME-1
// that nobody reserved, which it counts for both
// (TestReferencedByPagesLeaveOutALensAndAConstraintTheirAuthorReserved).
func TestReferencedByCountLeavesOutALensAndAConstraintTheirAuthorReserved(t *testing.T) {
	t.Parallel()
	seed := newReservedStandingSeed(t)
	ctx := context.Background()
	for _, surface := range referencedBySurfaces {
		for _, read := range reservedStandingReaders {
			count, err := ReferencedByCount(ctx, seed.database.Pool, read.reader.actor(), referencedByQueryFor("ACME-1", surface, read.reader))
			if err != nil {
				t.Fatalf("count the %s list for %s: %v", surface, read.name, err)
			}
			want := 0
			for _, one := range seed.rows {
				if read.author || !one.reserved {
					want++
				}
			}
			if count != want {
				t.Errorf("the %s list counts %d rows for %s; want %d", surface, count, read.name, want)
			}
		}
	}
}

// A lens of ACME-2 stands on a check result that PRIV-1, an issue of the private project PRIV,
// recorded against a check of ACME-2, and a risk and a finding stand below that lens. The node read
// and the batched node read of the risk and of the finding place each under the lens for both
// readers, and name ACME-2, reached through that result, only for alice, who reads both of its
// issues: bob, who may not read PRIV, gets no issue. TestALensOnACheckResultNamesItForAReaderOfBothItsIssues
// holds the lens itself alike.
func TestARiskAndAFindingBelowALensOnACheckResultNameItsIssueForAReaderOfBothItsIssuesAlone(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	for _, issue := range []string{"ACME-2", "PRIV-1"} {
		s.issue(issue, nil, s.at(0))
	}
	checks, _ := s.document("ACME-2", "checks-md", s.at(1))
	result := scanFixture(t, s.tx, "record on PRIV-1 a result of a check of ACME-2", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
		values ('PRIV-1', 'ACME-2', $1::uuid, 'c1', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}', $2) returning id::text`,
		checks, s.at(2))
	const lens, risk = "99999999-9999-4999-8999-999999999911", "99999999-9999-4999-8999-999999999912"
	finding := graphstore.FindingID(lens, "f1")
	s.storeNode(graphstore.KindLens, lens, "ACME", s.at(3))
	s.storeTuple(graphstore.KindLens, lens, graphstore.TuplePartOf, ResultNodeKind, result, s.at(3))
	for at, below := range []struct{ kind, id string }{{graphstore.KindRisk, risk}, {StoredKindOf(graphstore.KindLensBlock), finding}} {
		s.storeNode(below.kind, below.id, "ACME", s.at(4+at))
		s.storeTuple(below.kind, below.id, graphstore.TuplePartOf, graphstore.KindLens, lens, s.at(4+at))
	}
	s.commit()
	issueOf := func(node model.GraphNode) string {
		if node.IssueKey == nil {
			return "none"
		}
		return *node.IssueKey
	}
	for _, read := range []struct {
		reader referencedByReader
		issue  string
	}{{referencedByAlice, "ACME-2"}, {referencedByBob, "none"}} {
		for _, target := range []Target{{Kind: graphstore.KindRisk, ID: risk}, {Kind: graphstore.KindLensBlock, ID: finding}} {
			t.Run(read.reader.name+"/"+target.Kind, func(t *testing.T) {
				node, found, err := Node(ctx, database.Pool, read.reader.actor(), target.Kind, target.ID, true)
				if err != nil || !found {
					t.Fatalf("read the %s: found %t, error %v", target.Kind, found, err)
				}
				batch, err := Nodes(ctx, database.Pool, read.reader.actor(), []Target{target})
				if err != nil {
					t.Fatalf("read the batched %s: %v", target.Kind, err)
				}
				batched, found := batch[target]
				if !found {
					t.Fatalf("the batch omits the %s %s", target.Kind, target.ID)
				}
				for what, got := range map[string]model.GraphNode{"the node read": node, "the batched node read": batched} {
					if got.Parent == nil || got.Parent.Kind != graphstore.KindLens || got.Parent.ID != lens {
						t.Errorf("%s places the %s under %+v; want the lens %s", what, target.Kind, got.Parent, lens)
					}
					if issue := issueOf(got); issue != read.issue {
						t.Errorf("%s gives the %s the issue %s; want %s", what, target.Kind, issue, read.issue)
					}
				}
			})
		}
	}
}
