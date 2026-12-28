package store

func Open() error { return nil }

func TransactScoped(ctx, pool, scope any, run func()) error { return nil }
