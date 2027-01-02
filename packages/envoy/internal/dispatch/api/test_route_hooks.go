//go:build testhooks

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) unmountedTestRouteHooks(routes []core.ApiRoute) []string {
	var unmounted []string
	for _, hook := range []struct{ setting, route string }{
		{"DISPATCH_TEST_ROUTE_DELAY", s.Deps.TestHooks.Routes.DelayRoute},
		{"DISPATCH_TEST_PLANT_ITEM", s.Deps.TestHooks.Routes.PlantRoute},
	} {
		if hook.route != "" && !slices.ContainsFunc(routes, func(route core.ApiRoute) bool { return route.Method+" "+route.Pattern == hook.route }) {
			unmounted = append(unmounted, hook.setting+": the route table mounts no "+hook.route)
		}
	}
	return unmounted
}

func (s *server) withTestRouteHooks(route core.ApiRoute) http.HandlerFunc {
	hooks, name, handler := s.Deps.TestHooks.Routes, route.Method+" "+route.Pattern, route.Handler
	if hooks.DelayRoute == name {
		undelayed := handler
		handler = func(w http.ResponseWriter, r *http.Request) {
			if err := s.Clock().Sleep(r.Context(), hooks.Delay); err != nil {
				return
			}
			undelayed(w, r)
		}
	}
	if hooks.PlantRoute == name {
		unplanted := handler
		handler = func(w http.ResponseWriter, r *http.Request) { s.plantItem(w, r, hooks.PlantIssue, unplanted) }
	}
	return handler
}

const plantedMember = "planted"

func (s *server) plantItem(w http.ResponseWriter, r *http.Request, issue string, handler http.HandlerFunc) {
	held := &plantableAnswer{header: w.Header(), status: http.StatusOK}
	handler(held, r)
	body, err := s.withPlantedItem(r.Context(), held, issue)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("plant %s in the answer: %w", issue, err))
		return
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(held.status)
	_, _ = w.Write(body)
}

func (s *server) withPlantedItem(ctx context.Context, held *plantableAnswer, issue string) ([]byte, error) {
	body := held.body.Bytes()
	media, _, _ := mime.ParseMediaType(held.header.Get("Content-Type"))
	trimmed := bytes.TrimSpace(body)
	if held.status < 200 || held.status > 299 || media != "application/json" || len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return body, nil
	}
	// The request's own context reads only the rows its caller sees, which the planted issue is not
	// among: the item must be in the answer all the same.
	read, err := apiissues.Of(s.Server).ReadIssue(store.WithSystemWork(ctx), model.ServerReader, issue, false, apiissues.EveryIssueReadPartForTest)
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
		return nil, fmt.Errorf("the answer holds a member %q already", plantedMember)
	}
	members[plantedMember] = item
	return json.Marshal(members)
}

type plantableAnswer struct {
	header http.Header
	status int
	sent   bool
	body   bytes.Buffer
}

func (h *plantableAnswer) Header() http.Header { return h.header }

func (h *plantableAnswer) WriteHeader(status int) {
	if !h.sent {
		h.status, h.sent = status, true
	}
}

func (h *plantableAnswer) Write(body []byte) (int, error) {
	h.sent = true
	return h.body.Write(body)
}
