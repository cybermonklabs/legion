package main // want `^storewriters: graphstoretest\.StoreWriteCallSites names cmd/dispatch-seed#TestTheSeedsObjectNodeWritesTakeTheStoreLockOrder as the test that drives the lock steps of cmd/dispatch-seed/write_core\.go#writeIssues, and no _test\.go file of cmd/dispatch-seed that` `lock steps of cmd/dispatch-seed/write_items\.go#writeAsks, and no _test\.go file of cmd/dispatch-seed that` `lock steps of cmd/dispatch-seed/write_items\.go#writeMessages, and no _test\.go file of cmd/dispatch-seed that`

import "testing"

func TestTheSeedsDocumentWriteTakesTheStoreLockOrder(t *testing.T) { // allowed: a driver whose directory is named from the module
	if writeDocument(nil) != nil {
		t.Fatal("no document")
	}
}

func TestTheSeedsCommentWriteTakesTheStoreLockOrder(t *testing.T) {} // allowed: a driver the package's test file declares

func TestTheSeedsFollowerWriteTakesTheStoreLockOrder(t *testing.T) {} // allowed: a driver the package's test file declares

func TestInboxReaderSeedsAHeavyReadersInbox(t *testing.T) {} // allowed: a driver the package's test file declares
