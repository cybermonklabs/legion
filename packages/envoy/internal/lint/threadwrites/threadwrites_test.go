package threadwrites

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	apiPackage       = "github.com/sjawhar/envoy/internal/dispatch/api"
	storetestPackage = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// testSites is the census of the tree at testdata: one site of each shape the rule reads.
var testSites = []string{
	"api/ask_transitions.go#answerTransition asks.Answered",
	"api/ask_transitions.go#closeAsk closeAskTx",
	"api/comment_create.go#queueCommentRow insert comments",
	"api/comment_create.go#writeComment queueCommentRow",
	"api/messages.go#createStoredMessage insert messages",
	"api/messages.go#postIssueMessage createStoredMessage",
	"asks/settle.go#Queue set asks.answer",
	"cmd/dispatch-seed/write_items.go#writeComments insert comments",
	"store/storetest/send_request_key_column.go#previousReply insert messages",
	"store/storetest/send_request_key_column.go#previousSend insert messages",
}

// A write into a thread at a site the census does not list is reported: a statement that inserts
// a comment (the plant's shape), a message in capitals across lines or an ask that a package-level
// variable holds, one that sets an ask's answer, two in one literal, a call of asks.Resolved,
// asks.Restored, asks.Recorded, asks.Reopened and asks.AnswerFacts, of closeAskTx in a function
// literal, of queueCommentRow and of createStoredMessage, and a write of cmd/dispatch-seed; so is
// a second write at a listed site. The listed sites, two package-level constants of one file each
// a site by its own name among them, a read, an ask's state set with no answer, another table, an
// Answered another name qualifies, a bare call of a function named closeAskTx, a call inside
// package asks, a test file's write and a package outside internal/dispatch and cmd/dispatch-seed
// are not.
func TestAnUnlistedWriteIntoAThreadIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testSites), apiPackage,
		"github.com/sjawhar/envoy/internal/dispatch/asks", storetestPackage,
		"github.com/sjawhar/envoy/cmd/dispatch-seed", "github.com/sjawhar/envoy/internal/other")
}

// A listed site that makes its write no more is reported: at its function, which writes nothing;
// at its file's package clause, where its function is gone or its package-level constant holds
// the write no more; and at the package's first file, where its file is gone. An entry of a
// package the run does not load is not.
func TestAListedSiteThatWritesNoMoreIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer([]string{
		"api/broadcasts.go#writeBroadcast insert messages",
		"api/reviews.go#recordReview closeAskTx",
		"api/system_message.go#postSystemMessage createStoredMessage",
		"graphcensus/backfill_asks.go#writeAskBatch asks.AnswerFacts",
		"store/storetest/send_request_key_column.go#previousSend insert messages",
	}), apiPackage, storetestPackage)
}

// Each file Sites names is a file of the module, under internal/dispatch or cmd/dispatch-seed, so
// an entry whose file was moved or deleted fails here rather than in the pass of a package that is
// gone.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, entry := range Sites {
		file, _, _ := strings.Cut(entry, "#")
		if !strings.HasPrefix(file, seedDirectory) {
			file = dispatchDirectory + file
		}
		linttest.RequireFiles(t, fmt.Sprintf("the entry %q of threadwrites.Sites", entry), file)
	}
}
