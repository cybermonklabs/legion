package formgate_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/formgate"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A writer that opens an ask off the census (the plant in loadReviews, an update that
// writes state open, one over two lines from a parameter, a constant, an identifier a copy
// takes, a merge into asks, a copy statement into public.asks), a second caller of a person's
// review (directly, through a ledger, in a docs carry with no gate, through a ledger there, and a
// docs method of the name on another receiver), a second restore of withdrawn asks, a second
// builder of a reopen, a change literal, and a second setter of the form gate are reported; the
// censuses' own writers, changes, callers and setter, a statement that opens no ask, the code that
// passes a constant on, a plan review's write, a test file and the rule's own pattern are not.
func TestTheFormGateCensusesHoldTheCode(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), formgate.Analyzer,
		"github.com/sjawhar/envoy/cmd/dispatch",
		"github.com/sjawhar/envoy/cmd/dispatch-seed",
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// An entry the code no longer answers is reported: a writer that opens no ask, at its name; a
// change built in a file that is gone, at the package clause; a change no longer built, at the
// function; a census caller that no longer calls, at the caller; and a setter of the census that
// no longer sets the gate, at the setter.
func TestAnEntryTheCodeNoLongerAnswersIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), formgate.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/internal/dispatch/docs")
}

// Each file the censuses name is a file of the module, packages/envoy, so an entry whose file was
// moved or deleted fails here rather than in the pass of a package that is gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for name, file := range formgate.AskOpeningWriterCensus {
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of formgate.AskOpeningWriterCensus", name), file)
	}
	for name, file := range formgate.AskOpeningChangeCensus {
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of formgate.AskOpeningChangeCensus", name), file)
	}
	for _, setter := range formgate.FormGateSetter {
		file, _, _ := strings.Cut(setter, ": ")
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of formgate.FormGateSetter", setter), file)
	}
}
