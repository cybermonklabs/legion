package outbox // want `^storewriters: graphstoretest\.StoreWriteCallSites names outbox#TestRecordBatchTakesAPrefixOfTheStoreLockOrder as the test that drives the lock steps of outbox/publisher\.go#recordBatch, and no _test\.go file of outbox that`

import "testing"

func TestAFallbackCopyThePassPublishedIsADelivery(t *testing.T) { // allowed: a driver the package's test file declares
	if rawInsert() == "" {
		t.Fatal("no statement")
	}
}

func TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder(t *testing.T) {} // allowed: a driver the package's test file declares
