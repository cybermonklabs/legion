package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/envoy/internal/gosource"
)

const copyTargetVocabulary = "testdata/fillcompat/f860341/vocabulary.txt"

var (
	copyAPICodes   = map[string]bool{"both": true, "renamed": true, "v2Only": true, "v1Only": true, "statusFromCall": true}
	copyStatusWord = regexp.MustCompile(`^[A-Z][A-Z_]+$`)
)

func copyValueLiteral(expr ast.Expr) string {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil || len(s) > 64 || strings.ContainsFunc(s, unicode.IsSpace) {
		return ""
	}
	return s
}

func copyJSONName(field *ast.Field) (name string, tagged bool) {
	if field.Tag == nil {
		return "", false
	}
	tag, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return "", false
	}
	value, tagged := reflect.StructTag(tag).Lookup("json")
	name, _, _ = strings.Cut(value, ",")
	return name, tagged
}

func copyUntaggedFields(files []*ast.File) []string {
	structs := map[string]*ast.StructType{}
	var queue []*ast.StructType
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.TypeSpec:
				if s, ok := n.Type.(*ast.StructType); ok {
					structs[n.Name.Name] = s
				}
			case *ast.StructType:
				if slices.ContainsFunc(n.Fields.List, func(field *ast.Field) bool { _, tagged := copyJSONName(field); return tagged }) {
					queue = append(queue, n)
				}
			}
			return true
		})
	}
	var names []string
	seen := map[*ast.StructType]bool{}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		if seen[s] {
			continue
		}
		seen[s] = true
		for _, field := range s.Fields.List {
			name, _ := copyJSONName(field)
			exported := slices.DeleteFunc(slices.Clone(field.Names), func(ident *ast.Ident) bool { return !ident.IsExported() })
			if name == "-" || len(field.Names) > 0 && len(exported) == 0 {
				continue
			}
			if name == "" {
				for _, ident := range exported {
					names = append(names, ident.Name)
				}
			}
			ast.Inspect(field.Type, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.SelectorExpr:
					return false
				case *ast.StructType:
					queue = append(queue, n)
				case *ast.Ident:
					if held := structs[n.Name]; held != nil {
						queue = append(queue, held)
					}
				}
				return true
			})
		}
	}
	return names
}

func copyServerValues(t *testing.T, root string) map[string]bool {
	t.Helper()
	module := ""
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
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
	keep := func(literals ...ast.Expr) {
		for _, literal := range literals {
			values[copyValueLiteral(literal)] = true
		}
	}
	keepStatusWords := func(compared ...ast.Expr) {
		for _, expr := range compared {
			if s := copyValueLiteral(expr); copyStatusWord.MatchString(s) {
				values[s] = true
			}
		}
	}
	queue := []string{filepath.Join(root, "cmd", "dispatch")}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		files, err := gosource.ParseDir(token.NewFileSet(), dir, gosource.BuildSelected)
		if err != nil {
			t.Fatalf("UNKNOWN: %v", err)
		}
		for _, name := range copyUntaggedFields(files) {
			values[name] = true
		}
		for _, file := range files {
			for _, spec := range file.Imports {
				path, _ := strconv.Unquote(spec.Path.Value)
				if rest, ok := strings.CutPrefix(path, module+"/"); ok {
					queue = append(queue, filepath.Join(root, filepath.FromSlash(rest)))
				}
			}
			ast.Inspect(file, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.GenDecl:
					if n.Tok != token.CONST {
						return true
					}
					for _, spec := range n.Specs {
						keep(spec.(*ast.ValueSpec).Values...)
					}
				case *ast.CallExpr:
					if fn, ok := n.Fun.(*ast.Ident); ok && file.Name.Name == "apicode" && copyAPICodes[fn.Name] {
						keep(n.Args...)
					}
				case *ast.CaseClause:
					keepStatusWords(n.List...)
				case *ast.BinaryExpr:
					if n.Op == token.EQL || n.Op == token.NEQ {
						keepStatusWords(n.X, n.Y)
					}
				case *ast.Field:
					if n.Tag == nil {
						return true
					}
					tag, err := strconv.Unquote(n.Tag.Value)
					if err != nil {
						return true
					}
					if name, _ := copyJSONName(n); name != "" && name != "-" {
						values[name] = true
					}
					for value := range strings.FieldsFuncSeq(reflect.StructTag(tag).Get("enum"), func(r rune) bool { return r == ',' || r == '|' }) {
						values[value] = true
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

func copyCodeWords(t *testing.T, root string) map[string]bool {
	t.Helper()
	words := map[string]bool{}
	for value := range copyServerValues(t, root) {
		for _, word := range copyWords(value) {
			words[word] = true
		}
	}
	return words
}

func writeCopyWords(t *testing.T, path string, words map[string]bool) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(slices.Sorted(maps.Keys(words)), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d words to %s", len(words), path)
}

// copyWordsSince holds the words that copy_vocabulary.txt need not hold. Its head says which these are.
const copyWordsSince = "testdata/copy_words_since.txt"

func copySinceWords(text string) map[string]bool {
	words := map[string]bool{}
	for line := range strings.Lines(text) {
		if word := strings.TrimSpace(line); word != "" && !strings.HasPrefix(word, "#") {
			words[word] = true
		}
	}
	return words
}

// copyWordFailures holds the two lists to the words of the code: each word stands in one of them, and since
// holds none that the code lacks.
func copyWordFailures(code, kept, since map[string]bool) []string {
	var failures []string
	for _, word := range slices.Sorted(maps.Keys(code)) {
		if !kept[word] && !since[word] {
			failures = append(failures, fmt.Sprintf("the server's code, or the target server's, holds the word %q, which copy_vocabulary.txt lacks: the id rule would replace it in a private row. "+
				"Add it there, which asks for a new scrub of every copy, or to %s where no scrubbed dump can hold it", word, copyWordsSince))
		}
	}
	for _, word := range slices.Sorted(maps.Keys(since)) {
		if kept[word] {
			failures = append(failures, fmt.Sprintf("the word %q stands in copy_vocabulary.txt and in %s: delete it from the second", word, copyWordsSince))
		}
		if !code[word] {
			failures = append(failures, fmt.Sprintf("no code holds the word %q of %s", word, copyWordsSince))
		}
	}
	return failures
}

func TestAWordOfTheServersCodeStandsInOneList(t *testing.T) {
	t.Parallel()
	set := func(words string) map[string]bool {
		held := map[string]bool{}
		for word := range strings.FieldsSeq(words) {
			held[word] = true
		}
		return held
	}
	for _, c := range []struct{ code, kept, since, want string }{
		{"weir lock", "weir", "lock", ""},
		{"weir lock", "weir", "", "lock"},
		{"weir lock", "weir lock", "lock", "lock"},
		{"weir", "weir", "lock", "lock"},
	} {
		failures := copyWordFailures(set(c.code), set(c.kept), copySinceWords("# lock\n"+c.since+"\n"))
		if (c.want == "") != (len(failures) == 0) || len(failures) > 1 || c.want != "" && !strings.Contains(failures[0], `"`+c.want+`"`) {
			t.Errorf("the code's words %q against %q and %q: %q, want a failure for %q", c.code, c.kept, c.since, failures, c.want)
		}
	}
}

// TestTheCopyKeepsEveryWordOfTheServersCode holds copy_vocabulary.txt, the words the id rule keeps
// in a private row (copyServerVocabulary), and copyWordsSince to the words of the server's own values
// (copyServerValues) and of the target server's, which copyTargetVocabulary records.
// LOADTEST_WRITE_VOCABULARY=1 writes the file, and where LOADTEST_SERVER_SOURCE names packages/envoy
// of a checkout of the target server, it first records that server's words.
func TestTheCopyKeepsEveryWordOfTheServersCode(t *testing.T) {
	t.Parallel()
	write := os.Getenv("LOADTEST_WRITE_VOCABULARY") == "1"
	if source := os.Getenv("LOADTEST_SERVER_SOURCE"); write && source != "" {
		writeCopyWords(t, copyTargetVocabulary, copyCodeWords(t, source))
	}
	words := copyCodeWords(t, "..")
	target, err := os.ReadFile(copyTargetVocabulary)
	if err != nil {
		t.Fatalf("UNKNOWN: read the target server's words: %v", err)
	}
	for _, word := range strings.Fields(string(target)) {
		words[word] = true
	}
	if write {
		writeCopyWords(t, "copy_vocabulary.txt", words)
		return
	}
	later, err := os.ReadFile(copyWordsSince)
	if err != nil {
		t.Fatalf("UNKNOWN: read the words of later code: %v", err)
	}
	for _, failure := range copyWordFailures(words, copyServerVocabulary, copySinceWords(string(later))) {
		t.Error(failure)
	}
}

// TestTheCopyKeepsTheTargetServersWords holds copy_vocabulary.txt to words that server f860341
// writes into columns the id rule reads: refusal codes, JSON keys, enum values and the states GitHub
// gives it. A server reads another value where the rule replaces one in a private row.
func TestTheCopyKeepsTheTargetServersWords(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ column, words string }{
		{"check_state_sets.pull_checks", "pulls"},
		{"issue_close_requests.code", "CLOSE CHILD DEFECT OPEN PENDING PULL REVISION"},
		{"merge_bot_merges.failure_plan", "attempted"},
		{"workflow_nodes.plan_cancellation_answers", "archives cancellations attests workspace defect qualified guidance worktree"},
		{"workflow_plan_cancellation_answers.answer", "archives cancellations attests workspace defect qualified guidance worktree"},
		{"workflow_run_launches.end_result", "checkout"},
		{"workflow_run_launches.placement", "workspace worktree"},
		{"workflow_run_launches.review_comparison", "proved ancestor"},
		{"workflow_run_launches.scope_end", "attested"},
		{"workflow_run_report_refusals.code", "RUN BODY CAP EXCEEDED"},
		{"workflow_run_reports.protected_test_evidence", "Delivery CheckRepository Finalization Serial Inputs Head Base Merge Number Attests"},
		{"workflow_task_attempts.task", "implementation implementer joiner joining review reviewer testing"},
		{"workflow_task_github_readiness_owed.basis", "Approvals CodeOwners LastPushApproval ThreadResolution RequiredReviewers Read CheckApps MergeQueue REVIEW REQUIRED CHANGES REQUESTED SUCCESS FAILURE COMPLETED"},
	} {
		for word := range strings.FieldsSeq(held.words) {
			if !copyServerVocabulary[word] {
				t.Errorf("%s holds the word %q, which copy_vocabulary.txt lacks", held.column, word)
			}
		}
	}
}
