package tools

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
)

// golangciIssue is one issue of a golangci-lint JSON report: its linter, its file relative to the
// module, its line and its text.
type golangciIssue struct {
	linter, file string
	line         int
	text         string
}

// golangciReport is a JSON report as golangci-lint writes it with --output.json.path.
func golangciReport(t *testing.T, issues ...golangciIssue) []byte {
	t.Helper()
	type pos struct {
		Filename string
		Line     int
	}
	type issue struct {
		FromLinter string
		Text       string
		Pos        pos
	}
	list := []issue{}
	for _, i := range issues {
		list = append(list, issue{FromLinter: i.linter, Pos: pos{Filename: i.file, Line: i.line}, Text: i.text})
	}
	data, err := json.Marshal(map[string]any{"Issues": list})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestGolangciParseGivesFunctionAndFileFindingsTheirOwnIdentity(t *testing.T) {
	report := golangciReport(t,
		golangciIssue{"funlen", "server.go", 10, "Function 'serve' is too long (85 > 60)"},
		golangciIssue{"gocognit", "server.go", 10, "cognitive complexity 31 of func `serve` is high (> 15)"},
		golangciIssue{"cyclop", "server.go", 10, "calculated cyclomatic complexity for function serve is 12, max is 10"},
		golangciIssue{"revive", "server.go", 1204, "file-length-limit: file length is 1204 lines, which exceeds the limit of 1000"},
		golangciIssue{"revive", "server.go", 7, "exported: exported function Serve should have comment or be unexported"},
		golangciIssue{"errcheck", "server.go", 20, "Error return value of `w.Write` is not checked"},
	)
	findings, err := golangciParse("packages/daemon", 1, report, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{
		{Tool: census.Golangci, Rule: "funlen", Path: "packages/daemon/server.go", Line: 10, Message: "Function 'serve' is too long (85 > 60)", Anchor: golangciFunctionAnchor},
		{Tool: census.Golangci, Rule: "gocognit", Path: "packages/daemon/server.go", Line: 10, Message: "cognitive complexity 31 of func `serve` is high (> 15)", Anchor: golangciFunctionAnchor},
		{Tool: census.Golangci, Rule: "cyclop", Path: "packages/daemon/server.go", Line: 10, Message: "calculated cyclomatic complexity for function serve is 12, max is 10", Anchor: golangciFunctionAnchor},
		// A whole file's length names no line: revive places it on the file's last line.
		{Tool: census.Golangci, Rule: "revive", Path: "packages/daemon/server.go", Line: 0, Message: "file-length-limit: file length is 1204 lines, which exceeds the limit of 1000"},
		// Another revive rule, and every other linter, keeps its line, and run.Execute anchors it.
		{Tool: census.Golangci, Rule: "revive", Path: "packages/daemon/server.go", Line: 7, Message: "exported: exported function Serve should have comment or be unexported"},
		{Tool: census.Golangci, Rule: "errcheck", Path: "packages/daemon/server.go", Line: 20, Message: "Error return value of `w.Write` is not checked"},
	}
	if len(findings) != len(want) {
		t.Fatalf("findings = %+v, want %+v", findings, want)
	}
	for i := range want {
		if findings[i] != want[i] {
			t.Errorf("finding %d = %+v, want %+v", i, findings[i], want[i])
		}
	}
}

// The ratchet: a function the base already flags stays the same finding when the change moves it,
// grows it and edits its signature, and a function the base does not flag is new.
func TestGolangciFunctionFindingSurvivesASignatureChangeAndGrowth(t *testing.T) {
	base, err := golangciParse(".", 1, golangciReport(t,
		golangciIssue{"funlen", "server.go", 10, "Function 'serve' is too long (85 > 60)"},
		golangciIssue{"revive", "server.go", 1204, "file-length-limit: file length is 1204 lines, which exceeds the limit of 1000"},
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	head, err := golangciParse(".", 1, golangciReport(t,
		golangciIssue{"funlen", "server.go", 14, "Function 'serve' is too long (97 > 60)"},
		golangciIssue{"revive", "server.go", 1290, "file-length-limit: file length is 1290 lines, which exceeds the limit of 1000"},
		golangciIssue{"funlen", "server.go", 200, "Function 'handle' is too long (61 > 60)"},
	), nil)
	if err != nil {
		t.Fatal(err)
	}
	d := diag.Compare(base, head, nil)
	if len(d.Unchanged) != 2 || len(d.Fixed) != 0 || len(d.New) != 1 || d.New[0].Message != "Function 'handle' is too long (61 > 60)" {
		t.Fatalf("delta = %+v; want serve's and the file's findings unchanged and handle's new", d)
	}
}
