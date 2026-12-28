package api

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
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
	Position     *routeIndexPosition `json:"position"`
	List         *routeIndexList     `json:"list"`
	CrossProject bool                `json:"cross_project"`
}

type routeIndexPosition struct {
	Field string `json:"field"`
	Type  string `json:"type"`
}

type routeIndexList struct {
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
		entry := routeIndexV2Entry{
			Method:       route.Method,
			Path:         route.Pattern,
			Auth:         route.Caller.auth(),
			Scopes:       append([]string{}, route.Caller.scopes()...),
			Description:  route.Description,
			Resource:     route.Resource,
			Kind:         string(route.Kind),
			Key:          route.Key,
			TimeFields:   append([]string{}, route.TimeFields...),
			CrossProject: route.CrossProject,
		}
		if route.Position != (positionField{}) {
			entry.Position = &routeIndexPosition{Field: route.Position.Field, Type: string(route.Position.Type)}
		}
		if query, err := compileV2Query(route.Query); err == nil {
			if _, pages := query.field("limit"); pages {
				least, fallback, most := route.List.limits()
				entry.List = &routeIndexList{MinLimit: least}
				if !route.List.Whole {
					entry.List.DefaultLimit, entry.List.MaxLimit = &fallback, &most
				}
			}
		}
		entries[index] = entry
	}
	slices.SortFunc(entries, func(left, right routeIndexV2Entry) int {
		return cmp.Or(strings.Compare(left.Path, right.Path), strings.Compare(left.Method, right.Method))
	})
	return entries
}

const routeIndexV2Docs = "skill://using-dispatch"

func routeIndexV2Body(entries []routeIndexV2Entry, query pageQuery) routeIndexV2 {
	return routeIndexV2{Docs: routeIndexV2Docs, page: pageOf(entries, query)}
}

func (s *server) getRouteIndexV2(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, routeIndexV2Body(s.routeIndexV2, v2Query[routeIndexV2Query](r).pageQuery))
}
