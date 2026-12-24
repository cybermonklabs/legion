package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestRouteHooks are the two hooks a load test sets on a route of the table, each under
// DISPATCH_TEST_HOOKS=1 alone (cmd/dispatch), which production never sets:
//
//   - DelayRoute's every request waits Delay before the route's handler runs, inside the time its
//     access-log line and its series record (accesslog.Observer), so the server's own time shows
//     the delay: what the load test's judge must see fail (DISPATCH_TEST_ROUTE_DELAY).
//   - PlantRoute's every 2xx JSON answer holds one item more: a member "planted", or one element
//     more for an array answer, holding PlantIssue's GET /api/v1/issues/{key} answer as the server's
//     own viewer reads it (model.ServerReader), whatever the caller may read: what the load test's
//     access probe must count as a leak (DISPATCH_TEST_PLANT_ITEM).
//
// A route is "<METHOD> <pattern>", as the table mounts it (ParseTestRouteHook); empty is none.
// They reach the server as Deps.TestRouteHooks, so register refuses a hook on a route its table
// does not mount (unmountedTestRouteHooks), wraps the hooked routes alone, and mounts every other
// route's handler as it is.
type TestRouteHooks struct {
	DelayRoute string
	Delay      time.Duration
	PlantRoute string
	PlantIssue string
}

// ParseTestRouteHook reads one route hook's value, `<METHOD> <pattern>=<argument>`, answering the
// route as "<METHOD> <pattern>" and the argument as it stands. It reads the value's syntax alone,
// and the route table not at all: register refuses a route the table does not mount
// (unmountedTestRouteHooks).
func ParseTestRouteHook(value string) (route, argument string, err error) {
	route, argument, ok := strings.Cut(strings.TrimSpace(value), "=")
	method, pattern, spaced := strings.Cut(strings.TrimSpace(route), " ")
	if !ok || !spaced || method == "" || strings.TrimSpace(pattern) == "" || strings.TrimSpace(argument) == "" {
		return "", "", fmt.Errorf("%q is not <METHOD> <pattern>=<value>", value)
	}
	return method + " " + strings.TrimSpace(pattern), strings.TrimSpace(argument), nil
}

// unmountedTestRouteHooks names each hook of hooks whose route routes, the table register mounts,
// does not hold, by the setting that sets it, so a hook can never wait on or plant into a route
// nothing serves: the sockets, the sign-in routes and the probes, mounted beside the table, take no
// hook either.
func unmountedTestRouteHooks(hooks TestRouteHooks, routes []apiRoute) []string {
	var unmounted []string
	for _, hook := range []struct{ setting, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", hooks.DelayRoute},
		{"DISPATCH_TEST_PLANT_ITEM", hooks.PlantRoute},
	} {
		if hook.route != "" && !slices.ContainsFunc(routes, func(mounted apiRoute) bool { return mounted.Method+" "+mounted.Pattern == hook.route }) {
			unmounted = append(unmounted, hook.setting+": the route table mounts no "+hook.route)
		}
	}
	return unmounted
}

// testRouteHooks is handler, route's own, under the hooks Deps.TestRouteHooks set on route:
// DelayRoute's wait before it, and PlantRoute's item added to its answer. A route no hook names,
// every route of a process that sets none, keeps handler as it is.
func (s *server) testRouteHooks(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hooks, name := s.deps.TestRouteHooks, route.Method+" "+route.Pattern
	if hooks.DelayRoute == name && hooks.Delay > 0 {
		delayed := handler
		handler = func(w http.ResponseWriter, r *http.Request) {
			if err := s.clock().Sleep(r.Context(), hooks.Delay); err != nil {
				return // the client went away during the delay
			}
			delayed(w, r)
		}
	}
	if hooks.PlantRoute == name {
		planted := handler
		handler = func(w http.ResponseWriter, r *http.Request) {
			s.plantItem(w, r, hooks.PlantIssue, planted)
		}
	}
	return handler
}

// plantedMember is the member a planted item is added to an object answer under.
const plantedMember = "planted"

// plantItem serves r with handler into a buffer and writes its answer with issue's read added
// (TestRouteHooks.PlantRoute): a 2xx JSON object gains the member plantedMember, a 2xx JSON array
// one element more; every other answer is written as it was.
func (s *server) plantItem(w http.ResponseWriter, r *http.Request, issue string, handler http.HandlerFunc) {
	held := &heldAnswer{header: w.Header()}
	handler(held, r)
	body := held.body.Bytes()
	status := held.status
	if status == 0 {
		status = http.StatusOK
	}
	if planted, err := s.withPlantedItem(r.Context(), status, w.Header(), body, issue); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("plant %s in the answer: %w", issue, err))
		return
	} else if planted != nil {
		body = planted
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// withPlantedItem is body with issue's read added, or nil for an answer no item is planted in:
// one that is not a 2xx JSON object or array.
func (s *server) withPlantedItem(ctx context.Context, status int, header http.Header, body []byte, issue string) ([]byte, error) {
	media, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	trimmed := bytes.TrimSpace(body)
	if status < 200 || status > 299 || media != "application/json" || len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, nil
	}
	read, err := s.readIssue(ctx, model.ServerReader, issue, false, everyIssueReadPart)
	if err != nil {
		return nil, err
	}
	item, err := json.Marshal(read)
	if err != nil {
		return nil, err
	}
	if trimmed[0] == '[' {
		var elements []json.RawMessage
		if err := json.Unmarshal(trimmed, &elements); err != nil {
			return nil, err
		}
		return json.Marshal(append(elements, item))
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &members); err != nil {
		return nil, err
	}
	if _, taken := members[plantedMember]; taken {
		return nil, errors.New("the answer holds a member " + strconv.Quote(plantedMember) + " already")
	}
	members[plantedMember] = item
	return json.Marshal(members)
}

// heldAnswer is a response writer that keeps the answer a handler writes, with the headers it sets
// on the real writer's own.
type heldAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (h *heldAnswer) Header() http.Header { return h.header }

func (h *heldAnswer) WriteHeader(status int) {
	if h.status == 0 {
		h.status = status
	}
}

func (h *heldAnswer) Write(body []byte) (int, error) {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	return h.body.Write(body)
}
