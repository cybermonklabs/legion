package conversationnodes

import (
	"embed"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

//go:embed *.go
var conversationSources embed.FS

func TestConversationNodesImportsNoAPIPackage(t *testing.T) {
	files, err := conversationSources.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	inspected := 0
	for _, file := range files {
		if strings.HasSuffix(file.Name(), "_test.go") {
			continue
		}
		source, err := conversationSources.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file.Name(), source, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		inspected++
		for _, entry := range tree.Imports {
			path, err := strconv.Unquote(entry.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			const api = "github.com/sjawhar/envoy/internal/dispatch/api"
			if path == api || strings.HasPrefix(path, api+"/") {
				t.Errorf("%s imports the HTTP package %s", file.Name(), path)
			}
		}
	}
	if inspected == 0 {
		t.Fatal("this build provided no conversation node source files")
	}
}
