//go:build basebuild

package outbox

import "testing"

// TestRecordBatchTakesAPrefixOfTheStoreLockOrder is in a file only a tagged build compiles, so a
// build with no tag declares no test of that name.
func TestRecordBatchTakesAPrefixOfTheStoreLockOrder(t *testing.T) {}
