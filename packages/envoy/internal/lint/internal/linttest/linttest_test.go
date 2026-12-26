package linttest

import (
	"go/ast"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestRunTestPassAccountsForEveryDiagnosticExpectation(t *testing.T) {
	t.Parallel()
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		"sample/sample.go":      "package sample\nvar Single int // want `single diagnostic`\nvar Pair int // want `first diagnostic` \"second diagnostic\"\n",
		"sample/sample_test.go": "package sample\nvar TestValue int // want `test diagnostic`\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	for _, row := range []struct {
		name       string
		plain      bool
		omitSecond bool
		extra      bool
		wantError  bool
	}{
		{name: "all expectations matched"},
		{name: "one diagnostic missing", omitSecond: true, wantError: true},
		{name: "unexpected diagnostic", extra: true, wantError: true},
		{name: "plain pass reports diagnostics", plain: true, wantError: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			analyzer := &analysis.Analyzer{
				Name: "testpass",
				Doc:  "reports fixture diagnostics only when test files are present",
				Run: func(pass *analysis.Pass) (any, error) {
					if pass.Pkg.Path() != "sample" {
						return nil, nil
					}
					withTests := false
					for _, file := range pass.Files {
						withTests = withTests || strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go")
					}
					if !withTests && !row.plain {
						return nil, nil
					}
					for _, file := range pass.Files {
						ast.Inspect(file, func(node ast.Node) bool {
							spec, ok := node.(*ast.ValueSpec)
							if !ok || len(spec.Names) == 0 {
								return true
							}
							switch spec.Names[0].Name {
							case "TestValue":
								pass.Reportf(spec.Pos(), "test diagnostic")
							case "Single":
								pass.Reportf(spec.Pos(), "single diagnostic")
							case "Pair":
								pass.Reportf(spec.Pos(), "first diagnostic")
								if !row.omitSecond {
									pass.Reportf(spec.Pos(), "second diagnostic")
								}
								if row.extra {
									pass.Reportf(spec.Pos(), "unexpected diagnostic")
								}
							}
							return false
						})
					}
					return nil, nil
				},
			}
			recorder := testPassRecorder{t: t}
			runTestPass(&recorder, dir, analyzer, "sample")
			if gotError := len(recorder.Complaints) > 0; gotError != row.wantError {
				t.Errorf("driver rejected fixture = %t, want %t; complaints: %v", gotError, row.wantError, recorder.Complaints)
			}
		})
	}
}

type testPassRecorder struct {
	Recorder
	t *testing.T
}

func (r *testPassRecorder) Fatal(args ...any) {
	r.t.Fatal(args...)
}
