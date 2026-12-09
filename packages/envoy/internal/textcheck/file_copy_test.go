package textcheck

//ci:reads packages/envoy/** TestEveryCreatedDatabaseIsAFileCopy walks every .go file under packages/envoy (../.., infra included)

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// This diagnostic WAL_LOG branch requires every database creation to name strategy wal_log and
// rejects strategy file_copy on the same line. The test keeps its before-side name so both sides
// run the same guards (docs/testing/a-database-a-go-test-creates.md).
// The check reads every Go file of the module, tests included, since most such statements live in
// a test's own helper. Comments are not read. storetest's own test measures what one clone writes.
func TestEveryCreatedDatabaseIsAFileCopy(t *testing.T) {
	t.Parallel()
	if offences := creationsWithoutWALLog(t, "../.."); len(offences) > 0 {
		t.Fatalf("%d database creations do not use the diagnostic branch's WAL_LOG strategy:\n\t%s\n"+
			"write `strategy wal_log`, and no `strategy file_copy`, on the line that opens each one (docs/testing/a-database-a-go-test-creates.md)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}

// creationsWithoutWALLog names, as file:line, every line under root that holds a string literal
// opening a database's creation and either no literal holding strategy wal_log or a literal
// holding strategy file_copy. Comments are not literals, so prose about the statement is not read.
func creationsWithoutWALLog(t *testing.T, root string) []string {
	t.Helper()
	opening := "create" + " database" // written apart so this file holds no opening of its own
	var offences []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "node_modules" || name == "vendor" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files := token.NewFileSet()
		file := files.AddFile(path, files.Base(), len(source))
		var lex scanner.Scanner
		lex.Init(file, source, nil, 0)
		opens, logs, copies := map[int]bool{}, map[int]bool{}, map[int]bool{}
		for {
			position, kind, literal := lex.Scan()
			if kind == token.EOF {
				break
			}
			if kind != token.STRING {
				continue
			}
			text, err := strconv.Unquote(literal)
			if err != nil {
				text = literal
			}
			text = strings.ToLower(text)
			line := files.Position(position).Line
			if strings.Contains(text, opening) {
				opens[line] = true
			}
			if strings.Contains(text, "strategy wal_log") {
				logs[line] = true
			}
			if strings.Contains(text, "strategy file_copy") {
				copies[line] = true
			}
		}
		for line := range opens {
			if !logs[line] || copies[line] {
				offences = append(offences, filepath.ToSlash(path)+":"+strconv.Itoa(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	slices.Sort(offences)
	return offences
}
