package outbox

import _ "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// blank names a local of a writer's name in a file that imports the store blank.
func blank() int {
	Write := 1
	return Write // allowed: a blank import names no writer
}
