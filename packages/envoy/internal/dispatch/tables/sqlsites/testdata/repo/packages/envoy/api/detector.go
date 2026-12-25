package api

import "context"

func detect(ctx context.Context, r runner) {
	_ = "select 1" // want `sqlowner place: .* func detect:`
	_ = "begin"
	_ = "commit"
	_ = "show x"
	_ = "set enable_hashjoin = off"
	_ = "begin; select 2"
	_ = "could not select an issue"
	_ = "select from where"
	_ = "create schema scratch"                    // want `sqlowner place: .* func detect:`
	_ = "alter table entries add column x integer" // want `sqlowner place: .* func detect:` `sqlowner owner: .* func detect:`
	r.Exec(ctx, "begin")                           // want `sqlowner place: .* func detect:`
	r.Exec(ctx, "commit")                          // want `sqlowner place: .* func detect:`
	r.Exec(ctx, "show x")                          // want `sqlowner place: .* func detect:`
	r.Exec(ctx, "set enable_hashjoin = off")       // want `sqlowner place: .* func detect:`
	r.Exec(ctx, "could not select an issue")       // want `sqlowner place: .* func detect:` `sqlowner dynamic: .*cannot parse SQL argument`
}
