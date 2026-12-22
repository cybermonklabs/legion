package api

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Only the named keyword-clause changes may differ from the frozen statements.
func TestTheSplitHoldsTheHeadsKeywordLegsToMains(t *testing.T) {
	t.Parallel()
	if _, err := searchSplitStatements(); err != nil {
		t.Fatal(err)
	}
}

// searchSplitFixtures are the captured plans (testdata/search_split, its README.md says how each
// was captured): the medium word's plan of each of the head's statements, the keyword statement
// built with rank-free legs, and main's three meaning statements, whose document arm reads
// artifact_versions.
var searchSplitFixtures = []struct {
	file          string
	meaning, main bool
}{
	{"keyword.json", false, false},
	{"keyword_rank_free.json", false, false},
	{"meaning_every.json", true, false},
	{"meaning_scoped.json", true, false},
	{"meaning_joined.json", true, false},
	{"main_meaning_every.json", true, true},
	{"main_meaning_scoped.json", true, true},
	{"main_meaning_joined.json", true, true},
}

// readSearchSplitFixture reads one captured plan and finds its arms.
func readSearchSplitFixture(t *testing.T, name string) searchSplitPlan {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "search_split", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	plan, err := searchSplitPlanOf(raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return plan
}

// The split finds every arm of each captured plan, and its parts sum to the plan's total with no
// block in two parts or in none (searchSplitPlan.parts). Each meaning arm is the arm of its kind:
// main's meaning document arm reads artifact_versions for its date, and the head's reads none.
func TestTheSearchSplitFindsEveryArmOfACapturedPlan(t *testing.T) {
	t.Parallel()
	for _, fixture := range searchSplitFixtures {
		t.Run(fixture.file, func(t *testing.T) {
			t.Parallel()
			plan := readSearchSplitFixture(t, fixture.file)
			parts, err := plan.parts(fixture.meaning)
			if err != nil {
				t.Fatal(err)
			}
			if sum := parts.keyword.plus(parts.meaningSum).plus(parts.page).plus(parts.q); sum != parts.total {
				t.Errorf("keyword arms %s + meaning arms %s + page %s + CTE q %s = %s; the total is %s",
					parts.keyword, parts.meaningSum, parts.page, parts.q, sum, parts.total)
			}
			if parts.keyword.reads() == 0 {
				t.Errorf("the keyword arms read no block of the medium word's matches")
			}
			if !fixture.meaning {
				return
			}
			for _, kind := range searchSplitKinds {
				if parts.meaning[kind].reads() == 0 {
					t.Errorf("the meaning %s arm reads no block", kind)
				}
			}
			if reads := plan.armReads(searchSplitMeaning, "document", "artifact_versions"); reads != fixture.main {
				t.Errorf("the meaning document arm reads artifact_versions: %t; want %t", reads, fixture.main)
			}
		})
	}
}

// The ranking is the keyword arms' blocks less those of the same run of the statement built with
// rank-free legs, which reads the same matches with the same node types and no vector for a rank,
// and the reads of the matches are the rank-free run's keyword arms. The fixtures are that pair:
// each ranked keyword arm writes ts_rank_cd as its rank and each rank-free one the constant, and
// ts_rank_cd reads blocks the constant does not. A rank-free run whose keyword arms read their
// matches through another node fails the split.
func TestTheRankingIsTheKeywordArmsLessTheRankFreeArms(t *testing.T) {
	t.Parallel()
	ranked, rankFree := readSearchSplitFixture(t, "keyword.json"), readSearchSplitFixture(t, "keyword_rank_free.json")
	for _, pair := range []struct {
		run          string
		plan         searchSplitPlan
		rank, absent string
	}{{"ranked", ranked, "ts_rank_cd(", "'0'::real"}, {"rank-free", rankFree, "'0'::real", "ts_rank_cd("}} {
		for _, arm := range pair.plan.arms {
			output := strings.Join(pair.plan.nodes[arm.node].Output, ", ")
			if !strings.Contains(output, pair.rank) || strings.Contains(output, pair.absent) {
				t.Errorf("the %s run's keyword %s arm outputs %s; want its rank written %s", pair.run, arm.kind, output, pair.rank)
			}
		}
	}

	split, err := searchSplitOf(ranked, rankFree, false)
	if err != nil {
		t.Fatal(err)
	}
	rankedParts, err := ranked.parts(false)
	if err != nil {
		t.Fatal(err)
	}
	freeParts, err := rankFree.parts(false)
	if err != nil {
		t.Fatal(err)
	}
	if want := rankedParts.keyword.minus(freeParts.keyword); split.ranking != want {
		t.Errorf("the ranking is %s; want the ranked keyword arms' %s less the rank-free ones' %s, %s",
			split.ranking, rankedParts.keyword, freeParts.keyword, want)
	}
	if split.matchReads != freeParts.keyword {
		t.Errorf("the match reads are %s; want the rank-free keyword arms' %s", split.matchReads, freeParts.keyword)
	}
	if split.ranking.reads() <= 0 {
		t.Errorf("the ranking reads %s: ts_rank_cd read no block the constant rank did not", split.ranking)
	}
	if sum := split.ranking.plus(split.matchReads).plus(split.page).plus(split.q); sum != split.total {
		t.Errorf("ranking %s + match reads %s + page %s + CTE q %s = %s; the total is %s",
			split.ranking, split.matchReads, split.page, split.q, sum, split.total)
	}

	changed := rankFree
	changed.nodes = slices.Clone(rankFree.nodes)
	firstArm := changed.arms[0].node
	scan := slices.IndexFunc(changed.nodes[firstArm:changed.subtreeEnd(firstArm)], func(node searchSplitNode) bool {
		return node.Type == "Bitmap Heap Scan"
	})
	if scan < 0 {
		t.Fatal("the rank-free run's first keyword arm reads its matches through no Bitmap Heap Scan")
	}
	changed.nodes[firstArm+scan].Type = "Seq Scan"
	if _, err := searchSplitOf(ranked, changed, false); err == nil {
		t.Error("a rank-free run whose first keyword arm reads its matches by a Seq Scan split without failing")
	}
}
