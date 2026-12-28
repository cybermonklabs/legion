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
	"store/storetest/send_request_key_column.go#previousReply insert messages",
	"store/storetest/send_request_key_column.go#previousSend insert messages",
}

// If this test fails because it is brittle, delete it.
func TestAnUnlistedWriteIntoAThreadIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testSites), apiPackage,
		"github.com/sjawhar/envoy/internal/dispatch/asks", storetestPackage,
		"github.com/sjawhar/envoy/cmd/dispatch-seed", "github.com/sjawhar/envoy/internal/other")
}
