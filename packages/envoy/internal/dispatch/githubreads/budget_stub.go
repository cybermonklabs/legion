package githubreads

import "context"

func Remaining(context.Context) (int, bool) { return 0, false }

func Raise(context.Context, int) {}

func Reserve(ctx context.Context, _, _ int) (context.Context, bool) { return ctx, false }

func Release(context.Context) {}

var reserveRace func()
