//go:build basebuild

package outbox // want `^storewriters: graphstoretest\.StoreWriteCallSites names outbox#TestRecordBatchTakesAPrefixOfTheStoreLockOrder as the test that drives the lock steps of outbox/publisher\.go#recordBatch, and no _test\.go file of outbox that`

import "testing"

// TestRecordBatchTakesAPrefixOfTheStoreLockOrder is in a file the run's tag compiles and a build
// with no tag leaves out, so it drives nothing.
func TestRecordBatchTakesAPrefixOfTheStoreLockOrder(t *testing.T) {}
