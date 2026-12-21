package storeaudit_test

import (
	"bufio"
	"encoding/json"
	"errors"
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
	Time    int64  `json:"time_unix_nano"`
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

// unrecorded is each store request a server showed that no record holds: no record on that store
// whose call can send that verb (Decision 4's cross-check, by store and verb, not by count).
func unrecorded(requested map[storeVerb]bool, records []siteRecord) []string {
	var missing []string
	for request := range requested {
		if !slices.ContainsFunc(records, func(r siteRecord) bool {
			return r.Store == request.store && slices.Contains(r.verbs(), request.verb)
		}) {
			missing = append(missing, request.String())
		}
	}
	slices.Sort(missing)
	return missing
}

// recordsOn is each distinct call path of records on store, one a line: the record's call, then its
// frames' functions outward, for a failure that names a site no record reached.
func recordsOn(records []siteRecord, store string) string {
	var paths []string
	for _, r := range records {
		if r.Store != store {
			continue
		}
		path := []string{r.Package + "." + r.Type + "." + r.Method + r.Subject}
		for _, frame := range r.Frames {
			path = append(path, frame.Function)
		}
		if line := strings.Join(path, " <- "); !slices.Contains(paths, line) {
			paths = append(paths, line)
		}
	}
	return strings.Join(paths, "\n")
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

// attribute finds each record's sites in the register: each frame, outward from the callee, whose
// package and function hold a site of the record's store whose callee the frame's line calls,
// with the ordinal of that call among the function's calls of that callee, read from the
// function's syntax alone. A request reaches each such site on its stack: the register lists a
// call that leads to a request in the function that makes it, at each level. It answers each site
// found.
func attribute(t *testing.T, list storesites.List, p storesites.Process, records []siteRecord) map[storesites.SiteKey]bool {
	t.Helper()
	mainPackage := modulePath + "/cmd/listener"
	if p.Command[0] == "envoy-dispatch" {
		mainPackage = modulePath + "/cmd/dispatch"
	}
	sources := &syntax{files: map[string]*ast.File{}, fset: token.NewFileSet()}
	reached := map[storesites.SiteKey]bool{}
	for _, r := range records {
		for _, frame := range r.Frames {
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
			names, ordinals := sources.callsAt(pkg, frame.File, frame.Line)
			var found *storesites.Site
			for i, site := range candidates {
				name := calleeName(site.Call)
				ordinal, calls := ordinals[name]
				if calls && slices.Contains(names, name) && site.Ordinal == ordinal {
					found = &candidates[i]
					break
				}
			}
			if found == nil {
				for i, site := range candidates {
					if slices.Contains(names, calleeName(site.Call)) {
						found = &candidates[i]
						break
					}
				}
			}
			if found != nil {
				reached[found.SiteKey] = true
			}
		}
	}
	return reached
}

// syntax reads the module's sources for attribute.
type syntax struct {
	fset  *token.FileSet
	files map[string]*ast.File
}

// callsAt answers the names of the calls on line of the file of package pkg named by path, and,
// for each name, the ordinal of the first call of that name on the line among the calls of that
// name in the declared function that holds the line, in source order.
func (s *syntax) callsAt(pkg, path string, line int) ([]string, map[string]int) {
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
	var names []string
	seen := map[string]int{}
	ordinals := map[string]int{}
	ast.Inspect(holder.Body, func(n ast.Node) bool {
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
				names = append(names, name)
				ordinals[name] = seen[name]
			}
		}
		seen[name]++
		return true
	})
	return names, ordinals
}
