package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/settings", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings, store.OwnerWritesNewIssueSettings},
		Description: "Change how this Dispatch is set up. The body names new_issue, which is replaced whole, or null to give " +
			"it its default. new_issue takes label and session, where an empty text clears the setting, except that a session " +
			"the caller may not see stays. A body without new_issue, one that names anything else, in it or beside it, and a " +
			"value that new_issue does not take are 400 INVALID_BODY, and nothing is changed. Needs the settings scope, as " +
			"every write of a setting does (403 OAUTH_SCOPE_REQUIRED otherwise). Answers the settings as GET " +
			"/api/v2/settings does for this caller, and a repeat under the same Idempotency-Key answers them as they are then.",
		Handler:     (&Server{Server: s}).patchSettings,
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "settings", Kind: core.KindSingletonForAPI,
		Body:                   core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: patchSettingsInput{}},
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: settingsV2{}},
		Scope:                  core.ScopeDeploymentForAPI,
		Refusals:               []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}},
		RefusalForm:            core.RefusalProblem,
		AuthorizeStoredSuccess: (&Server{Server: s}).answerSettingsAgain,
	}
})
