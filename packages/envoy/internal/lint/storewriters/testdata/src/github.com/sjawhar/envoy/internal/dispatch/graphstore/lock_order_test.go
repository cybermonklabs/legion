<<<<<<< 05a4f6ee
package graphstore // want `^storewriters: the register StoreWriteCallSites names graphstore#TestAuthoredAndReachedTakeTheStoreLockOrder as the test that drives the lock steps of graphstore/people\.go#QueueReached, and no _test\.go file of graphstore that .go test. builds with no build tag declares func TestAuthoredAndReachedTakeTheStoreLockOrder\(\*testing\.T\): c-lock-order's run drives no test of graphstore/people\.go#QueueReached until one does$`
||||||| d853902591c6066fe414bd7f2036c97f2a665487
package graphstore // want `^storewriters: graphstoretest\.StoreWriteCallSites names graphstore#TestAuthoredAndReachedTakeTheStoreLockOrder as the test that drives the lock steps of graphstore/people\.go#QueueAuthored, and no _test\.go file of graphstore that .go test. builds with no build tag declares func TestAuthoredAndReachedTakeTheStoreLockOrder\(\*testing\.T\): c-lock-order's run drives no test of graphstore/people\.go#QueueAuthored until one does$` `graphstore/people\.go#QueueReached until one does$` `graphstore/people\.go#QueueSessionRecorded until one does$`
=======
package graphstore // want `^storewriters: the register StoreWriteCallSites names graphstore#TestAuthoredAndReachedTakeTheStoreLockOrder as the test that drives the lock steps of graphstore/people\.go#QueueAuthored, and no _test\.go file of graphstore that .go test. builds with no build tag declares func TestAuthoredAndReachedTakeTheStoreLockOrder\(\*testing\.T\): c-lock-order's run drives no test of graphstore/people\.go#QueueAuthored until one does$` `graphstore/people\.go#QueueReached until one does$` `graphstore/people\.go#QueueSessionRecorded until one does$`
>>>>>>> origin/legion/i19-e812

import "testing"

func TestEveryStoreWriteTakesOneLockOrder(t *testing.T) { // allowed: a driver the package's test file declares
	if Write(nil) != nil { // allowed: a test file is not read
		t.Fatal("no write")
	}
}

// steps is a type whose method shares the driver's name.
type steps struct{}

// TestAuthoredAndReachedTakeTheStoreLockOrder is a method, so go test runs no test of that name.
func (steps) TestAuthoredAndReachedTakeTheStoreLockOrder(t *testing.T) {}
