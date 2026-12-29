package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	blockTextsTable = "document_block_texts"
	repositoryRoot  = "../../../.."
)

type tableUse struct{ words, reason string }

var blockTextsUses = map[string][]tableUse{
	"packages/envoy/internal/dispatch/asof/shadows.go": {
		{"document_block_texts", "the list of the tables a read at a cut may use, which the view reads for it"},
	},
	"packages/envoy/internal/dispatch/refs/refstest/block_texts.go": {
		{"document_block_texts", "the table their plans must read by its key"},
	},
	"packages/envoy/internal/dispatch/refs/block_text_compaction.go": {
		{"document_block_texts", "the writer scans the physical rows to find whole past texts"},
		{"document_block_texts", "the writer checks for the later row that makes a text past"},
		{"document_block_texts", "the writer reads the bytes that it will replace with a range"},
		{"document_block_texts", "the writer replaces a verified whole text with its range"},
		{"document_block_texts", "the writer rechecks that a later row still makes the text past"},
	},
	"packages/envoy/scripts/rollback-block-texts.sh": {
		{"from public.document_block_texts", "rollback scans and locks marked rows before restoring their texts"},
		{"from public.document_block_texts", "rollback refuses the rename while any part of a mark remains"},
	},
	"packages/envoy/scripts/rollback_block_texts_test.py": {
		{"from document_block_texts", "the fixture checks that rollback restores the physical texts"},
		{"from document_block_texts", "the fixture checks a save after another upgrade"},
		{"from document_block_texts", "the fixture checks that a corrupt version leaves both marks"},
		{"from document_block_texts", "the fixture checks that a stopped rollback committed one batch"},
		{"from document_block_texts", "the fixture checks that an unpaused pass prevents rollback"},
		{"from document_block_texts", "the fixture checks that a bad batch size changes no row"},
	},
	"packages/envoy/cmd/dispatch-seed/report.go": {
		{"document_block_texts", "the tables whose rows the seed counts"},
		{"document_block_texts", "the row count that the seed compares with its estimate"},
	},
}

const (
	// A string that ends on one line and goes on in the next counts as a space.
	scriptGap   = `(?:\\n|[\s"'\\])`
	scriptTable = `(?:public"?\."?)?document_block_texts\b`
)

var scriptRead = regexp.MustCompile(
	`(?:\b(delete)(?:\\n|\s)` + scriptGap + `*|\b|\\n)(?:from|join|using)` + scriptGap + `+(?:only` + scriptGap + `+)?` +
		`(?:[\w.]+(?:\s+(?:as\s+)?\w+)?\s*,` + scriptGap + `*)*` + scriptTable +
		`|\bcopy` + scriptGap + `+` + scriptTable + `"?\s*(?:\([^)]*\)\s*)?to\b`)

// scriptReads gives the reads of the table in a lower-case text that is not Go, one a line. A list
// of names, an insert and a delete are no reads.
func scriptReads(says string) string {
	var reads strings.Builder
	for _, found := range scriptRead.FindAllStringSubmatch(says, -1) {
		if found[1] == "" {
			reads.WriteString(strings.Join(strings.Fields(found[0]), " ") + "\n")
		}
	}
	return reads.String()
}

func blockTextsNamed(root string, directories ...string) (map[string]string, error) {
	named := map[string]string{}
	read := 0
	for _, directory := range directories {
		err := filepath.WalkDir(filepath.Join(root, directory), func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if slices.Contains([]string{"testdata", "node_modules", "dist", "migrations"}, name) {
					return filepath.SkipDir
				}
				return nil
			}
			if !slices.Contains([]string{".go", ".js", ".mjs", ".py", ".sh", ".sql", ".ts", ".tsx", ".txt"}, filepath.Ext(name)) ||
				strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, ".test.ts") || strings.HasSuffix(name, ".test.tsx") {
				return nil
			}
			source, err := os.ReadFile(at)
			if err != nil {
				return err
			}
			read++
			says := strings.ToLower(string(source))
			if !strings.Contains(says, blockTextsTable) {
				return nil
			}
			if filepath.Ext(name) != ".go" {
				says = scriptReads(says)
			} else {
				if says, err = stringLiterals(at, source); err != nil {
					return err
				}
				says = strings.ToLower(says)
			}
			if strings.Contains(says, blockTextsTable) {
				relative, err := filepath.Rel(root, at)
				if err != nil {
					return err
				}
				named[filepath.ToSlash(relative)] = says
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", directory, err)
		}
	}
	if read == 0 {
		return nil, fmt.Errorf("no source file below %q in %s", directories, root)
	}
	return named, nil
}

func stringLiterals(at string, source []byte) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), at, source, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	var says strings.Builder
	ast.Inspect(file, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				says.WriteString(text + "\n")
			}
		}
		return true
	})
	return says.String(), nil
}

func judgeBlockTexts(named map[string]string, uses map[string][]tableUse) []string {
	var problems []string
	for _, file := range slices.Sorted(maps.Keys(uses)) {
		for _, use := range uses[file] {
			without := strings.Replace(named[file], use.words, "\n", 1)
			if without == named[file] {
				problems = append(problems, fmt.Sprintf("%s no longer says %q (%s): take the entry out of blockTextsUses", file, use.words, use.reason))
			}
			named[file] = without
		}
	}
	for _, file := range slices.Sorted(maps.Keys(named)) {
		for line := range strings.Lines(named[file]) {
			if strings.Contains(line, blockTextsTable) {
				problems = append(problems, fmt.Sprintf("%s says %q: read a block's text through the view document_block_history", file, strings.TrimSpace(line)))
			}
		}
	}
	return problems
}

func TestABlocksTextIsReadThroughItsView(t *testing.T) {
	t.Parallel()
	named, err := blockTextsNamed(repositoryRoot, "packages/envoy", "packages/dispatch", "scripts")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range judgeBlockTexts(named, blockTextsUses) {
		t.Error(problem)
	}
}

func TestTheScanFindsAReadPastTheView(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for at, contents := range map[string]string{
		"server/read.go":            "package server\n\nconst read = `select text from document_block_texts`\n",
		"server/built.go":           "package server\n\nconst table = \"document_block_texts\"\n\nvar read = \"select text from \" + table\n",
		"server/capitals.go":        "package server\n\nconst read = `SELECT text FROM DOCUMENT_BLOCK_TEXTS`\n",
		"server/comment.go":         "package server\n\n// document_block_texts holds the texts.\nconst read = `select text from document_block_history`\n",
		"server/writer.go":          "package server\n\nconst write = `insert into document_block_texts`\n\nconst read = `select max(version) from document_block_texts`\n",
		"server/plant_test.go":      "package server\n\nconst plant = `insert into document_block_texts`\n",
		"server/migrations/1.sql":   "create table document_block_texts ();\n",
		"server/testdata/dump.sql":  "copy document_block_texts from stdin;\n",
		"web/node_modules/a/one.ts": "sql`select text from document_block_texts`;\n",
		"web/e2e/read.ts":           "sql`select text from document_block_texts`;\n",
		"web/e2e/read.test.ts":      "sql`select text from document_block_texts`;\n",
		"scripts/read.sh":           "psql -c 'select text from document_block_texts'\n",
		"scripts/lines.py":          "read = (\"select h.text\\nfrom artifacts a,\\n\"\n        \"document_block_texts h\")\n",
		"scripts/wrapped.sql":       "select text\nFROM\n  public.document_block_texts;\n",
		"scripts/names.py":          "tables = [\"artifacts\", \"document_block_texts\"]\nload = \"insert into document_block_texts values (%s)\"\nclear = \"delete from document_block_texts\"\n",
	} {
		writeFile(t, filepath.Join(root, at), contents)
	}
	named, err := blockTextsNamed(root, "server", "web", "scripts")
	if err != nil {
		t.Fatal(err)
	}
	problems := judgeBlockTexts(named, map[string][]tableUse{
		"server/writer.go": {{"insert into document_block_texts", "the writer"}},
		"server/gone.go":   {{"delete from document_block_texts", "a use that is gone"}},
	})
	for index, want := range []string{"server/gone.go no longer", "scripts/lines.py", "scripts/read.sh", "scripts/wrapped.sql", "server/built.go", "server/capitals.go", "server/read.go", `server/writer.go says "select max(version)`, "web/e2e/read.ts"} {
		if index >= len(problems) || !strings.HasPrefix(problems[index], want) {
			t.Fatalf("the scan finds\n%s\nwant its problem %d to start %q", strings.Join(problems, "\n"), index, want)
		}
	}
	if len(problems) != 9 {
		t.Errorf("the scan finds %d problems, want 9:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

func writeFile(t *testing.T, at, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
