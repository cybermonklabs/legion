//go:build !testhooks

package refs

import "context"

// writesBlockTextsAsMain answers false: the production build writes every block index's texts by
// the rule (WriteBlockTextsAsMain is the testhooks build's alone).
func writesBlockTextsAsMain(context.Context) bool { return false }
