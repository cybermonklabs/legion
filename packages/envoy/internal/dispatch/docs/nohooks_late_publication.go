//go:build !testhooks

package docs

import "context"

// stampsVersionEvent is false: the production build has no test control to give a late pass the
// indexed version's event as its publication position.
func stampsVersionEvent(context.Context) bool { return false }
