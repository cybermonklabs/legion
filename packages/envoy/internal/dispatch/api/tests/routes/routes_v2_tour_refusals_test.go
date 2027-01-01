//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var tourRefusals = map[string][]testserver.TourRefusal{
	"PATCH /api/v2/people/{email}": {
		{Name: "a link for an unlisted email", Change: refusalPath("email", "unlisted@example.com"), Code: apicode.PasskeyLinkNotInvited},
		{Name: "a restricted registration", Change: refusalChange(map[string]any{"registration": map[string]any{"member_kind": "restricted"}}),
			Code: apicode.RestrictedMemberUnavailable},
		{Name: "a registration of an unknown kind", Change: refusalChange(map[string]any{"registration": map[string]any{"member_kind": "guest"}}),
			Code: apicode.MemberInput},
		{Name: "a registration that names no member_kind", Change: refusalChange(map[string]any{"registration": map[string]any{}}), Code: apicode.MemberInput},
		{Name: "a registration that is no object", Change: refusalChange(map[string]any{"registration": "full"}), Code: apicode.MemberInput},
		{Name: "a registration beside a link", Change: refusalBody("registration", nil), Code: apicode.MemberInput},
		{Name: "an invalid email", Change: refusalPath("email", "no-email"), Code: apicode.MemberInput},
		{Name: "no change named", Change: refusalBody("passkey_link", nil), Code: apicode.MemberInput},
		{Name: "both changes named", Change: refusalBody("passkeys", nil), Code: apicode.MemberInput},
		{Name: "passkeys that is not null", Change: refusalBody("passkeys", []any{}), Code: apicode.MemberInput},
	},
	"POST /api/v2/going-runs": {
		{Name: "a personal token naming a session a broker token proved for another person", Change: refusalSessionOfAnotherPerson, Code: apicode.ActorSessionMismatch},
	},
	"PUT /api/v2/going-runs/{id}/plan-review": {
		{Name: "a personal token cannot approve a plan", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
	},
	"PUT /api/v2/going-runs/{id}/reversal": {
		{Name: "a personal token cannot undo a run", Change: refusalCommandPersonalToken, Code: apicode.OAuthScopeRequired, ExplicitResponse: true},
		{Name: "a keyed reversal carrying a JSON body", Change: refusalReversalWithBody, Code: apicode.GoingPlanReviewInput},
	},
	"GET /api/v2/nodes": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
	},
	"GET /api/v2/agents": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/agents/{session_id}/answers": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
		{Name: "a to that is not after its from", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"GET /api/v2/agents/{session_id}/artifacts": {
		{Name: "the list, on a person's broker token, naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/agents/{session_id}/stream/history": {
		{Name: "a session_id that is not a UUID", Change: refusalPath("session_id", "no session"), Code: apicode.SessionIDInput},
		{Name: "an empty cursor", Change: refusalQueryReplaced("before", ""), Code: apicode.InvalidQuery},
		{Name: "a cursor the session did not answer", Change: refusalQueryReplaced("before", "unanswered"), Code: apicode.AgentHistoryNoAnswer},
	},
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
		{Name: "a credential proving a session, naming another in session=", Change: refusalQuery("session", "ses_other"), Code: apicode.ActorSessionMismatch},
	},
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report": {
		{Name: "a malformed event_id", Change: refusalPath("event_id", "dispatch-007"), Code: apicode.UnsubscribeRequestNotFound},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
	},
	"GET /api/v2/artifacts/{id}/subscribers": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {
		{Name: "a page that names its build and not the capability", Change: refusalHeader(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild), Code: apicode.EarlierPageRefused},
		{Name: "the shared token naming the session", Change: refusalUnprovenSession, Code: apicode.OAuthScopeRequired},
	},
	"POST /api/v2/issues/{key}/check-in/reminders": {
		{Name: "an ID that names no check-in of the issue", Change: refusalBody("check_in_id", "00000000-0000-4000-8000-000000000000"), Code: apicode.CheckInNotFound},
	},
	"GET /api/v2/issues/{key}/subscribers": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}": {
		{Name: "a page that names its build and not the capability", Change: refusalHeader(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild), Code: apicode.EarlierPageRefused},
		{Name: "the shared token naming the session", Change: refusalUnprovenSession, Code: apicode.OAuthScopeRequired},
	},
	"GET /api/v2/artifacts/{id}/versions/{number}": {
		{Name: "the blocks of a version holding an element a newer build wrote", Change: refusalStoredVersion(apitest.TourNewerContentVersion), Code: apicode.DocNewerContent},
		{Name: "the blocks of a version outside the schema", Change: refusalStoredVersion(tourMarkdownRefused), Code: apicode.DocSchema},
	},
	"GET /api/v2/known-sessions": {
		{Name: "an id that is no session id", Change: refusalQuery("id", "no session"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/reference-rows": {
		{Name: "a to that is no reference", Change: refusalQueryReplaced("to", "not a ref"), Code: apicode.InvalidReference},
		{Name: "a to that names a document, not an issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-1/spec"), Code: apicode.InvalidReference},
		{Name: "a to that names no issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-404"), Code: apicode.NotFound},
		{Name: "a surface no page draws", Change: refusalQueryReplaced("surface", "margin"), Code: apicode.InvalidQuery},
		{Name: "no node kind", Change: refusalQueryReplaced("node_kind", ""), Code: apicode.InvalidQuery},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/reference-row-count": {
		{Name: "a to that names a document, not an issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-1/spec"), Code: apicode.InvalidReference},
		{Name: "a to that names no issue", Change: refusalQueryReplaced("to", "dispatch://NOPE-404"), Code: apicode.NotFound},
		{Name: "no edge kind", Change: refusalQueryReplaced("kind", ""), Code: apicode.InvalidQuery},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/search-results": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
		{Name: "a number_project that is no project key", Change: refusalQuery("number_project", "lower"), Code: apicode.InvalidNumberProject},
		{Name: "a status that is no issue status", Change: refusalQuery("status", "nope"), Code: apicode.InvalidStatus},
		{Name: "an author that is no actor id", Change: refusalQuery("author", "has space"), Code: apicode.InvalidAuthor},
	},
	"GET /api/v2/search-records": {
		{Name: "an after that is no time and id", Change: refusalQuery("after", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "no window", Change: refusalWithoutWindow, Code: apicode.SearchRecordsWindowOver24Hours},
		{Name: "a window of 24 hours and one second", Change: refusalWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours},
	},
	"POST /api/v2/search-records/{id}/opened-hits": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SearchRecordNotFound},
		{Name: "another person's search", Change: refusalAsBob, Code: apicode.SearchRecordNotYours},
		{Name: "a hit the search did not answer at that rank", Change: refusalBody("id", "a-hit-the-search-never-answered"), Code: apicode.OpenedHitNotAtRank},
	},
	"GET /api/v2/related-check-stats": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/merge-bot/groups": {
		{Name: "a day that is no date", Change: refusalQueryReplaced("day", "2026-13-07"), Code: apicode.InvalidQuery},
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "cybermonklabs"), Code: apicode.InvalidRepository},
	},
	"GET /api/v2/merge-window/tail": {
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "cybermonklabs"), Code: apicode.InvalidRepository},
		{Name: "a repo the merge window does not serve", Change: refusalQueryReplaced("repo", "another/repo"), Code: apicode.NotFound},
	},
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a from commit that is no full SHA", Change: refusalQueryReplaced("from", "not-a-sha"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/snippets": {
		{Name: "a repo that is no owner/name", Change: refusalQueryReplaced("repo", "tour"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQueryReplaced("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/reference-targets": {
		{Name: "a ref that is no reference", Change: refusalQuery("ref", "not a ref"), Code: apicode.InvalidReference},
	},
	apitest.OutsideTaskGrantsReadRow: {
		{Name: "another project's proven daemon", Change: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
			request.As = testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As
			return request
		}, Code: apicode.RunReportForbidden},
		{Name: "a key of no project, whose daemon the caller cannot prove: the caller rule refuses before the project is read",
			Change: refusalPath("key", "NOPE"), Code: apicode.RunReportForbidden},
	},
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
	"DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {
		{Name: "a key of no issue, whose project's daemon the caller cannot prove: the caller rule refuses before the issue is read",
			Change: refusalPath("key", "NOPE-404"), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/projects": {
		{Name: "a key that is no project key", Change: refusalBody("key", "lower"), Code: apicode.InvalidProject},
	},
	"POST /api/v2/going-requests": {
		{Name: "a token that names another project, asking of a private project it does not name", Change: refusalGoingInAPrivateProject, Code: apicode.ProjectNotFound},
	},
	"POST /api/v2/priorities": {
		{Name: "a blank title", Change: refusalBody("title", "  "), Code: apicode.PriorityInput},
	},
	"PATCH /api/v2/priorities/{id}": {
		{Name: "an expected title the priority no longer stores", Change: refusalBody("expected", map[string]any{"title": "A title the tour never wrote"}), Code: apicode.PriorityChanged},
		{Name: "an expected description beside no description written", Change: refusalBody("expected", map[string]any{"description": "A description the tour never wrote"}), Code: apicode.PriorityInput},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/experiment": {
		{Name: "an experiment outside the daemon's rule for names", Change: refusalBody("experiment", "Not A Name"), Code: apicode.StepInput},
		{Name: "a variant without its experiment", Change: refusalBody("experiment", nil), Code: apicode.StepInput},
		{Name: "neither the experiment nor the variant", Change: refusalWithoutExperiment, Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {
		{Name: "a start_commit that is no whole commit id", Change: refusalBody("start_commit", apitest.HeadX[:39]), Code: apicode.StepInput},
		{Name: "a fix_check of a run named a retro", Change: refusalBody("kind", "retro"), Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "a precondition behind the document", Change: refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken}), Code: apicode.PreconditionFailed},
		{Name: "a precondition naming neither document nor blocks", Change: refusalBody("precondition", map[string]any{}), Code: apicode.InvalidPrecondition},
		{Name: "a quote the spec does not hold", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "words the tour never wrote", "with": "new words"}}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "a", "with": "the"}}), Code: apicode.TargetAmbiguous},
		{Name: "a check block that breaks a rule of a check CI proves", Change: refusalBody("ops", []map[string]any{{"op": "insert", "after": "end", "markdown": tourCICheckBroken}}), Code: apicode.InvalidCICheck},
		{Name: "an agent's edit dropping an answered ask's block", Change: refusalEditDropsAnsweredAsk, Code: apicode.AnsweredAskKept},
		{Name: "an edit of a retired document", Change: refusalOnRetiredDocument, Code: apicode.DocumentRetired},
		{Name: "an edit of a retired decisions document", Change: refusalOnRetiredDecisions, Code: apicode.DecisionsAreNodes},
		{Name: "an edit of a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanWrite(map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A step the holder did not write."}},
		})), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/artifacts/{id}/comments": {
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
		{Name: "a quote in a retired document", Change: refusalQuoteInRetiredProjectDocument, Code: apicode.DocumentRetired},
	},
	"POST /api/v2/artifacts/{id}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
	},
	"POST /api/v2/issues/{key}/close": {
		{Name: "a personal token naming a session a broker token proved for another person", Change: refusalTokenNamingSessionOfAnotherPerson, Code: apicode.ActorSessionMismatch},
	},
	"POST /api/v2/issues/{key}/comments": {
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"GET /api/v2/issues/{key}/ask-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/issues/{key}/comment-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/issues/{key}/message-threads": {
		{Name: "a before that is no time and id", Change: refusalQueryReplaced("before", "yesterday"), Code: apicode.PositionInvalid},
		{Name: "an after above the newest thread", Change: refusalQueryReplaced("after", "2999-01-01T00:00:00.000000Z,"+uuid.NewString()), Code: apicode.PositionInvalid},
		{Name: "an empty author", Change: refusalQueryReplaced("author", ""), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/issues/{key}/asks": {
		{Name: "a recipient who has not signed in", Change: refusalBody("asked_of", "unknown@example.com"), Code: apicode.AssigneeNotAllowed},
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"PATCH /api/v2/issues/{key}": {
		{Name: "a status-change option beside ordinary patch fields",
			Change: refusalBody("include_children", true), Code: apicode.StatusChangeInput},
		{Name: "a preview blocked by an open child",
			Change: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
				key := request.Path["key"]
				testserver.TourStatusChild(t, tour, apitest.TourIssue{Key: key})
				request.Body = map[string]any{"status": "done", "dry_run": true}
				return request
			}, Code: apicode.ParentStatusConflict},
		{Name: "a keyed status change with no credential", Change: refusalKeyedStatusChange, Code: apicode.NoIdentity},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
	"GET /api/v2/issues": {
		{Name: "a page_token that does not decode", Change: refusalQuery("page_token", "not-a-valid-page-token"), Code: apicode.PageTokenInvalid},
		{Name: "offset=0 beside continuation=true", Change: refusalContinuationOffset, Code: apicode.PageTokenOffset},
		{Name: "a page_token with moved=true added", Change: refusalContinuationFilters("/issues"), Code: apicode.PageTokenFilters},
		{Name: "a page_token sent by another person", Change: refusalContinuationCaller("/issues"), Code: apicode.PageTokenCaller},
		{Name: "a page_token whose continuation expired", Change: refusalContinuationExpired("/issues"), Code: apicode.PageTokenExpired},
	},
	"GET /api/v2/projects/{key}/issues": {
		{Name: "a page_token that does not decode", Change: refusalQuery("page_token", "not-a-valid-page-token"), Code: apicode.PageTokenInvalid},
		{Name: "offset=0 beside continuation=true", Change: refusalContinuationOffset, Code: apicode.PageTokenOffset},
		{Name: "a page_token with moved=true added", Change: refusalContinuationFilters("/projects/{key}/issues"), Code: apicode.PageTokenFilters},
		{Name: "a page_token sent by another person", Change: refusalContinuationCaller("/projects/{key}/issues"), Code: apicode.PageTokenCaller},
		{Name: "a page_token whose continuation expired", Change: refusalContinuationExpired("/projects/{key}/issues"), Code: apicode.PageTokenExpired},
		{Name: "a q past 200 characters", Change: refusalQuery("q", strings.Repeat("a", 201)), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/issues": {
		{Name: "a spec that is no Proof document", Change: refusalBody("spec", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a spec whose ask breaks its content rule", Change: refusalBody("spec", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a spec whose check breaks a rule of a check CI proves", Change: refusalBody("spec", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "a token that names another project, into a private project it does not name", Change: refusalCreateInAPrivateProject, Code: apicode.NotFound},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
	},
	"POST /api/v2/issues/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "an ask that breaks its content rule", Change: refusalBody("content", tourAskBlockBroken), Code: apicode.InvalidAskBlock},
		{Name: "a check that breaks a rule of a check CI proves", Change: refusalBody("content", tourCICheckBroken), Code: apicode.InvalidCICheck},
		{Name: "an agent's upload dropping an answered ask's block", Change: refusalUploadDropsAnsweredAsk(false), Code: apicode.AnsweredAskKept},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleIssueUpload, Code: apicode.PreconditionFailed},
		{Name: "a replacement of a document that names no version of it", Change: refusalUploadNamesNoVersion(false), Code: apicode.PreconditionRequired},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/issues/{key}/artifacts"), Code: apicode.PreconditionFailed},
		{Name: "a document named decisions.md", Change: refusalBody("name", "decisions.md"), Code: apicode.DecisionsAreNodes},
		{Name: "an upload over a retired document", Change: refusalUploadOverRetired(false), Code: apicode.DocumentRetired},
		{Name: "a file upload under a retired document's name", Change: refusalUploadOverRetired(true), Code: apicode.DocumentRetired},
		{Name: "a markdown file that is not UTF-8", Change: refusalUploadedFile("tour-notes.md", "text/markdown", "# a\xffb\n"), Code: apicode.InvalidUTF8},
		{Name: "a markdown file holding U+0000", Change: refusalUploadedFile("tour-notes.md", "text/markdown", "a\x00b"), Code: apicode.NULCharacter},
		{Name: "an upload over a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanUpload), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/projects/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "an agent's upload dropping an answered ask's block", Change: refusalUploadDropsAnsweredAsk(true), Code: apicode.AnsweredAskKept},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleProjectUpload, Code: apicode.PreconditionFailed},
		{Name: "a replacement of a document that names no version of it", Change: refusalUploadNamesNoVersion(true), Code: apicode.PreconditionRequired},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/projects/{key}/artifacts"), Code: apicode.PreconditionFailed},
	},
	"POST /api/v2/agents/{session_id}/artifacts": {
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/agents/{session_id}/artifacts"), Code: apicode.PreconditionFailed},
		{Name: "a file whose Content-Type is not UTF-8", Change: refusalUploadedFile("tour-blob.bin", "application/octet-stream; x=\"a\xffb\"", "blob"), Code: apicode.InvalidUTF8},
	},
	"POST /api/v2/agents/{session_id}/interrupts": {
		{Name: "an id that is no uuid", Change: refusalPath("session_id", "not-a-uuid"), Code: apicode.SessionIDInput},
		{Name: "an empty turn id", Change: refusalBody("turn_id", ""), Code: apicode.InterruptInput},
		{Name: "no session answers", Change: refusalPath("session_id", "cccccccc-cccc-4ccc-accc-cccccccccccc"), Code: apicode.AgentNoAnswer},
		{Name: "a person-scoped broker token naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/credential-grants": {
		{Name: "the broker's refusal of the approver", Change: brokerRefuses(http.MethodGet, "/v1/grants", "APPROVER_REQUIRED", http.StatusBadRequest), Code: apicode.ApproverRequired},
	},
	"DELETE /api/v2/credential-grants/{id}": {
		{Name: "a grant the broker saw move", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_MOVING", http.StatusConflict), Code: apicode.GrantMoving},
		{Name: "a code of the broker's the route does not declare", Change: brokerRefuses(http.MethodPost, "/v1/grants/{id}/revoke-by-approver", "GRANT_SHIFTING", http.StatusConflict), Code: apicode.AgentSecretsRefusalUndeclared},
	},
	"GET /api/v2/credential-requests": {
		{Name: "the broker's refusal of the states", Change: brokerRefuses(http.MethodGet, "/v1/pending", "STATE_INPUT", http.StatusBadRequest), Code: apicode.StateInput},
	},
	"PUT /api/v2/credential-requests/{id}/state": {
		{Name: "a denial that names scopes", Change: credentialStateWithScopes("denied"), Code: apicode.InvalidBody},
		{Name: "a dismissal that names scopes", Change: credentialStateWithScopes("dismissed"), Code: apicode.InvalidBody},
		{Name: "a code that is not the login's", Change: brokerRefuses(http.MethodPost, "/v1/credential-requests/{id}/approve", "CODE_MISMATCH", http.StatusForbidden), Code: apicode.CodeMismatch},
		{Name: "a secret request, decided on the broker's page", Change: brokerAnswers(http.MethodPost, "/v1/credential-requests/{id}/approve", http.StatusForbidden, map[string]string{
			"code": "DECIDE_ON_BROKER_PAGE", "error": "decide it on the broker's page", "approve_url": "https://secrets.example.com/approve/tour", "answer_id": "tour-broker-answer",
		}), Code: apicode.DecideOnBrokerPage},
	},
	"POST /api/v2/machine-login-lookups": {
		{Name: "a code no machine login has", Change: brokerRefuses(http.MethodPost, "/v1/machine-logins/lookup", "NO_SUCH_CODE", http.StatusNotFound), Code: apicode.NoSuchCode},
	},
	"GET /api/v2/machine-logins": {
		{Name: "Dispatch's own account, which the broker does not list", Change: brokerRefuses(http.MethodGet, "/v1/launcher-credentials", "ACCOUNT_NOT_LISTED", http.StatusForbidden), Code: apicode.AccountNotListed},
	},
	"DELETE /api/v2/machine-logins/{id}": {
		{Name: "a machine login the caller did not approve", Change: brokerRefuses(http.MethodPost, "/v1/launcher-credentials/{id}/revoke-by-approver", "NOT_APPROVER", http.StatusForbidden), Code: apicode.NotApprover},
	},
	"GET /api/v2/me/signins": {
		{Name: "the broker's refusal of the person", Change: brokerRefuses(http.MethodGet, "/v1/person-signins", "PERSON_REQUIRED", http.StatusBadRequest), Code: apicode.PersonRequired},
	},
	"DELETE /api/v2/me/signins/{id}": {
		{Name: "a sign-in id the broker refuses", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "SIGNIN_ID_INPUT", http.StatusBadRequest), Code: apicode.SigninIDInput},
		{Name: "Dispatch's own account, past the broker's rate", Change: brokerRefuses(http.MethodPost, "/v1/person-signins/{id}/revoke", "RATE_LIMITED", http.StatusTooManyRequests), Code: apicode.RateLimited},
	},
	"PATCH /api/v2/comments/{id}": {
		{Name: "an edit made over words a later edit replaced", Change: refusalBody("words_revision", "0"), Code: apicode.NodeChanged},
	},
	"PUT /api/v2/comments/{id}/body": {
		{Name: "no If-Match", Change: refusalWithoutHeader("If-Match"), Code: apicode.PreconditionRequired},
		{Name: "If-Match: *", Change: refusalHeader("If-Match", "*"), Code: apicode.PreconditionRequired},
		{Name: "an If-Match naming a body another save replaced", Change: refusalCommentSavedSince, Code: apicode.PreconditionFailed},
		{Name: "another person's comment", Change: refusalAsBob, Code: apicode.NotAuthor},
	},
	"PUT /api/v2/comments/{id}/state": {
		{Name: "an accept of a suggestion on a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanSuggestionAccept), Code: apicode.RunReportForbidden},
	},
	"DELETE /api/v2/comments/{id}": {
		{Name: "a delete of an insertion suggested on a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanInsertionDelete), Code: apicode.RunReportForbidden},
	},
	"GET /api/v2/issues/{key}/checks": {
		{Name: "an at that is no commit", Change: refusalQuery("at", "not-a-commit"), Code: apicode.InvalidQuery},
		{Name: "an empty check", Change: refusalQuery("check", ""), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/issues/{key}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
		{Name: "exclude_types naming an unknown type", Change: refusalQuery("exclude_types", "not.a.type"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/artifacts/{id}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
		{Name: "exclude_types naming an unknown type", Change: refusalQuery("exclude_types", "not.a.type"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/issues/{key}/handoffs/bodies": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidQuery},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.HandoffIDInput},
	},
	"GET /api/v2/projects/{key}/spec-check-results": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/projects/{key}/spec-check-run-reads": {
		{Name: "a commit that is no commit", Change: refusalQueryReplaced("commit", "main"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/spec-check-results": {
		{Name: "a person", Change: refusalByAlice, Code: apicode.ResultsScopeRequired},
		{Name: "a verdict that is no verdict", Change: refusalBody("verdict", "maybe"), Code: apicode.ResultInput},
		{Name: "a commit that is not the run's", Change: refusalBody("commit", apitest.ShaOne), Code: apicode.CommitNotTheRuns},
		{Name: "a run of another repository", Change: refusalRunOfAnotherRepository, Code: apicode.RepositoryNotTheProjects},
		{Name: "a check the spec files do not hold", Change: refusalBody("check", "no-such-check"), Code: apicode.CheckNotInFiles},
		{Name: "a check of another job", Change: refusalBody("check", "second-probe-passes"), Code: apicode.CheckNotThisJobs},
		{Name: "a check run recorded at another commit", Change: refusalSpecRunRecordedAt(apitest.ShaOne), Code: apicode.CheckRunNotTheRuns},
		{Name: "a check run with no record", Change: refusalSpecRunRecordedAt(""), Code: apicode.CheckRunUnreadable},
		{Name: "spec files GitHub does not answer", Change: refusalSpecRun(func(github *apitest.SpecGitHub) { github.FilesStatus = http.StatusBadGateway }), Code: apicode.GitHubUnreadable},
		{Name: "spec files with a problem", Change: refusalSpecRun(func(github *apitest.SpecGitHub) {
			github.Files[apitest.SpecResultsCommit] = map[string]string{"broken.yaml": "---\ntype: requirement\n"}
		}), Code: apicode.SpecFilesRefused},
		{Name: "a workflow file GitHub does not show", Change: refusalSpecRun(func(github *apitest.SpecGitHub) { github.WorkflowStatus = http.StatusNotFound }), Code: apicode.WorkflowNotShown},
	},
	"POST /api/v2/issues/{key}/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"PATCH /api/v2/artifacts/{id}": {
		{Name: "a rename to a decisions document", Change: refusalBody("name", "decisions.md"), Code: apicode.DecisionsAreNodes},
	},
	"POST /api/v2/artifacts/{id}/versions": {
		{Name: "a version of a retired document", Change: refusalOnRetiredDocument, Code: apicode.DocumentRetired},
		{Name: "a version of a plan document its plan task holds, named by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanWrite(map[string]any{"summary": "A version the holder did not name."})), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		{Name: "a rebuild from markdown of a plan document its plan task holds, by a caller that is not its holder", Change: refusalWriteToHeldPlan(heldPlanWrite(map[string]any{"markdown": "# Plan\n\nA plan the holder did not write.\n"})), Code: apicode.RunReportForbidden},
	},
	"GET /api/v2/projects/{key}/plans": {
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an action that is neither join nor end", Change: refusalBody("action", "pause"), Code: apicode.InvalidBody},
		{Name: "a start error past its comment's block bound", Change: refusalBody("last_error", strings.Repeat("x", contracts.DispatchBlockUnits+1)), Code: apicode.CapExceeded},
		{Name: "a start error that holds an ask block", Change: refusalBody("last_error", "\n\n:::ask{urgency=\"med\"}\nWhich one?\n:::"), Code: apicode.DecisionBlockInBody},
		{Name: "a second end of an ended item", Change: refusalOutageEndedAgain, Code: apicode.IssueClosed},
	},
	"PATCH /api/v2/asks/{id}": {
		{Name: "a reword made over words a later reword replaced", Change: refusalRewordOverOlderWords, Code: apicode.NodeChanged},
	},
	"PUT /api/v2/asks/{id}/rewrite": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskNotFound},
		{Name: "instructions past their bound", Change: refusalBody("instructions", strings.Repeat("x", askroutes.MaxInstructions+1)), Code: apicode.CapExceeded},
	},
	"POST /api/v2/asks/{id}/rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"POST /api/v2/asks/{id}/instructed-rewrites": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"GET /api/v2/asks/{id}/rewrites/stream": {
		{Name: "an ask id that is no UUID", Change: refusalPath("id", "not-a-uuid"), Code: apicode.AskIDInput},
	},
	"GET /api/v2/me/reviews": {
		{Name: "a from that is after its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"GET /api/v2/me/threads": {
		{Name: "an after outside the dismissed threads", Change: refusalQuery("after", "1"), Code: apicode.InvalidQuery},
	},
	"PATCH /api/v2/me/marks": {
		{Name: "a mark whose members are not its kind's", Change: refusalBody("items", []map[string]any{{"kind": "issue", "id": "TOUR-1", "pinned": "yes"}}), Code: apicode.InvalidJSON},
	},
	"POST /api/v2/session-moves": {
		{Name: "a body that is no JSON", Change: refusalAsUpload, Code: apicode.JSONContentType},
		{Name: "a sandbox_uid that is no string", Change: refusalBody("sandbox_uid", 1), Code: apicode.InvalidJSON},
		{Name: "a body past its byte bound", Change: refusalBody("registration_proof", strings.Repeat("a", contracts.JSONRequestMaxBytes)), Code: apicode.RequestTooLarge},
	},
}

func v2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, table []core.ApiRouteForTest) {
	first := map[string]testserver.TourStep{}
	for _, step := range testserver.TourSteps() {
		if _, seen := first[step.Route()]; !seen {
			first[step.Route()] = step
		}
	}
	inTourWalkGroups(t, func(t *testing.T, group int, _ []testserver.TourStep) {
		tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
		contract := testserver.NewTourContract(t)
		tour.WalkRefusals(t, "tourRefusals", refusalGroup(tourRefusals, group, tourWalkGroups), first, tour.StepRoute, func(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, refusal testserver.TourRefusal) {
			if refusal.ExplicitResponse && apitest.OpenAPIAt(contract.At(route.Pattern).Document, "paths", route.Pattern,
				strings.ToLower(route.Method), "responses", strconv.Itoa(refusal.Code.Status())) == nil {
				t.Errorf("%s %s does not declare a response at %d", route.Method, route.Pattern, refusal.Code.Status())
			}
			contract.HoldRefusal(t, route, tour, request, refusal.Code)
		})
	})
}

func refusalGroup(refusals map[string][]testserver.TourRefusal, group, groups int) map[string][]testserver.TourRefusal {
	routes := slices.Sorted(maps.Keys(refusals))
	walk := map[string][]testserver.TourRefusal{}
	for index := group; index < len(routes); index += groups {
		walk[routes[index]] = refusals[routes[index]]
	}
	return walk
}

func refusalCommandPersonalToken(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.As = testserver.TourBearer(testserver.PersonalTokenOwnedBy(t, tour.Database, apitest.CommandWitnessAlice, model.ScopePerson, model.ScopeApprove))
	return request
}

func refusalReversalWithBody(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{}
	request.Key = "tour-reversal-with-body"
	return request
}

func credentialStateWithScopes(state string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Body = map[string]any{"state": state, "scopes": []string{model.ScopePerson}}
		return request
	}
}

// refusalChange sends body in place of the step's own.
func refusalChange(body map[string]any) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Body = body
		return request
	}
}

func refusalPath(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Path = maps.Clone(request.Path)
		request.Path[name] = value
		return request
	}
}

func refusalQuery(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Query = apitest.WithQueryValue(request.Query, name, value)
		return request
	}
}

func refusalReversedWindow(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	query := url.Values{}
	for key, values := range request.Query {
		query[key] = slices.Clone(values)
	}
	now := time.Now().UTC()
	query.Set("from", now.Add(-time.Hour).Format(time.RFC3339))
	query.Set("to", now.Add(-2*time.Hour).Format(time.RFC3339))
	request.Query = query
	return request
}

func refusalQueryReplaced(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		query := url.Values{name: {value}}
		for key, values := range request.Query {
			if key != name {
				query[key] = slices.Clone(values)
			}
		}
		request.Query = query
		return request
	}
}

func refusalAsBob(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourPerson("bob")
	return request
}

func refusalUnprovenSession(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourBearer("agent-token")
	request.Body = map[string]any{"actor": map[string]any{"kind": "session", "id": request.Path["session_id"]}}
	return request
}

func refusalHeader(name, value string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Header = request.Header.Clone()
		if request.Header == nil {
			request.Header = http.Header{}
		}
		request.Header.Set(name, value)
		return request
	}
}

func refusalWithoutHeader(name string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

func refusalRewordOverOlderWords(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{"question": "Which way did the tour go?", "words_revision": "0"}
	return request
}

func refusalCommentSavedSince(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	saved := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/comments/"+request.Path["id"],
		map[string]any{"body": "Another tab's save of the toured comment."}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the other save: %d %s", saved.Code, saved.Body.String())
	}
	return request
}

func refusalWithoutWindow(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	query := url.Values{}
	for name, values := range request.Query {
		if name != "from" && name != "to" {
			query[name] = slices.Clone(values)
		}
	}
	request.Query = query
	return request
}

func refusalWindowOverADay(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request = refusalWithoutWindow(t, tour, request)
	to := time.Now().UTC()
	request.Query.Set("from", to.Add(-search.SearchRecordsWindowMaxForTest-time.Second).Format(time.RFC3339))
	request.Query.Set("to", to.Format(time.RFC3339))
	return request
}

func refusalByAlice(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.As = testserver.TourPerson("alice")
	return request
}

func refusalRunOfAnotherRepository(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "another default repository", `update projects set default_repo = 'tour/another' where key = $1`, request.Path["key"])
	return request
}

func refusalSpecRun(change func(*apitest.SpecGitHub)) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		github := apitest.NewSpecGitHub()
		change(github)
		return tour.SpecRun(t, github, apitest.SpecResultsCommit)
	}
}

func refusalSpecRunRecordedAt(commit string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		return tour.SpecRun(t, apitest.NewSpecGitHub(), commit)
	}
}

func refusalAnotherSession(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-for-a-person-" + uuid.NewString()
	tour.BrokerSays(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	request.Query = apitest.WithQueryValue(request.Query, "session", "session-tour-another")
	return request
}

func refusalSessionOfAnotherPerson(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	session := "session-tour-of-another-person-" + uuid.NewString()
	if _, err := access.TieSession(t.Context(), tour.Database.Pool, session, "another-person-of-the-tour@d.example", access.ProofHeld); err != nil {
		t.Fatalf("tie %s to another person: %v", session, err)
	}
	request.Query = apitest.WithQueryValue(request.Query, "session", session)
	return request
}

func refusalTokenNamingSessionOfAnotherPerson(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.As = testserver.TourBearer(tour.PersonToken)
	return refusalSessionOfAnotherPerson(t, tour, request)
}

func refusalCreateInAPrivateProject(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	body["force"] = true
	request.Body = body
	testserver.MadePrivateUntilHeld(t, tour, body["project"].(string))
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{tour.Project(t)}
	tour.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	return request
}

func refusalGoingInAPrivateProject(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	private := tour.Project(t)
	testserver.MadePrivateUntilHeld(t, tour, private)
	body := maps.Clone(request.Body.(map[string]any))
	body["project"] = private
	request.Body = body
	caller := testserver.NewBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects = []string{tour.Project(t)}
	tour.BrokerSays(token, answer)
	request.As = testserver.TourCaller{Token: token, Broker: caller}
	return request
}

func refusalStoredVersion(markdown string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		apitest.SeedExec(t, tour.Database, "the version's stored markdown", `
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2::int
		`, request.Path["id"], request.Path["number"], markdown)
		request.Query = apitest.WithQueryValue(request.Query, "include", "blocks")
		return request
	}
}

func eventIDsPastCap() string {
	ids := make([]string, core.MaxEventIDsForTest+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	return strings.Join(ids, ",")
}

func refusalEditDropsAnsweredAsk(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	issue := tour.Issue(t)
	tour.Answer(t, tour.QuestionBlock(t, issue), "Left.")
	testserver.AwaitSettled(t, tour.Database, issue.Document)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = issue.Document
	request.As = testserver.TourBearer("agent-token")
	request.Body = map[string]any{
		"actor":        map[string]any{"kind": "session", "id": apitest.TourSession},
		"ops":          []map[string]any{{"op": "delete", "block": "tour-way"}},
		"precondition": apitest.UploadBase(t, tour.Handler, issue.Document),
	}
	return request
}

func refusalUploadDropsAnsweredAsk(project bool) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		name := request.Body.(map[string]any)["name"].(string)
		var document model.Artifact
		if project {
			document = testserver.CreateProjectDocument(t, tour.Handler, request.Path["key"], name, apitest.TourQuestionBlock)
			testserver.AwaitSettled(t, tour.Database, document.ID)
		} else {
			document = tour.IssueDocument(t, request.Path["key"], name, apitest.TourQuestionBlock)
		}
		tour.Answer(t, testserver.BlockAskOf(t, tour.Handler, document.ID, "tour-way"), "Left.")
		testserver.AwaitSettled(t, tour.Database, document.ID)
		request.As = testserver.TourBearer("agent-token")
		request.Body = map[string]any{
			"actor":        map[string]any{"kind": "session", "id": apitest.TourSession},
			"name":         name,
			"content":      "The replacement leaves out the answered ask.\n",
			"precondition": apitest.UploadBase(t, tour.Handler, document.ID),
		}
		return request
	}
}

func refusalUploadNamesNoVersion(project bool) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		const name, held = "tour-replaced.md", "# Notes\n\nWhat the document holds.\n"
		if project {
			testserver.CreateProjectDocument(t, tour.Handler, request.Path["key"], name, held)
		} else {
			tour.IssueDocument(t, request.Path["key"], name, held)
		}
		request.Body = map[string]any{"name": name, "content": "# Notes\n\nWhat the upload would put in its place.\n"}
		return request
	}
}

const tourHeldPlan = "# Plan\n\nThe step the tour plans.\n\nA step the tour suggests.\n"

func refusalWriteToHeldPlan(aim func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any)) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		issue := tour.Issue(t)
		plan := tour.IssueDocument(t, issue.Key, "plan.md", tourHeldPlan)
		request.Path, request.Body = aim(t, tour, issue, plan)
		request.As = testserver.TourPerson("alice")
		testserver.ActivateTaskTeam(t, testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As})
		return request
	}
}

func heldPlanWrite(body map[string]any) func(*testing.T, *testserver.RouteTour, apitest.TourIssue, model.Artifact) (map[string]string, any) {
	return func(_ *testing.T, _ *testserver.RouteTour, _ apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
		return map[string]string{"id": plan.ID}, body
	}
}

func heldPlanUpload(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
	t.Helper()
	return map[string]string{"key": issue.Key}, map[string]any{
		"name": "plan.md", "content": "# Plan\n\nA plan the holder did not write.\n", "precondition": apitest.UploadBase(t, tour.Handler, plan.ID),
	}
}

func heldPlanSuggestionAccept(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
	t.Helper()
	suggestion := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
		"body": "Say the step plainer.", "anchor": map[string]any{"artifact": plan.Slug, "quote": "The step the tour plans."},
		"suggestion": map[string]any{"replace_with": "The plainer step the tour plans."},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	return map[string]string{"id": suggestion.ID}, map[string]any{"state": "accepted"}
}

func heldPlanInsertionDelete(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, plan model.Artifact) (map[string]string, any) {
	t.Helper()
	const mark, inserted = "tour-held-plan-insertion", "A step the tour suggests."
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	apitest.WriteBrowserMark(t, tour.Database, testserver.RoutedDocuments(t, tour.Served), plan.ID, docs.MarkSpec{
		Kind: docs.MarkSuggestion, ID: mark, Attrs: apitest.BrowserSuggestionAttrs(mark, "user:alice", "insert"),
	}, inserted)
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	storeInOneUpdate(t, tour.Database, plan.ID)
	tour.Set(t, sidebyside.State{Evicted: plan.ID})
	suggestion := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{
		"body": "Add this step.", "anchor": map[string]string{"artifact": plan.Slug, "mark_id": mark},
		"suggestion": map[string]string{"replace_with": inserted},
	}, "alice")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	return map[string]string{"id": suggestion.ID}, nil
}

func refusalOnRetiredDocument(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	document := tour.IssueDocument(t, tour.Issue(t).Key, "notes.md", "# Notes\n\nWhat a conversion retired.\n")
	apitest.RetireTestDocument(t, tour.Database, document.ID)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = document.ID
	return request
}

func refusalOnRetiredDecisions(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	decisions := apitest.SeedDecisionsDocument(t, tour.Database, api.ServerDepsForTest(tour.Served).Docs.(testserver.ContentWriteRecorder).Service, tour.Issue(t).Key,
		"# Decisions\n\n## The tour retires this\n\nThe spec holds this decision now.\n")
	apitest.RetireTestDocument(t, tour.Database, decisions)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = decisions
	return request
}

func refusalQuoteInRetiredProjectDocument(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	apitest.RetireTestDocument(t, tour.Database, request.Path["id"])
	return refusalDocumentAnchor("quote", "passage")(t, tour, request)
}

func refusalUploadOverRetired(file bool) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		const name = "notes.md"
		document := tour.IssueDocument(t, request.Path["key"], name, "# Notes\n\nWhat a conversion retired.\n")
		apitest.RetireTestDocument(t, tour.Database, document.ID)
		if file {
			request.Body = apitest.TourUpload{Fields: map[string]string{"name": name}, Filename: name, ContentType: "text/plain", Content: []byte("plain text\n")}
		} else {
			request.Body = map[string]any{"name": name, "content": "# Notes\n\nNew words for a retired document.\n"}
		}
		return request
	}
}

func refusalUploadedFile(name, contentType, content string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		request.Body = apitest.TourUpload{Fields: map[string]string{"name": name}, Filename: name, ContentType: contentType, Content: []byte(content)}
		return request
	}
}

func refusalAsUpload(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = apitest.TourUpload{Filename: "body.json", ContentType: "application/json", Content: []byte("{}")}
	return request
}

func refusalContinuationOffset(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Query = apitest.WithQueryValue(request.Query, "continuation", "true")
	request.Query = apitest.WithQueryValue(request.Query, "offset", "0")
	return request
}

func refusalContinuationToken(t *testing.T, tour *testserver.RouteTour, pattern string, request testserver.TourRequest) (testserver.TourRequest, uuid.UUID) {
	t.Helper()
	project := request.Path["key"]
	if project == "" {
		project = request.Query.Get("project")
	}
	tour.IssueIn(t, project)
	first := request
	first.Query = apitest.WithQueryValue(first.Query, "limit", "1")
	first.Query = apitest.WithQueryValue(first.Query, "continuation", "true")
	token, id := tour.ContinuedPageToken(t, pattern, first)
	request.Query = apitest.WithQueryValue(request.Query, "limit", "1")
	request.Query = apitest.WithQueryValue(request.Query, "page_token", token)
	return request, id
}

func refusalContinuationFilters(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, _ := refusalContinuationToken(t, tour, pattern, request)
		later.Query = apitest.WithQueryValue(later.Query, "moved", "true")
		return later
	}
}

func refusalContinuationCaller(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, _ := refusalContinuationToken(t, tour, pattern, request)
		later.As = testserver.TourPerson("bob")
		return later
	}
}

func refusalContinuationExpired(pattern string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		later, id := refusalContinuationToken(t, tour, pattern, request)
		apitest.ExpireContinuation(t, tour.Database, id)
		return later
	}
}
