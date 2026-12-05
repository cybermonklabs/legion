package baselinecase

import "context"

type runner interface {
	Exec(context.Context, string, ...any) error
}

func ExtraSite(ctx context.Context, r runner) {
	r.Exec(ctx, `delete from entry_log where id = 1`)
	r.Exec(ctx, `delete from entry_log where id = 2`) // want `sqlowner place: .*baseline allows 1 sites` `sqlowner owner: .*baseline allows 1 sites`
}

func NewHolder() {
	_ = `select 1` // want `sqlowner place: .* NewHolder:.*holder is not in the baseline`
}

func NewTable() {
	_ = `delete from other_log` // want `sqlowner place: .*table "other_log" is not in the holder's baseline` `sqlowner owner: .*table "other_log" is not in the holder's baseline`
}

func EditedInPlace() {
	_ = `delete from entry_log where id = 42 returning id`
}

func SameHolderNewRule(ctx context.Context, r runner, built string) {
	r.Exec(ctx, built) // want `sqlowner dynamic: .*holder is not in the baseline`
}

const ChangedDeclaration = `delete from entry_log where id = 9`
