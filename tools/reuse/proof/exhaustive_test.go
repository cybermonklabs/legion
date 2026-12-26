package proof

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

var provedRule = sync.OnceValues(func() (Built, error) {
	dir, err := os.MkdirTemp("", "reuse-proof-")
	if err != nil {
		return Built{}, err
	}
	workDir, err := os.MkdirTemp("", "reuse-proof-work-")
	if err != nil {
		return Built{}, err
	}
	if err := MaterializeSources(dir); err != nil {
		return Built{}, err
	}
	return Build(context.Background(), dir, workDir)
})

func exhaustivePart(t *testing.T, index int) {
	t.Helper()
	t.Parallel()
	part, err := enum.PartOf(index, enum.Parts)
	if err != nil {
		t.Fatal(err)
	}
	building := make(chan struct{})
	go func() {
		defer close(building)
		provedRule()
	}()
	walker, err := enum.New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	seen, err := walker.Compare(part, nil, func(lines []string) ([]enum.Outcome, error) {
		<-building
		proved, err := provedRule()
		if err != nil {
			return nil, err
		}
		return NewOracle(proved).Outcomes(t.Context(), lines)
	})
	if err != nil {
		t.Fatalf("after %d of %d requests of part %d, over a walk of %d: %v",
			seen.Requests, part.Requests(), index, seen.Walked, err)
	}
	if seen.Walked != enum.Product {
		t.Errorf("part %d walked %d requests, the bound declares %d", index, seen.Walked, enum.Product)
	}
	if err := enum.CheckReasons(seen.Reasons); err != nil {
		t.Error(err)
	}
	for _, reason := range enum.RequiredReasons {
		t.Logf("reason %-44s %d", reason, seen.Reasons[reason])
	}
	t.Logf("part %d of %d: %d requests, %d distinct oracle lines, 0 disagreements",
		index, enum.Parts, seen.Requests, len(seen.Proved))
}

// TestExhaustiveShippedMatchesProvedRulePart1 and the parts behind it give every request of the
// bound to the shipped decision and to the proved rule, each part its own test so that each runs
// in a shard of its own, and fail on the first case they decide differently. Each part walks the
// whole bound, because a tier is built from the one before it, and decides the requests of its
// own partition; TestEveryPartOfTheBoundHasATest holds the parts to covering the bound, and
// TestThePartsHoldTheWholeBound holds their declared counts to its product.
func TestExhaustiveShippedMatchesProvedRulePart1(t *testing.T)  { exhaustivePart(t, 1) }
func TestExhaustiveShippedMatchesProvedRulePart2(t *testing.T)  { exhaustivePart(t, 2) }
func TestExhaustiveShippedMatchesProvedRulePart3(t *testing.T)  { exhaustivePart(t, 3) }
func TestExhaustiveShippedMatchesProvedRulePart4(t *testing.T)  { exhaustivePart(t, 4) }
func TestExhaustiveShippedMatchesProvedRulePart5(t *testing.T)  { exhaustivePart(t, 5) }
func TestExhaustiveShippedMatchesProvedRulePart6(t *testing.T)  { exhaustivePart(t, 6) }
func TestExhaustiveShippedMatchesProvedRulePart7(t *testing.T)  { exhaustivePart(t, 7) }
func TestExhaustiveShippedMatchesProvedRulePart8(t *testing.T)  { exhaustivePart(t, 8) }
func TestExhaustiveShippedMatchesProvedRulePart9(t *testing.T)  { exhaustivePart(t, 9) }
func TestExhaustiveShippedMatchesProvedRulePart10(t *testing.T) { exhaustivePart(t, 10) }
func TestExhaustiveShippedMatchesProvedRulePart11(t *testing.T) { exhaustivePart(t, 11) }
func TestExhaustiveShippedMatchesProvedRulePart12(t *testing.T) { exhaustivePart(t, 12) }

// TestThePartsHoldTheWholeBound adds up what each partition declares and holds the total to the
// declared size of the bound, so a partition that holds too few requests cannot pass unnoticed.
func TestThePartsHoldTheWholeBound(t *testing.T) {
	t.Parallel()
	held := 0
	for index := 1; index <= enum.Parts; index++ {
		part, err := enum.PartOf(index, enum.Parts)
		if err != nil {
			t.Fatal(err)
		}
		held += part.Requests()
	}
	if held != enum.Product {
		t.Errorf("the %d parts hold %d requests between them, the bound declares %d", enum.Parts, held, enum.Product)
	}
	if _, err := enum.PartOf(enum.Parts+1, enum.Parts); err == nil {
		t.Error("a part beyond the count is read as a partition of the bound")
	}
}

// TestEveryPartOfTheBoundHasATest reads this file for the test of each partition, so a part that
// is deleted or never written fails here instead of leaving its requests undecided by every test
// that runs.
func TestEveryPartOfTheBoundHasATest(t *testing.T) {
	t.Parallel()
	const name = "exhaustive_test.go"
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tested := map[int]bool{}
	for _, declared := range file.Decls {
		function, isFunction := declared.(*ast.FuncDecl)
		if !isFunction {
			continue
		}
		index, isPart := strings.CutPrefix(function.Name.Name, "TestExhaustiveShippedMatchesProvedRulePart")
		if !isPart {
			continue
		}
		at, err := strconv.Atoi(index)
		if err != nil {
			t.Errorf("%s is named for the part %q, which is no index", function.Name.Name, index)
			continue
		}
		if tested[at] {
			t.Errorf("two tests of %s run part %d", name, at)
		}
		tested[at] = true
	}
	for index := 1; index <= enum.Parts; index++ {
		if !tested[index] {
			t.Errorf("no test of %s runs part %d of the %d the bound is split into", name, index, enum.Parts)
		}
	}
	for at := range tested {
		if at < 1 || at > enum.Parts {
			t.Errorf("%s holds a test of part %d, which is no part of the %d the bound is split into", name, at, enum.Parts)
		}
	}
}
