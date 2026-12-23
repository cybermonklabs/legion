package threadwrites

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

const (
	apiPackage       = "github.com/sjawhar/envoy/internal/dispatch/api"
	storetestPackage = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var testSites = []string{
	"api/ask_transitions.go#answerTransition asks.Answered",
	"api/ask_transitions.go#closeAsk closeAskTx",
	"api/comment_create.go#queueCommentRow insert comments",
	"api/comment_create.go#writeComment queueCommentRow",
	"api/messages.go#createStoredMessage insert messages",
	"api/messages.go#postIssueMessage createStoredMessage",
	"asks/settle.go#Queue set asks.answer",
	"cmd/dispatch-seed/write_items.go#writeComments insert comments",
	"store/storetest/send_request_key_column.go#(package level) insert messages",
}

// A write into a thread at a site the census does not list is reported: a statement that inserts
// a comment (the plant's shape), a message in capitals across lines or an ask outside any
// function, one that sets an ask's answer, two in one literal, a call of asks.Resolved,
// asks.Restored, asks.Recorded, asks.Reopened and asks.AnswerFacts, of closeAskTx in a function
// literal, of queueCommentRow and of createStoredMessage, and a write of cmd/dispatch-seed; so is
// a second write at a listed site. The listed sites, a read, an ask's state set with no answer,
// another table, an Answered another name qualifies, a bare call of a function named closeAskTx, a
// call inside package asks, a test file's write and a package outside internal/dispatch and
// cmd/dispatch-seed are not.
func TestAnUnlistedWriteIntoAThreadIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testSites), apiPackage,
		"github.com/sjawhar/envoy/internal/dispatch/asks", storetestPackage,
		"github.com/sjawhar/envoy/cmd/dispatch-seed", "github.com/sjawhar/envoy/internal/other")
}
