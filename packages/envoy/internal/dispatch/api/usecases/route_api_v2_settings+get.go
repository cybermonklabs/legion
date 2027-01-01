package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/settings", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightFilteredForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings},
		Read:       core.ReadNoHistory,
		Description: "How this Dispatch is set up. Every signed-in caller reads it, and left_out names each part that " +
			"the caller may not see. new_issue and text_model are in every answer. delivery is left out for a limited " +
			"member, credential_broker for a credential without the person scope, and push for every caller that is not " +
			"a person's browser. Until PATCH /api/v2/settings stores new_issue, DISPATCH_NEW_ISSUE_LABEL and " +
			"DISPATCH_NEW_ISSUE_SESSION give its values. push holds the public key of this deployment's notifications, " +
			"a base64url uncompressed P-256 point, or null when push is off.",
		Handler:  (&Server{Server: s}).getSettings,
		Resource: "settings", Kind: core.KindSingletonForAPI,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: settingsV2{}},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal},
		RefusalForm: core.RefusalProblem,
	}
})
