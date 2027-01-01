//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const subscribersGolden = "../../testdata/subscribers-golden.json"

type subscriberRecords struct {
	handler                              http.Handler
	listener                             *apitest.FakeListener
	issue, crowded, unfollowed, document string
}

const subscriberRecordsDiffering = "PREFIX-1"

func newSubscriberRecords(t *testing.T) subscriberRecords {
	t.Helper()
	database := storetest.Open(t)
	bootstrap := testserver.NewSubscribersHandler(t, database, "")
	issue := testserver.CreateTestIssue(t, bootstrap, "TEST", "Followed issue")
	more := func(title string) string {
		t.Helper()
		created := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": title}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, created).Key
	}
	crowded, unfollowed := more("Crowded issue"), more("Unfollowed issue")
	document := testserver.CreateProjectDocument(t, bootstrap, "TEST", "Followed notes", "# Followed notes\n")
	if created := apitest.DispatchRequest(t, bootstrap, http.MethodPost, "/api/v1/projects", map[string]string{"key": "REAL", "name": "Stored project"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create stored project: status=%d body=%s", created.Code, created.Body.String())
	}
	apitest.SeedExec(t, database, "an issue whose stored project differs from its key prefix", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('`+subscriberRecordsDiffering+`', 'REAL', 1, 'Stored issue', '{"kind":"user","id":"alice"}', 'U')
	`)
	legacy := contracts.LegacyDispatchIssueSubject(issue, ">")
	documentTopic := contracts.DispatchDocumentSubject(document.Project, document.Slug, ">")
	envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
		"legacy-exact":      {legacy},
		"project-exact":     {"notifications.dispatch.issue.TEST." + issue + ".>"},
		"project-wide":      {"notifications.dispatch.issue.TEST.>"},
		"dispatch-wide":     {"notifications.dispatch.>"},
		"other-issue":       {"notifications.dispatch.issue.TEST-9.>", "notifications.agent.other-issue"},
		"document-exact":    {documentTopic},
		"unresponsive":      {legacy, documentTopic},
		"stopped":           {"notifications.dispatch.issue.TEST." + issue + ".>"},
		"unregistered":      {strings.TrimSuffix(legacy, ".>"), legacy},
		"differing-project": {"notifications.dispatch.issue.REAL." + subscriberRecordsDiffering + ".>"},
	}, []map[string]any{
		{"session_id": "legacy-exact", "title": "old form", "state": envoy.StateLive, "last_seen": 1800000000006},
		{"session_id": "project-exact", "title": "project form", "state": envoy.StateLive, "last_seen": 1800000000005},
		{"session_id": "project-wide", "title": "every issue of the project", "state": envoy.StateLive, "last_seen": 1800000000004},
		{"session_id": "dispatch-wide", "title": "every event", "state": envoy.StateLive, "last_seen": 1800000000003},
		{"session_id": "other-issue", "title": "another issue", "state": envoy.StateLive, "last_seen": 1800000000002},
		{"session_id": "document-exact", "title": "the document", "state": envoy.StateLive, "last_seen": 1800000000001},
		{"session_id": "unresponsive", "title": "stalled", "state": envoy.StateUnresponsive, "last_seen": 1790000000000},
		{"session_id": "differing-project", "title": "stored project", "state": envoy.StateLive, "last_seen": 1800000000000},
		{"session_id": "idle", "title": "follows nothing", "state": envoy.StateLive, "last_seen": 1800000000007},
	})
	listener.LastSeen = map[string]int64{"stopped": 1700000500000}
	listener.Stopped = map[string]bool{"stopped": true}
	return subscriberRecords{
		handler: testserver.NewSubscribersHandler(t, database, envoyURL), listener: listener,
		issue: issue, crowded: crowded, unfollowed: unfollowed, document: document.ID,
	}
}

type subscriberRead struct {
	name, method, target, v2Route string
}

func (records subscriberRecords) Reads() []subscriberRead {
	issue := func(version, key string) string { return "/api/" + version + "/issues/" + key + "/subscribers" }
	document := func(version string) string {
		return "/api/" + version + "/artifacts/" + records.document + "/subscribers"
	}
	return []subscriberRead{
		{"GET v1 issue", http.MethodGet, issue("v1", records.issue), ""},
		{"GET v2 issue", http.MethodGet, issue("v2", records.issue), "GET /api/v2/issues/{key}/subscribers"},
		{"GET v1 issue of another stored project", http.MethodGet, issue("v1", subscriberRecordsDiffering), ""},
		{"GET v2 issue of another stored project", http.MethodGet, issue("v2", subscriberRecordsDiffering), "GET /api/v2/issues/{key}/subscribers"},
		{"GET v1 document", http.MethodGet, document("v1"), ""},
		{"GET v2 document", http.MethodGet, document("v2"), "GET /api/v2/artifacts/{id}/subscribers"},
		{"DELETE v2 issue: an exact topic", http.MethodDelete, issue("v2", records.issue) + "/legacy-exact", "DELETE /api/v2/issues/{key}/subscribers/{session_id}"},
		{"DELETE v2 issue: notifications.dispatch.> alone", http.MethodDelete, issue("v2", records.issue) + "/dispatch-wide", "DELETE /api/v2/issues/{key}/subscribers/{session_id}"},
		{"DELETE v2 document: no matching topic", http.MethodDelete, document("v2") + "/other-issue", "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"},
		{"DELETE v2 issue: every issue of the project alone", http.MethodDelete, issue("v2", records.issue) + "/project-wide", "DELETE /api/v2/issues/{key}/subscribers/{session_id}"},
		{"DELETE v2 issue of another stored project", http.MethodDelete, issue("v2", subscriberRecordsDiffering) + "/differing-project", "DELETE /api/v2/issues/{key}/subscribers/{session_id}"},
		{"DELETE v2 document: an exact topic", http.MethodDelete, document("v2") + "/document-exact", "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}"},
	}
}

type subscriberAnswer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

func readSubscribersGolden(t *testing.T) map[string]subscriberAnswer {
	t.Helper()
	raw, err := os.ReadFile(subscribersGolden)
	if err != nil {
		t.Fatalf("read %s (TestTheSubscriberAnswerIsTheSameAsBefore writes it under -update): %v", subscribersGolden, err)
	}
	var golden map[string]subscriberAnswer
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode %s: %v", subscribersGolden, err)
	}
	return golden
}

// The four subscriber lists (v1 and v2, issue and document) and the removals that are refused
// answer, status and body byte for byte, as the routes answered at the base of their move onto the
// listener's filtered reads, over one set of listener records served with the filters on
// (subscriberRecords): a session that follows only every issue of the project is listed by the
// issue routes and by no document route, an issue whose stored project differs from its key's is
// read through its stored project's form, and each removal is requested, refused or not found. A
// requested removal answers 202 with its request's write recipients.
func TestTheSubscriberAnswerIsTheSameAsBefore(t *testing.T) {
	t.Parallel()
	records := newSubscriberRecords(t)
	got := map[string]subscriberAnswer{}
	for _, read := range records.Reads() {
		response := apitest.DispatchRequest(t, records.handler, read.method, read.target, nil, "alice")
		got[read.name] = subscriberAnswer{Status: response.Code, Body: response.Body.String()}
	}
	if *apitest.UpdateFixtures {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(got); err != nil {
			t.Fatalf("encode %s: %v", subscribersGolden, err)
		}
		if err := os.WriteFile(subscribersGolden, encoded.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", subscribersGolden, err)
		}
		return
	}
	golden := readSubscribersGolden(t)
	for _, read := range records.Reads() {
		if want, answer := golden[read.name], got[read.name]; answer != want {
			t.Errorf("%s (%s %s) answers %d %q, want %d %q (%s)",
				read.name, read.method, read.target, answer.Status, answer.Body, want.Status, want.Body, subscribersGolden)
		}
	}
	if len(golden) != len(got) {
		t.Errorf("%s holds %d answers, and the test reads %d", subscribersGolden, len(golden), len(got))
	}
}

func subscriberReadRefusal(t *testing.T, line string) string {
	t.Helper()
	method, target, _ := strings.Cut(line, " ")
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("read the listener's request line %q: %v", line, err)
	}
	query := parsed.Query()
	switch {
	case method != http.MethodGet:
		return ""
	case parsed.Path == "/v1/sessions" && !query.Has("ids"):
		return "a GET /v1/sessions with no ids"
	case parsed.Path == "/v1/interests/" && !query.Has("subject"):
		return "a GET /v1/interests/ with no subject"
	case strings.HasPrefix(parsed.Path, "/v1/interests/") && !query.Has("subject"):
		return "a GET /v1/interests/{id} with no subject"
	}
	return ""
}

func sessionReadSizes(t *testing.T, lines []string) []int {
	t.Helper()
	var sizes []int
	for _, line := range lines {
		target, found := strings.CutPrefix(line, http.MethodGet+" ")
		parsed, err := url.Parse(target)
		if !found || err != nil || parsed.Path != "/v1/sessions" || !parsed.Query().Has("ids") {
			continue
		}
		sizes = append(sizes, len(strings.Split(parsed.Query().Get("ids"), ",")))
	}
	return sizes
}

// Each subscriber route asks the listener for one topic's interests and the sessions they name,
// never for the whole lists: no GET /v1/sessions without ids, no GET /v1/interests/ without subject
// and no GET /v1/interests/{id} without subject, over the four lists and the four removals of
// TestTheSubscriberAnswerIsTheSameAsBefore's records, whose removals answer as that test's golden
// holds. An issue followed by 201 sessions lists all 201, read in two session
// reads of 200 ids and of 1, the listener's bound (listenerwire.MaxSessionQueryIDs), and an issue
// nobody follows lists nobody and makes no session read.
func TestTheSubscriberRouteAsksForOneTopicAndItsSessionsOnly(t *testing.T) {
	t.Parallel()
	records := newSubscriberRecords(t)
	golden := readSubscribersGolden(t)
	read := func(t *testing.T, method, target string) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		before := len(records.listener.RequestLines())
		response := apitest.DispatchRequest(t, records.handler, method, target, nil, "alice")
		lines := records.listener.RequestLines()[before:]
		for _, line := range lines {
			if refusal := subscriberReadRefusal(t, line); refusal != "" {
				t.Errorf("%s %s sent the listener %q, %s", method, target, line, refusal)
			}
		}
		return response, lines
	}

	contract, issueList := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/issues/{key}/subscribers")
	for _, subscribers := range records.Reads() {
		response, _ := read(t, subscribers.method, subscribers.target)
		if subscribers.v2Route != "" {
			contract.HoldStatusOrDefault(t, testserver.TableRoute(t, subscribers.v2Route), response)
		}
		if subscribers.method == http.MethodGet {
			if response.Code != http.StatusOK {
				t.Errorf("%s (%s): status=%d body=%s, want 200", subscribers.name, subscribers.target, response.Code, response.Body.String())
			}
			continue
		}
		want := golden[subscribers.name]
		if answer := (subscriberAnswer{Status: response.Code, Body: response.Body.String()}); answer != want {
			t.Errorf("%s (%s) answers %d %q, want %d %q (%s)",
				subscribers.name, subscribers.target, answer.Status, answer.Body, want.Status, want.Body, subscribersGolden)
		}
		if response.Code == http.StatusAccepted {
			apitest.RequestNamedBy(t, subscribers.name, response)
		} else if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response); refusal.Code == "" || refusal.Error == "" {
			t.Errorf("%s (%s) is refused with %+v, want a code and its words", subscribers.name, subscribers.target, refusal)
		}
	}

	const crowd = listenerwire.MaxSessionQueryIDs + 1
	records.listener.Mu.Lock()
	delete(records.listener.Interests, "project-wide")
	delete(records.listener.Interests, "dispatch-wide")
	for index := range crowd {
		session := fmt.Sprintf("crowd-%03d", index)
		records.listener.Interests[session] = []string{contracts.LegacyDispatchIssueSubject(records.crowded, ">")}
		records.listener.Sessions = append(records.listener.Sessions,
			map[string]any{"session_id": session, "title": session, "state": envoy.StateLive, "last_seen": 1800000000000 + int64(index)})
	}
	records.listener.Mu.Unlock()
	crowded := "/api/v1/issues/" + records.crowded + "/subscribers"
	paged := "/api/v2/issues/" + records.crowded + "/subscribers?limit=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)
	for _, pages := range [][]string{{crowded}, {paged, paged + "&offset=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)}} {
		listed := map[string]bool{}
		rows := 0
		for _, target := range pages {
			response, lines := read(t, http.MethodGet, target)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			}
			if target != crowded {
				contract.Hold(t, issueList, response)
			}
			var answered []conversationkit.SubscriberForTest
			if target == crowded {
				answered = apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response)
			} else if onePage := apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response); onePage.Total != crowd {
				t.Errorf("GET %s answers a total of %d, want %d", target, onePage.Total, crowd)
			} else {
				answered = onePage.Items
			}
			for _, row := range answered {
				listed[row.SessionID] = row.Live
			}
			rows += len(answered)
			if sizes := sessionReadSizes(t, lines); !slices.Equal(sizes, []int{listenerwire.MaxSessionQueryIDs, 1}) {
				t.Errorf("GET %s read the listener's sessions in reads of %v ids, want %d and 1: %q", target, sizes, listenerwire.MaxSessionQueryIDs, lines)
			}
		}
		if rows != crowd || len(listed) != crowd || slices.Contains(slices.Collect(maps.Values(listed)), false) {
			t.Errorf("GET %s lists %d rows of %d sessions, want each of the %d live followers once", strings.Join(pages, " and "), rows, len(listed), crowd)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + records.unfollowed + "/subscribers"
		response, lines := read(t, http.MethodGet, target)
		switch {
		case response.Code != http.StatusOK:
			t.Errorf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		case version == "v1":
			if rows := apitest.DecodeBody[[]conversationkit.SubscriberForTest](t, response); len(rows) != 0 || response.Body.String() != "[]\n" {
				t.Errorf("GET %s answers %q, want []", target, response.Body.String())
			}
		default:
			contract.Hold(t, issueList, response)
			if onePage := apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, response); len(onePage.Items) != 0 || onePage.Total != 0 {
				t.Errorf("GET %s answers %+v, want no item", target, onePage)
			}
		}
		for _, line := range lines {
			if strings.HasPrefix(line, http.MethodGet+" /v1/sessions") {
				t.Errorf("GET %s, which nobody follows, sent the listener %q, want no session read", target, line)
			}
		}
	}
}
