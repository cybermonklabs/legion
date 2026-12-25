package api

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type tourRefusal struct {
	Name   string
	Change func(t *testing.T, tour *routeTour, request tourRequest) tourRequest
	Code   apicode.Code
}

var tourRefusals = map[string][]tourRefusal{
	"GET /api/v2/deploy-runs/{id}": {
		{Name: "an id that is not a positive integer", Change: refusalPath("id", "0"), Code: apicode.RunIDInput},
		{Name: "no delivery settings", Change: withoutDeliverySettings, Code: apicode.DeliveryNotConfigured},
	},
	"GET /api/v2/source-maps/{file}": {
		{Name: "a name that is no chunk's map", Change: refusalPath("file", "index-tour.js"), Code: apicode.SourceMapNotFound},
	},
	"GET /api/v2/nodes": {
		{Name: "a project that is no project key", Change: refusalQuery("project", "lower"), Code: apicode.InvalidProject},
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
	"GET /api/v2/artifacts/{id}/versions/{number}": {
		{Name: "the blocks of a version holding an element a newer build wrote", Change: refusalStoredVersion(tourNewerContentVersion), Code: apicode.DocNewerContent},
		{Name: "the blocks of a version outside the schema", Change: refusalStoredVersion(tourMarkdownRefused), Code: apicode.DocSchema},
	},
	"GET /api/v2/known-sessions": {
		{Name: "an id that is no session id", Change: refusalQuery("id", "no session"), Code: apicode.InvalidQuery},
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
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a from commit that is no full SHA", Change: refusalQueryReplaced("from", "not-a-sha"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/repositories/{owner}/{repo}/snippet": {
		{Name: "an owner that is no GitHub owner", Change: refusalPath("owner", "bad owner"), Code: apicode.InvalidRepository},
		{Name: "a blob that climbs out of the repository", Change: refusalQuery("blob", "main/../main.go"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/reference-targets": {
		{Name: "a ref that is no reference", Change: refusalQuery("ref", "not a ref"), Code: apicode.InvalidReference},
	},
	"DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a repo that is no GitHub name", Change: refusalPath("repo", "bad repo"), Code: apicode.SourceInput},
	},
	"PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}": {
		{Name: "a blank branch", Change: refusalBody("branch", "  "), Code: apicode.SourceInput},
	},
	"POST /api/v2/session-groups": {
		{Name: "a blank name", Change: refusalBody("name", "  "), Code: apicode.SessionGroupInput},
	},
	"DELETE /api/v2/session-groups/{id}": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SessionGroupNotFound},
	},
	"PATCH /api/v2/session-groups/{id}": {
		{Name: "an id that is no uuid", Change: refusalPath("id", "not-a-uuid"), Code: apicode.SessionGroupNotFound},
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
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {
		{Name: "a start_commit that is no whole commit id", Change: refusalBody("start_commit", headX[:39]), Code: apicode.StepInput},
		{Name: "a fix_check of a run named a retro", Change: refusalBody("kind", "retro"), Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"POST /api/v2/artifacts/{id}/edits": {
		{Name: "a precondition behind the document", Change: refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken}), Code: apicode.PreconditionFailed},
		{Name: "a precondition naming neither document nor blocks", Change: refusalBody("precondition", map[string]any{}), Code: apicode.InvalidPrecondition},
		{Name: "a quote the spec does not hold", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "words the tour never wrote", "with": "new words"}}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("ops", []map[string]any{{"op": "replace", "find": "a", "with": "the"}}), Code: apicode.TargetAmbiguous},
		{Name: "a check block that breaks a rule of a check CI proves", Change: refusalBody("ops", []map[string]any{{"op": "insert", "after": "end", "markdown": tourCICheckBroken}}), Code: apicode.InvalidCICheck},
		{Name: "an edit of a retired document", Change: refusalOnRetiredDocument, Code: apicode.DocumentRetired},
		{Name: "an edit of a retired decisions document", Change: refusalOnRetiredDecisions, Code: apicode.DecisionsAreNodes},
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
	"POST /api/v2/issues/{key}/comments": {
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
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
			Change: func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
				key := request.Path["key"]
				tourStatusChild(t, tour, tourIssue{Key: key})
				request.Body = map[string]any{"status": "done", "dry_run": true}
				return request
			}, Code: apicode.ParentStatusConflict},
		{Name: "a keyed status change with no credential", Change: refusalKeyedStatusChange, Code: apicode.NoIdentity},
		{Name: "a due_date that is no calendar day", Change: refusalBody("due_date", "2026-13-01"), Code: apicode.DueDateInput},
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
		{Name: "a precondition behind the document it replaces", Change: refusalStaleIssueUpload, Code: apicode.PreconditionFailed},
		{Name: "a precondition behind the file it replaces", Change: refusalStaleFileUpload("/api/v2/issues/{key}/artifacts"), Code: apicode.PreconditionFailed},
		{Name: "a document named decisions.md", Change: refusalBody("name", "decisions.md"), Code: apicode.DecisionsAreNodes},
		{Name: "an upload over a retired document", Change: refusalUploadOverRetired(false), Code: apicode.DocumentRetired},
		{Name: "a file upload under a retired document's name", Change: refusalUploadOverRetired(true), Code: apicode.DocumentRetired},
		{Name: "a markdown file that is not UTF-8", Change: refusalUploadedFile("tour-notes.md", "text/markdown", "# a\xffb\n"), Code: apicode.InvalidUTF8},
		{Name: "a markdown file holding U+0000", Change: refusalUploadedFile("tour-notes.md", "text/markdown", "a\x00b"), Code: apicode.NULCharacter},
	},
	"POST /api/v2/projects/{key}/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a precondition behind the document it replaces", Change: refusalStaleProjectUpload, Code: apicode.PreconditionFailed},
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
	"PUT /api/v2/comments/{id}/body": {
		{Name: "no If-Match", Change: refusalWithoutHeader("If-Match"), Code: apicode.PreconditionRequired},
		{Name: "If-Match: *", Change: refusalHeader("If-Match", "*"), Code: apicode.PreconditionRequired},
		{Name: "an If-Match naming a body another save replaced", Change: refusalCommentSavedSince, Code: apicode.PreconditionFailed},
		{Name: "another person's comment", Change: refusalAsBob, Code: apicode.NotAuthor},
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
	"GET /api/v2/issues/{key}/checks": {
		{Name: "an at that is no commit", Change: refusalQuery("at", "not-a-commit"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/projects/{key}/plans": {
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"GET /api/v2/me/threads": {
		{Name: "an after outside the dismissed threads", Change: refusalQuery("after", "1"), Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an action that is neither join nor end", Change: refusalBody("action", "pause"), Code: apicode.InvalidBody},
		{Name: "a start error past its comment's block bound", Change: refusalBody("last_error", strings.Repeat("x", contracts.DispatchBlockUnits+1)), Code: apicode.CapExceeded},
		{Name: "a start error that holds an ask block", Change: refusalBody("last_error", "\n\n:::ask{urgency=\"med\"}\nWhich one?\n:::"), Code: apicode.DecisionBlockInBody},
		{Name: "a second end of an ended item", Change: refusalOutageEndedAgain, Code: apicode.IssueClosed},
	},
	"GET /api/v2/issues/{key}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/artifacts/{id}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
	},
	"PATCH /api/v2/me/marks": {
		{Name: "a mark whose members are not its kind's", Change: refusalBody("items", []map[string]any{{"kind": "issue", "id": "TOUR-1", "pinned": "yes"}}), Code: apicode.InvalidJSON},
	},
	"POST /api/v2/issues/{key}/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/session-moves": {
		{Name: "a body that is no JSON", Change: refusalAsUpload, Code: apicode.JSONContentType},
		{Name: "a sandbox_uid that is no string", Change: refusalBody("sandbox_uid", 1), Code: apicode.InvalidJSON},
		{Name: "a body past its byte bound", Change: refusalBody("registration_proof", strings.Repeat("a", contracts.JSONRequestMaxBytes)), Code: apicode.RequestTooLarge},
	},
	"PATCH /api/v2/artifacts/{id}": {
		{Name: "a rename to a decisions document", Change: refusalBody("name", "decisions.md"), Code: apicode.DecisionsAreNodes},
	},
	"POST /api/v2/artifacts/{id}/versions": {
		{Name: "a version of a retired document", Change: refusalOnRetiredDocument, Code: apicode.DocumentRetired},
	},
	"GET /api/v2/messages/{id}": {
		{Name: "a direct thread read while the listener reads its successors", Change: refusalSuccessorsPending, Code: apicode.EnvoyUnavailable},
	},
	"GET /api/v2/messages/{id}/corrections": {
		{Name: "a direct thread read while the listener reads its successors", Change: refusalSuccessorsPending, Code: apicode.EnvoyUnavailable},
	},
}

// If this test fails because it is brittle, delete it.
func TestV2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	contract := newTourContract(t)
	steps := tourSteps()
	first := map[string]tourStep{}
	for _, step := range steps {
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
		t.Run(step.name(), func(t *testing.T) {
			route := tour.stepRoute(t, step)
			setup := step.Setup(t, tour)
			t.Run("an undeclared query key", func(t *testing.T) {
				request := setup
				request.Query = withQueryValue(request.Query, "zz_undeclared", "1")
				contract.holdRefusal(t, route, tour, request, apicode.QueryKeyUnknown)
			})
			for _, missing := range step.Missing {
				t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
					request := setup
					request.Path = maps.Clone(request.Path)
					request.Path[missing.Param] = missing.Value
					contract.holdRefusal(t, route, tour, request, missing.Code)
				})
			}
			if route.Auth != authPublic {
				t.Run("no credential", func(t *testing.T) {
					request := setup
					request.As = tourCaller{}
					contract.holdRefusal(t, route, tour, request, cmp.Or(step.NoCredential, apicode.NoIdentity))
				})
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(tourRefusals)) {
		step, stepped := first[name]
		if !stepped {
			t.Errorf("tourRefusals names %s, which no step of the route tour calls", name)
			continue
		}
		for _, refusal := range tourRefusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := refusal.Change(t, tour, step.Setup(t, tour))
				contract.holdRefusal(t, route, tour, request, refusal.Code)
			})
		}
	}
}

func (contract *tourContract) holdRefusal(t *testing.T, route apiRoute, tour *routeTour, request tourRequest, want apicode.Code) {
	t.Helper()
	contract.holdRefusalAnswer(t, route, tour.send(t, route, request, ""), want)
}

func (contract *tourContract) holdRefusalAnswer(t *testing.T, route apiRoute, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	code, words := refusalOf(t, response)
	if code != want.Name() || response.Code != want.Status() {
		t.Fatalf("answered %d %s, want %d %s", response.Code, response.Body.String(), want.Status(), want.Name())
	}
	if want == apicode.ActorSessionMismatch &&
		(!strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, brokerTestSession)) {
		t.Fatalf("refusal = %q, want a pointer to whoami without naming %s", words, brokerTestSession)
	}
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	operation := openAPIAt(contract.document, "paths", route.Pattern, method)
	listed, _ := operation["x-refusal-codes"].(map[string]any)
	if at, held := listed[code]; !held || fmt.Sprint(at) != status {
		t.Errorf("%s %s answered %s %s, and its x-refusal-codes lists it at %v (absent: %v)",
			route.Method, route.Pattern, status, code, at, !held)
	}
	if openAPIAt(operation, "responses", status) != nil {
		contract.hold(t, route, response)
		return
	}
	mediaType, _, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
	if err != nil {
		t.Fatalf("answered %s under the content type %q, which is no media type: %v", status, response.Header().Get("Content-Type"), err)
	}
	if openAPIAt(operation, "responses", "default", "content", mediaType) == nil {
		t.Fatalf("%s %s answered the refusal %s %s as %s, and declares neither a response at %s nor a default one of that type",
			route.Method, route.Pattern, status, code, mediaType, status)
	}
	schema := contract.schemaAt(t, "paths", route.Pattern, method, "responses", "default", "content", mediaType, "schema")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(response.Body.Bytes()))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, response.Body.String(), err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the refusal %s %s of %s %s holds to no default response the document declares:\n%v",
			status, code, route.Method, route.Pattern, err)
	}
}

func refusalPath(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Path = maps.Clone(request.Path)
		request.Path[name] = value
		return request
	}
}

func refusalQuery(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Query = withQueryValue(request.Query, name, value)
		return request
	}
}

func refusalReversedWindow(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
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

func refusalQueryReplaced(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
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

func refusalAsBob(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.As = tourPerson("bob")
	return request
}

func refusalHeader(name, value string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Header = request.Header.Clone()
		if request.Header == nil {
			request.Header = http.Header{}
		}
		request.Header.Set(name, value)
		return request
	}
}

func refusalWithoutHeader(name string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Header = request.Header.Clone()
		request.Header.Del(name)
		return request
	}
}

func refusalCommentSavedSince(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	saved := dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/comments/"+request.Path["id"],
		map[string]any{"body": "Another tab's save of the toured comment."}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("the other save: %d %s", saved.Code, saved.Body.String())
	}
	return request
}

func refusalWithoutWindow(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	query := url.Values{}
	for name, values := range request.Query {
		if name != "from" && name != "to" {
			query[name] = slices.Clone(values)
		}
	}
	request.Query = query
	return request
}

func refusalWindowOverADay(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	request = refusalWithoutWindow(t, tour, request)
	to := time.Now().UTC()
	request.Query.Set("from", to.Add(-searchRecordsWindowMax-time.Second).Format(time.RFC3339))
	request.Query.Set("to", to.Format(time.RFC3339))
	return request
}

func withoutDeliverySettings(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	settings, err := delivery.GetSettings(t.Context(), tour.database.Pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	if _, err := tour.database.Pool.Exec(t.Context(), `delete from delivery_settings`); err != nil {
		t.Fatalf("delete the delivery settings: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := delivery.PutSettings(context.Background(), tour.database.Pool, settings, model.Actor{Kind: "system", ID: "tour"}); err != nil {
			t.Errorf("write the delivery settings back: %v", err)
		}
	})
	return request
}

func refusalAnotherSession(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-tour-token-for-a-person-" + uuid.NewString()
	tour.brokerSays(token, personScopedTokenAnswer(caller.jkt))
	request.As = tourCaller{Token: token, Broker: caller}
	request.Query = withQueryValue(request.Query, "session", "session-tour-another")
	return request
}

func refusalCreateInAPrivateProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	body["force"] = true
	request.Body = body
	madePrivateUntilHeld(t, tour, body["project"].(string))
	caller := newBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{tour.project(t)}
	tour.brokerSays(token, answer)
	request.As = tourCaller{Token: token, Broker: caller}
	return request
}

func refusalGoingInAPrivateProject(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	private := tour.project(t)
	madePrivateUntilHeld(t, tour, private)
	body := maps.Clone(request.Body.(map[string]any))
	body["project"] = private
	request.Body = body
	caller := newBrokerCaller(t)
	token := "a-tour-token-naming-another-project-" + uuid.NewString()
	answer := liveNamedToken(caller.jkt)
	answer.Projects = []string{tour.project(t)}
	tour.brokerSays(token, answer)
	request.As = tourCaller{Token: token, Broker: caller}
	return request
}

func madePrivateUntilHeld(t *testing.T, tour *routeTour, key string) {
	t.Helper()
	var owner *string
	var visibility string
	if err := tour.database.Pool.QueryRow(context.Background(), `select owner, visibility from projects where key = $1`, key).Scan(&owner, &visibility); err != nil {
		t.Fatalf("read the access of the tour's project %s: %v", key, err)
	}
	seedExec(t, tour.database, "the tour's project made private", `
		update projects set owner = 'alice', visibility = 'private' where key = $1
	`, key)
	testcleanup.Add(t, func() {
		seedExec(t, tour.database, "the tour's project given back its access", `
			update projects set owner = $2, visibility = $3 where key = $1
		`, key, owner, visibility)
	})
}

const tourNewerContentVersion = "Before.\n\n:::" + docs.UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"

func refusalStoredVersion(markdown string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		seedExec(t, tour.database, "the version's stored markdown", `
			update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2::int
		`, request.Path["id"], request.Path["number"], markdown)
		request.Query = withQueryValue(request.Query, "include", "blocks")
		return request
	}
}

func eventIDsPastCap() string {
	ids := make([]string, maxEventIDs+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	return strings.Join(ids, ",")
}

func refusalOnRetiredDocument(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	document := tour.issueDocument(t, tour.issue(t).Key, "notes.md", "# Notes\n\nWhat a conversion retired.\n")
	retireTestDocument(t, tour.database, document.ID)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = document.ID
	return request
}

func refusalOnRetiredDecisions(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	decisions := seedDecisionsDocument(t, tour.database, tour.served.deps.Docs.(contentWriteRecorder).Service, tour.issue(t).Key,
		"# Decisions\n\n## The tour retires this\n\nThe spec holds this decision now.\n")
	retireTestDocument(t, tour.database, decisions)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = decisions
	return request
}

func refusalQuoteInRetiredProjectDocument(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	retireTestDocument(t, tour.database, request.Path["id"])
	return refusalDocumentAnchor("quote", "passage")(t, tour, request)
}

func refusalUploadOverRetired(file bool) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		const name = "notes.md"
		document := tour.issueDocument(t, request.Path["key"], name, "# Notes\n\nWhat a conversion retired.\n")
		retireTestDocument(t, tour.database, document.ID)
		if file {
			request.Body = tourUpload{Fields: map[string]string{"name": name}, Filename: name, ContentType: "text/plain", Content: []byte("plain text\n")}
		} else {
			request.Body = map[string]any{"name": name, "content": "# Notes\n\nNew words for a retired document.\n"}
		}
		return request
	}
}

func refusalUploadedFile(name, contentType, content string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		request.Body = tourUpload{Fields: map[string]string{"name": name}, Filename: name, ContentType: contentType, Content: []byte(content)}
		return request
	}
}

func refusalSuccessorsPending(t *testing.T, tour *routeTour, _ tourRequest) tourRequest {
	t.Helper()
	t.Cleanup(tour.listener.holdSuccessors(tourRecipient))
	return tourRequest{
		Path:  map[string]string{"id": tour.directMessage(t)},
		Query: url.Values{"session": {"session-tour-successor"}},
		As:    tourBearer("agent-token"),
	}
}

const (
	tourDecodeCapMargin = 256
	tourDecodeCapAsk    = "# Notes\n\n:::ask{#tour-cap}\nWhich way does the tour go?\n:::\n"
)

var tourDecodeCapFiller struct {
	once   sync.Once
	update []byte
}

func decodeCapFiller() []byte {
	tourDecodeCapFiller.once.Do(func() {
		writer := crdt.New(crdt.WithClientID(docstest.CapHistoryClient))
		writer.Transact(func(transaction *crdt.Transaction) {
			filler := transaction.GetMap("decode-cap-filler")
			for entry := range docs.MaxUpdateItems() - tourDecodeCapMargin {
				filler.Set(transaction, strconv.Itoa(entry), true)
			}
		})
		tourDecodeCapFiller.update = crdt.EncodeStateAsUpdateV1(writer, nil)
	})
	return tourDecodeCapFiller.update
}

func (tour *routeTour) atTheDecodeCap(t *testing.T, artifactID string) {
	t.Helper()
	documents := tour.served.deps.Docs.(contentWriteRecorder).Service
	if err := documents.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the room of %s before its history grows: %v", artifactID, err)
	}
	testcleanup.Add(t, func() {
		if err := documents.Evict(context.Background(), artifactID); err != nil {
			t.Errorf("close the room of %s, its history at the decode cap: %v", artifactID, err)
		}
	})
	topUp := tourDecodeCapMargin - loadStoredDocument(t, tour.database, artifactID).StructCount()
	if topUp < 0 {
		t.Fatalf("document %s holds %d items more than the %d the decode-cap filler leaves it", artifactID, -topUp, tourDecodeCapMargin)
	}
	if topUp > 0 {
		if err := docs.AppendStoredChangeForTest(t.Context(), tour.database, artifactID, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
			filler := transaction.GetMap("decode-cap-top-up")
			for entry := range topUp {
				filler.Set(transaction, strconv.Itoa(entry), true)
			}
			return nil
		}); err != nil {
			t.Fatalf("top document %s up to the decode-cap filler's margin: %v", artifactID, err)
		}
	}
	if _, err := docs.NewPgVersioned(tour.database).AppendUpdate(t.Context(), artifactID, decodeCapFiller()); err != nil {
		t.Fatalf("fill document %s to the decode cap: %v", artifactID, err)
	}
}

func (tour *routeTour) askBlockAtTheDecodeCap(t *testing.T, issueKey string) string {
	t.Helper()
	document := tour.issueDocument(t, issueKey, "decode-cap.md", tourDecodeCapAsk)
	settleIssue(t, tour.served.deps.Docs.(contentWriteRecorder).Service, issueKey)
	ask := blockAskID(t, tour.handler, issueKey, "tour-cap")
	tour.atTheDecodeCap(t, document.ID)
	return ask
}

func refusalAnswerPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = tour.askBlockAtTheDecodeCap(t, tour.issue(t).Key)
	return request
}

func refusalDeletePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	issue := tour.issue(t)
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A comment whose margin record its delete writes.", "anchor": map[string]any{"artifact": issue.Document, "quote": "passage"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored comment: %d %s", created.Code, created.Body.String())
	}
	awaitSettled(t, tour.database, issue.Document)
	tour.atTheDecodeCap(t, issue.Document)
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = decodeBody[model.Comment](t, created).ID
	return request
}

func refusalClosePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	tour.askBlockAtTheDecodeCap(t, request.Path["key"])
	request.Body = map[string]any{"status": "done"}
	return request
}

func refusalStatusWritePastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	key := request.Path["key"]
	tour.askBlockAtTheDecodeCap(t, key)
	request.Body = map[string]any{
		"status": "done", "expected_sequence": readMarkedIssueState(t, tour.database, key).lastSeq, "write_id": uuid.NewString(),
	}
	return request
}

func refusalOutageEndPastTheDecodeCap(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	route := tour.requireMounted(t, http.MethodPost, "/projects/{key}/legion-outages")
	joined := tour.send(t, route, request, "outage-join-"+request.Path["key"])
	if joined.Code != http.StatusOK {
		t.Fatalf("the join before the end: %d %s", joined.Code, joined.Body.String())
	}
	tour.askBlockAtTheDecodeCap(t, decodeBody[legionOutageRecord](t, joined).Issue)
	end := request
	end.Body = map[string]any{"action": "end", "item": 1, "effect": 2}
	return end
}
