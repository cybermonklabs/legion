package errorbody

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// byteTransports lists functions or writer types that pass on a response
// already written elsewhere. It does not exempt their own JSON encodes.
var byteTransports = map[string]map[string]string{
	"request_keys.go": {
		"replayStoredAnswer": "replays bytes already written for this request key",
		"replayAnswer":       "replays the answer held by the request-key layer",
	},
	"body_drain.go":             {"drainingWriter": "passes on an answer held while draining the request"},
	"status_change_refusals.go": {"changedRefusalWriter": "passes on a refusal held by the status-change layer"},
	"response_compression.go": {
		"gzipResponseWriter": "passes on compressed bytes from the original writer",
		"compressAnswers":    "passes on bytes from the original writer",
	},
	"as_of_answer.go": {"pastAnswer": "passes on an answer held while adding as-of headers"},
}

const githubProxyTransportReason = "passes on GitHub's own REST status and bytes, not a Dispatch refusal"

type write struct {
	call   *ast.CallExpr
	writer ast.Expr
	body   ast.Expr // nil for raw bytes with unknown contents
	raw    bool
}

func checkWrites(pass *analysis.Pass, node ast.Node, function *ast.FuncDecl, builder bool, inline map[*ast.FuncLit]bool) {
	pkg := pass.Pkg.Path()
	name := ""
	if function != nil {
		name = function.Name.Name
	}
	inFunction := func(path, functionName string) bool {
		return pkg == path && function != nil && function.Recv == nil && name == functionName
	}
	var callsInBody []*ast.CallExpr
	assignments := make(map[types.Object][]ast.Expr)
	assign := func(lhs, rhs []ast.Expr) {
		if len(rhs) != 1 && len(lhs) != len(rhs) {
			return
		}
		for i, l := range lhs {
			id, ok := l.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if len(rhs) == 1 && i != 0 {
				continue // json.Marshal's first result is the only result of interest.
			}
			obj := pass.TypesInfo.ObjectOf(id)
			assignments[obj] = append(assignments[obj], rhs[i])
		}
	}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			checkWrites(pass, n.Body, function, builder || inline[n], inline)
			return false
		case *ast.AssignStmt:
			assign(n.Lhs, n.Rhs)
		case *ast.ValueSpec:
			if len(n.Values) != 0 {
				lhs := make([]ast.Expr, len(n.Names))
				for i, id := range n.Names {
					lhs[i] = id
				}
				assign(lhs, n.Values)
			}
		case *ast.CompositeLit:
			if pkg != apirefusalPackage && !builder && IsRefusalMap(pass, n) {
				report.Reportf(pass, n.Pos(), "a map with code and error keys outside apirefusal: build the refusal with WriteBody")
			}
		case *ast.CallExpr:
			callsInBody = append(callsInBody, n)
		}
		return true
	})

	// Follow simple local aliases back to the value assigned before the use.
	origin := func(expr ast.Expr) ast.Expr {
		for {
			id, ok := ast.Unparen(expr).(*ast.Ident)
			if !ok {
				return ast.Unparen(expr)
			}
			var previous ast.Expr
			for _, rhs := range assignments[pass.TypesInfo.ObjectOf(id)] {
				if rhs.End() <= id.Pos() && (previous == nil || rhs.Pos() > previous.Pos()) {
					previous = rhs
				}
			}
			if previous == nil {
				return id
			}
			expr = previous
		}
	}
	var headers, contentTypes []write
	var writes []write
	for _, call := range callsInBody {
		switch {
		case calls(pass, call, apirefusalPackage, "Relay"):
			if !inFunction(apiPackage, "runTestHookEverywhere") &&
				!(pkg == apiPackage && name == "runTestHookEverywhere" && receiverName(function, pass) == "server") {
				report.Reportf(pass, call.Pos(), "apirefusal.Relay is only for api.runTestHookEverywhere")
			}
		case calls(pass, call, apicodePackage, "Relayed"):
			if !inFunction(apiPackage, "relayBrokerResponse") {
				report.Reportf(pass, call.Pos(), "apicode.Relayed is only for api.relayBrokerResponse")
			}
		}
		if pkg == apirefusalPackage {
			continue
		}
		if calls(pass, call, apiPackage, "WriteJSON") && len(call.Args) == 3 {
			if refusalStatus(pass, call.Args[1]) {
				report.Reportf(pass, call.Pos(), "WriteJSON with an error or non-constant status: use the shared refusal writer")
			}
			if !builder && (HasRefusalFields(pass.TypesInfo.TypeOf(call.Args[2])) || HasRefusalFields(pass.TypesInfo.TypeOf(origin(call.Args[2])))) {
				reportRefusalStruct(pass, call.Pos())
			}
			continue
		}
		method, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if !ok {
			continue
		}
		switch method.Sel.Name {
		case "WriteHeader":
			if len(call.Args) == 1 && responseWriter(pass.TypesInfo.TypeOf(method.X)) && refusalStatus(pass, call.Args[0]) {
				headers = append(headers, write{call: call, writer: origin(method.X)})
			}
		case "Encode":
			encoder, ok := origin(method.X).(*ast.CallExpr)
			if ok && len(call.Args) == 1 && len(encoder.Args) == 1 && calls(pass, encoder, "encoding/json", "NewEncoder") && responseWriter(pass.TypesInfo.TypeOf(encoder.Args[0])) {
				writes = append(writes, write{call: call, writer: origin(encoder.Args[0]), body: call.Args[0]})
			}
		case "Write":
			if len(call.Args) == 1 && responseWriter(pass.TypesInfo.TypeOf(method.X)) {
				var body ast.Expr
				if marshal, ok := origin(call.Args[0]).(*ast.CallExpr); ok && len(marshal.Args) > 0 &&
					(calls(pass, marshal, "encoding/json", "Marshal") || calls(pass, marshal, "encoding/json", "MarshalIndent")) {
					body = marshal.Args[0]
				}
				writes = append(writes, write{call: call, writer: origin(method.X), body: body, raw: true})
			}
		case "Set", "Add":
			if len(call.Args) != 2 || !strings.EqualFold(constantString(pass, call.Args[0]), "Content-Type") {
				continue
			}
			mediaType, _, _ := strings.Cut(constantString(pass, call.Args[1]), ";")
			hdr, ok := origin(method.X).(*ast.CallExpr)
			if !ok || !strings.EqualFold(strings.TrimSpace(mediaType), "application/json") {
				continue
			}
			if sel, ok := ast.Unparen(hdr.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" && responseWriter(pass.TypesInfo.TypeOf(sel.X)) {
				contentTypes = append(contentTypes, write{call: call, writer: origin(sel.X)})
			}
		}
	}
	for _, w := range writes {
		if w.body != nil && !builder && (HasRefusalFields(pass.TypesInfo.TypeOf(w.body)) || HasRefusalFields(pass.TypesInfo.TypeOf(origin(w.body)))) {
			reportRefusalStruct(pass, w.call.Pos())
		}
	}
	// This generic encoder is checked at calls to api.WriteJSON instead.
	if inFunction(apiPackage, "WriteJSON") {
		return
	}
	for _, header := range headers {
		for _, w := range writes {
			if w.call.Pos() <= header.call.Pos() || !sameWriter(pass, w.writer, header.writer) {
				continue
			}
			if w.raw && w.body == nil {
				if transportReason(pass, function, header, w) != "" {
					continue
				}
				json := false
				for _, ct := range contentTypes {
					if ct.call.Pos() < header.call.Pos() && sameWriter(pass, ct.writer, header.writer) {
						json = true
						break
					}
				}
				if !json {
					continue
				}
			}
			report.Reportf(pass, header.call.Pos(), "WriteHeader with an error or non-constant status beside a JSON response: use the shared refusal writer")
			break
		}
	}
}

func reportRefusalStruct(pass *analysis.Pass, pos token.Pos) {
	report.Reportf(pass, pos, "a struct with code and error JSON fields written outside WriteBody: use the shared refusal writer")
}

func responseWriter(t types.Type) bool {
	if t == nil {
		return false
	}
	// Header's result identifies net/http even if its interface is not
	// imported directly by this file or package.
	method, _, _ := types.LookupFieldOrMethod(t, false, nil, "Header")
	f, ok := method.(*types.Func)
	if !ok || f.Signature().Results().Len() != 1 {
		return false
	}
	named, ok := types.Unalias(f.Signature().Results().At(0).Type()).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "net/http" || named.Obj().Name() != "Header" {
		return false
	}
	writer := named.Obj().Pkg().Scope().Lookup("ResponseWriter").Type().Underlying().(*types.Interface)
	return types.Implements(t, writer)
}

func sameWriter(pass *analysis.Pass, a, b ast.Expr) bool {
	if ast.Unparen(a) == ast.Unparen(b) {
		return true
	}
	switch a := ast.Unparen(a).(type) {
	case *ast.Ident:
		id, ok := ast.Unparen(b).(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(a) == pass.TypesInfo.ObjectOf(id)
	case *ast.SelectorExpr:
		sel, ok := ast.Unparen(b).(*ast.SelectorExpr)
		return ok && pass.TypesInfo.ObjectOf(a.Sel) == pass.TypesInfo.ObjectOf(sel.Sel) && sameWriter(pass, a.X, sel.X)
	}
	return false
}

func receiverName(f *ast.FuncDecl, pass *analysis.Pass) string {
	if f == nil || f.Recv == nil {
		return ""
	}
	t := types.Unalias(pass.TypesInfo.TypeOf(f.Recv.List[0].Type))
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	if named, ok := t.(*types.Named); ok {
		return named.Obj().Name()
	}
	return ""
}

func transportReason(pass *analysis.Pass, f *ast.FuncDecl, header, body write) string {
	if f == nil {
		return ""
	}
	file := filepath.Base(pass.Fset.File(f.Pos()).Name())
	switch pass.Pkg.Path() {
	case apiPackage:
		owners := byteTransports[file]
		if reason := owners[receiverName(f, pass)]; reason != "" {
			return reason
		}
		return owners[f.Name.Name]
	case dispatchPrefix + "githubapi":
		// Exempt only answer.status with answer.body, never a refusal
		// written by another branch of proxyREST.
		if file == "proxy.go" && f.Name.Name == "proxyREST" &&
			answerField(header.call.Args[0], "status") && answerField(body.call.Args[0], "body") {
			return githubProxyTransportReason
		}
	}
	return ""
}

func answerField(expr ast.Expr, field string) bool {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != field {
		return false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	return ok && id.Name == "answer"
}
