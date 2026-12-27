package httpanswer

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type deadlineSite struct {
	file           string
	typeName       string
	function       string
	receiver       string
	classification string
	origin         string
}

type deadlineSource struct {
	path string
	file *ast.File
}

func expressionName(expression ast.Expr) string {
	switch value := expression.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.StarExpr:
		return expressionName(value.X)
	case *ast.SelectorExpr:
		return expressionName(value.X) + "." + value.Sel.Name
	case *ast.CallExpr:
		return expressionName(value.Fun) + "()"
	}
	return fmt.Sprintf("%T", expression)
}

func receiverType(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return ""
	}
	return expressionName(function.Recv.List[0].Type)
}

func findFunction(file *ast.File, owner, name string) *ast.FuncDecl {
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if ok && receiverType(function) == owner && function.Name.Name == name {
			return function
		}
	}
	return nil
}

func assignedFrom(function *ast.FuncDecl, target, origin string) bool {
	if function == nil {
		return false
	}
	assignments, matches := 0, 0
	ast.Inspect(function.Body, func(node ast.Node) bool {
		switch statement := node.(type) {
		case *ast.AssignStmt:
			for index, left := range statement.Lhs {
				if expressionName(left) != target {
					continue
				}
				assignments++
				if index < len(statement.Rhs) && expressionName(statement.Rhs[index]) == origin {
					matches++
				}
			}
		case *ast.ValueSpec:
			for _, name := range statement.Names {
				if name.Name == target {
					assignments++
				}
			}
		}
		return true
	})
	return assignments == 1 && matches == 1
}

func untouched(function *ast.FuncDecl, name string) bool {
	if function == nil {
		return false
	}
	clean := true
	ast.Inspect(function.Body, func(node ast.Node) bool {
		switch statement := node.(type) {
		case *ast.AssignStmt:
			for _, left := range statement.Lhs {
				if expressionName(left) == name {
					clean = false
				}
			}
		case *ast.ValueSpec:
			for _, local := range statement.Names {
				if local.Name == name {
					clean = false
				}
			}
		}
		return true
	})
	return clean
}

func parameter(function *ast.FuncDecl, name, typ string) bool {
	if function == nil {
		return false
	}
	for _, field := range function.Type.Params.List {
		for _, named := range field.Names {
			if named.Name == name && expressionName(field.Type) == typ {
				return true
			}
		}
	}
	return false
}

func literalField(function *ast.FuncDecl, typ, key, value string) bool {
	if function == nil {
		return false
	}
	found := false
	ast.Inspect(function.Body, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok || expressionName(literal.Type) != typ {
			return true
		}
		for _, element := range literal.Elts {
			field, ok := element.(*ast.KeyValueExpr)
			if ok && expressionName(field.Key) == key && expressionName(field.Value) == value {
				found = true
			}
		}
		return true
	})
	return found
}

func originCalls(sources []deadlineSource, name, owner, function, receiver, argument string) bool {
	count, valid := 0, true
	for _, source := range sources {
		for _, declaration := range source.file.Decls {
			caller, ok := declaration.(*ast.FuncDecl)
			if !ok || caller.Body == nil {
				continue
			}
			ast.Inspect(caller.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := expressionName(call.Fun)
				if callee != receiver {
					return true
				}
				count++
				valid = valid && receiverType(caller) == owner && caller.Name.Name == function && callee == receiver && len(call.Args) > 0 && expressionName(call.Args[0]) == argument
				return true
			})
		}
	}
	return count > 0 && valid
}

func provenOrigins(sources []deadlineSource) (live, unix bool) {
	var liveFile, agentFile *ast.File
	for _, source := range sources {
		switch {
		case strings.HasSuffix(filepath.ToSlash(source.path), "/api/live_socket.go"):
			liveFile = source.file
		case strings.HasSuffix(filepath.ToSlash(source.path), "/api/going_agent.go"):
			agentFile = source.file
		}
	}
	if liveFile != nil {
		constructor := findFunction(liveFile, "", "newLiveSocket")
		upgrade := findFunction(liveFile, "server", "serveLiveSocket")
		write := findFunction(liveFile, "liveSocket", "writeFrame")
		live = parameter(constructor, "conn", "gws.Conn") && untouched(constructor, "conn") && literalField(constructor, "liveSocket", "conn", "conn") && assignedFrom(upgrade, "conn", "upgrader.Upgrade()") && untouched(write, "socket.conn")
		for _, source := range sources {
			for _, declaration := range source.file.Decls {
				function, ok := declaration.(*ast.FuncDecl)
				if !ok || function.Body == nil {
					continue
				}
				ast.Inspect(function.Body, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if ok && expressionName(call.Fun) == "newLiveSocket" {
						live = live && receiverType(function) == "server" && function.Name.Name == "serveLiveSocket" && len(call.Args) > 1 && expressionName(call.Args[1]) == "conn"
					}
					assignment, ok := node.(*ast.AssignStmt)
					if ok {
						for _, left := range assignment.Lhs {
							if expressionName(left) == "socket.conn" {
								live = false
							}
						}
					}
					return true
				})
			}
		}
	}
	if agentFile != nil {
		listen := findFunction(agentFile, "server", "listenAgentAtItsDirectory")
		accept := findFunction(agentFile, "AgentListener", "accept")
		serve := findFunction(agentFile, "AgentListener", "serve")
		answer := findFunction(agentFile, "AgentListener", "answer")
		unix = assignedFrom(listen, "listener", "net.Listen()") && literalField(listen, "AgentListener", "listener", "listener") && assignedFrom(accept, "conn", "a.listener.Accept()") && parameter(serve, "conn", "net.Conn") && untouched(serve, "conn") && parameter(answer, "conn", "net.Conn") && untouched(answer, "conn")
		unixListen := false
		if listen != nil {
			ast.Inspect(listen.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if ok && expressionName(call.Fun) == "net.Listen" && len(call.Args) > 0 {
					if literal, ok := call.Args[0].(*ast.BasicLit); ok {
						value, err := strconv.Unquote(literal.Value)
						unixListen = err == nil && value == "unix"
					}
				}
				return true
			})
		}
		unix = unix && unixListen && originCalls(sources, "answer", "AgentListener", "serve", "a.answer", "conn") && originCalls(sources, "serve", "AgentListener", "accept", "a.serve", "conn")
	}
	return live, unix
}

func deadlineSites(filename string, parsed *ast.File, live, unix bool) []deadlineSite {
	var sites []deadlineSite
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Body == nil {
			continue
		}
		typeName := receiverType(function)
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "SetWriteDeadline" {
				return true
			}
			site := deadlineSite{file: filepath.ToSlash(filename), typeName: typeName, function: function.Name.Name, receiver: expressionName(selector.X)}
			switch {
			case strings.HasSuffix(site.file, "/httpanswer/httpanswer.go") && typeName == "writer" && site.function == "setDeadline":
				controller, ok := selector.X.(*ast.CallExpr)
				if ok && expressionName(controller.Fun) == "http.NewResponseController" && len(controller.Args) == 1 && expressionName(controller.Args[0]) == "w.ResponseWriter" {
					site.classification, site.origin = "HTTP answer", "net/http ResponseWriter passed to Wrap"
				}
			case live && strings.HasSuffix(site.file, "/api/live_socket.go") && typeName == "liveSocket" && site.function == "writeFrame" && site.receiver == "socket.conn":
				site.classification, site.origin = "upgraded live socket", "serveLiveSocket gws.Upgrader.Upgrade -> newLiveSocket -> liveSocket.conn"
			case unix && strings.HasSuffix(site.file, "/api/going_agent.go") && typeName == "AgentListener" && site.function == "answer" && site.receiver == "conn":
				site.classification, site.origin = "Unix-domain frame connection", "net.Listen(unix) -> AgentListener.listener.Accept -> serve(conn) -> answer(conn)"
			}
			sites = append(sites, site)
			return true
		})
	}
	return sites
}

func TestHTTPAnswersHaveOneDeadlineWriter(t *testing.T) {
	t.Parallel()
	roots := []string{filepath.Join("..", "..", "..", "cmd", "dispatch"), filepath.Join("..", "routes"), filepath.Join("..", "api"), "."}
	var sources []deadlineSource
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			absolute, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), absolute, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			sources = append(sources, deadlineSource{absolute, parsed})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	live, unix := provenOrigins(sources)
	counts := map[string]int{}
	for _, source := range sources {
		for _, site := range deadlineSites(source.path, source.file, live, unix) {
			counts[site.classification]++
			t.Logf("%s: %s.%s receiver=%s class=%s origin=%s", site.file, site.typeName, site.function, site.receiver, site.classification, site.origin)
			if site.classification == "" {
				t.Errorf("%s: %s.%s receiver=%s has no canonical HTTP owner or proven transport origin", site.file, site.typeName, site.function, site.receiver)
			}
		}
	}
	for _, class := range []string{"HTTP answer", "upgraded live socket", "Unix-domain frame connection"} {
		if counts[class] != 1 {
			t.Errorf("%s sites = %d, want 1", class, counts[class])
		}
	}
}

func TestDeadlineInventoryRejectsAnotherHTTPWriter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ file, source, function, typeName string }{
		{"/source/internal/dispatch/api/planted.go", "package api\nfunc planted(w interface{}) { http.NewResponseController(w).SetWriteDeadline(deadline) }", "planted", ""},
		{"/source/internal/dispatch/httpanswer/planted.go", "package httpanswer\ntype secondWriter struct{}\nfunc (w *secondWriter) setDeadline() { conn.SetWriteDeadline(deadline) }", "setDeadline", "secondWriter"},
		{"/source/internal/dispatch/api/going_agent.go", "package api\nfunc (a *AgentListener) answer(conn net.Conn) { conn, _ = http.NewResponseController(w).Hijack(); conn.SetWriteDeadline(deadline) }", "answer", "AgentListener"},
	} {
		parsed, err := parser.ParseFile(token.NewFileSet(), row.file, row.source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		sites := deadlineSites(row.file, parsed, false, false)
		if len(sites) != 1 || sites[0].classification != "" || sites[0].function != row.function || sites[0].typeName != row.typeName {
			t.Fatalf("unclassified setter = %v, want refusal naming %s %s %s", sites, row.file, row.function, row.typeName)
		}
		if row.typeName == "AgentListener" && untouched(findFunction(parsed, "AgentListener", "answer"), "conn") {
			t.Fatal("HTTP-origin reassignment retained the Unix-domain exception")
		}
	}
}
