//go:build testhooks

package sight_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type scratchNotesRead struct {
	routing.Chain
	Issue   routing.Optional[string] `query:"issue"`
	Project routing.Optional[string] `query:"project"`
	Agent   routing.Optional[string] `query:"agent"`
}

type scratchNotesWrite struct {
	routing.Chain
	Body scratchNoteMembers
}

type scratchNoteMembers struct {
	Issue   *string `json:"issue"`
	Project *string `json:"project"`
	Agent   *string `json:"agent"`
}

type scratchNotes struct{ Body scratchNoteMembers }

func scratchNotesOfOneOwner() []routing.Binding {
	read := routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOwner, Versions: routing.OnlyV2,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Owner: routing.OwnerKeys{In: routing.PartQuery, Keys: []routing.OwnerKey{
			{Name: "issue", Of: routing.ProjectPathIssue}, {Name: "project", Of: routing.ProjectPathProject},
			{Name: "agent", Of: routing.ProjectPathSession, FullMembersOnly: true},
		}},
	}
	write := read
	write.Read, write.Scope, write.KeptAnswer, write.Owner.In = routing.Read{}, routing.ScopeOwner, routing.KeptNoProject, routing.PartBody
	set := routing.NewSet("scratch", routing.Policy{})
	return []routing.Binding{
		routing.Bind(routing.Declare(set, routing.Operation[scratchNotesRead, scratchNotes]{
			Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-notes", Description: "Notes of one owner."}, Policy: read,
		}), func(context.Context, *scratchNotesRead) (*scratchNotes, error) { return &scratchNotes{}, nil }, routing.Hooks{}),
		routing.Bind(routing.Declare(set, routing.Operation[scratchNotesWrite, scratchNotes]{
			Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch-notes", Description: "A note of one owner."}, Policy: write,
		}), func(context.Context, *scratchNotesWrite) (*scratchNotes, error) { return &scratchNotes{}, nil }, routing.Hooks{}),
	}
}

type sightAsk struct {
	path, body string
	short      bool
	class      core.ApiRouteForTest
}

func asksAtHidden(f *routedrives.SightFixture, route core.ApiRouteForTest, spellings []bool) []sightAsk {
	var asks []sightAsk
	for _, short := range spellings {
		asks = append(asks, sightAsk{f.Path(route, f.Hidden, short), testserver.RouteProbeBody(route), short, route})
	}
	if !route.Owner.Stated() {
		return asks
	}
	plain := asks[0]
	asks = nil
	rows := map[routing.ProjectPath]string{routing.ProjectPathIssue: f.Hidden.Issue, routing.ProjectPathProject: f.Hidden.Key}
	for _, key := range route.Owner.Keys {
		ask, value := plain, cmp.Or(rows[key.Of], "x")
		if rows[key.Of] != "" {
			ask.class.Sight, ask.class.ProjectOf = routing.SightPath, key.Of
		}
		ask.class.FullMembersOnly = route.FullMembersOnly || key.FullMembersOnly
		if route.Owner.In == routing.PartQuery {
			ask.path += "?" + url.Values{key.Name: {value}}.Encode()
		} else {
			ask.body = withMember(ask.body, key.Name, value)
		}
		asks = append(asks, ask)
	}
	return asks
}

func withMember(body, name, value string) string {
	members := map[string]any{}
	if err := json.Unmarshal([]byte(body), &members); err != nil {
		panic(err)
	}
	members[name] = value
	with, err := json.Marshal(members)
	if err != nil {
		panic(err)
	}
	return string(with)
}

func sightRequest(route core.ApiRouteForTest, path, login string) *http.Request {
	return sightRequestWith(route.Method, path, testserver.RouteProbeBody(route), login)
}

func sightRequestWith(method, path, body, login string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}
