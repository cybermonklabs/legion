package codesites_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/codesites"
)

// A var of two names set by two constructor calls, a constructor called in a func literal, in
// parentheses, in init, in a function that is no constructor and in a local var, a constructor
// named as a value, declare called outside a constructor, and a code declared in a non-embedded
// file and in a test file are reported. Codes declared in a var group and alone in codes.go and
// in an embedded *_code.go file, the call of declare in each constructor's body, a call of a
// function that calls no declare, a call of a function that calls a constructor, and a package
// other than apicode are not.
func TestACodeDeclaredOutsideAValueSpecIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), codesites.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api/apicode",
		"github.com/sjawhar/envoy/internal/dispatch/api")
}

// A package apicode with no declare, with no //go:embed directive on declarationFiles, or with no
// function that calls declare is reported at its package clause, since the rule reads nothing.
func TestApicodeWithNothingToReadIsReported(t *testing.T) {
	t.Parallel()
	for _, tree := range []string{"nodeclare", "noembed", "noconstructor"} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), tree), codesites.Analyzer,
			"github.com/sjawhar/envoy/internal/dispatch/api/apicode")
	}
}
