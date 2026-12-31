package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) withRouteOwnerRules(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	declare := ownerRulesOf(route)
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(declare(r.Context())))
	}
}

func (*server) judgeOwnerRules(ctx context.Context, _ core.Queryer, _ core.RuleCaller, step *core.RuleStep, _ []byte) (layerJudgement, error) {
	return layerJudgement{marked: ownerRulesOf(*step.Route)(ctx)}, nil
}

func ownerRulesOf(route core.ApiRoute) func(context.Context) context.Context {
	name := route.Method + " " + route.Pattern
	rules := append(slices.Clone(everyRouteOwnerRules), route.OwnerRules...)
	return func(ctx context.Context) context.Context {
		return store.WithOwnerRules(ctx, name, rules)
	}
}

var everyRouteOwnerRules = []ownerrule.Rule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse}
