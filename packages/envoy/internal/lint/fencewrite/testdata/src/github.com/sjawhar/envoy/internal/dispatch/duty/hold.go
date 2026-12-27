package duty

import "context"

type Holds interface {
	Exec(context.Context, string, ...any) error
}

type Hold struct{ db Holds }

func TryHold(ctx context.Context, db Holds) *Hold {
	_ = db.Exec(ctx, "insert into duty_holds (name) values ('short-card')")
	return &Hold{db: db}
}

func (h *Hold) renew(ctx context.Context) {
	_ = h.db.Exec(ctx, "update duty_holds set renewed = true")
}

func (h *Hold) end(ctx context.Context, sql string) {
	_ = h.db.Exec(ctx, sql)
}

func (h *Hold) Release(ctx context.Context) {
	h.end(ctx, "delete from duty_holds where name = 'short-card'")
}

func (h *Hold) Lapse(ctx context.Context) {
	h.end(ctx, "update duty_holds set expired = true")
}

func (h *Hold) SetToken(ctx context.Context) {
	_ = h.db.Exec(ctx, "update duty_holds set token = 'changed'")
}

func (h *Hold) Renew(ctx context.Context) { h.renew(ctx) }
