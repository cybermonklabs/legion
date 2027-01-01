//go:build testhooks

package access_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAPersonsRequestWritesOneAccessLogLineNamingThem(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	seedTestProject(t, database)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "http://B.Example.Test:8443/api/v1/issues?project=ACCESS", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues = %d: %s", response.Code, response.Body.String())
	}
	line := apitest.OneAccessLogLine(t, logged, 0)
	if level := cmp.Or(accesslogtest.Field(line, "severity"), accesslogtest.Field(line, "level")); level != "INFO" {
		t.Errorf("access-log line %q is written at %q, want INFO", line, level)
	}
	apitest.Carries(t, line, `method=GET`, `route=/api/v1/issues`, `path=/api/v1/issues`, `host=B.Example.Test:8443`,
		`caller_kind=user`, `caller=alice`, `status=200`)
	for _, key := range []string{"elapsed_ms", "bytes"} {
		if _, err := strconv.ParseInt(accesslogtest.Field(line, key), 10, 64); err != nil {
			t.Errorf("access-log line %q carries no %s: %v", line, key, err)
		}
	}
}

func TestABearersRequestIsNamedByItsSessionAndCarriesNoToken(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	seedTestProject(t, database)

	body, err := json.Marshal(map[string]any{
		"project": "ACCESS",
		"title":   "An issue a session created",
		"actor":   map[string]string{"kind": "session", "id": "session-0123456789abcdef"},
	})
	if err != nil {
		t.Fatalf("encode issue: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/issues = %d: %s", response.Code, response.Body.String())
	}
	line := apitest.OneAccessLogLine(t, logged, 0)
	apitest.Carries(t, line, `method=POST`, `route=/api/v1/issues`, `caller_kind=session`, `caller=session-0123456789abcdef`, `credential=shared-token`, `status=201`)
	for _, forbidden := range []string{"agent-token", "Bearer", "Authorization", "An issue a session created"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("access-log line %q carries %q, which no line may hold", line, forbidden)
		}
	}
}

func TestARefusedRequestIsLoggedWithNoCaller(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})

	request := httptest.NewRequest(http.MethodGet, "http://old.example.test/api/v1/issues", nil)
	request.Header.Set("Authorization", "Bearer not-a-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/issues with an unknown bearer = %d, want 401", response.Code)
	}
	line := apitest.OneAccessLogLine(t, logged, 0)
	apitest.Carries(t, line, `caller_kind=anonymous`, `host=old.example.test`, `status=401`)
	if strings.Contains(line, "not-a-token") {
		t.Fatalf("access-log line %q carries the refused bearer", line)
	}
}

func TestConversationUploadLogsOnlyACommittedFilePickerUpload(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	const filenamePrefix = "private-attachment-name-"
	const fileText = "private attachment content"
	const unknownSource = "private unrecognized upload source"
	base := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"

	checkLine := func(t *testing.T, line string, want []string) {
		t.Helper()
		for _, forbidden := range []string{filenamePrefix, fileText, unknownSource, "agent-token", "File-Picker"} {
			if strings.Contains(line, forbidden) {
				t.Errorf("access-log line %q carries %q", line, forbidden)
			}
		}
		if len(want) == 0 {
			for _, field := range []string{"upload_source", "artifact_id", "artifact_version"} {
				if len(apitest.MembersNamed(line, field)) != 0 {
					t.Errorf("access-log line %q unexpectedly carries %s", line, field)
				}
			}
			return
		}
		apitest.Carries(t, line, want...)
	}

	for at, row := range []struct {
		name, field, source string
		queryAndHeader      bool
		bearer              bool
		refused             bool
		picked              bool
		replay              bool
	}{
		{name: "paste or drop", replay: true},
		{name: "picker", field: "upload_source", source: "file-picker", picked: true, replay: true},
		{name: "unrecognized source", field: "upload_source", source: unknownSource},
		{name: "wrong case", field: "upload_source", source: "File-Picker"},
		{name: "misspelled field", field: "upload-source", source: "file-picker"},
		{name: "query and header instead of a form field", queryAndHeader: true},
		{name: "agent credential", field: "upload_source", source: "file-picker", bearer: true},
		{name: "refused markdown", field: "upload_source", source: "file-picker", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			filename := fmt.Sprintf("%s%d.txt", filenamePrefix, at)
			key := fmt.Sprintf("upload-%d", at)
			fields := map[string]string{"name": filename}
			if row.field != "" {
				fields[row.field] = row.source
			}
			path, mime, wantStatus := base, "text/plain", http.StatusCreated
			if row.queryAndHeader {
				path += "?upload_source=file-picker"
			}
			if row.bearer {
				fields["actor"] = `{"kind":"session","id":"uploader-session"}`
			}
			if row.refused {
				mime, wantStatus = "text/markdown", http.StatusBadRequest
			}
			encode := func(t *testing.T, fields map[string]string) (*bytes.Buffer, string) {
				t.Helper()
				body, contentType, err := apitest.MultipartUpload(fields, filename, mime, []byte(fileText))
				if err != nil {
					t.Fatal(err)
				}
				return body, contentType
			}
			send := func(t *testing.T, body *bytes.Buffer, contentType, key string) (*httptest.ResponseRecorder, string) {
				t.Helper()
				before := len(apitest.AccessLines(t, logged))
				r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body.Bytes()))
				r.Header.Set("Content-Type", contentType)
				r.Header.Set("X-Dispatch-User", "alice")
				r.Header.Set("User-Agent", "Mozilla/5.0")
				r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-chooser.js")
				if row.queryAndHeader {
					r.Header.Set("Upload-Source", "file-picker")
				}
				if row.bearer {
					r.Header.Set("Authorization", "Bearer agent-token")
				} else {
					r.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, r)
				if _, found := response.Result().Header[requestkit.StoredFilePickerUploadForTest]; found {
					t.Error("response carries private upload metadata")
				}
				return response, apitest.OneAccessLogLine(t, logged, before)
			}
			var unmarked *bytes.Buffer
			var unmarkedType string
			if row.picked {
				unmarked, unmarkedType = encode(t, map[string]string{"name": filename})
				first, line := send(t, unmarked, unmarkedType, key+"-first")
				if first.Code != http.StatusCreated {
					t.Fatalf("seed file: status=%d, want 201: %s", first.Code, first.Body)
				}
				checkLine(t, line, nil)
			}
			body, contentType := encode(t, fields)
			response, line := send(t, body, contentType, key)
			if response.Code != wantStatus {
				t.Fatalf("upload: status=%d, want %d: %s", response.Code, wantStatus, response.Body)
			}
			var created documents.ArtifactUploadResponseForTest
			var want []string
			if row.picked {
				created = apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, response)
				if created.Version.Number != 2 {
					t.Fatalf("picker upload stored version %d, want version 2", created.Version.Number)
				}
				want = []string{
					"method=POST", "route=/api/v1/agents/{session_id}/artifacts", "path=" + base,
					"caller_kind=user", "user_agent=Mozilla/5.0", "web_build=/assets/index-chooser.js", "status=201",
					"upload_source=file-picker", "artifact_id=" + created.Artifact.ID, fmt.Sprintf("artifact_version=%d", created.Version.Number),
				}
			}
			checkLine(t, line, want)
			if row.picked {
				newer, line := send(t, unmarked, unmarkedType, key+"-next")
				if newer.Code != http.StatusCreated {
					t.Fatalf("replace picker upload: status=%d, want 201: %s", newer.Code, newer.Body)
				}
				checkLine(t, line, nil)
			}
			if row.replay {
				t.Run("same-key replay", func(t *testing.T) {
					again, line := send(t, body, contentType, key)
					if again.Code != http.StatusCreated || !apitest.Replayed(again) || !bytes.Equal(again.Body.Bytes(), response.Body.Bytes()) {
						t.Fatalf("same-key upload did not replay the original 201: %d %s", again.Code, again.Body)
					}
					headers := again.Result().Header.Clone()
					headers.Del(contracts.IdempotencyReplayedHeader)
					if first := response.Result().Header; !maps.EqualFunc(headers, first, slices.Equal[[]string]) {
						t.Errorf("replay headers = %v, want the original headers %v plus the replay header", again.Result().Header, first)
					}
					checkLine(t, line, want)
				})
			}
			if !row.picked {
				return
			}

			t.Run("same key without the marker", func(t *testing.T) {
				delete(fields, row.field)
				changed, changedType := encode(t, fields)
				refusal, line := send(t, changed, changedType, key)
				if refusal.Code != http.StatusUnprocessableEntity || apitest.ResponseCode(t, refusal) != "KEY_REUSED" || apitest.Replayed(refusal) {
					t.Fatalf("same-key upload without the marker = %d %s, want 422 KEY_REUSED without replay", refusal.Code, refusal.Body)
				}
				checkLine(t, line, nil)
			})

			var id, originalContent string
			var latest, versions int
			if err := database.Pool.QueryRow(t.Context(), `
				select a.id::text, max(v.number),
				       max(convert_from(v.content, 'UTF8')) filter (where v.number = $3), count(*)
				from artifacts a join artifact_versions v on v.artifact_id = a.id
				where a.session_id = $1 and a.name = $2
				group by a.id
			`, apitest.AgentSession, filename, created.Version.Number).Scan(&id, &latest, &originalContent, &versions); err != nil {
				t.Fatalf("read stored upload: %v", err)
			}
			if id != created.Artifact.ID || latest != 3 || versions != 3 || originalContent != fileText {
				t.Fatalf("after the retries, artifact %s has %d versions, newest %d, and picker content %q; want %s with 3 versions, newest 3, and picker content %q",
					id, versions, latest, originalContent, created.Artifact.ID, fileText)
			}
		})
	}
}

func TestDirectPersonSendLogsStoredMessageAndLiveViewSource(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	logged, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Logger: logger})
	issue := testserver.CreateTestIssue(t, handler, "ACTN", "Conversation action logs")
	const body = "private reply body"
	const agentPath = "/api/v1/agents/s1/messages"
	const unknownSource = "private unrecognized message source"

	var liveID, ordinaryID string
	for _, row := range []struct {
		name, path, key, source, delivery string
		wantStatus                        int
		wantSource                        bool
		id                                *string
	}{
		{"live view", agentPath, "live-1", "live-view", "steer", http.StatusCreated, true, &liveID},
		{"live-view retry", agentPath, "live-1", "live-view", "steer", http.StatusCreated, true, &liveID},
		{"other surface", agentPath, "row-1", "", "steer", http.StatusCreated, false, &ordinaryID},
		{"marker added only on retry", agentPath, "row-1", "live-view", "steer", http.StatusCreated, false, &ordinaryID},
		{"unrecognized source", agentPath, "other-1", unknownSource, "steer", http.StatusCreated, false, nil},
		{"refused send", agentPath, "refused-1", "live-view", "not-a-mode", http.StatusBadRequest, false, nil},
		{"issue message", "/api/v1/issues/" + issue + "/messages", "issue-1", "live-view", "", http.StatusCreated, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(apitest.AccessLines(t, logged))
			web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("User-Agent", "Mozilla/5.0")
				r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-ask.js")
				if row.source != "" {
					r.Header.Set("Dispatch-Message-Source", row.source)
				}
				handler.ServeHTTP(w, r)
			})
			input := map[string]any{"body": body}
			if row.delivery != "" {
				input["delivery"] = row.delivery
			}
			response := apitest.KeyedRequest(t, web, http.MethodPost, row.path, input, "alice", row.key)
			if response.Code != row.wantStatus {
				t.Fatalf("send: status=%d, want %d: %s", response.Code, row.wantStatus, response.Body)
			}
			line := apitest.OneAccessLogLine(t, logged, before)
			if strings.Contains(line, body) || strings.Contains(line, unknownSource) {
				t.Errorf("access-log line carries request text: %s", line)
			}
			if !row.wantSource && len(apitest.MembersNamed(line, "message_source")) != 0 {
				t.Errorf("unmarked send logged a source: %s", line)
			}
			if row.path != agentPath || row.wantStatus != http.StatusCreated {
				if len(apitest.MembersNamed(line, "dispatch_message_id")) != 0 {
					t.Errorf("not a successful direct send, but the line names a message: %s", line)
				}
				return
			}

			message := apitest.DecodeBody[model.Message](t, response)
			var storedBody, target string
			if err := database.Pool.QueryRow(t.Context(), `select body, target from messages where id = $1`,
				message.ID).Scan(&storedBody, &target); err != nil {
				t.Fatalf("read stored message %s: %v", message.ID, err)
			}
			if storedBody != body || target != "session:s1" {
				t.Fatalf("message %s stored for %q with body %q", message.ID, target, storedBody)
			}
			if row.id != nil {
				if *row.id == "" {
					*row.id = message.ID
				} else if !apitest.Replayed(response) || message.ID != *row.id {
					t.Fatalf("retry did not replay message %s: %s", *row.id, response.Body)
				}
			}
			apitest.Carries(t, line, "method=POST", "route=/api/v1/agents/{session_id}/messages", "path="+agentPath,
				"caller_kind=user", "user_agent=Mozilla/5.0", "web_build=/assets/index-ask.js", "status=201",
				"dispatch_message_id="+message.ID)
			if row.wantSource {
				apitest.Carries(t, line, "message_source=live-view")
			}
		})
	}
}

var inboxFieldNames = []string{"inbox_dismissed", "inbox_state", "inbox_page", "inbox_gated", "inbox_quoted"}

func requireInboxFields(t *testing.T, line string, fields ...string) {
	t.Helper()
	for _, field := range fields {
		name, value, _ := strings.Cut(field, "=")
		if named := apitest.MembersNamed(line, name); len(named) != 1 || named[0] != value {
			t.Errorf("the request line names %s as %q, want %s: %s", name, named, field, line)
		}
	}
}

func requireNoInboxFields(t *testing.T, line string, names ...string) {
	t.Helper()
	if len(names) == 0 {
		names = inboxFieldNames
	}
	for _, name := range names {
		if named := apitest.MembersNamed(line, name); len(named) != 0 {
			t.Errorf("the request line names %s as %q, want no %s field: %s", name, named, name, line)
		}
	}
}

func requireDismissedFieldAlone(t *testing.T, database *store.Store, line, want string, sent ...string) {
	t.Helper()
	if want == "" {
		requireNoInboxFields(t, line)
	} else {
		requireInboxFields(t, line, want)
		requireNoInboxFields(t, line, inboxFieldNames[1:]...)
	}
	requireLineCarriesNoSeededText(t, database, line, sent...)
}

func recordMark(t *testing.T, database *store.Store, marks *[]string) string {
	t.Helper()
	at := testserver.DatabaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	*marks = append(*marks, at)
	return at
}

var lineOwnFields = []string{"time", "path", "message_id", "dispatch_message_id", "envoy_envelope_id", "artifact_id", "request_id"}

const seededLineTexts = `
	select id::text from comments union all select body from comments
	union all select id::text from messages union all select body from messages
	union all select id::text from asks union all select question from asks`

func requireLineCarriesNoSeededText(t *testing.T, database *store.Store, line string, also ...string) {
	t.Helper()
	var rest []string
	for _, member := range accesslogtest.Members(line) {
		if !slices.Contains(lineOwnFields, member[0]) {
			rest = append(rest, member[0]+"="+member[1])
		}
	}
	read := strings.Join(rest, " ")
	rows, err := database.Pool.Query(t.Context(), seededLineTexts)
	if err != nil {
		t.Fatalf("read the seeded ids and texts: %v", err)
	}
	defer rows.Close()
	texts := also
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("scan a seeded id or text: %v", err)
		}
		texts = append(texts, text)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded ids and texts: %v", err)
	}
	for _, text := range texts {
		if text != "" && strings.Contains(read, text) {
			t.Errorf("the request line carries %q, which the test seeded or sent: %s", text, line)
		}
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheDismissRouteNamesHowManyThreadsItDismissed(t *testing.T) {
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	named := []string{inbox.InboxDismissReplyPrefixForTest + seed.First, inbox.InboxDismissReplyPrefixForTest + seed.Second}
	agent := []string{inbox.InboxDismissAgentPrefixForTest + seed.Agent}
	var marks []string
	logged := apitest.CaptureLog(t)
	for _, row := range []struct {
		name      string
		login     string
		body      func(t *testing.T) map[string]any
		status    int
		dismissed int
		want      string
	}{
		{name: "an Agent row still in the Inbox", login: "alice", status: http.StatusOK, dismissed: 1, want: "inbox_dismissed=1",
			body: func(t *testing.T) map[string]any { return testserver.DismissBody(t, database, "alice", agent) }},
		{name: "two named Reply threads", login: "alice", status: http.StatusOK, dismissed: 2, want: "inbox_dismissed=2",
			body: func(t *testing.T) map[string]any { return testserver.DismissBody(t, database, "alice", named) }},
		{name: "the same two again, already dismissed", login: "alice", status: http.StatusOK, dismissed: 0, want: "inbox_dismissed=0",
			body: func(t *testing.T) map[string]any { return testserver.DismissBody(t, database, "alice", named) }},
		{name: "a restore of both", login: "alice", status: http.StatusOK, dismissed: 2, want: "inbox_dismissed=0",
			body: func(*testing.T) map[string]any { return map[string]any{"threads": named, "restore": true} }},
		{name: "the list's filters through a mark over three threads", login: "alice", status: http.StatusOK, dismissed: 3, want: "inbox_dismissed=3",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"dismiss_through": recordMark(t, database, &marks), "project": []string{"TEST"}}
			}},
		{name: "named threads and filters both", login: "alice", status: http.StatusBadRequest,
			body: func(t *testing.T) map[string]any {
				return map[string]any{"threads": named, "dismiss_through": recordMark(t, database, &marks), "project": []string{"TEST"}}
			}},
		{name: "nobody signed in", status: http.StatusUnauthorized,
			body: func(t *testing.T) map[string]any { return testserver.DismissBody(t, database, "alice", named) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := row.body(t)
			before := len(apitest.AccessLines(t, logged))
			response := apitest.PostInboxDismiss(t, handler, row.login, body)
			line := apitest.RequestLineSince(t, logged, before, http.MethodPost, "/api/v1/me/inbox/dismiss")
			if response.Code != row.status {
				t.Fatalf("dismiss: status=%d body=%s, want %d", response.Code, response.Body.String(), row.status)
			}
			if row.status == http.StatusOK {
				if dismissed := apitest.DismissedBy(t, response); dismissed != row.dismissed {
					t.Fatalf("the route answered dismissed=%d, want %d", dismissed, row.dismissed)
				}
			}
			requireDismissedFieldAlone(t, database, line, row.want, marks...)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheMarksRoutesNameHowManyThreadsTheyDismissed(t *testing.T) {
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	var marks []string
	version := func(t *testing.T, thread string) int64 {
		t.Helper()
		return apitest.ThreadRowWrites(t, database, "alice", thread).Version
	}
	dismiss := func(t *testing.T, thread string) map[string]any {
		t.Helper()
		return map[string]any{"kind": "thread", "id": thread, "dismissed": true, "version": version(t, thread)}
	}
	restore := func(thread string) map[string]any {
		return map[string]any{"kind": "thread", "id": thread, "dismissed": false}
	}
	items := func(named ...map[string]any) map[string]any { return map[string]any{"items": named} }
	const marksRoute = "/api/v2/me/marks"
	logged := apitest.CaptureLog(t)
	for _, row := range []struct {
		name, path, route string
		body              func(t *testing.T) map[string]any
		want              string
		dismissed, kept   []string
	}{
		{name: "items that dismiss two threads", path: marksRoute, route: marksRoute, want: "inbox_dismissed=2",
			body:      func(t *testing.T) map[string]any { return items(dismiss(t, seed.First), dismiss(t, seed.Second)) },
			dismissed: []string{seed.First, seed.Second}},
		{name: "items that dismiss one thread and restore another", path: marksRoute, route: marksRoute, want: "inbox_dismissed=1",
			body:      func(t *testing.T) map[string]any { return items(dismiss(t, seed.Other), restore(seed.First)) },
			dismissed: []string{seed.Other}, kept: []string{seed.First}},
		{name: "items that only restore", path: marksRoute, route: marksRoute, want: "inbox_dismissed=0",
			body: func(*testing.T) map[string]any { return items(restore(seed.Second)) },
			kept: []string{seed.Second}},
		{name: "items that only move a read mark", path: marksRoute, route: marksRoute,
			body: func(t *testing.T) map[string]any {
				return items(map[string]any{"kind": "thread", "id": seed.Document, "read_through": recordMark(t, database, &marks)})
			},
			kept: []string{seed.Document}},
		{name: "one thread's own route that dismisses it", path: marksRoute + "/thread/" + seed.Document, route: marksRoute + "/{kind}/{id}",
			want: "inbox_dismissed=1",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"dismissed": true, "version": version(t, seed.Document)}
			},
			dismissed: []string{seed.Document}},
		{name: "the filter form that dismisses two threads", path: marksRoute, route: marksRoute, want: "inbox_dismissed=2",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"filter": map[string]any{"project": []string{"TEST"}}, "set": map[string]any{"dismissed_through": recordMark(t, database, &marks)}}
			},
			dismissed: []string{seed.First, seed.Second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := row.body(t)
			before := len(apitest.AccessLines(t, logged))
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, row.path, body, "alice")
			line := apitest.RequestLineSince(t, logged, before, http.MethodPatch, row.route)
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s: status=%d body=%s, want 200", row.path, response.Code, response.Body.String())
			}
			for _, thread := range row.dismissed {
				if at := apitest.ThreadDismissal(t, database, "alice", thread); at == nil {
					t.Fatalf("thread %s is in alice's Inbox after the request, want it dismissed", thread)
				}
			}
			for _, thread := range row.kept {
				if at := apitest.ThreadDismissal(t, database, "alice", thread); at != nil {
					t.Fatalf("thread %s is dismissed at %s after the request, want it in alice's Inbox", thread, at)
				}
			}
			requireDismissedFieldAlone(t, database, line, row.want, marks...)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEachOwnWriteThatDismissesNamesItsCountOnItsLine(t *testing.T) {
	f := testserver.NewOwnDismissFixture(t)
	type ownWriteRow struct {
		name            string
		drive           func(*testing.T) apitest.OwnWrite
		want            string
		keeps           bool
		dismissedBefore bool
	}
	var rows []ownWriteRow
	for _, row := range testserver.OwnDismissInventory(f) {
		if row.Drive == nil {
			continue
		}
		want := ""
		switch {
		case row.Dismisses:
			want = "inbox_dismissed=1"
		case row.ClosesNone:
			want = "inbox_dismissed=0"
		}
		rows = append(rows, ownWriteRow{name: row.Name, drive: row.Drive, want: want, keeps: row.Keeps})
	}
	rows = append(rows,
		ownWriteRow{name: "reply under an Agent row whose root holds no unread reply", keeps: true,
			drive: func(t *testing.T) apitest.OwnWrite {
				root, answer := apitest.AgentThread(t, f.Handler, "btw", "Can you rerun the flaky job?", "Rerunning it.")
				read := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v1/me/agents/s1/state",
					map[string]any{"read_replies": []string{answer.ID}}, "alice")
				apitest.RequireOwnWriteStatus(t, read, http.StatusOK)
				f.RequireInboxThread(t, root.ID)
				if row := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.Handler, "alice", "?kind=agent&state=inbox"), root.ID); row.Unread || row.UnreadCount != 0 {
					t.Fatalf("before alice's reply her Agent row is %#v, want no unread reply", row)
				}
				apitest.OwnDismissAgentReplyAt(t, f.Handler, "/api/v1/agents/s1/messages", answer.ID, "Thanks, it passed.", "")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
			}},
		ownWriteRow{name: "reply under an Agent row whose root holds two unread replies", keeps: true,
			drive: func(t *testing.T) apitest.OwnWrite {
				root, first := apitest.AgentThread(t, f.Handler, "btw", "Can you check the canary?", "Checking it now.")
				apitest.RequireOwnWriteStatus(t, apitest.ReplyTo(t, f.Handler, root.ID, "The canary is green."), http.StatusCreated)
				if row := apitest.ReplyRow(t, apitest.GetMyReplies(t, f.Handler, "alice", "?kind=agent&state=inbox"), root.ID); !row.Unread || row.UnreadCount != 2 {
					t.Fatalf("before alice's reply her Agent row is %#v, want two unread replies", row)
				}
				apitest.OwnDismissAgentReplyAt(t, f.Handler, "/api/v1/agents/s1/messages", first.ID, "Thanks for both updates.", "")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
			}},
		ownWriteRow{name: "a person's reply in a thread nobody else wrote in",
			drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Note to self: rerun the soak test."}, "alice")
				apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "The soak test passed.", "reply_to": root.ID}, "alice")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		ownWriteRow{name: "a person's reply in a Reply thread they had already dismissed", dismissedBefore: true,
			drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Is the rollback rehearsed?"}, "alice")
				apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Rehearsed on Monday.", "reply_to": root.ID}, "bob")
				f.RequireInboxThread(t, root.ID)
				if dismissed := testserver.DismissRows(t, f.Handler, f.Database, "alice", inbox.InboxDismissReplyPrefixForTest+root.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", root.ID, dismissed)
				}
				apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Good, then it can ship.", "reply_to": root.ID}, "alice")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		ownWriteRow{name: "a reply under an Agent row the person had already dismissed", dismissedBefore: true,
			drive: func(t *testing.T) apitest.OwnWrite {
				root, answer := apitest.AgentThread(t, f.Handler, "btw", "Can you tag the release?", "Tagged it.")
				f.RequireInboxThread(t, root.ID)
				if dismissed := testserver.DismissRows(t, f.Handler, f.Database, "alice", inbox.InboxDismissAgentPrefixForTest+root.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", root.ID, dismissed)
				}
				apitest.OwnDismissAgentReplyAt(t, f.Handler, "/api/v1/agents/s1/messages", answer.ID, "Thanks, I saw the tag.", "")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
			}},
		ownWriteRow{name: "an answer to an ask whose thread the person had already dismissed", want: "inbox_dismissed=0", dismissedBefore: true,
			drive: func(t *testing.T) apitest.OwnWrite {
				ask := f.CreateAsk(t, "bob", "v1")
				f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
				if dismissed := testserver.DismissRows(t, f.Handler, f.Database, "alice", inbox.InboxDismissReplyPrefixForTest+ask.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", ask.ID, dismissed)
				}
				apitest.AnswerAskForChange(t, f.Handler, ask.ID, "alice", "Ship", nil)
				return f.AnsweredWrite(t, ask.ID)
			}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			logged := apitest.CaptureLog(t)
			written := row.drive(t)
			var line string
			for _, drove := range apitest.AccessLines(t, logged) {
				if accesslogtest.Field(drove, "method") != http.MethodGet {
					line = drove
				}
			}
			if line == "" {
				t.Fatalf("the drive wrote no access-log line of a write:\n%s", strings.Join(apitest.AccessLines(t, logged), "\n"))
			}
			if row.want == "" {
				requireNoInboxFields(t, line, "inbox_dismissed")
			} else {
				requireInboxFields(t, line, row.want)
			}
			if row.want == "inbox_dismissed=1" || row.keeps || row.dismissedBefore {
				if accesslogtest.Field(line, "caller_kind") != accesslog.KindUser || accesslogtest.Field(line, "caller") != written.Person {
					t.Fatalf("the drive's last write is not %s's own: %s", written.Person, line)
				}
			}
			switch {
			case row.dismissedBefore:
				if mark := apitest.ProjectedDismissal(t, f.Database, written); mark == nil ||
					slices.Contains(apitest.ThreadsInState(t, f.Handler, written.Person, inbox.MyRepliesStateInboxForTest), written.RootID) {
					t.Errorf("%s's own write brought %s back into the Inbox (mark %v), want it still dismissed", written.Person, written.RootID, mark)
				}
			case row.want == "inbox_dismissed=1":
				testserver.RequireOwnDismissal(t, f, written)
			case row.keeps:
				testserver.RequireOwnReplyKeeps(t, f, written)
			default:
				testserver.RequireNoOwnDismissal(t, f, written)
			}
			requireNoInboxFields(t, line, inboxFieldNames[1:]...)
			requireLineCarriesNoSeededText(t, f.Database, line)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheRepliesReadNamesItsStateAndPage(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PAGE", "A page of dismissed threads", "A spec")
	shape := &apitest.DismissedScaleShape{Handler: handler, Database: database, Issue: issue.Key}
	apitest.DismissedScaleCommentPairs(t, shape, apitest.DismissedScalePileLabel, inbox.MyRepliesDismissedPageForTest+1, apitest.DismissedScalePileAge)
	apitest.MarkDismissedScaleThreads(t, shape, inbox.MyRepliesDismissedPageForTest+1)
	token := apitest.MintPersonalToken(t, handler, "alice", "inbox reader", []string{model.ScopePerson}).Token
	const route = "/api/v1/me/replies"
	var cursor string
	logged := apitest.CaptureLog(t)
	for _, row := range []struct {
		name   string
		query  func() string
		login  string
		bearer bool
		status int
		first  bool
		caller string
		want   []string
	}{
		{name: "no state", query: func() string { return "" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=unread", "inbox_page=first"}},
		{name: "state=inbox", query: func() string { return "?state=inbox" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=inbox", "inbox_page=first"}},
		{name: "state=inbox past an offset", query: func() string { return "?state=inbox&offset=1" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=inbox", "inbox_page=next"}},
		{name: "state=dismissed", query: func() string { return "?state=dismissed" }, login: "alice", status: http.StatusOK, first: true,
			caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=first"}},
		{name: "state=dismissed from the first page's cursor", query: func() string { return "?state=dismissed&cursor=" + url.QueryEscape(cursor) },
			login: "alice", status: http.StatusOK, caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=next"}},
		{name: "state=dismissed with an empty cursor", query: func() string { return "?state=dismissed&cursor=" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=first"}},
		{name: "a state that is none of the three", query: func() string { return "?state=bogus" }, login: "alice", status: http.StatusBadRequest,
			caller: "caller_kind=user"},
		{name: "nobody signed in", query: func() string { return "?state=inbox" }, status: http.StatusUnauthorized,
			caller: "caller_kind=anonymous"},
		{name: "a person-scope agent token", query: func() string { return "?state=inbox" }, bearer: true, status: http.StatusOK,
			caller: "caller_kind=token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := route + row.query()
			before := len(apitest.AccessLines(t, logged))
			var response *httptest.ResponseRecorder
			if row.bearer {
				response = apitest.TokenRequest(t, handler, http.MethodGet, target, nil, token, "")
			} else {
				response = apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, row.login)
			}
			line := apitest.RequestLineSince(t, logged, before, http.MethodGet, route)
			if response.Code != row.status {
				t.Fatalf("GET %s: status=%d body=%s, want %d", target, response.Code, response.Body.String(), row.status)
			}
			if key, value, _ := strings.Cut(row.caller, "="); accesslogtest.Field(line, key) != value {
				t.Fatalf("the request line names no %s: %s", row.caller, line)
			}
			if row.first {
				page := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, response)
				if len(page.Rows) != inbox.MyRepliesDismissedPageForTest || page.NextCursor == "" {
					t.Fatalf("the first Dismissed page answered %d rows and next_cursor %q, want %d rows and a cursor",
						len(page.Rows), page.NextCursor, inbox.MyRepliesDismissedPageForTest)
				}
				cursor = page.NextCursor
			}
			if row.want == nil {
				requireNoInboxFields(t, line)
			} else {
				requireInboxFields(t, line, row.want...)
				requireNoInboxFields(t, line, "inbox_dismissed")
			}
			at, thread, _ := strings.Cut(cursor, ",")
			requireLineCarriesNoSeededText(t, database, line, cursor, at, thread)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheInboxReadsNameTheirGatedAndQuotedRows(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	logged := apitest.CaptureLog(t)
	const asksRoute, repliesRoute = "/api/v1/inbox", "/api/v1/me/replies"
	read := func(t *testing.T, route, query string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		before := len(apitest.AccessLines(t, logged))
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route+query, nil, "alice")
		line := apitest.RequestLineSince(t, logged, before, http.MethodGet, route)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s, want 200", route, query, response.Code, response.Body.String())
		}
		requireLineCarriesNoSeededText(t, database, line)
		return response, line
	}
	t.Run("an empty Inbox's asks", func(t *testing.T) {
		response, line := read(t, asksRoute, "")
		if rows := apitest.GateRows(t, response, asksRoute); len(rows) != 0 {
			t.Fatalf("GET %s answered %d asks on a server nobody asked anything on", asksRoute, len(rows))
		}
		requireInboxFields(t, line, "inbox_gated=0", "inbox_quoted=0")
		requireNoInboxFields(t, line, "inbox_dismissed", "inbox_state", "inbox_page")
	})
	t.Run("an empty Inbox's threads", func(t *testing.T) {
		response, line := read(t, repliesRoute, "?state=inbox")
		if page := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, response); len(page.Rows) != 0 {
			t.Fatalf("GET %s?state=inbox answered %d threads on a server nobody wrote on", repliesRoute, len(page.Rows))
		}
		requireInboxFields(t, line, "inbox_gated=0", "inbox_quoted=0")
	})

	plain := apitest.CreateInteractionIssue(t, handler, "PLAIN", "A plain issue", "A spec")
	quoted := apitest.CreateInteractionIssue(t, handler, "QUOTE", "A quoted issue", "The quick brown fox jumps over the lazy dog.")
	document := testserver.CreateProjectDocument(t, handler, "PLAIN", "Runbook", "# Runbook\n\nStep one.\n")
	anchored := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quoted.Key+"/asks", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "brown fox"}, "question": "What does the fox stand for?", "actor": apitest.SessionActor(),
	})
	apitest.RequireGateStatus(t, anchored, http.StatusCreated)
	plainAsk := apitest.CreateIssueAsk(t, handler, plain.Key, "Is the plain issue ready?")
	documentAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Is step one current?")
	asks := map[string]bool{plainAsk: true, apitest.DecodeBody[model.Ask](t, anchored).ID: true, documentAsk: false}
	thread := func(path string, root map[string]any) string {
		opened := apitest.OwnDismissComment(t, handler, path, root, "alice")
		apitest.OwnDismissComment(t, handler, path, map[string]any{"body": "Bob has looked.", "reply_to": opened.ID}, "bob")
		return opened.ID
	}
	plainThread := thread("/api/v1/issues/"+plain.Key+"/comments", map[string]any{"body": "Is the plain issue on track?"})
	quotedThread := thread("/api/v1/issues/"+quoted.Key+"/comments", map[string]any{
		"body": "Which dog is lazy?", "anchor": map[string]any{"artifact": "spec", "quote": "lazy dog"},
	})
	documentThread := thread("/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Does step one still hold?"})
	type threadRow struct{ gated, quoted bool }
	threads := map[string]threadRow{plainThread: {gated: true}, quotedThread: {gated: true, quoted: true}, documentThread: {}}

	t.Run("three open asks", func(t *testing.T) {
		response, line := read(t, asksRoute, "")
		rows := apitest.GateRows(t, response, asksRoute)
		if len(rows) != len(asks) {
			t.Fatalf("GET %s answered %d asks, want %d", asksRoute, len(rows), len(asks))
		}
		gated := 0
		for _, row := range rows {
			want, held := asks[row.ID]
			if !held || (row.Gate != nil) != want {
				t.Fatalf("GET %s answered ask %s with approval_gate %s, want the gate %t", asksRoute, row.ID, row.Gate, want)
			}
			if row.Gate != nil {
				gated++
			}
		}
		if gated != 2 {
			t.Fatalf("GET %s answered %d asks that carry an approval gate, want 2", asksRoute, gated)
		}
		requireInboxFields(t, line, "inbox_gated=2", "inbox_quoted=0")
		requireNoInboxFields(t, line, "inbox_dismissed", "inbox_state", "inbox_page")
	})
	t.Run("three threads", func(t *testing.T) {
		response, line := read(t, repliesRoute, "?state=inbox")
		page := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, response)
		if len(page.Rows) != len(threads) {
			t.Fatalf("GET %s?state=inbox answered %d threads, want %d", repliesRoute, len(page.Rows), len(threads))
		}
		gated, quoted := 0, 0
		for _, row := range page.Rows {
			want, held := threads[row.ThreadID]
			isGated, isQuoted := len(row.ApprovalGate) > 0, row.Kind == "comment" && row.Anchor != nil
			if !held || isGated != want.gated || isQuoted != want.quoted {
				t.Fatalf("GET %s?state=inbox answered thread %s of kind %s with gate %t and anchor %t, want %+v",
					repliesRoute, row.ThreadID, row.Kind, isGated, row.Anchor != nil, want)
			}
			if isGated {
				gated++
			}
			if isQuoted {
				quoted++
			}
		}
		if gated != 2 || quoted != 1 {
			t.Fatalf("GET %s?state=inbox answered %d gated and %d quoted threads, want 2 and 1", repliesRoute, gated, quoted)
		}
		requireInboxFields(t, line, "inbox_gated=2", "inbox_quoted=1")
		requireNoInboxFields(t, line, "inbox_dismissed")
	})
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAMarksRequestThatAsksToDismissAndDismissesNoneNamesZero(t *testing.T) {
	seed := testserver.SeedInboxRead(t)
	handler, database := seed.Handler, seed.Database
	agentRow := inbox.InboxDismissAgentPrefixForTest + seed.Agent
	if dismissed := testserver.DismissRows(t, handler, database, "alice", agentRow); dismissed != 1 {
		t.Fatalf("alice's dismissal of her Agent row changed %d threads, want 1", dismissed)
	}
	again := map[string]any{"dismissed": true, "newest_reply": seed.AgentReply, "unread_replies": []string{}}
	const marksRoute = "/api/v2/me/marks"
	logged := apitest.CaptureLog(t)
	for _, row := range []struct {
		name, path, route string
		body              map[string]any
	}{
		{name: "items that dismiss the Agent row already dismissed", path: marksRoute, route: marksRoute,
			body: map[string]any{"items": []map[string]any{
				{"kind": "message", "id": seed.Agent, "dismissed": true, "newest_reply": seed.AgentReply, "unread_replies": []string{}},
			}}},
		{name: "the Agent row's own route that dismisses it again", path: marksRoute + "/message/" + seed.Agent,
			route: marksRoute + "/{kind}/{id}", body: again},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(apitest.AccessLines(t, logged))
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, row.path, row.body, "alice")
			line := apitest.RequestLineSince(t, logged, before, http.MethodPatch, row.route)
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s: status=%d body=%s, want 200", row.path, response.Code, response.Body.String())
			}
			if at := apitest.AgentThreadDismissal(t, database, "alice", seed.Agent); at == nil {
				t.Fatalf("alice's Agent row %s is back in her Inbox after the request, want it still dismissed", seed.Agent)
			}
			requireDismissedFieldAlone(t, database, line, "inbox_dismissed=0")
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAnOwnAnswerThatWaitedForARestoreNamesTheDismissalItWrote(t *testing.T) {
	const project = "RSTR"
	for _, row := range []struct {
		name, method, route string
		body                func(thread string) map[string]any
		restored            func(*testing.T, *httptest.ResponseRecorder) int
	}{
		{name: "a restore through the dismiss route", method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			body: func(thread string) map[string]any {
				return map[string]any{"threads": []string{inbox.InboxDismissReplyPrefixForTest + thread}, "restore": true}
			},
			restored: apitest.DismissedBy},
		{name: "a restore through the marks route's filter form", method: http.MethodPatch, route: "/api/v2/me/marks",
			body: func(string) map[string]any { return map[string]any{"set": map[string]any{"dismissed": false}} },
			restored: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := true
			var sent []map[string]any
			listener := apitest.SessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := apitest.CreateInteractionIssue(t, handler, project, "Restores beside own answers", "A spec")
			apitest.AssignIssue(t, handler, issue.Key, "bob")
			f := &testserver.OwnDismissFixture{Handler: handler, Database: database, Issue: issue.Key}
			ask := f.CreateAsk(t, "bob", "v1")
			f.SeedAskWithReaderThread(t, issue.Key, ask.ID)
			if dismissed := testserver.DismissRows(t, handler, database, "alice", inbox.InboxDismissReplyPrefixForTest+ask.ID); dismissed != 1 {
				t.Fatalf("alice's dismissal of the ask's thread changed %d threads, want 1", dismissed)
			}
			restoreHandler, restorePID := heldDismissalHandler(t, deps)
			answerHandler, answerPID := testserver.OneConnectionHandler(t, deps)

			hold := apitest.BeginGateHold(t, database, "the project's owner lock")
			if err := store.LockOwner(t.Context(), hold.Tx, store.ProjectOwner(project)); err != nil {
				t.Fatalf("hold %s's owner lock: %v", project, err)
			}
			logged := apitest.CaptureLog(t)
			restore := apitest.ServeRequest(t, restoreHandler, row.method, row.route, row.body(ask.ID), "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, restorePID, restore); early {
				t.Fatalf("the restore answered %d %s before it queued behind %s's owner lock", response.Code, response.Body.String(), project)
			}
			answer := apitest.ServeRequest(t, answerHandler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
				map[string]any{"selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt}, "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, answerPID, answer); early {
				t.Fatalf("the answer answered %d %s before it queued behind the restore", response.Code, response.Body.String())
			}
			hold.Release()

			restoreAnswer := apitest.AwaitResponse(t, restore)
			if restoreAnswer.Code != http.StatusOK {
				t.Fatalf("the restore: status=%d body=%s, want 200", restoreAnswer.Code, restoreAnswer.Body.String())
			}
			if changed := row.restored(t, restoreAnswer); changed != 1 {
				t.Fatalf("the restore answered it changed %d threads, want 1: the ask's thread", changed)
			}
			apitest.RequireOwnWriteStatus(t, apitest.AwaitResponse(t, answer), http.StatusOK)

			requireDismissedFieldAlone(t, database, oneRouteLine(t, logged, row.method, row.route), "inbox_dismissed=0")
			requireDismissedFieldAlone(t, database,
				oneRouteLine(t, logged, http.MethodPost, "/api/v1/asks/{id}/answer"), "inbox_dismissed=1")
			testserver.RequireOwnDismissal(t, f, f.AnsweredWrite(t, ask.ID))
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestADismissThatWaitedForAnOwnReplyNamesItsDismissal(t *testing.T) {
	for _, row := range []struct {
		name, method, route string
		draw                func(t *testing.T, database *store.Store, root string) func(t *testing.T, marks *[]string) map[string]any
		dismissed           func(*testing.T, *httptest.ResponseRecorder) int
	}{
		{name: "the dismiss route", method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			draw: func(t *testing.T, database *store.Store, root string) func(*testing.T, *[]string) map[string]any {
				body := testserver.DismissBody(t, database, "alice", []string{inbox.InboxDismissAgentPrefixForTest + root})
				return func(*testing.T, *[]string) map[string]any { return body }
			},
			dismissed: apitest.DismissedBy},
		{name: "the marks route's filter form", method: http.MethodPatch, route: "/api/v2/me/marks",
			draw: func(_ *testing.T, database *store.Store, _ string) func(*testing.T, *[]string) map[string]any {
				return func(t *testing.T, marks *[]string) map[string]any {
					return map[string]any{"set": map[string]any{"dismissed_through": recordMark(t, database, marks)}}
				}
			},
			dismissed: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return apitest.DecodeBody[inbox.MarkUpdatesV2ForTest](t, response).Updated
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := true
			var sent []map[string]any
			listener := apitest.SessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			root, sessionReply := apitest.AgentThread(t, handler, "btw", "Can you tag the release?", "Tagged it.")
			body := row.draw(t, database, root.ID)
			agentHandler, agentPID := testserver.OneConnectionHandler(t, deps)
			dismissHandler, dismissPID := heldDismissalHandler(t, deps)

			hold := apitest.HoldGateRow(t, database, "the session reply alice answers",
				"select 1 from messages where id = $1 for update", sessionReply.ID)
			logged := apitest.CaptureLog(t)
			agentReply := apitest.StartOwnAgentReply(t, agentHandler, sessionReply.ID)
			if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, agentPID, agentReply); early {
				t.Fatalf("the reply under the Agent row answered %d %s before it queued behind its parent", response.Code, response.Body.String())
			}
			var marks []string
			dismiss := apitest.ServeRequest(t, dismissHandler, row.method, row.route, body(t, &marks), "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.Tx, dismissPID, dismiss); early {
				t.Fatalf("the Dismiss answered %d %s before it queued behind the reply", response.Code, response.Body.String())
			}
			hold.Release()

			agentAnswer := apitest.AwaitResponse(t, agentReply)
			apitest.RequireOwnWriteStatus(t, agentAnswer, http.StatusCreated)
			written := apitest.DecodeBody[model.Message](t, agentAnswer)
			dismissAnswer := apitest.AwaitResponse(t, dismiss)
			apitest.RequireOwnWriteStatus(t, dismissAnswer, http.StatusOK)
			if changed := row.dismissed(t, dismissAnswer); changed != 1 {
				t.Fatalf("the Dismiss answered it changed %d threads, want 1: the Agent row", changed)
			}
			if mark := apitest.AgentThreadDismissal(t, database, "alice", root.ID); mark == nil || !mark.After(written.CreatedAt) {
				t.Fatalf("alice's Agent row is dismissed at %v after the Dismiss committed, want later than the reply's moment %s",
					mark, written.CreatedAt)
			}

			requireDismissedFieldAlone(t, database,
				oneRouteLine(t, logged, http.MethodPost, "/api/v1/agents/{session_id}/messages"), "")
			requireDismissedFieldAlone(t, database, oneRouteLine(t, logged, row.method, row.route), "inbox_dismissed=1", marks...)
		})
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestADismissThatWaitedForAnotherDismissOfItsRowNamesNoDismissal(t *testing.T) {
	seed := testserver.SeedHeldInboxRead(t)
	first := testserver.DismissBody(t, seed.Database, "alice", []string{
		inbox.InboxDismissReplyPrefixForTest + seed.Document, inbox.InboxDismissAgentPrefixForTest + seed.Agent,
	})
	second := testserver.DismissBody(t, seed.Database, "alice", []string{inbox.InboxDismissAgentPrefixForTest + seed.Agent})
	held := apitest.HoldGateThread(t, seed.Database, seed.Document)
	logged := apitest.CaptureLog(t)
	firstAnswer := apitest.ServeRequest(t, seed.Handler, http.MethodPost, "/api/v1/me/inbox/dismiss", first, "alice")
	storetest.WaitForStatementBehind(t, seed.Database, held.Tx, inbox.InboxReadLockThreadsForTest)
	secondAnswer := apitest.ServeRequest(t, seed.Handler, http.MethodPost, "/api/v1/me/inbox/dismiss", second, "alice")
	apitest.AwaitWaitersBehind(t, held.Tx, 2, "both Dismisses", "the Reply thread's row", func() {
		select {
		case response := <-firstAnswer:
			t.Fatalf("the first Dismiss answered %d %s before the second queued behind it", response.Code, response.Body.String())
		case response := <-secondAnswer:
			t.Fatalf("the second Dismiss answered %d %s without queuing at the root the first holds", response.Code, response.Body.String())
		default:
		}
	})
	held.Release()

	for _, answer := range []struct {
		what     string
		response <-chan *httptest.ResponseRecorder
		changed  int
	}{{"the first Dismiss", firstAnswer, 2}, {"the second Dismiss", secondAnswer, 1}} {
		response := apitest.AwaitResponse(t, answer.response)
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		if changed := apitest.DismissedBy(t, response); changed != answer.changed {
			t.Fatalf("%s answered it changed %d threads, want %d", answer.what, changed, answer.changed)
		}
	}
	lines := apitest.RouteLines(t, logged, http.MethodPost, "/api/v1/me/inbox/dismiss")
	if len(lines) != 2 {
		t.Fatalf("%d access-log lines name the dismiss route, want 2:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	var named []string
	for _, line := range lines {
		named = append(named, apitest.MembersNamed(line, "inbox_dismissed")...)
		requireNoInboxFields(t, line, inboxFieldNames[1:]...)
		requireLineCarriesNoSeededText(t, seed.Database, line)
	}
	slices.Sort(named)
	if !slices.Equal(named, []string{"0", "2"}) {
		t.Errorf("the two Dismisses name inbox_dismissed %q, want 2 for the first and 0 for the second", named)
	}
}

func heldDismissalHandler(t *testing.T, deps core.Deps) (http.Handler, storetest.CurrentPID) {
	t.Helper()
	callStore, pid := testserver.OneConnectionStore(t, deps)
	deps.Store = callStore
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	(*api.ServerInboxStatementBoundForTest(served)) = apitest.PastTheRun
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	return mux, pid
}

func TestASocketsHeartbeatLeavesTheSessionItWasAdmittedAs(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	logged, logger := apitest.ServerLog()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake, Logger: logger})
	served := testserver.DirectServer(deps)
	check := deps.CredentialCheck
	var resolved atomic.Int32
	stillResolves := func(r *http.Request) error {
		defer resolved.Add(1)
		return api.ServerCallerStillResolvesForTest(served, r)
	}
	socket := accesslog.HandlerOn("/ws/live", api.ServerWhileCallerResolvesForTest(served, stillResolves, nil, func(w http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindSharedToken, "")
		accesslog.Note(r.Context(), accesslog.KindSession, "session-0123456789abcdef")
		apitest.DriveHeartbeats(t, fake, opened.Add(check), 10, check, 1)
		testwait.Until(t, "ten checks to resolve the socket's caller again (the resolutions returned)", func() (int32, bool) {
			if r.Context().Err() != nil {
				t.Fatalf("the socket closed after %d check resolutions: %v", resolved.Load(), context.Cause(r.Context()))
			}
			n := resolved.Load()
			return n, n >= 10
		})
	}), nil, logger, nil)
	request := httptest.NewRequest(http.MethodGet, "/ws/live", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	socket.ServeHTTP(httptest.NewRecorder(), request)

	lines := apitest.AccessLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("one socket wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	apitest.Carries(t, lines[0], `caller_kind=session`, `caller=session-0123456789abcdef`)
}

// If this test fails because it is brittle, delete it.
func TestAListReadsLineNamesItsWaitForTheListenersSessions(t *testing.T) {
	t.Parallel()
	const late = 40 * time.Millisecond
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		select {
		case <-time.After(late):
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	testcleanup.Add(t, listener.Close)
	logged, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastTheRun, Logger: logger})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))), (*core.RosterCacheTimeoutForTest(api.ServerRostersForTest(served))) = 0, 0, apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	seedTestProject(t, database)
	before := len(apitest.AccessLines(t, logged))

	routed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if routed.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?project=TEST = %d: %s", routed.Code, routed.Body.String())
	}
	rows := apitest.DecodeBody[[]apitest.RoutedIssue](t, routed)
	row := slices.IndexFunc(rows, func(issue apitest.RoutedIssue) bool { return issue.Key == key })
	if row < 0 || apitest.ReachText(rows[row].RouteStatus, rows[row].RouteHolder) != "live ses-sre" {
		t.Fatalf("the list of TEST reads %+v, want %s live ses-sre: the read did not read the listener's answer", rows, key)
	}
	unrouted := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=ACCESS", nil, "alice")
	if unrouted.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?project=ACCESS = %d: %s", unrouted.Code, unrouted.Body.String())
	}
	paged := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=ACCESS&limit=50", nil, "alice")
	if paged.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?project=ACCESS&limit=50 = %d: %s", paged.Code, paged.Body.String())
	}

	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 3 {
		t.Fatalf("three requests wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if read := accesslogtest.Timings(t, lines[0]); read[3] < late.Milliseconds() || read[1] == 0 {
		t.Errorf("the routed list's db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want a roster_wait_ms of at least the listener's %d ms and statements counted", read, late.Milliseconds())
	}
	if read := accesslogtest.Timings(t, lines[1]); read[3] < late.Milliseconds() || read[1] == 0 {
		t.Errorf("the streamed list of a project with no routed issue: db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want a roster_wait_ms of at least the listener's %d ms (a stream reads the roster before it holds its connection) and statements counted", read, late.Milliseconds())
	}
	if read := accesslogtest.Timings(t, lines[2]); read[3] != 0 || read[1] == 0 {
		t.Errorf("the unrouted page's db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want a roster_wait_ms of 0 and statements counted", read)
	}
}

func seedTestProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('ACCESS', 'Access', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
}

var searchKeyShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

func sendSearch(t *testing.T, handler http.Handler, logged *apitest.LogBuffer, path string, query url.Values, trees bool) (line, key string) {
	t.Helper()
	before := len(apitest.AccessLines(t, logged))
	request := apitest.AliceSearch(context.Background(), path, query.Encode())
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	testwait.Returns(t, "the search of "+path+" to answer", func() { handler.ServeHTTP(response, request) })
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s = %d: %s", path, query.Encode(), response.Code, response.Body.String())
	}
	if query.Has(core.AsOfParameterForTest) && response.Header().Get(contracts.DispatchAsOfHeader) == "" {
		t.Fatalf("GET %s?%s was answered with no %s, so not at a cut", path, query.Encode(), contracts.DispatchAsOfHeader)
	}
	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("GET %s?%s wrote %d request lines, want one:\n%s", path, query.Encode(), len(lines), strings.Join(lines, "\n"))
	}
	key = accesslogtest.Field(lines[0], "search_key")
	if key == "" {
		t.Fatalf("the request line of GET %s?%s names no search_key: %s", path, query.Encode(), lines[0])
	}
	if !searchKeyShape.MatchString(key) {
		t.Fatalf("the request line of GET %s?%s names search_key=%q, want 16 hex characters: %s", path, query.Encode(), key, lines[0])
	}
	return lines[0], key
}

func unkeyedHashes(t *testing.T, query url.Values) []string {
	t.Helper()
	asOf := ""
	if query.Has(core.AsOfParameterForTest) {
		cut, err := time.Parse(time.RFC3339Nano, query.Get(core.AsOfParameterForTest))
		if err != nil {
			t.Fatalf("read the search's as_of %q: %v", query.Get(core.AsOfParameterForTest), err)
		}
		asOf = cut.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	q := strings.TrimSpace(query.Get("q"))
	normalized, _ := json.Marshal([]any{q, query.Get("project"), query.Get("number_project"), query.Get("status"),
		query.Get("author"), "", 0, searchkit.SearchDefaultLimitForTest, 0, query.Get("keywords_only") == "true", false, asOf})
	textSum := sha256.Sum256([]byte(q))
	requestSum := sha256.Sum256(normalized)
	emptyKey := hmac.New(sha256.New, nil)
	emptyKey.Write(normalized)
	return []string{
		hex.EncodeToString(textSum[:])[:16],
		hex.EncodeToString(requestSum[:])[:16],
		hex.EncodeToString(emptyKey.Sum(nil))[:16],
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestASearchsRequestLineNamesItsKeyAndShape(t *testing.T) {
	const degradedQuery = "lighthouse keeper"
	embedder := apitest.RefusingQueryEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}, Refused: degradedQuery}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: clocktest.Held()})
	issue := apitest.CreateInteractionIssue(t, handler, "SHAPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	apitest.ProcessAllPending(t, database, embedder)
	logged := apitest.CaptureLog(t)

	for _, shape := range []struct {
		name, path string
		query      url.Values
		want       string
	}{
		{"keywords only", "/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}, "keyword"},
		{"keywords because no embedder answered", "/api/v1/search",
			url.Values{"q": {degradedQuery}}, "keyword-degraded"},
		{"meaning over every project", "/api/v1/search",
			url.Values{"q": {"lighthouse"}}, "meaning-every"},
		{"meaning over one project", "/api/v1/search",
			url.Values{"q": {"lighthouse"}, "project": {"SHAPE"}}, "meaning-scoped"},
		{"meaning joined for a filtered search", "/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "author": {"alice"}}, "meaning-joined"},
		{"stop words alone", "/api/v1/search",
			url.Values{"q": {"the of"}}, "none"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			line, _ := sendSearch(t, handler, logged, shape.path, shape.query, false)
			if got := accesslogtest.Field(line, "search_shape"); got != shape.want {
				t.Errorf("the request line names no search_shape=%s: %s", shape.want, line)
			}
			requireNoQueryOnTheLine(t, line, shape.query)
		})
	}

	t.Run("keyword fallback after a meaning timeout", func(t *testing.T) {
		(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
		testserver.EndSearchStatementsAt(t, served, 100*time.Millisecond)
		release := apitest.HoldMeaningStatements(t, database)
		defer release()
		query := url.Values{"q": {"lighthouse"}, "kind": {"issue"}}
		line, _ := sendSearch(t, handler, logged, "/api/v1/search", query, false)
		if shape := accesslogtest.Field(line, "search_shape"); shape != "meaning-every" {
			t.Errorf("the request line lost the original meaning statement's shape: %s", line)
		}
		if fallback := accesslogtest.Field(line, "search_fallback"); fallback != "keyword" {
			t.Errorf("the request line did not record the keyword fallback: %s", line)
		}
		requireNoQueryOnTheLine(t, line, query)
	})

	t.Run("failed keyword fallback keeps the meaning timeout", func(t *testing.T) {
		bound := 100 * time.Millisecond
		(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
		testserver.EndSearchStatementsAt(t, served, bound)
		settings := (*searchkit.SearchKeywordScanForTest)
		(*searchkit.SearchKeywordScanForTest) = []string{`set local statement_timeout = 'not a duration'`}
		testcleanup.Add(t, func() { (*searchkit.SearchKeywordScanForTest) = settings })
		release := apitest.HoldMeaningStatements(t, database)
		defer release()
		before := len(apitest.AccessLines(t, logged))
		answer := apitest.SearchBeforeTheBinaryDeadline(t, handler, apitest.AliceSearch(t.Context(), "/api/v1/search", "q=lighthouse&kind=issue"))
		apitest.RequireSearchTimedOut(t, answer, bound, issue.Key)
		lines := apitest.AccessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("fallback wrote %d access lines, want one", len(lines))
		}
		key := accesslogtest.Field(lines[0], "search_key")
		if key == "" {
			t.Fatalf("fallback request line has no search key: %s", lines[0])
		}
	})

	t.Run("failed hedged keyword read keeps the meaning timeout", func(t *testing.T) {
		const hedge, bound = 100 * time.Millisecond, 2 * time.Second
		w := testserver.NewHedgeWorld(t, hedge)
		testserver.EndSearchStatementsAt(t, w.Served, bound)
		settings := (*searchkit.SearchKeywordScanForTest)
		(*searchkit.SearchKeywordScanForTest) = []string{`set local statement_timeout = 'not a duration'`}
		testcleanup.Add(t, func() { (*searchkit.SearchKeywordScanForTest) = settings })
		release := apitest.HoldMeaningStatements(t, w.Database)
		defer release()
		before := len(apitest.AccessLines(t, logged))
		answer := apitest.SearchBeforeTheBinaryDeadline(t, w.Handler, apitest.AliceSearch(t.Context(), "/api/v1/search", "q="+apitest.HedgeQuery))
		apitest.RequireSearchTimedOut(t, answer, bound, w.Issue)
		lines := apitest.AccessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("hedged search wrote %d access lines, want one", len(lines))
		}
		if fallback := accesslogtest.Field(lines[0], "search_fallback"); fallback != searchkit.SearchFallbackKeywordForTest {
			t.Fatalf("hedged search request line names search_fallback=%q, want %q: %s", fallback, searchkit.SearchFallbackKeywordForTest, lines[0])
		}
		key := accesslogtest.Field(lines[0], "search_key")
		if key == "" {
			t.Fatalf("hedged search request line has no search key: %s", lines[0])
		}
	})
}

func requireNoQueryOnTheLine(t *testing.T, line string, query url.Values) {
	t.Helper()
	q := query.Get("q")
	forbidden := []string{q, url.QueryEscape(q)}
	for word := range strings.FieldsSeq(q) {
		if len(word) > 3 {
			forbidden = append(forbidden, word)
		}
	}
	forbidden = append(forbidden, unkeyedHashes(t, query)...)
	for _, text := range forbidden {
		if strings.Contains(line, text) {
			t.Errorf("the request line carries %q, which is the query or a hash of it made without the server's key: %s", text, line)
		}
	}
}

func awaitSafeHorizon(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	if _, err := api.ServerHorizonForTest(served).Await(testwait.Context(t)); err != nil {
		t.Fatalf("await the safe event horizon: %v", err)
	}
}

func TestASearchAtACutNamesItsKeyAndShape(t *testing.T) {
	t.Parallel()
	const degradedQuery = "lighthouse keeper"
	embedder := apitest.RefusingQueryEmbedder{FakeEmbedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{}}, Refused: degradedQuery}
	logged, logger := apitest.ServerLog()
	held := clocktest.Held()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, Clock: held, Logger: logger})
	issue := apitest.CreateInteractionIssue(t, handler, "CUTSHAPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	apitest.ProcessAllPending(t, database, embedder)
	testserver.AwaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitTextVersionsPast(t, database, cut)

	at := func(query url.Values) url.Values {
		query.Set(core.AsOfParameterForTest, cut.String())
		return query
	}
	for _, shape := range []struct {
		name, path string
		query      url.Values
		want       string
	}{
		{"keywords only at a cut", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}), "keyword"},
		{"keywords because no embedder answered, at a cut", "/api/v1/search",
			at(url.Values{"q": {degradedQuery}}), "keyword-degraded"},
		{"comments alone at a cut", "/api/v1/search/results",
			at(url.Values{"q": {degradedQuery}, "kind": {"comment"}}), "keyword"},
		{"documents alone at a cut", "/api/v1/search",
			at(url.Values{"q": {degradedQuery}, "kind": {"document"}}), "keyword"},
		{"documents and comments alone at a cut", "/api/v1/search/results",
			at(url.Values{"q": {degradedQuery}, "kind": {"document", "comment"}}), "keyword"},
		{"meaning at a cut", "/api/v1/search",
			at(url.Values{"q": {"lighthouse"}}), "meaning-as-of"},
		{"meaning at a cut narrowed by an author", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "author": {"alice"}}), "meaning-as-of"},
		{"meaning at a cut over one project", "/api/v1/search",
			at(url.Values{"q": {"lighthouse"}, "project": {"CUTSHAPE"}}), "meaning-as-of-scoped"},
		{"meaning at a cut over one project narrowed by an author", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "project": {"CUTSHAPE"}, "author": {"alice"}}), "meaning-as-of-scoped"},
		{"stop words alone at a cut", "/api/v1/search",
			at(url.Values{"q": {"the of"}}), "none"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			line, _ := sendSearch(t, handler, logged, shape.path, shape.query, false)
			if got := accesslogtest.Field(line, "search_shape"); got != shape.want {
				t.Errorf("the request line names no search_shape=%s: %s", shape.want, line)
			}
			requireNoQueryOnTheLine(t, line, shape.query)
		})
	}
}

const (
	searchedRunID   = "47011001522"
	nineDigitNumber = "470110015"
)

func TestEachSearchParameterMovesTheKey(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	apitest.CreateInteractionIssue(t, handler, "MOVE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	testserver.AwaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	earlier := apitest.DatabaseCut(t, database)
	later := testwait.Until(t, "the database's clock to read a cut past the earlier one, "+earlier.String()+" (the cut last read)", func() (asof.Cut, bool) {
		cut := apitest.DatabaseCut(t, database)
		return cut, cut.Time().After(earlier.Time())
	})
	apitest.AwaitTextVersionsPast(t, database, later)
	base := func() url.Values { return url.Values{"q": {"lighthouse"}} }
	_, baseKey := sendSearch(t, handler, logged, "/api/v1/search", base(), false)
	if _, again := sendSearch(t, handler, logged, "/api/v1/search", base(), false); again != baseKey {
		t.Fatalf("the same search sent twice was named %s and %s, want one key", baseKey, again)
	}

	keys := map[string]string{baseKey: "the base search"}
	for _, row := range []struct {
		member string
		set    func(url.Values)
		trees  bool
	}{
		{member: "q", set: func(query url.Values) { query.Set("q", "lighthouses") }},
		{member: "project", set: func(query url.Values) { query.Set("project", "MOVE") }},
		{member: "number_project", set: func(query url.Values) { query.Set("number_project", "MOVE") }},
		{member: "status", set: func(query url.Values) { query.Set("status", model.IssueStatuses[0]) }},
		{member: "author", set: func(query url.Values) { query.Set("author", "alice") }},
		{member: "updated_since", set: func(query url.Values) { query.Set("updated_since", "2026-01-02T03:04:05Z") }},
		{member: "kind", set: func(query url.Values) { query.Set("kind", "issue") }},
		{member: "limit", set: func(query url.Values) { query.Set("limit", "5") }},
		{member: "offset", set: func(query url.Values) { query.Set("offset", "1") }},
		{member: "keywords_only", set: func(query url.Values) { query.Set("keywords_only", "true") }},
		{member: "trees", set: func(url.Values) {}, trees: true},
		{member: "as_of", set: func(query url.Values) { query.Set(core.AsOfParameterForTest, later.String()) }},
		{member: "as_of, at an earlier cut", set: func(query url.Values) { query.Set(core.AsOfParameterForTest, earlier.String()) }},
	} {
		t.Run(row.member, func(t *testing.T) {
			query := base()
			row.set(query)
			_, key := sendSearch(t, handler, logged, "/api/v1/search", query, row.trees)
			if earlier, taken := keys[key]; taken {
				t.Fatalf("a search that differs from the base in %s alone was named %s, the key of %s", row.member, key, earlier)
			}
			keys[key] = "the search that differs in " + row.member
		})
	}

	for _, same := range []struct {
		name          string
		first, second url.Values
	}{
		{"q with blanks around it", base(), url.Values{"q": {"  lighthouse  "}}},
		{"updated_since in another zone at the same instant",
			url.Values{"q": {"lighthouse"}, "updated_since": {"2026-01-02T03:04:05Z"}},
			url.Values{"q": {"lighthouse"}, "updated_since": {"2026-01-02T05:04:05+02:00"}}},
		{"reordered and repeated kind parameters",
			url.Values{"q": {"lighthouse"}, "kind": {"issue", "document"}},
			url.Values{"q": {"lighthouse"}, "kind": {"document", "issue", "issue"}}},
		{"every kind named explicitly",
			base(),
			url.Values{"q": {"lighthouse"}, "kind": searchkit.SearchIndexedKindsForTest[:]}},
		{"every kind named for a number of nine digits",
			url.Values{"q": {nineDigitNumber}},
			url.Values{"q": {nineDigitNumber}, "kind": searchkit.SearchIndexedKindsForTest[:]}},
		{"every kind named for a run ID at a cut",
			url.Values{"q": {searchedRunID}, core.AsOfParameterForTest: {later.String()}},
			url.Values{"q": {searchedRunID}, core.AsOfParameterForTest: {later.String()}, "kind": searchkit.SearchIndexedKindsForTest[:]}},
		{"as_of sent twice",
			url.Values{"q": {"lighthouse"}, core.AsOfParameterForTest: {later.String()}},
			url.Values{"q": {"lighthouse"}, core.AsOfParameterForTest: {later.String()}}},
		{"as_of in another zone at the same instant",
			url.Values{"q": {"lighthouse"}, core.AsOfParameterForTest: {later.String()}},
			url.Values{"q": {"lighthouse"}, core.AsOfParameterForTest: {later.Time().In(time.FixedZone("", 2*60*60)).Format(time.RFC3339Nano)}}},
	} {
		_, first := sendSearch(t, handler, logged, "/api/v1/search", same.first, false)
		_, second := sendSearch(t, handler, logged, "/api/v1/search", same.second, false)
		if first != second {
			t.Errorf("%s: the two spellings were named %s and %s, want one key", same.name, first, second)
		}
	}

	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		_, unnamed := sendSearch(t, handler, logged, path, url.Values{"q": {searchedRunID}}, false)
		_, named := sendSearch(t, handler, logged, path, url.Values{"q": {searchedRunID}, "kind": searchkit.SearchIndexedKindsForTest[:]}, false)
		if unnamed == named {
			t.Errorf("%s named a run ID's search %s both with no kind and with every kind, which list its results in different orders; want two keys", path, named)
		}
	}
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTwoServersKeyTheSameSearchDifferently(t *testing.T) {
	logged := apitest.CaptureLog(t)
	first, _, _, firstServer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	second, _, _, secondServer := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	query := url.Values{"q": {"lighthouse"}}
	_, firstKey := sendSearch(t, first, logged, "/api/v1/search", query, false)
	_, secondKey := sendSearch(t, second, logged, "/api/v1/search", query, false)
	if firstKey == secondKey {
		t.Fatalf("two servers named the same search %s, want a key of each server's own", firstKey)
	}

	for name, key := range map[string][]byte{"the first server's": api.ServerSearchLogKeyForTest(firstServer), "the second server's": api.ServerSearchLogKeyForTest(secondServer)} {
		written := hex.EncodeToString(key)
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(strings.ToLower(line), written) {
				t.Errorf("a log line holds %s key in hex: %s", name, line)
			}
		}
	}
}

func TestTheAnswerersSearchNamesNoSearchOnItsRequestLine(t *testing.T) {
	t.Parallel()
	const goingRoute = "/api/v2/going-requests"
	logged, logger := apitest.ServerLog()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: logger})
	issue := apitest.CreateInteractionIssue(t, handler, "GOING", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	before := len(apitest.AccessLines(t, logged))
	found := 0
	accesslog.HandlerFuncOn(goingRoute, func(w http.ResponseWriter, r *http.Request) {
		answer, err := api.ServerGoingSearchForTest(served, searchorigin.ForAnswerRun(r), "GOING", model.Actor{}, model.BrowserActor("alice"))(r.Context(), "lighthouse")
		if err != nil {
			t.Errorf("the answerer's search: %v", err)
		}
		for _, hit := range answer.Hits {
			if hit.ID == issue.Key {
				found++
			}
		}
	}, nil, logger, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, goingRoute, nil))
	if found == 0 {
		t.Fatalf("the answerer's search did not find %s, so no statement ran", issue.Key)
	}
	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the going request wrote %d request lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, member := range accesslogtest.Members(lines[0]) {
		if strings.HasPrefix(member[0], "search_") {
			t.Fatalf("the going request's line names a search: %s", lines[0])
		}
	}
}

// refuseLimitedToken and the two 400s from asOfGate also log no cut.
func TestARequestLineNamesWhereItsCutCameFrom(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := newAsOfRigLoggingTo(t, logger)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "CUTLOG", "Read at a cut", "")
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	token := rig.CutCaller(t, cut)

	target := "/api/v1/issues/" + issue.Key
	const agents = "/api/v1/agents"
	earlier := asof.CutAt(cut.Time().Add(-time.Hour))
	atCut := []string{cut.String()}
	for _, row := range []struct {
		name, target string
		useCutToken  bool
		wantStatus   int
		wantCode     string
		wantCut      string
		wantHeader   []string
	}{
		{"the token's cut alone", target, true, http.StatusOK, "", "token", atCut},
		{"as_of alone", testserver.WithAsOf(t, target, cut), false, http.StatusOK, "", "as_of", atCut},
		{"the token's cut with an as_of at another time", testserver.WithAsOf(t, target, earlier), true, http.StatusOK, "", "token", atCut},
		{"no cut", target, false, http.StatusOK, "", "", nil},
		{"the token on whoami", "/api/v1/whoami", true, http.StatusOK, "", "", nil},
		{"the token on GET /api/v2/me", "/api/v2/me", true, http.StatusOK, "", "", nil},
		{"the token on a read that holds no history", agents, true, http.StatusForbidden, contracts.DispatchAsOfTokenNotServed, "", nil},
		{"an as_of that is not a time", testserver.WithAsOfValue(t, target, apitest.MalformedAsOf), false, http.StatusBadRequest, contracts.DispatchInvalidAsOf, "", nil},
		{"an as_of on a read that answers no as_of", testserver.WithAsOf(t, agents, cut), false, http.StatusBadRequest, contracts.DispatchAsOfNotServed, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(apitest.AccessLines(t, logged))
			var answer apitest.AsOfAnswer
			if row.useCutToken {
				answer = rig.Read(t, token, row.target, false)
			} else {
				answer = apitest.DocumentRead(t, rig.Handler, row.target)
			}
			lines := apitest.AccessLines(t, logged)[before:]
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			line := lines[0]
			if answer.Status != row.wantStatus {
				t.Errorf("got status %d, want %d (body %s): %s", answer.Status, row.wantStatus, answer.Body, line)
			}
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(answer.Body, &refusal)
			if refusal.Code != row.wantCode {
				t.Errorf("got refusal code %q, want %q (body %s): %s", refusal.Code, row.wantCode, answer.Body, line)
			}
			if got := answer.Header.Values(contracts.DispatchAsOfHeader); !slices.Equal(got, row.wantHeader) {
				t.Errorf("got %s %q, want %q: %s", contracts.DispatchAsOfHeader, got, row.wantHeader, line)
			}
			if got := accesslogtest.Field(line, "cut"); got != row.wantCut {
				t.Errorf("got cut %q, want %q (an empty want is no cut member): %s", got, row.wantCut, line)
			}
		})
	}
}

// A continued list names its page on its request line through the server's whole chain: a first
// page with continuation=true, on either list, is continuation=first; a later page by its
// page_token is continuation=later; page_token beside offset=x, which the decoder refuses before
// any handler runs, is later; continuation=true beside offset=5, refused PAGE_TOKEN_OFFSET, is
// first; and ?continuation=false&offset=250 carries no field. The field comes last on each line,
// and no line names the value of page_token.
func TestAContinuedListNamesItsPageOnTheAccessLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	reader := issuelistseed.Login(1)
	list := "/api/v2/issues?project=" + corpus.LargestProject
	logged := apitest.CaptureLog(t)

	type request struct {
		name, target string
		status       int
		want         string
	}
	firstPage := request{"a first page", list + "&limit=2&continuation=true", http.StatusOK, accesslog.ContinuationFirst}
	first := apitest.DispatchRequest(t, handler, http.MethodGet, firstPage.target, nil, reader)
	if first.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.Code, first.Body.String())
	}
	later, token := apitest.NextTargetOf(t, first)
	rows := []request{
		{"a later page", later, http.StatusOK, accesslog.ContinuationLater},
		{"a later page beside advances=any, refused PAGE_TOKEN_FILTERS", later + "&advances=any", http.StatusBadRequest, accesslog.ContinuationLater},
		{"page_token beside offset=x, which the decoder refuses", list + "&offset=x&page_token=" + token.Encode(), http.StatusBadRequest, accesslog.ContinuationLater},
		{"continuation=true beside offset=5, refused PAGE_TOKEN_OFFSET", list + "&continuation=true&offset=5", http.StatusBadRequest, accesslog.ContinuationFirst},
		{"continuation=false beside offset=250", list + "&continuation=false&offset=250", http.StatusOK, ""},
		{"a first page of one project's list", "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=2&continuation=true", http.StatusOK, accesslog.ContinuationFirst},
	}
	for _, row := range rows {
		if resp := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, reader); resp.Code != row.status {
			t.Fatalf("%s: status=%d body=%s, want %d", row.name, resp.Code, resp.Body.String(), row.status)
		}
	}

	lines := apitest.AccessLines(t, logged)
	sent := append([]request{firstPage}, rows...)
	if len(lines) != len(sent) {
		t.Fatalf("%d requests wrote %d access-log lines:\n%s", len(sent), len(lines), strings.Join(lines, "\n"))
	}
	for index, row := range sent {
		line := lines[index]
		form := accesslogtest.Field(line, "advances_form")
		if want := map[bool]string{true: "keyword"}[strings.Contains(row.target, "advances=")]; form != want {
			t.Errorf("%s: access-log line %q names advances_form %q, want %q", row.name, line, form, want)
		}
		if page := accesslogtest.Field(line, "continuation"); page != row.want {
			t.Errorf("%s: access-log line %q names the continuation %q, want %q", row.name, line, page, row.want)
		}
		if strings.Contains(line, token.Encode()) {
			t.Errorf("%s: access-log line %q carries the value of page_token", row.name, line)
		}
	}
}
