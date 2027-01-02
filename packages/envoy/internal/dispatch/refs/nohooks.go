//go:build !testhooks

package refs

import "context"

type keptCountHooks struct{}

func (keptCountHooks) runBeforeCommit([]string) {}

func runBeforeCountStatement(context.Context, *string, string, []string, bool) {}
