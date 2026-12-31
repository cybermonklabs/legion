//go:build !testhooks

package treelocks

import "context"

func sharedByFault(context.Context, string) bool { return false }
