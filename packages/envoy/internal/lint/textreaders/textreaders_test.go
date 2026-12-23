package textreaders

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// A raw read of one of the server's messages, in a non-test file or a test file, is reported in
// each spelling (msg="dispatch quoted, escaped, bare and as a pattern's optional quote or dot, a
// message of a package the server links, a textPayload filter, a format, a CloudWatch filter), and
// so is a read of the access line by route= or path= with Dispatch's own route or path (in a tool's
// non-test file of loadtest too), or by status= beside its message; on a text row whose table names
// the Cloud form on another line; and beyond the texts its file's entries name. A level alone,
// method= or status= without the access line's message, a flag, a metric's labels, a JSON member, a
// message the server does not write, a captured line, a read on a line that names the Cloud form, a
// read the census admits and the shared reader's package are not.
func TestARawReadOfTheTextFormIsReported(t *testing.T) {
	t.Parallel()
	analyzer := newAnalyzer(map[string]map[string]Entry{
		"internal/dispatch/api/admitted_test.go": {`msg="dispatch: open database; retrying"`: {OwnLogger, "the row's own logger"}},
	})
	analysistest.Run(t, analysistest.TestData(), analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/loadtest",
		"github.com/sjawhar/envoy/dispatchlog")
}

// An entry whose text no read of its file holds is reported at its file's package clause, and one
// whose file is gone at its package's; one whose file the build leaves out is neither, and one of an
// external test file is judged by that file's pass alone.
func TestAnEntryThatAdmitsNoReadIsReported(t *testing.T) {
	t.Parallel()
	analyzer := newAnalyzer(map[string]map[string]Entry{
		"internal/dispatch/api/converted_test.go": {
			`msg="dispatch: listening"`:               {OwnLogger, "converted since"},
			`msg="dispatch: open database; retrying"`: {OwnLogger, "still read"},
		},
		"internal/dispatch/api/external_test.go": {`msg="dispatch: request"`: {OwnLogger, "an external test's read"}},
		"internal/dispatch/api/gone_test.go":     {`msg="dispatch: listening"`: {OwnLogger, "its file deleted"}},
		"internal/dispatch/api/tagged_test.go":   {`msg="dispatch: listening"`: {OwnLogger, "its file built by another tag set"}},
	})
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), analyzer, "github.com/sjawhar/envoy/internal/dispatch/api")
}

// Each entry of TextReaders names its class and the evidence of it.
func TestEveryEntryHasItsClassAndEvidence(t *testing.T) {
	t.Parallel()
	for file, texts := range TextReaders {
		for text, entry := range texts {
			if entry.Class < ChangesWithTheFormat || entry.Class > OwnLogger || entry.Evidence == "" {
				t.Errorf("TextReaders' entry %s %q has class %d and evidence %q, want a class of 1 to 3 and its evidence", file, text, entry.Class, entry.Evidence)
			}
		}
	}
}

// Each writer messages.txt names is a file or a directory of the module, so a writer that was
// moved or deleted fails here rather than leaving a message no writer names.
func TestEveryWriterOfAMessageIsInTheModule(t *testing.T) {
	t.Parallel()
	for _, message := range Messages {
		linttest.RequireFiles(t, "messages.txt's "+message.Text, message.Writers...)
	}
}
