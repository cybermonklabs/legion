//go:build testhooks

package routes_test

import (
	"cmp"
	"maps"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/locksteps"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	"POST /api/v1/agents/{session_id}/artifacts",
	"POST /api/v2/agents/{session_id}/artifacts",
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
	"POST /api/v2/artifacts/{id}/reviews",
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/v1/artifacts/{id}/restores": callerNoRestore,
	"POST /api/v2/artifacts/{id}/restores": callerNoRestore,
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/artifacts/{id}/restores": noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/artifacts":                     {postCall: postCall{succeeds: true, body: map[string]any{"name": "one-address.md", "content": "# Notes\n"}}, sendPrepared: uploadToTheIssueInTheQuery},
	"POST /api/v2/issues/{key}/artifacts":        {postCall: v1PostCall("POST /api/v1/issues/{key}/artifacts")},
	"POST /api/v2/projects/{key}/artifacts":      {postCall: v1PostCall("POST /api/v1/projects/{key}/artifacts")},
	"POST /api/v2/agents/{session_id}/artifacts": {postCall: v1PostCall("POST /api/v1/agents/{session_id}/artifacts")},
	"POST /api/v2/artifacts/{id}/edits":          {postCall: v1PostCall("POST /api/v1/artifacts/{id}/edits")},
	"POST /api/v2/artifacts/{id}/versions":       {postCall: v1PostCall("POST /api/v1/artifacts/{id}/versions")},
	"POST /api/v2/artifacts/{id}/rebuilds": {
		postCall: v1PostCall("POST /api/v1/artifacts/{id}/rebuild"),
		id:       func(f everyKindFixture) string { return f.unloadable },
	},
	"POST /api/v2/artifacts/{id}/restores":     {postCall: noObject},
	"POST /api/v2/artifacts/{id}/plan-reviews": {postCall: noObject},
	"POST /api/v2/artifacts/{id}/reviews":      {postCall: noObject},
	"POST /api/v2/definitions":                 {postCall: noObject},
	"POST /api/v2/markdown-file-round-trips":   {postCall: noObject},
	"POST /api/v2/markdown-round-trips":        {postCall: postCall{succeeds: true, body: map[string]any{"markdown": "# Plan\n"}}},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/artifacts": {
		{Name: "a conversation's list, on a person's broker token, naming another session", Change: refusalAnotherSessionsFiles, Code: apicode.ActorSessionMismatch},
	},
	"GET /api/v2/agents/{session_id}/artifacts": {
		{Name: "the list, on a person's broker token, naming another session", Change: refusalAnotherSession, Code: apicode.ActorSessionMismatch},
	},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": {
		{Name: "a page that names its build and not the capability", Change: refusalHeader(contracts.DispatchWebBuildHeader, apitest.EarlierPageBuild), Code: apicode.EarlierPageRefused},
		{Name: "the shared token naming the session", Change: refusalUnprovenSession, Code: apicode.OAuthScopeRequired},
	},
	"GET /api/v2/artifacts/{id}": {
		{
			Name:   "the tasks of no version",
			Change: refusalQuery("include", "task_identities"),
			Code:   apicode.InvalidInput,
		},
		{
			Name:   "a version that it does not hold",
			Change: refusalQuery("version", "999"),
			Code:   apicode.VersionNotFound,
		},
		{
			Name:   "the blocks of a version holding an element a newer build wrote",
			Change: refusalStoredFirstVersion(apitest.TourNewerContentVersion),
			Code:   apicode.DocNewerContent,
		},
		{
			Name:   "the blocks of a version outside the schema",
			Change: refusalStoredFirstVersion(tourMarkdownRefused),
			Code:   apicode.DocSchema,
		},
	},
	"GET /api/v2/artifacts/{id}/versions/{number}": {
		{Name: "the blocks of a version holding an element a newer build wrote", Change: refusalStoredVersion(apitest.TourNewerContentVersion), Code: apicode.DocNewerContent},
		{Name: "the blocks of a version outside the schema", Change: refusalStoredVersion(tourMarkdownRefused), Code: apicode.DocSchema},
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
	"POST /api/v2/artifacts": {
		{Name: "content that is no Proof document", Change: refusalBody("content", tourMarkdownRefused), Code: apicode.InvalidMarkdown},
		{Name: "a precondition beside free_name", Change: refusalFreeNameBesideAToken, Code: apicode.InvalidInput},
		{Name: "a replacement of a document that names no version of it", Change: refusalUploadNamesNoVersion(false), Code: apicode.PreconditionRequired},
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
	"POST /api/v2/markdown-round-trips": {
		{Name: "a text that holds U+0000", Change: refusalBody("markdown", "a\x00b"), Code: apicode.NULCharacter},
		{Name: "a file that is not UTF-8", Change: refusalRoundTripOfFile("# a\xffb\n"), Code: apicode.InvalidUTF8},
		{Name: "a file beside the markdown", Change: refusalBody("file", []byte("# Notes\n")), Code: apicode.InvalidInput},
		{Name: "neither a markdown nor a file", Change: refusalBody("markdown", nil), Code: apicode.InvalidInput},
	},
	"GET /api/v2/artifacts/{id}/subscribers": {
		{Name: "an after outside the order of session_id", Change: refusalQuery("after", "ses_tour"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/artifacts/{id}/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.InvalidQuery},
		{Name: "exclude_types naming an unknown type", Change: refusalQuery("exclude_types", "not.a.type"), Code: apicode.InvalidQuery},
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
	"GET /api/v2/me/reviews": {
		{Name: "a from that is after its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
})

const callerNoRestore = "no build of Dispatch restores a document yet: restoreArtifact answers 409 RESTORE_NOT_AVAILABLE once it has read the document"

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

func refusalStoredFirstVersion(markdown string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		refusalStoredVersion(markdown)(t, tour, refusalPath("number", "1")(t, tour, request))
		return refusalQuery("include", "blocks")(t, tour, refusalQuery("version", "1")(t, tour, request))
	}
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
			tour.IssueDocument(t, cmp.Or(request.Path["key"], request.Query.Get("issue")), name, held)
		}
		request.Body = map[string]any{"name": name, "content": "# Notes\n\nWhat the upload would put in its place.\n"}
		return request
	}
}

func refusalFreeNameBesideAToken(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request = refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken})(t, tour, request)
	request.Query = apitest.WithQueryValue(request.Query, "free_name", "true")
	return request
}

func uploadToTheIssueInTheQuery(t *testing.T, rig *locksteps.StoreWriterRig, fixture everyKindFixture, _, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	return v2CreateCalls["POST "+pattern].postCall.Send(t, rig.Handler, pattern+"?issue="+fixture.issue)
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

func refusalAnotherSessionsFiles(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	request.Query = url.Values{"agent": {"session-tour-files"}}
	return refusalAnotherSession(t, tour, request)
}
