package docs

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/countedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	blockPathProbeEnv = "DOCS_BLOCK_PATH_COUNTED_CALL"
	blockPathSmallEnv = "DOCS_BLOCK_PATH_VISIT_SMALL_FIXTURE"
	blockPathProbeRan = "counted block path: "
	// blockPathBinaryEnv names, under Bazel, the runfiles path of the counted test binary the
	// target declares: :docs_counted_test_binary in its data and its $(rlocationpath) here.
	blockPathBinaryEnv = "DOCS_COUNTED_TEST_BINARY"
)

// blockPathCountedPackages are the packages whose blocks the counted binary counts and whose
// sources findBlockPathVisitSites reads: docs_counted_test_binary's coverpkg in BUILD.bazel names
// the same, and profileVisits refuses a profile that counts any other set.
var blockPathCountedPackages = []string{"github.com/sjawhar/envoy/internal/dispatch/docs", "github.com/sjawhar/envoy/internal/dispatch/pmdoc"}

func TestBlockPathVisitsInProportionToItsPath(t *testing.T) {
	// Not parallel: runs a separate coverage binary for the resident document.
	if os.Getenv(blockPathProbeEnv) != "" {
		t.Fatal("a counted child must not start another counted binary")
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Skip(storetest.DatabaseURLEnv + " is not set")
	}

	// Subtract a child that stops just before the call. The counted child makes the weak load
	// rendering and settlement deterministic before the two paths split.
	dir := t.TempDir()
	// The module's directory, from this package's: under go test the checkout's, and under Bazel
	// the runfiles', which hold the sources of the counted packages (pmdoc's go_files and this
	// package's files). The visit-site parser reads the sources the counted binary was built from.
	module := filepath.Join("..", "..", "..")
	binary := blockPathBinary(t, module, dir)
	sites := findBlockPathVisitSites(t, module)

	if !t.Run("full scan control", func(t *testing.T) {
		visits, count := measureBlockPathCall(t, dir, binary, sites, "scan", false)
		t.Logf("full scan: %d visits for %d nodes", visits, count.nodes)
		if visits < int64(count.nodes) || count.nodes == 0 {
			t.Fatalf("full scan visited %d counted nodes, want at least the document's %d nodes", visits, count.nodes)
		}
	}) {
		return
	}
	for _, moved := range []bool{false, true} {
		version := "original"
		if moved {
			version = "after inserting before the target"
		}
		for _, shape := range []string{"top-level block", "table cell"} {
			t.Run(version+"/"+shape, func(t *testing.T) {
				visits, count := measureBlockPathCall(t, dir, binary, sites, shape, moved)
				t.Logf("BlockPath: %d visits, path length %d, %d bytes allocated", visits, count.pathLen, count.allocated)
				if limit := int64(10 * count.pathLen); visits > limit {
					t.Errorf("BlockPath visited %d nodes for a path of length %d, want at most %d visits", visits, count.pathLen, limit)
				}
				if count.allocated > 64<<10 {
					t.Errorf("BlockPath allocated %d bytes, want at most 65536", count.allocated)
				}
			})
		}
	}
}

// blockPathBinary is this package's tests with coverage counters in blockPathCountedPackages,
// -covermode=atomic: under Bazel the binary the target declares (blockPathBinaryEnv), which a build
// action made (bazel/go/cover_test_binary.bzl), and under go test one built here, into dir, from
// the module's directory. Atomic is the only coverage mode that allows -race, which GOFLAGS can
// pass to that build.
func blockPathBinary(t *testing.T, module, dir string) string {
	t.Helper()
	if binary, declared, err := countedtest.Declared(blockPathBinaryEnv); declared {
		if err != nil {
			t.Fatal(err)
		}
		return binary
	}
	binary := filepath.Join(dir, "counted.test")
	build := exec.CommandContext(testwait.Context(t), "go", "test", "-c", "-o", binary,
		"-covermode=atomic", "-coverpkg="+strings.Join(blockPathCountedPackages, ","), "./internal/dispatch/docs")
	build.Dir = module
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build counted docs tests: %v\n%s", err, out)
	}
	return binary
}

type blockPathCallCount struct {
	pathLen, nodes int
	allocated      uint64
}

// measureBlockPathCall subtracts the tree visits shared by setup and teardown in two children.
func measureBlockPathCall(t *testing.T, dir, binary string, sites blockPathVisitSites, shape string, moved bool) (int64, blockPathCallCount) {
	t.Helper()
	before, baseline := runCountedBlockPathChild(t, dir, binary, sites, shape, moved, false)
	after, called := runCountedBlockPathChild(t, dir, binary, sites, shape, moved, true)
	if baseline.nodes != called.nodes || baseline.pathLen != called.pathLen {
		t.Fatalf("the two counted children prepared different documents or paths: %+v vs %+v", baseline, called)
	}
	if after < before {
		t.Fatalf("the counted child that made the call inspected %d nodes; setup alone inspected %d", after, before)
	}
	return after - before, called
}

// runCountedBlockPathChild records coverage for one side of measureBlockPathCall.
func runCountedBlockPathChild(t *testing.T, dir, binary string, sites blockPathVisitSites, shape string, moved, call bool) (int64, blockPathCallCount) {
	t.Helper()
	profile, err := os.CreateTemp(dir, "profile-*.out")
	if err != nil {
		t.Fatal(err)
	}
	if err := profile.Close(); err != nil {
		t.Fatal(err)
	}
	arg := fmt.Sprintf("%s|%t|%t", shape, moved, call)
	timeout := "0"
	if deadline, ok := t.Deadline(); ok {
		timeout = time.Until(deadline).String()
	}
	child := exec.CommandContext(testwait.Context(t), binary, "-test.run=^TestBlockPathCountedChild$", "-test.count=1", "-test.v",
		"-test.coverprofile="+profile.Name(), "-test.timeout="+timeout)
	// Inherit the same database URL and run no other tests alongside the measured call.
	child.Env = append(os.Environ(), blockPathProbeEnv+"="+arg, "GOMAXPROCS=1")
	out, err := child.CombinedOutput()
	_, result, ran := strings.Cut(string(out), blockPathProbeRan)
	if err != nil || !ran {
		t.Fatalf("counted child %q did not finish its probe (%v):\n%s", arg, err, out)
	}
	var count blockPathCallCount
	if _, err := fmt.Sscanf(result, "%d %d %d", &count.pathLen, &count.nodes, &count.allocated); err != nil {
		t.Fatalf("read counted child %q result: %v\n%s", arg, err, out)
	}
	return sites.profileVisits(t, profile.Name()), count
}

// TestBlockPathCountedChild prepares the same fixture with and without the measured call.
func TestBlockPathCountedChild(t *testing.T) {
	// Not parallel: measures process-wide allocations with runtime.ReadMemStats.
	arg := os.Getenv(blockPathProbeEnv)
	if arg == "" {
		t.Skip("the child process that counts BlockPath visits")
	}
	parts := strings.Split(arg, "|")
	if len(parts) != 3 {
		t.Fatalf("invalid counted call %q", arg)
	}
	shape := parts[0]
	moved, err := strconv.ParseBool(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	call, err := strconv.ParseBool(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	var markdown string
	if os.Getenv(blockPathSmallEnv) == "1" {
		markdown = proseFixture100KiB(t) // Exercise the counted child on the smaller fixture when the variable is set.
	} else {
		markdown = proseFixture1MiB(t)
	}
	if shape == "scan" {
		countBlockPathFullScan(t, markdown, call)
		return
	}
	ctx := testwait.Context(t)
	service, id := newResidentReadService(t, markdown)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	// Collect the room's weak load rendering now, not at an arbitrary point during setup:
	// otherwise one child can reuse it and the other can render the whole document.
	runtime.GC()
	// Pay the seed's settlement here in both children, not in a shutdown worker.
	settleCurrentGeneration(t, service, id)
	peer.sync()
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatal(err)
	}
	var target *pmdoc.Node
	switch shape {
	case "top-level block":
		target = tree.Children[len(tree.Children)-1]
	case "table cell":
		for i := len(tree.Children) - 1; i >= 0; i-- {
			table := tree.Children[i]
			if table.Type == "table" {
				row := table.Children[len(table.Children)-1]
				target = row.Children[len(row.Children)-1]
				break
			}
		}
	default:
		t.Fatalf("unknown path target %q", shape)
	}
	if target == nil {
		t.Fatal("the fixture has no target block")
	}
	blockID := target.ID()
	if blockID == "" {
		t.Fatal("the fixture's target has no block ID")
	}
	original, err := pmdoc.BlockPathOf(tree, blockID)
	if err != nil {
		t.Fatal(err)
	}
	if original.Path[0].Index < len(tree.Children)-5 || (shape == "table cell") != (original.Table != nil) {
		t.Fatalf("expected a late %s; path = %+v", shape, original)
	}
	if _, err := service.Blocks(ctx, id); err != nil {
		t.Fatalf("prime the original room version through Blocks: %v", err)
	}
	want := original
	if moved {
		peer.send(func(tx *crdt.Transaction) {
			block := crdt.NewYXmlElement("paragraph")
			block.SetAttribute(tx, pmdoc.BlockIDAttr, "block-path-inserted")
			peer.fragment.InsertElement(tx, 0, block)
		})
		settleCurrentGeneration(t, service, id)
		peer.sync()
		tree, err = treeOf(peer.doc)
		if err != nil {
			t.Fatal(err)
		}
		want, err = pmdoc.BlockPathOf(tree, blockID)
		if err != nil {
			t.Fatal(err)
		}
		if want.Path[0].Index != original.Path[0].Index+1 {
			t.Fatalf("target moved from top-level index %d to %d, want one place later", original.Path[0].Index, want.Path[0].Index)
		}
		if _, err := service.Blocks(ctx, id); err != nil {
			t.Fatalf("prime the edited room version through Blocks: %v", err)
		}
	}
	if service.srv.GetDoc(id) != room {
		t.Fatal("the peer's room is no longer resident")
	}
	if pending, err := settlementPending(ctx, service.store.Pool, id); err != nil || pending {
		t.Fatalf("the measured room still owes a settlement: %t (%v)", pending, err)
	}
	var allocated uint64
	if call {
		var before, after runtime.MemStats
		var got model.BlockPath
		runtime.ReadMemStats(&before)
		got, err = service.BlockPath(ctx, id, blockID)
		runtime.ReadMemStats(&after)
		allocated = after.TotalAlloc - before.TotalAlloc
		if err != nil || !reflect.DeepEqual(got, modelBlockPath(want)) {
			t.Fatalf("BlockPath: got %+v (%v), want %+v", got, err, want)
		}
	}
	t.Logf("%s%d %d %d", blockPathProbeRan, len(want.Path), blockPathTreeNodes(tree), allocated)
}

// countBlockPathFullScan is the unchanged control: a whole tree scan without a service.
func countBlockPathFullScan(t *testing.T, markdown string, call bool) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if call {
		// A missing block ID forces BlockPathOf to inspect the whole fixture.
		if _, err := pmdoc.BlockPathOf(tree, "not-a-block-id-in-this-fixture"); !errors.Is(err, pmdoc.ErrTargetNotFound) {
			t.Fatalf("full scan: got %v, want ErrTargetNotFound", err)
		}
	}
	t.Logf("%s0 %d 0", blockPathProbeRan, blockPathTreeNodes(tree))
}

func blockPathTreeNodes(tree *pmdoc.Node) int {
	var nodes int
	pmdoc.Walk(tree, func(*pmdoc.Node) bool { nodes++; return true })
	return nodes
}

// A visit is one execution of a coverage block at a tree-node function's entry or at the
// body of a loop over children. Parse the source in the counted build, not a list of current
// function names: a new walker is counted by the same rule as every walker before it.
type blockPathVisitSites map[string]map[[2]int]bool

func findBlockPathVisitSites(t *testing.T, module string) blockPathVisitSites {
	t.Helper()
	sites := make(blockPathVisitSites)
	for _, pkg := range []string{"internal/dispatch/pmdoc", "internal/dispatch/docs"} {
		files, err := filepath.Glob(filepath.Join(module, pkg, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("find %s sources: %v", pkg, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			positions := token.NewFileSet()
			source, err := parser.ParseFile(positions, file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			starts := make(map[[2]int]bool)
			mark := func(body *ast.BlockStmt) {
				if body == nil {
					return
				}
				// cmd/cover reports the first executable token, not the opening brace.
				start := body.Lbrace + 1 // The position it uses for an empty block.
				if len(body.List) > 0 {
					start = body.List[0].Pos()
				}
				pos := positions.PositionFor(start, false)
				starts[[2]int{pos.Line, pos.Column}] = true
			}
			ast.Inspect(source, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.FuncDecl:
					if nodeParameters(node.Recv) || nodeParameters(node.Type.Params) {
						mark(node.Body)
					}
				case *ast.FuncLit:
					if nodeParameters(node.Type.Params) {
						mark(node.Body)
					}
				case *ast.RangeStmt:
					if childrenExpression(node.X, 0) {
						mark(node.Body)
					}
				case *ast.ForStmt:
					// An indexed walk or a first-child/next-sibling walk need not use range.
					for _, part := range []ast.Node{node.Init, node.Cond, node.Post} {
						if part == nil {
							continue
						}
						ast.Inspect(part, func(header ast.Node) bool {
							if expr, ok := header.(ast.Expr); ok && childrenExpression(expr, 0) {
								mark(node.Body)
							}
							return true
						})
					}
				}
				return true
			})
			sites["github.com/sjawhar/envoy/"+pkg+"/"+filepath.Base(file)] = starts
		}
	}
	return sites
}

func treeNodeType(expr ast.Expr) bool {
	switch node := expr.(type) {
	case *ast.StarExpr:
		return treeNodeType(node.X)
	case *ast.SelectorExpr:
		return treeNodeType(node.Sel)
	case *ast.Ident:
		switch node.Name {
		case "Node", "ValidDocument", "YXmlElement", "YXmlText", "YXmlFragment", "XMLNode", "xmlNode":
			return true
		}
	}
	return false
}

func nodeParameters(fields *ast.FieldList) bool {
	if fields != nil {
		for _, field := range fields.List {
			if treeNodeType(field.Type) {
				return true
			}
		}
	}
	return false
}

// Recognize child access, slices of nodes passed to a walker, and local aliases such as
// children := node.Children. Bound alias resolution so cyclical declarations cannot loop.
func childrenExpression(expr ast.Expr, depth int) bool {
	if depth == 8 {
		return false
	}
	switch expr := expr.(type) {
	case *ast.SelectorExpr:
		switch expr.Sel.Name {
		case "Children", "XMLChildren", "Content", "ChildCount", "FirstChild", "LastChild", "NextSibling", "PreviousSibling":
			return true
		}
	case *ast.CallExpr:
		return childrenExpression(expr.Fun, depth+1)
	case *ast.SliceExpr:
		return childrenExpression(expr.X, depth+1)
	case *ast.StarExpr:
		return childrenExpression(expr.X, depth+1)
	case *ast.Ident:
		if expr.Obj == nil {
			return false
		}
		switch decl := expr.Obj.Decl.(type) {
		case *ast.Field:
			return nodeSlice(decl.Type)
		case *ast.AssignStmt:
			for i, lhs := range decl.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Obj == expr.Obj && i < len(decl.Rhs) {
					return childrenExpression(decl.Rhs[i], depth+1)
				}
			}
		case *ast.ValueSpec:
			if nodeSlice(decl.Type) {
				return true
			}
			for i, name := range decl.Names {
				if name.Obj == expr.Obj && i < len(decl.Values) {
					return childrenExpression(decl.Values[i], depth+1)
				}
			}
		}
	}
	return false
}

func nodeSlice(typ ast.Expr) bool {
	if ptr, ok := typ.(*ast.StarExpr); ok {
		typ = ptr.X
	}
	slice, ok := typ.(*ast.ArrayType)
	return ok && slice.Len == nil && treeNodeType(slice.Elt)
}

// profileVisits sums the coverage counters at the detected tree visit sites. It refuses a profile
// that counts a package outside blockPathCountedPackages or names no block of one of them.
func (sites blockPathVisitSites) profileVisits(t *testing.T, profile string) int64 {
	t.Helper()
	file, err := os.Open(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }() // Read only: a close error loses nothing.
	lines := bufio.NewScanner(file)
	if !lines.Scan() || lines.Text() != "mode: atomic" {
		t.Fatalf("%s: want atomic-mode coverage profile, got %q (%v)", profile, lines.Text(), lines.Err())
	}
	var total int64
	named := make(map[string]bool)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) != 3 {
			t.Fatalf("%s: malformed coverage block %q", profile, lines.Text())
		}
		path, span, _ := strings.Cut(fields[0], ":")
		pkg := path[:max(strings.LastIndex(path, "/"), 0)]
		if !slices.Contains(blockPathCountedPackages, pkg) {
			t.Fatalf("%s counts %s, outside %v, so it is not docs_counted_test_binary's profile", profile, pkg, blockPathCountedPackages)
		}
		named[pkg] = true
		starts := sites[path]
		if len(starts) == 0 {
			continue
		}
		start, _, _ := strings.Cut(span, ",")
		line, col, _ := strings.Cut(start, ".")
		lineno, lineErr := strconv.Atoi(line)
		colno, colErr := strconv.Atoi(col)
		if lineErr != nil || colErr != nil {
			t.Fatalf("%s: malformed coverage position %q", profile, start)
		}
		if starts[[2]int{lineno, colno}] {
			visits, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			total += visits // Count each execution, not the statements inside the block.
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range blockPathCountedPackages {
		if !named[pkg] {
			t.Fatalf("%s names no block of %s, so it counts another set than %v", profile, pkg, blockPathCountedPackages)
		}
	}
	return total
}
