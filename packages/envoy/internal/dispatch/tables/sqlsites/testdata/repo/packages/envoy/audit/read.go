package audit

import "context"

type runner interface {
	Exec(context.Context, string, ...any) error
}

func Read(ctx context.Context, r runner) {
	r.Exec(ctx, `select * from entries e join entry_log l on e.id = l.id`)
	r.Exec(ctx, `with ids as (select id from entries) select * from ids join entry_log using (id)`)
	r.Exec(ctx, `with recursive ids as (select id from entries union all select id + 1 from ids where id < 10) select * from ids`)
	r.Exec(ctx, `with other_log as (select * from other_log) select * from other_log`)              // want `sqlowner place: .*table "other_log"`
	r.Exec(ctx, `select * from entries e join other_log l on e.id = l.id`)                          // want `sqlowner place: .*table "entries"`
	r.Exec(ctx, `delete from entries`)                                                              // want `sqlowner place: .*table "entries"` `sqlowner owner: .*table "entries"`
	r.Exec(ctx, `with wrote as (insert into entry_log values (1) returning *) select * from wrote`) // want `sqlowner place: .*table "entry_log"` `sqlowner owner: .*table "entry_log"`
}
