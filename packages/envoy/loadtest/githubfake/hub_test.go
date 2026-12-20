package githubfake_test

import (
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// The live delivery hub is the non-test files of hubPackage whose names match hubFiles.
const (
	hubPackage = "internal/dispatch/api"
	hubFiles   = "delivery_live_hub*.go"
)

// hubFilesOf is the hub's files in the server's code.
func hubFilesOf(code *serverCode) []*codeFile {
	var files []*codeFile
	if pkg := code.pkgs[code.module+"/"+hubPackage]; pkg != nil {
		for _, file := range pkg.files {
			if matched, _ := filepath.Match(hubFiles, filepath.Base(code.fset.Position(file.file.Pos()).Filename)); matched {
				files = append(files, file)
			}
		}
	}
	return files
}

// gitHubClients is each package the server's code reaches GitHub through, by import path, with
// why: go-github, the outside package the server's clients build their requests with
// (apiBaseFlow.builders); each package of the server that builds requests on the API base
// (apiBaseFlow.clients), and each that imports go-github; and the server's GitHub proxy.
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
// proxy, each found from the server's code.
func TestTheHubsFilesImportNoGitHubClient(t *testing.T) {
	t.Parallel()
	code := readingOf(t).code
	files := hubFilesOf(code)
	if len(files) == 0 {
		t.Fatalf("UNKNOWN: %s holds no file %s", hubPackage, hubFiles)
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
			if why, ok := clients[path]; ok {
				t.Errorf("%s imports %s, a GitHub client: %s", code.position(spec), path, why)
			}
		}
	}
}
