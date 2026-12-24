//go:build !testhooks

package docs

import "context"

func stampsVersionEvent(context.Context) bool { return false }
