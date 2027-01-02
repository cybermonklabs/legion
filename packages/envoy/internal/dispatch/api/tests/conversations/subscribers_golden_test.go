//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const subscribersGolden = "../../testdata/subscribers-golden.json"

type subscriberRecords struct {
	handler                              http.Handler
	listener                             *envoytest.Envoy
	issue, crowded, unfollowed, document string
}

const subscriberRecordsDiffering = "PREFIX-1"

// subscriberRecordsNow is the present of the server that answers the golden, so that the ages of the records
// stand still.
var subscriberRecordsNow = time.UnixMilli(1800000001000)

var subscriberRecordsSessions = []envoytest.Session{
	envoytest.Live("legacy-exact", "old form").SeenAt(time.UnixMilli(1800000000006)),
	envoytest.Live("project-exact", "project form").SeenAt(time.UnixMilli(1800000000005)),
	envoytest.Live("project-wide", "every issue of the project").SeenAt(time.UnixMilli(1800000000004)),
	envoytest.Live("dispatch-wide", "every event").SeenAt(time.UnixMilli(1800000000003)),
	envoytest.Live("other-issue", "another issue").SeenAt(time.UnixMilli(1800000000002)),
	envoytest.Live("document-exact", "the document").SeenAt(time.UnixMilli(1800000000001)),
	envoytest.Away("unresponsive", "stalled", subscriberRecordsNow.Add(-10*time.Minute)),
	envoytest.Live("differing-project", "stored project").SeenAt(time.UnixMilli(1800000000000)),
	envoytest.Live("idle", "follows nothing").SeenAt(time.UnixMilli(1800000000007)),
}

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
	listener := envoytest.New(t, subscriberRecordsSessions...)
	listener.FollowEach(map[string][]string{
		"legacy-exact":      {legacy},
		"project-exact":     {"notifications.dispatch.issue.TEST." + issue + ".>"},
		"project-wide":      {"notifications.dispatch.issue.TEST.>"},
		"dispatch-wide":     {"notifications.dispatch.>"},
		"other-issue":       {"notifications.dispatch.issue.TEST-9.>", "notifications.agent.other-issue"},
		"document-exact":    {documentTopic},
		"unresponsive":      {legacy, documentTopic},
		"unregistered":      {strings.TrimSuffix(legacy, ".>"), legacy},
		"differing-project": {"notifications.dispatch.issue.REAL." + subscriberRecordsDiffering + ".>"},
	})
	listener.SetFollow("stopped", envoytest.Follow{
		Topics: []string{"notifications.dispatch.issue.TEST." + issue + ".>"}, UpdatedAt: envoytest.FollowedAt, LastSeen: 1700000500000, Stopped: true,
	})
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: database, EnvoyURL: listener.URL, Clock: clocktest.WithNow(clock.Real(), func() time.Time { return subscriberRecordsNow }),
	})
	return subscriberRecords{
		handler: handler, listener: listener,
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
// answer, status and body byte for byte, as the golden holds them, over one set of Envoy's records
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

// Each subscriber route asks Envoy for the follows of a topic and the sessions that they name, and never
// for every session or every role, over the four lists and the four removals of
// TestTheSubscriberAnswerIsTheSameAsBefore's records, whose removals answer as that test's golden
// holds. An issue followed by 201 sessions lists all 201 from one read of their presence, and an issue
// nobody follows lists nobody and reads no session.
func TestTheSubscriberRouteAsksForOneTopicAndItsSessionsOnly(t *testing.T) {
	t.Parallel()
	records := newSubscriberRecords(t)
	golden := readSubscribersGolden(t)
	read := func(t *testing.T, method, target string) (*httptest.ResponseRecorder, []envoytest.Call) {
		t.Helper()
		whole := func() int {
			return records.listener.Calls(envoytest.AskEverySession, "") + records.listener.Calls(envoytest.AskRoles, "")
		}
		before, lists := len(records.listener.Each(envoytest.AskPresent)), whole()
		response := apitest.DispatchRequest(t, records.handler, method, target, nil, "alice")
		if asked := whole() - lists; asked != 0 {
			t.Errorf("%s %s asked Envoy %d times for a whole list, want the sessions of its topic alone", method, target, asked)
		}
		return response, records.listener.Each(envoytest.AskPresent)[before:]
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
		} else if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); refusal.Code == "" || refusal.Error == "" {
			t.Errorf("%s (%s) is refused with %+v, want a code and its words", subscribers.name, subscribers.target, refusal)
		}
	}

	const crowd = listenerwire.MaxSessionQueryIDs + 1
	records.listener.DropFollows("project-wide", "dispatch-wide")
	for index := range crowd {
		session := fmt.Sprintf("crowd-%03d", index)
		records.listener.Follow(session, contracts.LegacyDispatchIssueSubject(records.crowded, ">"))
		records.listener.Set(envoytest.Live(session, session).SeenAt(time.UnixMilli(1800000000000 + int64(index))))
	}
	crowded := "/api/v1/issues/" + records.crowded + "/subscribers"
	paged := "/api/v2/issues/" + records.crowded + "/subscribers?limit=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)
	for _, pages := range [][]string{{crowded}, {paged, paged + "&offset=" + strconv.Itoa(listenerwire.MaxSessionQueryIDs)}} {
		listed := map[string]bool{}
		rows := 0
		for _, target := range pages {
			response, sessions := read(t, http.MethodGet, target)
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
			if len(sessions) != 1 || len(sessions[0].Sessions) != crowd {
				t.Errorf("GET %s read the sessions of Envoy in %v, want one read of the %d followers", target, sessions, crowd)
			}
		}
		if rows != crowd || len(listed) != crowd || slices.Contains(slices.Collect(maps.Values(listed)), false) {
			t.Errorf("GET %s lists %d rows of %d sessions, want each of the %d live followers once", strings.Join(pages, " and "), rows, len(listed), crowd)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + records.unfollowed + "/subscribers"
		response, sessions := read(t, http.MethodGet, target)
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
		if len(sessions) != 0 {
			t.Errorf("GET %s, which nobody follows, asked Envoy %v, want no session read", target, sessions)
		}
	}
}
