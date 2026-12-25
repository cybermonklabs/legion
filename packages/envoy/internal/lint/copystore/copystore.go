// Package copystore holds the listener's copy paths to one store call and one end: inside the
// functions of cmd/listener that store an already-accepted message again (CopyPaths), no code
// publishes through the listener's store fields, the bus methods behind them or NATS itself, or
// calls forwardAndWait, other than by passing a field to bus.Client.StoreCopy or StartCopy, and no code
// but the one end (Ends) reads a size refusal. Outside those functions, and outside cmd/listener,
// it reports nothing, so a route's admission still reads a size refusal of its own. It fails where
// a listed function is no longer declared, so a rename cannot drop a path from the list.
package copystore

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	listener = report.ModulePath + "/cmd/listener"
	busPath  = report.ModulePath + "/internal/bus"
	natsPath = "github.com/nats-io/nats.go"
)

// CopyPaths are the functions of cmd/listener that store an accepted message again (the takeover
// pass, the relay, the hand-over, the role lane's forward, keep and late frame), the keep helpers
// the role lane shares with the routes, and the one end, each named as a function or as
// Receiver.method.
var CopyPaths = []string{
	"runTakeoverPass",
	"sessionRelays.takeOverFrame",
	"relayCopyFrame",
	"keepTakenCopy",
	"storeTakenCopy",
	"handOverDirectFrame",
	"roleForwarder.publish",
	"roleForwarder.finish",
	"forwardCopy",
	"refreshStaleRoleForward",
	"keepRoleLaneMessage",
	"keepRoleMessage",
	"storeKeptRoleCopy",
	"roleSend.answeredLateForward",
	"roleSend.standing",
	"lateFrameWithdrawn",
	"walkKeptRole",
	"forwardPastLateFrame",
	"copyTooLargeReason",
	"endingCopy.tooLarge",
	"endCopyTooLarge",
	"endLaneCopyTooLarge",
	"markTooLargeFrame",
	"supersededCopies.take",
	"endUnkeptCopy",
	"keptCopyEnding",
	"keptEndVerdict",
}

// Ends are the functions of the one end, the only copy-path functions that read a size refusal.
var Ends = []string{
	"copyTooLargeReason",
	"endingCopy.tooLarge",
	"endCopyTooLarge",
	"endLaneCopyTooLarge",
	"markTooLargeFrame",
	"supersededCopies.take",
	"endUnkeptCopy",
	"keptCopyEnding",
	"keptEndVerdict",
}

var Analyzer = &analysis.Analyzer{
	Name: "copystore",
	Doc:  "reports, inside the listener's copy paths, a read of a size refusal outside the one end, a publish through the listener's store fields, the bus methods behind them or a raw NATS publish, and a call of forwardAndWait",
	Run:  run,
}

var storeMethods = []string{"PublishStoredAckKeptFor", "StartRequestStoredWithin", "PublishStoredAs", "PublishStoredAck", "PublishAckWithinKeptFor"}

var storeFieldTypes = []string{"keptRolePublish", "roleForwardStart"}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != listener {
		return nil, nil
	}
	declared := map[string]bool{}
	for _, file := range pass.Files {
		if strings.HasSuffix(filepath.Base(pass.Fset.Position(file.Pos()).Filename), "_test.go") {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := funcName(fn)
			if !slices.Contains(CopyPaths, name) {
				continue
			}
			declared[name] = true
			end := slices.Contains(Ends, name)
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if !end {
					if sizeRead := readsSizeRefusal(pass, call); sizeRead != "" {
						report.Reportf(pass, call.Pos(), "%s reads %s: on a copy path only the one end reads a size refusal (copyTooLargeReason)", name, sizeRead)
					}
				}
				if direct := storesDirectly(pass, call); direct != "" {
					report.Reportf(pass, call.Pos(), "%s calls %s: a copy path stores through bus.Client.StoreCopy or StartCopy, passing the store field to it", name, direct)
				}
				return true
			})
		}
	}
	for _, name := range CopyPaths {
		if !declared[name] {
			report.Absence(pass, token.NoPos, "%s is no longer declared in package %s: correct copystore.CopyPaths, so no copy path drops out of the rule", name, pass.Pkg.Name())
		}
	}
	return nil, nil
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := ast.Unparen(fn.Recv.List[0].Type)
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func readsSizeRefusal(pass *analysis.Pass, call *ast.CallExpr) string {
	fn := calledFunc(pass, call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "errors" || len(call.Args) != 2 {
		return ""
	}
	switch fn.Name() {
	case "As":
		if named := pointedNamed(pass.TypesInfo.TypeOf(call.Args[1])); named != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == busPath &&
			(named.Obj().Name() == "CopyTooLargeError" || named.Obj().Name() == "MessageTooLargeError") {
			return "errors.As to *bus." + named.Obj().Name()
		}
	case "Is":
		if obj := objectOf(pass, call.Args[1]); obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == busPath && obj.Name() == "ErrTooLarge" {
			return "errors.Is(err, bus.ErrTooLarge)"
		}
	}
	return ""
}

func storesDirectly(pass *analysis.Pass, call *ast.CallExpr) string {
	if named, ok := pass.TypesInfo.TypeOf(call.Fun).(*types.Named); ok && named.Obj().Pkg() == pass.Pkg && slices.Contains(storeFieldTypes, named.Obj().Name()) {
		return "a store field of type " + named.Obj().Name() + " directly"
	}
	fn := calledFunc(pass, call)
	if fn == nil || fn.Pkg() == nil {
		return ""
	}
	recv := fn.Type().(*types.Signature).Recv()
	if recv == nil {
		return ""
	}
	switch {
	case fn.Pkg().Path() == busPath && slices.Contains(storeMethods, fn.Name()):
		return "bus.Client." + fn.Name()
	case fn.Pkg() == pass.Pkg && fn.Name() == "forwardAndWait":
		return "forwardAndWait"
	case strings.HasPrefix(fn.Pkg().Path(), natsPath) && strings.HasPrefix(fn.Name(), "Publish"):
		return "a raw NATS publish (" + fn.Name() + ")"
	}
	return ""
}

func calledFunc(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	fn, _ := objectOf(pass, call.Fun).(*types.Func)
	return fn
}

func objectOf(pass *analysis.Pass, expr ast.Expr) types.Object {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return pass.TypesInfo.Uses[x]
	case *ast.SelectorExpr:
		return pass.TypesInfo.Uses[x.Sel]
	}
	return nil
}

func pointedNamed(t types.Type) *types.Named {
	for range 2 {
		pointer, ok := t.(*types.Pointer)
		if !ok {
			break
		}
		t = pointer.Elem()
	}
	named, _ := t.(*types.Named)
	return named
}
