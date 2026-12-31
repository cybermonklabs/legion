//go:build !testhooks

package kvwatch

import "context"

type watcherHooks struct{}

func (*watcherHooks) scanDelivered(Read) {}

func beforeLastTake(context.Context) {}
