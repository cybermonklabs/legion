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
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	blockTextsTable = "document_block_texts"
	repositoryRoot  = "../../../.."
)

// tableUse is one place that may name document_block_texts: its words, with the name in them, and why.
type tableUse struct{ words, reason string }

// blockTextsUses are the places that may name document_block_texts, by file. Any other reader asks the
// view document_block_history: a later release stores an old text as a range of its version's Markdown,
// and a reader of the table would then take that block for removed.
var blockTextsUses = map[string][]tableUse{
	"packages/envoy/internal/dispatch/refs/blocks.go": {
		{"insert into document_block_texts (artifact_id, block_id, version, text)", "the block index, the table's one writer"},
	},
	"packages/envoy/internal/dispatch/api/block_cut_hook.go": {
		{"update document_block_texts t set text = $3", "the test hook, which cuts a stored text"},
		{"and t.version = (select max(held.version) from document_block_texts held where", "the row that update cuts"},
		{"delete from document_block_texts where artifact_id = $1 and block_id = $2", "the test hook, which takes a block's texts out"},
	},
	"packages/envoy/internal/dispatch/asof/shadows.go": {
		{"document_block_texts", "the list of the tables a read at a cut may use, which the view reads for it"},
	},
	"packages/envoy/internal/dispatch/refs/refstest/block_texts.go": {
		{"insert into document_block_texts (artifact_id, block_id, version, text)", "the history the tests of the reads write"},
		{"document_block_texts", "the table their plans must read by its key"},
	},
	"packages/envoy/cmd/dispatch-seed/report.go": {
		{"document_block_texts", "the tables whose rows the seed counts"},
		{"document_block_texts", "the row count that the seed compares with its estimate"},
	},
	"packages/envoy/scripts/corpus-copy-tables.txt": {
		{"\ndocument_block_texts\n", "the corpus copy, which takes the whole table"},
	},
	"packages/envoy/scripts/card_questions.py": {
		{"insert into document_block_texts (artifact_id, block_id, version, text)", "the load of a corpus, which fills the table"},
	},
	"scripts/search-measure/copy_run.py": {
		{`"document_block_texts": ("document", "artifact_id")`, "the key of the rows a restore deletes"},
	},
}

// blockTextsNamed answers what each file below directories that names the table says: a Go file its
// string literals, one a line, and any other source its whole text. It leaves out tests and their
// data, which plant and check rows, and the migrations, which define the table.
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
			says := string(source)
			if strings.Contains(says, blockTextsTable) && filepath.Ext(name) == ".go" {
				if says, err = stringLiterals(at, source); err != nil {
					return err
				}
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

// judgeBlockTexts takes each use out of what its file says once, and answers the uses no file has and
// the lines that still name the table.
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
		"server/comment.go":         "package server\n\n// document_block_texts holds the texts.\nconst read = `select text from document_block_history`\n",
		"server/writer.go":          "package server\n\nconst write = `insert into document_block_texts`\n\nconst read = `select max(version) from document_block_texts`\n",
		"server/plant_test.go":      "package server\n\nconst plant = `insert into document_block_texts`\n",
		"server/migrations/1.sql":   "create table document_block_texts ();\n",
		"server/testdata/dump.sql":  "copy document_block_texts from stdin;\n",
		"web/node_modules/a/one.ts": "sql`select text from document_block_texts`;\n",
		"web/e2e/read.ts":           "sql`select text from document_block_texts`;\n",
		"web/e2e/read.test.ts":      "sql`select text from document_block_texts`;\n",
		"scripts/read.sh":           "psql -c 'select text from document_block_texts'\n",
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
	for index, want := range []string{"server/gone.go no longer", "scripts/read.sh", "server/built.go", "server/read.go", `server/writer.go says "select max(version)`, "web/e2e/read.ts"} {
		if index >= len(problems) || !strings.HasPrefix(problems[index], want) {
			t.Fatalf("the scan finds\n%s\nwant its problem %d to start %q", strings.Join(problems, "\n"), index, want)
		}
	}
	if len(problems) != 6 {
		t.Errorf("the scan finds %d problems, want 6:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}
