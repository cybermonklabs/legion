package githubfake_test

import (
	"go/ast"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

const (
	hubPackage        = "internal/dispatch/api/core"
	hubStarterPackage = "internal/dispatch/api/core/requestkit"
	hubFiles          = "delivery_live_hub*.go"
	hubType           = "DeliveryHub"
)

func hubFilesOf(code *serverCode, rel string) []*codeFile {
	var files []*codeFile
	if pkg := code.pkgs[code.module+"/"+rel]; pkg != nil {
		for _, file := range pkg.files {
			if matched, _ := filepath.Match(hubFiles, filepath.Base(code.fset.Position(file.file.Pos()).Filename)); matched {
				files = append(files, file)
			}
		}
	}
	return files
}

func usesBeyondTheHub(code *serverCode, file *codeFile) []string {
	hub, files := code.pkgs[code.module+"/"+hubPackage], hubFilesOf(code, hubPackage)
	declared := map[string]bool{}
	for name, decl := range hub.types {
		declared[name] = slices.Contains(files, decl.file)
	}
	for name, decl := range hub.values {
		declared[name] = slices.Contains(files, decl.file)
	}
	for name, fn := range hub.funcs {
		declared[name] = slices.Contains(files, fn.file)
	}
	if held, _ := code.structOf(typeRef{hub.path, hubType}); held != nil {
		for _, field := range held.Fields.List {
			if pointer, ok := field.Type.(*ast.StarExpr); ok {
				if name, ok := pointer.X.(*ast.Ident); ok {
					declared[name.Name] = true
				}
			}
		}
	}
	var beyond []string
	ast.Inspect(file.file, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			if from, ok := selector.X.(*ast.Ident); ok && file.imports[from.Name] == hub.path && !declared[selector.Sel.Name] {
				beyond = append(beyond, code.position(selector)+" uses "+from.Name+"."+selector.Sel.Name)
			}
		}
		return true
	})
	return beyond
}

func gitHubClients(code *serverCode) map[string]string {
	clients := map[string]string{}
	for builder := range code.apiBase.builders {
		clients[builder] = "go-github, which the server's GitHub clients build their requests with"
	}
	for _, pkg := range code.pkgs {
		for _, file := range pkg.files {
			for _, path := range file.imports {
				if code.apiBase.builders[path] {
					clients[pkg.path] = "it imports go-github (" + path + ")"
				}
			}
		}
	}
	for rel, at := range code.apiBase.clients {
		clients[code.module+"/"+rel] = "it builds requests on " + apiBaseSetting + " (" + at[0] + ")"
	}
	clients[code.module+"/"+proxyPackage] = "the server's GitHub proxy, which forwards the web app's reads to GitHub (" + proxyREST + ")"
	return clients
}

// The live hub's files import no GitHub client (R15): neither go-github, nor a package of the
// server that builds requests on DISPATCH_GITHUB_API_BASE or imports go-github, nor the GitHub
// proxy, each found from the server's code. The hub's own package also holds the CI record's reads,
// which import go-github, so the file that starts the hub from outside that package uses only what
// the hub's files there declare, and the types that the hub's own fields hold.
func TestTheHubsFilesImportNoGitHubClient(t *testing.T) {
	t.Parallel()
	code := readingOf(t).code
	var files []*codeFile
	for _, rel := range []string{hubPackage, hubStarterPackage} {
		held := hubFilesOf(code, rel)
		if len(held) == 0 {
			t.Fatalf("UNKNOWN: %s holds no file %s", rel, hubFiles)
		}
		files = append(files, held...)
	}
	clients := gitHubClients(code)
	if len(code.apiBase.builders) == 0 {
		t.Errorf("UNKNOWN: no GitHub client of the server's builds a request with go-github that this reading finds, so go-github is not among the clients: %v", slices.Sorted(maps.Keys(clients)))
	}
	for _, path := range slices.Sorted(maps.Keys(clients)) {
		t.Logf("a GitHub client: %s: %s", path, clients[path])
	}
	for _, file := range files {
		for _, spec := range file.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			why, ok := clients[path]
			switch {
			case !ok:
			case path == code.module+"/"+hubPackage:
				for _, use := range usesBeyondTheHub(code, file) {
					t.Errorf("%s, which no file %s of %s declares and no field of its hub holds, and that package is a GitHub client: %s", use, hubFiles, path, why)
				}
			default:
				t.Errorf("%s imports %s, a GitHub client: %s", code.position(spec), path, why)
			}
		}
	}
}
