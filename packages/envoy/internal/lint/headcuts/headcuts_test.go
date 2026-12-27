package headcuts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestPackageExemptions(t *testing.T) {
	const envoy = "github.com/sjawhar/envoy/"
	dir := analysistest.TestData()
	external := false
	for _, result := range analysistest.Run(t, dir, Analyzer, envoy+"internal/dispatch/owned", envoy+"internal/outside") {
		if result.Pass != nil && result.Pass.Pkg.Name() == "owned_test" {
			external = true
		}
	}
	if !external {
		t.Error("analysistest did not run the owned_test pass")
	}
	got := linttest.Reported(t, dir, Analyzer, linttest.Unmatched,
		envoy+"internal/dispatch/empty_reason", envoy+"internal/dispatch/invalid", envoy+"internal/dispatch/malformed")
	const invalidCuts = "internal/dispatch/invalid: internal/dispatch/invalid/cuts.go:"
	const invalid = "internal/dispatch/invalid: internal/dispatch/invalid/headcuts_exemptions.go:"
	linttest.Expect(t, got,
		"internal/dispatch/empty_reason: internal/dispatch/empty_reason/headcuts_exemptions.go:3: headcuts: //headcuts:exempt row must hold 3 nonempty strings",
		"internal/dispatch/invalid: internal/dispatch/invalid/after_move.go:6: headcuts: invalid/after_move.go moved cuts Dispatch text",
		invalidCuts+"10: headcuts: invalid/cuts.go unlisted cuts Dispatch text",
		invalidCuts+"17: headcuts: invalid/cuts.go same cuts Dispatch text",
		invalidCuts+"7: headcuts: cuts.go stale is listed in headcuts_exemptions.go but makes no plain cut",
		invalid+"10: headcuts: a headcuts exemption must name a non-test .go basename",
		invalid+"11: headcuts: a headcuts exemption must name a Go identifier",
		invalid+"4: headcuts: duplicate headcuts exemption for cuts.go valid",
		invalid+"6: headcuts: headcuts exemption for before_move.go moved names no production file in this package",
		invalid+"7: headcuts: headcuts exemption for cuts.go deleted names no declaration",
		invalid+"8: headcuts: headcuts exemption for cuts.go same is ambiguous",
		invalid+"9: headcuts: a headcuts exemption must name a non-test .go basename",
		"internal/dispatch/malformed: internal/dispatch/malformed/cuts.go:6: headcuts: malformed/cuts.go unlisted cuts Dispatch text",
		"internal/dispatch/malformed: internal/dispatch/malformed/headcuts_exemptions.go:4: headcuts: //headcuts:exempt row must be a JSON array",
	)
	analysistest.Run(t, dir, Analyzer, envoy+"internal/dispatch/missing", envoy+"internal/dispatch/omitted")
}

func TestPhysicalDispatchSourceIsCheckedOutsideItsPackage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		dispatch   string
		wantReport bool
	}{
		{name: "plain cut", dispatch: `func cut(s string) string { return text.HeadRunes(s, 8) }`, wantReport: true},
		{name: "no plain cut", dispatch: `func cut(s string) string { return s }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			var files []*ast.File
			for _, source := range []struct{ name, body string }{
				{"/src/envoy/internal/outside/primary.go", "package fixture\nvar text struct { HeadRunes func(string, int) string }"},
				{"/src/envoy/internal/dispatch/physical/cuts.go", "package fixture\n" + test.dispatch},
				{"/src/envoy/internal/outside/headcuts_exemptions.go", "package fixture\n//headcuts:exempt [\"cuts.go\", \"cut\", \"not this package's source\"]"},
			} {
				file, err := parser.ParseFile(fset, source.name, source.body, parser.ParseComments)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, file)
			}
			config := types.Config{}
			pkg, err := config.Check("github.com/sjawhar/envoy/internal/outside", fset, files, nil)
			if err != nil {
				t.Fatal(err)
			}
			var diagnostics []analysis.Diagnostic
			pass := &analysis.Pass{
				Analyzer: Analyzer,
				Fset:     fset,
				Files:    files,
				Pkg:      pkg,
				Report:   func(d analysis.Diagnostic) { diagnostics = append(diagnostics, d) },
			}
			if _, err := Analyzer.Run(pass); err != nil {
				t.Fatal(err)
			}
			if !test.wantReport {
				if len(diagnostics) != 0 {
					t.Fatalf("unexpected findings for unchanged text: %+v", diagnostics)
				}
				return
			}
			if len(diagnostics) != 1 {
				t.Fatalf("findings = %+v, want one unlisted cut", diagnostics)
			}
			at := fset.PositionFor(diagnostics[0].Pos, false)
			if at.Filename != "/src/envoy/internal/dispatch/physical/cuts.go" || at.Line != 2 {
				t.Errorf("finding at %s, want the physical Dispatch call", at)
			}
			if !strings.Contains(diagnostics[0].Message, "cuts Dispatch text with text.HeadRunes") {
				t.Errorf("unexpected finding: %s", diagnostics[0].Message)
			}
		})
	}
}
