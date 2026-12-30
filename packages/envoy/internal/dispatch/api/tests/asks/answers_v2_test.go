//go:build testhooks

package asks_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func personOrNone(person *string) string {
	if person == nil {
		return "nobody (null or absent)"
	}
	return *person
}

func v2AnswersRead(t *testing.T, handler http.Handler, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers on /api/v2%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return response
}

func v2AnswerPage(t *testing.T, response *httptest.ResponseRecorder) ([]map[string]json.RawMessage, int) {
	t.Helper()
	var read struct {
		Items []map[string]json.RawMessage `json:"items"`
		Total int                          `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode a read of /api/v2's answers: %v", err)
	}
	return read.Items, read.Total
}

func itemMember[T any](t *testing.T, item map[string]json.RawMessage, name string) T {
	t.Helper()
	raw, present := item[name]
	if !present {
		t.Fatalf("an item of /api/v2's answers read has no %s: %v", name, item)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s of an item of /api/v2's answers read: %v", name, err)
	}
	return value
}

func sameDoneToken(left, right *doneToken) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Session == right.Session && left.TokenName == right.TokenName &&
		(left.Scopes == nil) == (right.Scopes == nil) && slices.Equal(left.Scopes, right.Scopes)
}

type v2Change struct {
	AnswerEventID int64       `json:"answer_event_id"`
	At            time.Time   `json:"at"`
	By            model.Actor `json:"by"`
}

type v2Agreement struct {
	AgreedAt     time.Time  `json:"agreed_at"`
	Change       *v2Change  `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

// A read of /api/v2's answers reads its page and the caller's marks on it in one snapshot: a mark
// alice commits after the page read and before the marks read is not on that read's page, and is
// on the next read's.
func TestTheAnswersReadOnAPIV2ReadsItsPageAndItsMarksInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(" as waiting_on_person")
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := apitest.CreateInteractionIssue(t, writer, "SNAP", "The answers read's snapshot", "A spec")
	ask := testserver.OpenAskAs(t, writer, issue.Key, "session-asking", "Read in one snapshot?")
	browserAnswer(t, writer, ask, "alice", "Yes", nil)
	event := apitest.AnswerEventIDsOf(t, database, ask)[0]
	commits.Arm(func() { agreeWith(t, writer, "alice", ask, event, true) })
	items, _ := v2AnswerPage(t, v2AnswersRead(t, reader, "alice", ""))
	if !commits.Fired() {
		t.Fatal("UNKNOWN: no mark was committed between the page read and the marks read, so the read was not put to the test")
	}
	if len(items) != 1 {
		t.Fatalf("UNKNOWN: alice's page holds %d items, want her one answer: %v", len(items), items)
	}
	if got := itemMember[*v2Agreement](t, items[0], "agreement"); got != nil {
		t.Fatalf("the read whose page was read before alice marked answer event %d carries her mark %+v: "+
			"its page and its marks are not one snapshot", event, *got)
	}
	items, _ = v2AnswerPage(t, v2AnswersRead(t, reader, "alice", ""))
	if len(items) != 1 || itemMember[*v2Agreement](t, items[0], "agreement") == nil {
		t.Fatalf("UNKNOWN: the next read carries no mark on answer event %d either, so the mark never landed: %v", event, items)
	}
}
