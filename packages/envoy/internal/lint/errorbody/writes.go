package errorbody

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// byteTransports lists functions or writer types that answer at the status a kept or held answer
// recorded, never at one they choose, so their writes are not judged by their status. It does not
// exempt their own JSON encodes of a refusal-shaped body.
var byteTransports = map[string]map[string]string{
	"request_keys.go": {
		"replayStoredAnswer": "replays bytes already written for this request key",
		"replayAnswer":       "replays the answer held by the request-key layer",
		"writeRefreshed":     "answers a kept success's post read again, at the status the key kept",
	},
	"body_drain.go":             {"drainingWriter": "passes on an answer held while draining the request"},
	"status_change_refusals.go": {"changedRefusalWriter": "passes on a refusal held by the status-change layer"},
	"response_compression.go":   {"compressAnswers": "passes on bytes from the original writer"},
	"as_of_answer.go":           {"pastAnswer": "passes on an answer held while adding as-of headers"},
	"write_recipients.go": {
		"writeRecipientWriter": "passes on the handler's own answer at its status, adding the write's recipients",
		"deliverWriteAnswer":   "sends a kept answer again at its kept status, adding the write's recipients",
	},
	"definitions.go": {"replayDefinitionAnswer": "replays the answer the request key kept, at its kept status"},
}

const githubProxyTransportReason = "passes on GitHub's own REST status and bytes, not a Dispatch refusal"

// jsonWriters are api's functions that write body, their third argument, as a JSON answer at
// status, their second, which their caller chooses: each call of one is judged by the status and
// the body it passes, and the function's own writes are not judged by their status.
var jsonWriters = []string{"WriteJSON", "writeIssueSummariesJSON"}

type write struct {
	call   *ast.CallExpr
	writer ast.Expr
	body   ast.Expr // nil for raw bytes with unknown contents
	raw    bool
}

func checkWrites(pass *analysis.Pass, proof *statuses, node ast.Node, function *ast.FuncDecl, builder bool, inline map[*ast.FuncLit]bool) {
	pkg := pass.Pkg.Path()
	name := ""
	if function != nil {
		name = function.Name.Name
	}
	inFunction := func(path, functionName string) bool {
		return pkg == path && function != nil && function.Recv == nil && name == functionName
	}
	writesCallersStatus := slices.ContainsFunc(jsonWriters, func(writer string) bool { return inFunction(report.APIPackage, writer) })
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
			checkWrites(pass, proof, n.Body, function, builder || inline[n], inline)
			return false
		case *ast.AssignStmt:
			assign(n.Lhs, n.Rhs)
			if pkg != report.APIRefusalPackage {
				for _, lhs := range n.Lhs {
					if field, ok := ast.Unparen(lhs).(*ast.SelectorExpr); ok {
						if shape := socketRefusalMutation(pass, field); shape != "" {
							reportSocketRefusal(pass, field.Pos(), shape)
						}
					}
				}
			}
		case *ast.ValueSpec:
			if len(n.Values) != 0 {
				lhs := make([]ast.Expr, len(n.Names))
				for i, id := range n.Names {
					lhs[i] = id
				}
				assign(lhs, n.Values)
			}
		case *ast.CompositeLit:
			if pkg != report.APIRefusalPackage && !builder && isRefusalMap(pass, n) {
				report.Reportf(pass, n.Pos(), "a map with code and error keys outside apirefusal: build the refusal with WriteBody")
			}
			if pkg != report.APIRefusalPackage {
				if shape := socketRefusal(pass.TypesInfo.TypeOf(n)); shape != "" {
					reportSocketRefusal(pass, n.Pos(), shape)
				} else if socketRefusalMap(pass, n) {
					reportSocketRefusal(pass, n.Pos(), "a map with code and message keys")
				}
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
		case calls(pass, call, report.APIRefusalPackage, "Relay"):
			if !(pkg == report.APIPackage && name == "runTestHookEverywhere" && receiverName(function) == "server") {
				report.Reportf(pass, call.Pos(), "apirefusal.Relay is only for api.runTestHookEverywhere")
			}
		case calls(pass, call, report.APICodePackage, "Relayed"):
			if !inFunction(report.APIPackage, "relayBrokerResponse") {
				report.Reportf(pass, call.Pos(), "apicode.Relayed is only for api.relayBrokerResponse")
			}
		}
		if pkg == report.APIRefusalPackage {
			continue
		}
		if len(call.Args) > 0 && (calls(pass, call, "encoding/json", "Marshal") || calls(pass, call, "encoding/json", "MarshalIndent") || calls(pass, call, "encoding/json", "Encode")) {
			body := origin(call.Args[0])
			if pointer, ok := body.(*ast.UnaryExpr); ok && pointer.Op == token.AND {
				body = ast.Unparen(pointer.X)
			}
			if _, literal := body.(*ast.CompositeLit); !literal {
				shape := socketRefusal(pass.TypesInfo.TypeOf(call.Args[0]))
				if shape == "" {
					shape = socketRefusal(pass.TypesInfo.TypeOf(body))
				}
				if shape != "" {
					reportSocketRefusal(pass, call.Pos(), shape)
				}
			}
		}
		if writer := jsonWriter(pass, call); writer != "" && len(call.Args) == 3 {
			if !writesCallersStatus && proof.refusal(call.Args[1]) && transportOf(pass, function) == "" {
				report.Reportf(pass, call.Pos(), "%s with an error status, or one read at run time that is not always a 2xx: use the shared refusal writer", writer)
			}
			if !builder && (hasRefusalFields(pass.TypesInfo.TypeOf(call.Args[2])) || hasRefusalFields(pass.TypesInfo.TypeOf(origin(call.Args[2])))) {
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
			if len(call.Args) == 1 && responseWriter(pass.TypesInfo.TypeOf(method.X)) && proof.refusal(call.Args[0]) {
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
			if len(call.Args) != 2 {
				continue
			}
			header, _ := astread.StringValue(pass, call.Args[0])
			if !strings.EqualFold(header, "Content-Type") {
				continue
			}
			value, _ := astread.StringValue(pass, call.Args[1])
			mediaType, _, _ := strings.Cut(value, ";")
			hdr, ok := origin(method.X).(*ast.CallExpr)
			if !ok || !jsonMediaType(strings.TrimSpace(mediaType)) && !formContentType(pass, call.Args[1]) {
				continue
			}
			if sel, ok := ast.Unparen(hdr.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Header" && responseWriter(pass.TypesInfo.TypeOf(sel.X)) {
				contentTypes = append(contentTypes, write{call: call, writer: origin(sel.X)})
			}
		}
	}
	for _, w := range writes {
		if w.body != nil && !builder && (hasRefusalFields(pass.TypesInfo.TypeOf(w.body)) || hasRefusalFields(pass.TypesInfo.TypeOf(origin(w.body)))) {
			reportRefusalStruct(pass, w.call.Pos())
		}
	}
	if writesCallersStatus {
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
			report.Reportf(pass, header.call.Pos(), "WriteHeader with an error status, or one read at run time that is not always a 2xx, beside a JSON response: use the shared refusal writer")
			break
		}
	}
}

// jsonWriter is the name of the function of jsonWriters that call calls, "" for any other call.
func jsonWriter(pass *analysis.Pass, call *ast.CallExpr) string {
	for _, name := range jsonWriters {
		if calls(pass, call, report.APIPackage, name) {
			return name
		}
	}
	return ""
}

func reportRefusalStruct(pass *analysis.Pass, pos token.Pos) {
	report.Reportf(pass, pos, "a struct with code and error JSON fields written outside WriteBody: use the shared refusal writer")
}

// jsonMediaType reports whether mediaType is JSON: application/json, or a type of the +json
// suffix (RFC 6839), such as the application/problem+json a /api/v2 refusal is answered as.
func jsonMediaType(mediaType string) bool {
	const suffix = "+json"
	return strings.EqualFold(mediaType, "application/json") ||
		len(mediaType) > len(suffix) && strings.EqualFold(mediaType[len(mediaType)-len(suffix):], suffix)
}

// formContentType reports whether expr is the Content-Type of a refusal's form
// (apirefusal.Form.ContentType), which is JSON whichever the form.
func formContentType(pass *analysis.Pass, expr ast.Expr) bool {
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	return ok && calls(pass, call, report.APIRefusalPackage, "ContentType")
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

// receiverName is the name of the base type of f's method receiver, and "" for no declaration and
// for a function (astread.Receiver).
func receiverName(f *ast.FuncDecl) string {
	if f == nil {
		return ""
	}
	name, _, _ := astread.Receiver(f)
	return name
}

func transportReason(pass *analysis.Pass, f *ast.FuncDecl, header, body write) string {
	if f == nil {
		return ""
	}
	switch pass.Pkg.Path() {
	case report.APIPackage:
		return transportOf(pass, f)
	case githubapiPackage:
		// Exempt only answer.status with answer.body, never a refusal
		// written by another branch of proxyREST.
		if filepath.Base(pass.Fset.File(f.Pos()).Name()) == "proxy.go" && f.Name.Name == "proxyREST" &&
			answerField(header.call.Args[0], "status") && answerField(body.call.Args[0], "body") {
			return githubProxyTransportReason
		}
	}
	return ""
}

// transportOf is the reason byteTransports gives f of package api, by its receiver's type or its
// own name, and "" for any other function.
func transportOf(pass *analysis.Pass, f *ast.FuncDecl) string {
	if f == nil || pass.Pkg.Path() != report.APIPackage {
		return ""
	}
	owners := byteTransports[filepath.Base(pass.Fset.File(f.Pos()).Name())]
	if reason := owners[receiverName(f)]; reason != "" {
		return reason
	}
	return owners[f.Name.Name]
}

func answerField(expr ast.Expr, field string) bool {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != field {
		return false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	return ok && id.Name == "answer"
}
