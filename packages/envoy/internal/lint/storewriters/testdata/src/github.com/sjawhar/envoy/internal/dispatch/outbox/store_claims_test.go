package outbox // want `^storewriters: the register StoreWriteCallSites names outbox#TestRecordBatchTakesAPrefixOfTheStoreLockOrder as the test that drives the lock steps of outbox/publisher\.go#recordBatch, and no _test\.go file of outbox that`

import "testing"

func TestTheBatchIsRecorded(t *testing.T) { // allowed: a test that drives no listed site
	if rawInsert() == "" {
		t.Fatal("no statement")
	}
}
