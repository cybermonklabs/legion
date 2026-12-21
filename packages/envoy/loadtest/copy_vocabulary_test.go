package main

import (
	"bufio"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// copyServerValues reads, from each package the Dispatch server's command imports from this
// module, directly or through another such package, the server's own values a column may hold:
// each string constant that is one value (no white space, at most 64 bytes) and each JSON field
// name of its types. It follows build constraints as the go command does (build.Default.MatchFile).
func copyServerValues(t *testing.T) map[string]bool {
	t.Helper()
	module := ""
	goMod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatalf("UNKNOWN: read the module's go.mod: %v", err)
	}
	for line := range strings.SplitSeq(string(goMod), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			module = strings.TrimSpace(rest)
		}
	}
	if module == "" {
		t.Fatal("UNKNOWN: the module's go.mod names no module")
	}
	values := map[string]bool{}
	seen := map[string]bool{}
	queue := []string{"../cmd/dispatch"}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("UNKNOWN: read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			if match, err := build.Default.MatchFile(dir, name); err != nil || !match {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("UNKNOWN: parse %s/%s: %v", dir, name, err)
			}
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if rest, ok := strings.CutPrefix(path, module+"/"); ok {
					queue = append(queue, filepath.Join("..", filepath.FromSlash(rest)))
				}
			}
			ast.Inspect(file, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.GenDecl:
					if n.Tok != token.CONST {
						return true
					}
					for _, spec := range n.Specs {
						for _, value := range spec.(*ast.ValueSpec).Values {
							if lit, ok := value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if s, err := strconv.Unquote(lit.Value); err == nil && len(s) <= 64 && !strings.ContainsFunc(s, unicode.IsSpace) {
									values[s] = true
								}
							}
						}
					}
				case *ast.Field:
					if n.Tag == nil {
						return true
					}
					tag, err := strconv.Unquote(n.Tag.Value)
					if err != nil {
						return true
					}
					if name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ","); name != "" && name != "-" {
						values[name] = true
					}
				}
				return true
			})
		}
	}
	if len(seen) < 2 {
		t.Fatalf("UNKNOWN: the server's command imports %d packages of %s, so the test reads none of its values", len(seen)-1, module)
	}
	return values
}

// TestTheCopyKeepsEveryWordOfTheServersCode holds copy_vocabulary.txt, the words the id rule keeps
// in a private row (copyServerVocabulary), to the words of the server's own values
// (copyServerValues): it fails naming each word of the code the file lacks and each word of the
// file no value of the code holds. LOADTEST_WRITE_VOCABULARY=1 writes the file from the code.
func TestTheCopyKeepsEveryWordOfTheServersCode(t *testing.T) {
	words := map[string]bool{}
	for value := range copyServerValues(t) {
		for _, word := range copyWords(value) {
			words[word] = true
		}
	}
	if os.Getenv("LOADTEST_WRITE_VOCABULARY") == "1" {
		f, err := os.Create("copy_vocabulary.txt")
		if err != nil {
			t.Fatal(err)
		}
		w := bufio.NewWriter(f)
		for _, word := range slices.Sorted(maps.Keys(words)) {
			if _, err := w.WriteString(word + "\n"); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d words to copy_vocabulary.txt", len(words))
		return
	}
	for _, word := range slices.Sorted(maps.Keys(words)) {
		if !copyServerVocabulary[word] {
			t.Errorf("the server's code holds the word %q, which copy_vocabulary.txt lacks: the id rule would replace it in a private row", word)
		}
	}
	for _, word := range slices.Sorted(maps.Keys(copyServerVocabulary)) {
		if !words[word] {
			t.Errorf("copy_vocabulary.txt holds the word %q, which no value of the server's code holds", word)
		}
	}
}
