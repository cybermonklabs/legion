//go:build testhooks

package requests_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestEachDecoderTellsAWrongKindOfValueWithNoGoName sends a value of the wrong kind to a route of each
// place that decodes a request's JSON, and holds the whole text, so no Go type or package name fits in.
func TestEachDecoderTellsAWrongKindOfValueWithNoGoName(t *testing.T) {
	t.Parallel()
	rig, caller := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Settle: time.Hour}), testserver.NewBrokerCaller(t)
	rig.Broker.Says("words-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "WORDS"))
	named := apitest.LiveNamedToken(caller.Jkt)
	named.Projects = []string{"WORDS"}
	rig.Broker.Says("words-session", named)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "WORDS", "Refusal words", "the source")

	person := func(method, path, body string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, path, json.RawMessage(body), "alice")
	}
	session := func(method, path, body string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, rig.Handler, method, path, json.RawMessage(body))
	}
	token := func(name string) func(method, path, body string) *httptest.ResponseRecorder {
		return func(method, path, body string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, name, json.RawMessage(body)))
		}
	}
	upload := func(_, path, deleteCount string) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, rig.Handler, path, map[string]string{"name": "notes.md", "delete_count": deleteCount},
			"notes.md", "text/markdown", []byte("notes"), "alice")
	}
	v1Issue, v2Issue := "/api/v1/issues/"+issue.Key, "/api/v2/issues/"+issue.Key
	for _, row := range []struct {
		decoder            string
		send               func(method, path, body string) *httptest.ResponseRecorder
		method, path, body string
		code, want         string
	}{
		{"a v1 body", person, http.MethodPost, "/api/v1/issues", `{"title":7}`,
			"INVALID_JSON", "invalid JSON body: title takes a string, not a number"},
		{"a v2 body", person, http.MethodPost, "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/edits", `{"ops":[{"op":"replace","attributes":"x"}]}`,
			"INVALID_JSON", "invalid JSON body: ops.0.attributes takes an object, not a string"},
		{"a whole v1 body", person, http.MethodPost, "/api/v1/issues", `[]`,
			"INVALID_JSON", "invalid JSON body: the value takes an object, not a list"},
		{"a whole v2 body", person, http.MethodPost, "/api/v2/issues", `[]`,
			"INVALID_JSON", "invalid JSON body: the value takes an object, not a list"},
		{"a body that names an earlier fault, v1", person, http.MethodPost, "/api/v1/issues", `{"blocked_by":7,"title":8}`,
			"INVALID_JSON", "invalid JSON body: blocked_by takes a list, not a number"},
		{"a body that names an earlier fault, v2", person, http.MethodPatch, v2Issue, `{"blocked_by":7,"title":8}`,
			"INVALID_JSON", "invalid JSON body: blocked_by takes a list, not a number"},
		{"the actor a caller gate reads", session, http.MethodPut, v1Issue + "/steps/one", `{"actor":7}`,
			"INVALID_JSON", "invalid JSON body: actor takes an object, not a number"},
		{"a field of an upload's form", upload, http.MethodPost, v2Issue + "/artifacts", `"two"`,
			"INVALID_BODY", "an upload's field holds no value of its member: delete_count takes a whole number, not a string"},
		{"one item of a marks write", person, http.MethodPatch, "/api/v2/me/marks", `{"items":[{"kind":"document","id":"one","read_version":"two"}]}`,
			"INVALID_JSON", "the document mark on one: read_version takes a whole number, not a string"},
		{"the kind of a marks item", person, http.MethodPatch, "/api/v2/me/marks", `{"items":[{"kind":7}]}`,
			"INVALID_JSON", "invalid JSON body: an item of items: kind takes a string, not a number"},
		{"a marks item that is no object", person, http.MethodPatch, "/api/v2/me/marks", `{"items":[7]}`,
			"INVALID_JSON", "invalid JSON body: an item of items: the value takes an object, not a number"},
		{"a notice's artifact_refusal", token("words-daemon"), http.MethodPost, v2Issue + "/notice-comments",
			`{"body":"A notice.","actor":{"kind":"session","id":"legion-daemon:WORDS"},"artifact_refusal":{"status":"x","code":"A"}}`,
			"NOTICE_ARTIFACT_REFUSAL_INVALID", "invalid artifact_refusal: status takes a whole number, not a string"},
		{"the new-issue settings", person, http.MethodPut, "/api/v2/settings/new-issue", `{"label":7,"session":""}`,
			"INVALID_JSON", "invalid JSON body: label: the value takes a string, not a number"},
		{"a parent approval's version", token("words-session"), http.MethodPost, v2Issue + "/parent-approvals", `{"spec_version":"two"}`,
			"INVALID_JSON", "invalid JSON body: document version must be a positive integer"},
		{"a parent approval's link", token("words-session"), http.MethodPost, v2Issue + "/parent-approvals", `{"spec_version":1,"divides":{"one":7}}`,
			"INVALID_JSON", "invalid JSON body: parent block link must be a string"},
		{"a parent approval's links", token("words-session"), http.MethodPost, v2Issue + "/parent-approvals", `{"spec_version":1,"divides":[]}`,
			"INVALID_JSON", "invalid JSON body: parent block links must be a JSON object"},
		{"a markdown of the wrong kind", person, http.MethodPost, "/api/v2/markdown-round-trips", `{"markdown":1234}`,
			"INVALID_JSON", "invalid JSON body: markdown takes a string, not a number"},
		{"a file of the wrong kind", person, http.MethodPost, "/api/v2/markdown-file-round-trips", `{"file":1234}`,
			"INVALID_JSON", "invalid JSON body: file takes base64 text, not a number"},
		{"a file that is no base64", person, http.MethodPost, "/api/v2/markdown-file-round-trips", `{"file":"aGVsbG8!"}`,
			"INVALID_JSON", "invalid JSON body: file takes base64 text: illegal base64 data at input byte 7"},
		{"a premortem entry", person, http.MethodPost, v1Issue + "/artifacts/spec/premortem-convert", `{"prevented_by":[7]}`,
			"ARTIFACT_INPUT", "prevented_by entry 1 is no entry " + premortemEntryWords + ": the value takes an object, not a number"},
		{"a member of a premortem entry", person, http.MethodPost, v1Issue + "/artifacts/spec/premortem-convert", `{"prevented_by":[{"risk":1.5}]}`,
			"ARTIFACT_INPUT", "prevented_by entry 1 is no entry " + premortemEntryWords + ": risk takes a whole number in its range, with no fraction and no exponent"},
	} {
		response := row.send(row.method, row.path, row.body)
		got := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || got.Code != row.code || got.Error != row.want {
			t.Errorf("%s, %s %s of %s: answered %d %s %q, want 400 %s %q",
				row.decoder, row.method, row.path, row.body, response.Code, got.Code, got.Error, row.code, row.want)
		}
	}
}

const premortemEntryWords = `{"risk": <the risk's number>, "checks": [<check address>, ...], "reason": "<text>"}, with checks [] for none`

func TestALiveFrameTellsAWrongKindOfValueWithNoGoName(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Settle: time.Hour}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	for _, row := range []struct{ frame, sub, want string }{
		{`{"type":7}`, "", "a frame is one JSON object with a string type and sub: type takes a string, not a number"},
		{`{"type":"subscribe","sub":"a","view":7}`, "a", "a subscribe frame: view takes an object, not a number"},
		{`{"type":"subscribe","sub":"b","view":{"kind":"events"},"resume":7}`, "b", "a subscribe frame's resume: the value takes an object, not a number"},
	} {
		client.SendText(t, []byte(row.frame))
		if got := client.Refusal(t, row.sub, "INVALID_FRAME").Message; got != row.want {
			t.Errorf("%s: refused %q, want %q", row.frame, got, row.want)
		}
	}
}
