package api

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	handoffBodyLimit = core.BodyLimitOf(handoffRequestLimit, errHandoffTooLarge)
)

const (
	PartPath core.RequestPart = "path"
)

func v1Route(s *server, declaration core.RouteDecl) core.ApiRoute {
	row := core.RouteRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight, OwnerRules: declaration.OwnerRules,
		Description: declaration.Description,
		Scope:       declaration.WriteClass, WritesContent: declaration.WritesContent, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, HidesRow: declaration.HidesRow, BodyLimit: declaration.BodyLimitForAPI(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm, AnswersLatency: declaration.AnswersLatency,
		AbsentFields: declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, SendsOnLaterPost: declaration.SendsOnLaterPost, ProjectOf: core.ProjectPathOf(declaration.ProjectOf, declaration.Pattern),
	}
	switch {
	case declaration.HandlerKey != "":
		row.Handler = s.Deps.BoundHandlers[declaration.HandlerKey]
	case declaration.Handler != nil:
		row.Handler = s.bound(declaration.Handler)
	}
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	if declaration.Replay != nil {
		row.Replay = declaration.Replay(s.Server)
	}
	row.RefuseKey = declaration.RefuseKey
	if authorize := declaration.AuthorizeStoredSuccess; authorize != nil {
		row.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) bool {
			return authorize(s.Server, w, r, stored)
		}
	}
	row.DocumentOwner = core.DocumentOwnerOf(row.Pattern)
	if declaration.ResolvesQueryIDPrefix {
		row.Refusals = []apicode.Refusal{core.RefPrefixAmbiguousRefusal}
	}
	return core.ApiRoute{
		RouteRow: row, Version: core.ApiV1, Successor: declaration.Successor, ResultsScope: declaration.ResultsScope,
		HandlerKey: declaration.HandlerKey,
	}
}

func mountRow(row core.RouteRow) []core.ApiRoute {
	row.ProjectOf = core.ProjectPathOf(row.ProjectOf, row.Pattern)
	versions := []core.ApiVersion{core.ApiV1, core.ApiV2}
	if row.Versions == core.OnlyV2 {
		versions = []core.ApiVersion{core.ApiV2}
	}
	routes := make([]core.ApiRoute, 0, len(versions))
	for _, version := range versions {
		mounted := core.ApiRoute{RouteRow: row, Version: version, Columns: true}
		mounted.Pattern = core.VersionPrefix(version) + row.Pattern
		mounted.BodyLimit = row.BodyLimitForAPI()
		if version == core.ApiV1 {
			mounted.Successor = core.Successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	return routes
}

func testHookRoutes(s *server, hook core.RouteDecl) []core.ApiRoute {
	atV1 := v1Route(s, hook)
	atV1.TestHook = true
	atV2 := atV1
	atV2.Pattern = core.TestHookV2Pattern(hook.Pattern)
	atV2.Version = core.ApiV2
	atV1.Successor = core.Successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []core.ApiRoute{atV1, atV2}
}

func servedAt(version core.ApiVersion, routes []core.ApiRoute) []core.ApiRoute {
	count := 0
	for index := range routes {
		if routes[index].Version == version {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if routes[index].Version == version {
			served = append(served, routes[index])
		}
	}
	return served
}
