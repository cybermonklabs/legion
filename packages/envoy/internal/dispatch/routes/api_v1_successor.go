package routes

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func (r *router) successorOfV1(req *http.Request) string {
	rest, under := strings.CutPrefix(req.URL.EscapedPath(), "/api/v1")
	if !under {
		return ""
	}
	moved, err := http.NewRequestWithContext(req.Context(), req.Method, "/api/v2"+rest, nil)
	if err != nil {
		return ""
	}
	if successor, ended := r.ctx.endedV2.successorOf(moved); ended {
		return forCallers(successor)
	}
	if successor, going := r.ctx.goingV2.successorOf(moved); going && (successor == NoSuccessor || r.servesEach(successor)) {
		return forCallers(successor)
	}
	pattern := r.servedPattern(moved)
	if !strings.HasPrefix(addressOf(pattern), "/api/v2/") || !holdsIDs(pattern, moved.URL) {
		return ""
	}
	return moved.Method + " " + moved.URL.EscapedPath()
}

func forCallers(successor string) string {
	if successor == NoSuccessor || strings.HasPrefix(successor, ForPrograms) {
		return ""
	}
	return successor
}

func (r *router) servesEach(successor string) bool {
	return !slices.ContainsFunc(strings.Split(strings.TrimPrefix(successor, ForPrograms), SuccessorJoin), func(named string) bool {
		route, query, _ := strings.Cut(named, "?")
		method, address, _ := strings.Cut(route, " ")
		return r.servedPattern(&http.Request{Method: method, URL: &url.URL{Path: address}}) != route || !r.takes(route, query)
	})
}

func (r *router) takes(route, query string) bool {
	return query == "" || slices.ContainsFunc(r.server.V2Routes, func(served core.ApiRoute) bool {
		if served.Method+" "+served.Pattern != route {
			return false
		}
		schema, err := served.QuerySchema()
		return err == nil && len(schema.Untaken(query)) == 0
	})
}

func (r *router) servedPattern(req *http.Request) string {
	_, pattern := r.served.Handler(req)
	return pattern
}

func addressOf(route string) string {
	_, address, _ := strings.Cut(route, " ")
	return address
}

var idShapes = map[string]func(string) bool{
	"issues/{key}":   text.IsIssueKey,
	"projects/{key}": text.IsProjectKey,
	"artifacts/{id}": namesAnItem,
	"asks/{id}":      namesAnItem,
	"comments/{id}":  namesAnItem,
	"messages/{id}":  namesAnItem,
}

func namesAnItem(id string) bool { return uuid.Validate(id) == nil || mentions.IsIDPrefix(id) }

func holdsIDs(pattern string, sent *url.URL) bool {
	segments, values := strings.Split(addressOf(pattern), "/"), strings.Split(sent.EscapedPath(), "/")
	for i := 1; i < len(segments); i++ {
		if fits, held := idShapes[segments[i-1]+"/"+segments[i]]; held {
			if value, err := url.PathUnescape(values[i]); err != nil || !fits(value) {
				return false
			}
		}
	}
	return true
}
