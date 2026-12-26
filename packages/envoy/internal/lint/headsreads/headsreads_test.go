package headsreads_test

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/headsreads"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const deliveryPackage = "github.com/sjawhar/envoy/internal/dispatch/delivery"

// If this test fails because it is brittle, delete it.
func TestABreakOfTheHeadsReadsInventoryIsReported(t *testing.T) {
	t.Parallel()
	dir := analysistest.TestData()
	var complaints linttest.Recorder
	results := analysistest.Run(&complaints, dir, headsreads.Analyzer, deliveryPackage)
	var want []string
	testPasses := 0
	for _, result := range results {
		if result.Pass == nil {
			t.Errorf("analysistest ran no pass of %s", result.Action)
			continue
		}
		test := slices.ContainsFunc(result.Pass.Files, func(file *ast.File) bool {
			return strings.HasSuffix(result.Pass.Fset.File(file.Pos()).Name(), "_test.go")
		})
		if test {
			testPasses++
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			if !test {
				t.Errorf("the plain pass reports %s: %s", at, diagnostic.Message)
				continue
			}
			if !strings.HasSuffix(at.Filename, "_test.go") {
				file, err := filepath.Rel(filepath.Join(dir, "src"), at.Filename)
				if err != nil {
					t.Fatal(err)
				}
				want = append(want, fmt.Sprintf("%s:%d", filepath.ToSlash(file), at.Line))
			}
		}
	}
	if testPasses != 1 {
		t.Errorf("analysistest ran %d passes whose files hold a test file, want 1", testPasses)
	}
	missing := regexp.MustCompile(`^(\S+):(\d+): no diagnostic was reported matching `)
	var got []string
	for _, complaint := range complaints.Complaints {
		match := missing.FindStringSubmatch(complaint)
		if match == nil {
			t.Errorf("analysistest: %s", complaint)
			continue
		}
		got = append(got, match[1]+":"+match[2])
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the unmatched plain-pass diagnostics are %q, want one for each matched non-test diagnostic: %q", got, want)
	}
}
