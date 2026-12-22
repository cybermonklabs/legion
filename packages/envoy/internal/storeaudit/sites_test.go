package storeaudit_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/storesites"
)

// siteRecord is one line of the storeaudit build's record file (internal/siterecord): a stream
// request's callee, store and callers, outward from the callee's own frame.
type siteRecord struct {
	Package string `json:"package"`
	Type    string `json:"type"`
	Method  string `json:"method"`
	Subject string `json:"subject"`
	Verb    string `json:"verb"`
	Store   string `json:"store"`
	Frames  []struct {
		Function string `json:"function"`
		File     string `json:"file"`
		Line     int    `json:"line"`
	} `json:"frames"`
}

// readRecords is each line of path; a run that sent no stream request leaves no file.
func readRecords(t *testing.T, path string) []siteRecord {
	t.Helper()
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var records []siteRecord
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var r siteRecord
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			t.Fatalf("read a record of %s: %v: %s", path, err, scanner.Bytes())
		}
		records = append(records, r)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

// verbs are the verbs r's call can send: its method's (storesites.Methods), or its raw subject's.
func (r siteRecord) verbs() []storesites.Verb {
	if r.Method == "" {
		return []storesites.Verb{storesites.Verb(r.Verb)}
	}
	for _, m := range storesites.Methods {
		if m.Package == r.Package && m.Type == r.Type && m.Name == r.Method {
			return m.Verbs
		}
	}
	return nil
}

// unrecorded is each store request the servers showed that no record answers for. Each record's
// call answers for one request of each verb it can send on its store, so where the servers show a
// store and verb sent more often than the records hold calls on that store that can send it, a
// request came from a path no hook recorded, even beside a listed site that asks the same.
func unrecorded(sent map[storeVerb]int, records []siteRecord) []string {
	var missing []string
	for request, n := range sent {
		calls := 0
		for _, r := range records {
			if r.Store == request.store && slices.Contains(r.verbs(), request.verb) {
				calls++
			}
		}
		if n > calls {
			missing = append(missing, fmt.Sprintf("the servers saw %d %s, and the records hold %d calls on that store that can send that verb", n, request, calls))
		}
	}
	slices.Sort(missing)
	return missing
}

// recordsOn is each distinct call path of records on store, one a line, for a failure that names a
// site no record reached.
func recordsOn(records []siteRecord, store string) string {
	var paths []string
	for _, r := range records {
		if line := r.callPath(); r.Store == store && !slices.Contains(paths, line) {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "\n")
}

// callPath is r's call on its store, then its frames' functions outward.
func (r siteRecord) callPath() string {
	path := []string{r.Package + "." + r.Type + "." + r.Method + r.Subject + " on " + r.Store}
	for _, frame := range r.Frames {
		path = append(path, frame.Function)
	}
	return strings.Join(path, " <- ")
}

const modulePath = "github.com/sjawhar/envoy"

// closureSuffix is what the compiler adds to the name of a function literal, a method value or a
// go statement's wrapper inside a declared function.
var closureSuffix = regexp.MustCompile(`(\.func\d+|\.gowrap\d+|-fm|\.\d+)+$`)

// frameFunction is a runtime frame's package and the declared function that holds it, as the
// register keys a site: "(*Type).Name", "Type.Name" or "Name", with type arguments left out. A
// frame of package main is the program's: cmd/listener or cmd/dispatch.
func frameFunction(function, mainPackage string) (pkg, fn string) {
	function = strings.ReplaceAll(function, "[...]", "")
	slash := strings.LastIndexByte(function, '/')
	dot := strings.IndexByte(function[slash+1:], '.')
	if dot < 0 {
		return "", ""
	}
	pkg, fn = function[:slash+1+dot], function[slash+1+dot+1:]
	if pkg == "main" {
		pkg = mainPackage
	}
	return pkg, closureSuffix.ReplaceAllString(fn, "")
}

// calleeName is the name a call's selector or identifier carries for a register call: the last
// name of its full name.
func calleeName(call string) string {
	call = strings.TrimSuffix(call, ")")
	return call[strings.LastIndexByte(call, '.')+1:]
}

// frameCall is the function of a frame, as frameFunction gives it, written as the register writes a
// call of it: "(*<pkg>.Type).Name", "(<pkg>.Type).Name" or "<pkg>.Name".
func frameCall(pkg, fn string) string {
	typ, name, method := strings.Cut(fn, ".")
	if !method {
		return pkg + "." + fn
	}
	if pointer, ok := strings.CutPrefix(typ, "(*"); ok {
		return "(*" + pkg + "." + strings.TrimSuffix(pointer, ")") + ")." + name
	}
	return "(" + pkg + "." + typ + ")." + name
}

// attribute finds each record's sites in the register: each frame, outward from the callee, whose
// package and function hold a site of the record's store whose callee the frame's line calls,
// with the ordinal of that call among the function's calls of that callee, read from the
// function's syntax alone; else whose callee the line passes as a method value, which a helper
// then calls; else, where the line calls it through a function value, whose callee is the next
// frame inward. A request reaches each such site on its stack: the register lists a call that
// leads to a request in the function that makes it, at each level. It answers each site found, and
// the call path of each record none of whose frames holds a listed site, once each: a request from
// a path the register does not list.
func attribute(t *testing.T, list storesites.List, p storesites.Process, records []siteRecord) (map[storesites.SiteKey]bool, []string) {
	t.Helper()
	mainPackage := modulePath + "/cmd/listener"
	if p.Command[0] == "envoy-dispatch" {
		mainPackage = modulePath + "/cmd/dispatch"
	}
	sources := &syntax{files: map[string]*ast.File{}, fset: token.NewFileSet()}
	reached := map[storesites.SiteKey]bool{}
	var unlisted []string
	for _, r := range records {
		listed := false
		for k, frame := range r.Frames {
			pkg, fn := frameFunction(frame.Function, mainPackage)
			var candidates []storesites.Site
			for _, site := range list.Sites {
				if site.Package == pkg && site.Function == fn && site.Store == r.Store {
					candidates = append(candidates, site)
				}
			}
			if len(candidates) == 0 {
				continue
			}
			ordinals, values := sources.callsAt(pkg, frame.File, frame.Line)
			var found *storesites.Site
			for i, site := range candidates {
				if ordinal, calls := ordinals[calleeName(site.Call)]; calls && site.Ordinal == ordinal {
					found = &candidates[i]
					break
				}
			}
			if found == nil {
				for i, site := range candidates {
					if _, calls := ordinals[calleeName(site.Call)]; calls {
						found = &candidates[i]
						break
					}
				}
			}
			if found == nil {
				for i, site := range candidates {
					if values[calleeName(site.Call)] {
						found = &candidates[i]
						break
					}
				}
			}
			if found == nil && k > 0 {
				callee := frameCall(frameFunction(r.Frames[k-1].Function, mainPackage))
				for i, site := range candidates {
					if site.Call == callee {
						found = &candidates[i]
						break
					}
				}
			}
			if found != nil {
				reached[found.SiteKey] = true
				listed = true
			}
		}
		if path := r.callPath(); !listed && !slices.Contains(unlisted, path) {
			unlisted = append(unlisted, path)
		}
	}
	return reached, unlisted
}

// syntax reads the module's sources for attribute.
type syntax struct {
	fset  *token.FileSet
	files map[string]*ast.File
}

// callsAt answers, for each name of a call on line of the file of package pkg named by path, the
// ordinal of the first call of that name on the line among the calls of that name in the declared
// function that holds the line, in source order; and each name a selector on the line takes, such
// as a method passed as a value, which a helper then calls.
func (s *syntax) callsAt(pkg, path string, line int) (map[string]int, map[string]bool) {
	rel, ok := strings.CutPrefix(pkg, modulePath+"/")
	if !ok {
		return nil, nil
	}
	file := filepath.Join(moduleRoot, filepath.FromSlash(rel), filepath.Base(path))
	parsed, ok := s.files[file]
	if !ok {
		parsed, _ = parser.ParseFile(s.fset, file, nil, parser.SkipObjectResolution)
		s.files[file] = parsed
	}
	if parsed == nil {
		return nil, nil
	}
	var holder *ast.FuncDecl
	for _, decl := range parsed.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil &&
			s.fset.Position(fn.Pos()).Line <= line && line <= s.fset.Position(fn.End()).Line {
			holder = fn
		}
	}
	if holder == nil {
		return nil, nil
	}
	seen := map[string]int{}
	ordinals := map[string]int{}
	values := map[string]bool{}
	ast.Inspect(holder.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && s.fset.Position(sel.Sel.Pos()).Line == line {
			values[sel.Sel.Name] = true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		case *ast.Ident:
			name = fun.Name
		case *ast.IndexExpr:
			if sel, ok := fun.X.(*ast.SelectorExpr); ok {
				name = sel.Sel.Name
			} else if id, ok := fun.X.(*ast.Ident); ok {
				name = id.Name
			}
		}
		if name == "" {
			return true
		}
		if s.fset.Position(call.Pos()).Line <= line && line <= s.fset.Position(call.End()).Line {
			if _, first := ordinals[name]; !first {
				ordinals[name] = seen[name]
			}
		}
		seen[name]++
		return true
	})
	return ordinals, values
}
