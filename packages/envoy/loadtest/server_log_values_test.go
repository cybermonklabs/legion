package main

import (
	"go/ast"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/gosource"
)

func serverWords(t *testing.T, source, prefix string, except ...string) []string {
	t.Helper()
	path := filepath.Join("..", filepath.FromSlash(source))
	var files []*ast.File
	var err error
	if strings.HasSuffix(path, ".go") {
		files = make([]*ast.File, 1)
		files[0], err = gosource.ParseFile(token.NewFileSet(), path, nil)
	} else {
		files, err = gosource.ParseDir(token.NewFileSet(), path, gosource.BuildSelected)
	}
	if err != nil {
		t.Fatal(err)
	}
	var decls []ast.Decl
	for _, file := range files {
		decls = append(decls, file.Decls...)
	}
	values := map[string]ast.Expr{}
	for _, decl := range decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			spec := spec.(*ast.ValueSpec)
			for i, name := range spec.Names {
				if i < len(spec.Values) {
					values[name.Name] = spec.Values[i]
				}
			}
		}
	}
	var words []string
	for name, value := range values {
		if len(name) < len(prefix) || !strings.EqualFold(name[:len(prefix)], prefix) || slices.Contains(except, name) {
			continue
		}
		if other, ok := value.(*ast.Ident); ok {
			value = values[other.Name]
		}
		literal, ok := value.(*ast.BasicLit)
		if !ok {
			t.Fatalf("%s's %s is no word of its own", source, name)
		}
		word, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		words = append(words, word)
	}
	if len(words) == 0 {
		t.Fatalf("%s holds no constant %s...", source, prefix)
	}
	return words
}

func wordsApart(server map[string][]string, listed map[string][]string) []string {
	var apart []string
	for _, field := range slices.Sorted(maps.Keys(server)) {
		for _, word := range server[field] {
			if !slices.Contains(listed[field], word) {
				apart = append(apart, "the server writes "+field+"="+word+", which is on no list")
			}
		}
		for _, word := range listed[field] {
			if !slices.Contains(server[field], word) {
				apart = append(apart, "the list holds "+field+"="+word+", which the server does not write")
			}
		}
	}
	return apart
}

// TestSearchExtractListsHoldEachWordOfTheServersSource: the control takes each word out of its list in turn.
func TestSearchExtractListsHoldEachWordOfTheServersSource(t *testing.T) {
	t.Parallel()
	const core = "internal/dispatch/api/core"
	const search, record = core + "/search.go", core + "/search_record.go"
	shapes := serverWords(t, core, "searchShape", "searchShapeVectors")
	vectors := serverWords(t, search, "searchShapeVectors")[0]
	for _, shape := range slices.Clone(shapes) {
		if strings.HasPrefix(shape, "meaning-") {
			shapes = append(shapes, shape+vectors)
		}
	}
	server := map[string][]string{
		searchDegradedField:       serverWords(t, "internal/contracts/generated.go", "SearchDegraded"),
		searchMeaningPartialField: serverWords(t, record, "SearchCause", "SearchCauseSlotsBusy"),
		searchShapeField:          shapes,
		searchFallbackField:       serverWords(t, search, "searchFallback"),
	}
	if apart := wordsApart(server, searchExtractValues); len(apart) > 0 {
		t.Errorf("the lists and the server's source differ:\n%s", strings.Join(apart, "\n"))
	}
	for field, words := range searchExtractValues {
		for i := range words {
			short := maps.Clone(searchExtractValues)
			short[field] = slices.Delete(slices.Clone(words), i, i+1)
			if len(wordsApart(server, short)) != 1 {
				t.Errorf("without %s=%s the lists and the source do not differ by one word", field, words[i])
			}
		}
	}
}
