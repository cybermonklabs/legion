package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/settings", Caller: core.CallerRule{Kind: core.CallerSettingsForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings, store.OwnerWritesNewIssueSettings},
		Description: "Change how this Dispatch is set up. The body names new_issue, delivery or both. A part that it names is " +
			"replaced whole, null gives the part its default, and a part that it does not name stays. All of it is written, or " +
			"none. new_issue takes label and session, where an empty text clears the setting, except that a session the caller " +
			"may not see stays. delivery takes a workflow's file name or path in the deploy repository and stores the full path " +
			"that GitHub returns. A body that names neither part, one that names anything else, in it or in a part, and a value that " +
			"new_issue does not take are 400 INVALID_BODY, " +
			"a workflow that GitHub does not find is 400 DELIVERY_SETTINGS_INPUT, and a repository that the GitHub App cannot " +
			"read is 409 DELIVERY_SETTINGS_ACCESS. Needs the settings scope, as every write of a setting does (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise). Answers the settings as GET /api/v2/settings does for this caller, and a " +
			"repeat under the same Idempotency-Key answers them as they are then.",
		Handler:     (&Server{Server: s}).patchSettings,
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "settings", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: patchSettingsInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: settingsV2{}},
		Scope: core.ScopeDeploymentForAPI,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, {Condition: apicode.SettingValueInvalid, Code: apicode.InvalidBody}, core.SourceInputRefusal,
			apidelivery.SettingsInvalidRefusal, apidelivery.RepositoryUnreadableRefusal, core.GitHubReadFailedRefusal,
		},
		RefusalForm:            core.RefusalProblem,
		AuthorizeStoredSuccess: (&Server{Server: s}).answerSettingsAgain,
	}
})
