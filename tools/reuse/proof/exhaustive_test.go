package proof

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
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

const partPrefix = "TestExhaustiveShippedMatchesProvedRulePart"

func partNamed(name string) (int, error) {
	index, isPart := strings.CutPrefix(name, partPrefix)
	if !isPart {
		return 0, fmt.Errorf("the test %s runs a part of the bound, and its name does not begin %s", name, partPrefix)
	}
	at, err := strconv.Atoi(index)
	if err != nil {
		return 0, fmt.Errorf("the test %s is named for the part %q, which is no index", name, index)
	}
	if strconv.Itoa(at) != index {
		return 0, fmt.Errorf("the test %s is named for the part %q, which is not how part %d prints", name, index, at)
	}
	return at, nil
}

func exhaustivePart(t *testing.T) {
	t.Helper()
	t.Parallel()
	index, err := partNamed(t.Name())
	if err != nil {
		t.Fatal(err)
	}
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
	for _, class := range slices.Sorted(maps.Keys(seen.Classes)) {
		t.Logf("lines of the class %-31s %d", class, seen.Classes[class])
	}
	t.Logf("part %d of %d: %d requests, %d distinct oracle lines, 0 disagreements",
		index, enum.Parts, seen.Requests, len(seen.Proved))
}

// TestExhaustiveShippedMatchesProvedRulePart1 and the parts behind it give every request of the
// bound to the shipped decision and to the proved rule, each part its own test so that each runs
// in a shard of its own, and fail on the first case they decide differently. Each part walks the
// whole bound, because a tier is built from the one before it, and decides the requests of its
// own partition, which exhaustivePart reads from the test's own name. TestEveryPartOfTheBoundHasATest
// holds the names to covering the bound and each test's body to that one call, and
// TestThePartsHoldTheWholeBound holds the declared counts of the parts to the product of the bound.
func TestExhaustiveShippedMatchesProvedRulePart1(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart2(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart3(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart4(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart5(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart6(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart7(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart8(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart9(t *testing.T)  { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart10(t *testing.T) { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart11(t *testing.T) { exhaustivePart(t) }
func TestExhaustiveShippedMatchesProvedRulePart12(t *testing.T) { exhaustivePart(t) }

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
// that runs. A test runs the part its name gives, so this check over the names is a check over
// the parts that run: each test of a part is a plain function, since go test runs no method, named
// for its part exactly as the part's number prints, holding one statement, the call exhaustivePart
// with its own testing.T; no two tests run one part, and no other function calls exhaustivePart.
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
		if function.Recv != nil {
			if strings.HasPrefix(function.Name.Name, partPrefix) || callsThePart(function) {
				t.Errorf("%s is a method, which go test never runs, so the part it is named for runs in no test", function.Name.Name)
			}
			continue
		}
		at, err := partNamed(function.Name.Name)
		if err != nil {
			if callsThePart(function) {
				t.Errorf("%s calls exhaustivePart: %v", function.Name.Name, err)
			}
			continue
		}
		if !bodyIsThePartCall(function) {
			t.Errorf("the body of %s is not the one call exhaustivePart(t), so the part it runs is not the part it is named for", function.Name.Name)
			continue
		}
		if tested[at] {
			t.Errorf("%s runs part %d, which another test of %s runs already", function.Name.Name, at, name)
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

func callsThePart(function *ast.FuncDecl) bool {
	called := false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		if callee, isName := call.Fun.(*ast.Ident); isName && callee.Name == "exhaustivePart" {
			called = true
		}
		return true
	})
	return called
}

func bodyIsThePartCall(function *ast.FuncDecl) bool {
	params := function.Type.Params.List
	if function.Body == nil || len(function.Body.List) != 1 || len(params) != 1 || len(params[0].Names) != 1 {
		return false
	}
	statement, isExpression := function.Body.List[0].(*ast.ExprStmt)
	if !isExpression {
		return false
	}
	call, isCall := statement.X.(*ast.CallExpr)
	if !isCall || len(call.Args) != 1 {
		return false
	}
	callee, isName := call.Fun.(*ast.Ident)
	given, isGivenName := call.Args[0].(*ast.Ident)
	return isName && callee.Name == "exhaustivePart" && isGivenName && given.Name == params[0].Names[0].Name
}
