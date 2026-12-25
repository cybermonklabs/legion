package api

import "context"

type runner interface {
	Exec(context.Context, string, ...any) error
}

const byDeclaration = `select * from entries` // want `sqlowner place: .* decl byDeclaration:.*table "entries" \(owner "alpha"\).*packages/envoy/alphastore`

func Handler(ctx context.Context, r runner) {
	_ = `SELECT * FROM entries`            // want `sqlowner place: .* func Handler:.*module "api".*table "entries".*packages/envoy/alphastore`
	r.Exec(ctx, `select * from other_log`) // want `sqlowner place: .* func Handler:.*owner "gamma".*packages/envoy/internal/dispatch/domains/gamma/store.*dispatch-gamma.md`
}

type HandlerMethod struct{}

func (HandlerMethod) Run() {
	_ = "select " + "1" // want `sqlowner place: .* func HandlerMethod.Run:`
}
