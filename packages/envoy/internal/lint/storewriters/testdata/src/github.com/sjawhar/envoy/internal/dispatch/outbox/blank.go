package outbox // want `^storewriters: the register StoreWriteCallSites lists outbox/mentions\.go#recordFallbackCopies, and no file of the module holds a call of a store writer there any more`

import _ "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// blank names a local of a writer's name in a file that imports the store blank.
func blank() int {
	Write := 1
	return Write // allowed: a blank import names no writer
}
