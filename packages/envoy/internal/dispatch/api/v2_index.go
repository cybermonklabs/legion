package api

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type routeIndexV2Query struct {
	pageQuery
}

type routeIndexV2Entry struct {
	Method       string              `json:"method"`
	Path         string              `json:"path"`
	Auth         string              `json:"auth"`
	Scopes       []string            `json:"scopes"`
	Description  string              `json:"description"`
	Resource     string              `json:"resource"`
	Kind         string              `json:"kind"`
	Key          string              `json:"key"`
	TimeFields   []string            `json:"time_fields"`
	Position     *RouteIndexPosition `json:"position"`
	List         *RouteIndexList     `json:"list"`
	CrossProject bool                `json:"cross_project"`
}

// RouteIndexPosition is routing.RouteIndexPosition: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type RouteIndexPosition = routing.RouteIndexPosition

type RouteIndexList struct {
	DefaultLimit *int `json:"default_limit"`
	MaxLimit     *int `json:"max_limit"`
	MinLimit     int  `json:"min_limit"`
}

type routeIndexV2 struct {
	Docs string `json:"docs"`
	page[routeIndexV2Entry]
}

func routeIndexV2Entries(routes []apiRoute) []routeIndexV2Entry {
	entries := make([]routeIndexV2Entry, len(routes))
	for index, route := range routes {
		entries[index] = routeIndexV2Entry{
			Method:       route.Method,
			Path:         route.Pattern,
			Auth:         callerRuleAuth(route.Caller),
			Scopes:       append([]string{}, callerRuleScopes(route.Caller)...),
			Description:  route.Description,
			Resource:     route.Resource,
			Kind:         string(route.Kind),
			Key:          route.Key,
			TimeFields:   append([]string{}, route.TimeFields...),
			Position:     routeIndexPositionOf(route),
			List:         routeIndexListOf(route),
			CrossProject: route.CrossProject,
		}
	}
	slices.SortFunc(entries, func(left, right routeIndexV2Entry) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), strings.Compare(left.Method, right.Method))
	})
	return entries
}

func routeIndexPositionOf(route apiRoute) *RouteIndexPosition {
	if route.Position == (PositionField{}) {
		return nil
	}
	return &RouteIndexPosition{Field: route.Position.Field, Type: string(route.Position.Type)}
}

func routeIndexListOf(route apiRoute) *RouteIndexList {
	query, err := compileV2Query(route.Query)
	if err != nil {
		return nil
	}
	if _, pages := query.Field("limit"); !pages {
		return nil
	}
	least, fallback, most := route.List.Limits()
	list := &RouteIndexList{MinLimit: least}
	if !route.List.Whole {
		list.DefaultLimit, list.MaxLimit = &fallback, &most
	}
	return list
}

const routeIndexV2Docs = "skill://using-dispatch"

func routeIndexV2Body(entries []routeIndexV2Entry, query pageQuery) routeIndexV2 {
	return routeIndexV2{Docs: routeIndexV2Docs, page: pageOf(entries, query)}
}

func (s *server) getRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, routeIndexV2Body(s.routeIndexV2, v2Query[routeIndexV2Query](r).pageQuery))
}
