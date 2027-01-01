//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const pastAnswers = "/agents/" + apitest.AsOfListenerSession + "/answers"

type pastAnswersRead struct {
	body   map[string]any
	items  []any
	absent []string
}

func readPastAnswers(t *testing.T, rig *testserver.AsOfRig, caller apitest.AsOfReader, target string, cut asof.Cut) pastAnswersRead {
	t.Helper()
	answer := rig.Read(t, caller, target, false)
	decoded, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil || answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("%s: GET %s answered %d as of %q (%v), want 200 as of the cut %s: %s", caller.Name, target, answer.Status,
			answer.Header.Get(contracts.DispatchAsOfHeader), err, cut, apitest.AbbreviateAnswer(answer.Body))
	}
	read := pastAnswersRead{absent: apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))}
	read.body, _ = decoded.(map[string]any)
	read.items, _ = read.body["items"].([]any)
	return read
}

func TestTheV2AnswersAtACutAreTheV1AnswersAtIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	for _, body := range []string{"The second message to the session.", "The third message to the session, before the cut."} {
		sent := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.Parent+"/messages",
			map[string]any{"body": body, "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"}, "alice"))
		testserver.SettledMessageDelivery(t, rig.Database, sent.ID, 1)
	}
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time().Add(time.Second))
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)

	callers := rig.Callers(t)
	for name, query := range map[string]url.Values{"whole": {}, "cut at max_chars": {"max_chars": {"60"}}} {
		same := func(caller apitest.AsOfReader, query url.Values) int {
			old, whole := readPastAnswers(t, rig, caller, "/api/v1"+pastAnswers+"?"+query.Encode(), cut), readPastAnswers(t, rig, caller, "/api/v2"+pastAnswers+"?"+query.Encode(), cut)
			if !reflect.DeepEqual(whole.items, old.items) || !slices.Equal(whole.absent, old.absent) {
				difference, _ := apitest.FirstDifference("", any(old.items), any(whole.items))
				t.Errorf("%s, %s: /api/v2 answers %d items without %v, want the %d of /api/v1 without %v: %s", name, caller.Name, len(whole.items), whole.absent, len(old.items), old.absent, difference)
			}
			for member, renamed := range map[string]string{"total": "total", "session_id": "session_id", "since": "from"} {
				if !reflect.DeepEqual(whole.body[renamed], old.body[member]) {
					t.Errorf("%s, %s: /api/v2 answers %s %v, want the %s of /api/v1, %v", name, caller.Name, renamed, whole.body[renamed], member, old.body[member])
				}
			}
			for offset := range whole.items {
				query.Set("limit", "1")
				query.Set("offset", strconv.Itoa(offset))
				page := readPastAnswers(t, rig, caller, "/api/v2"+pastAnswers+"?"+query.Encode(), cut)
				if !reflect.DeepEqual(page.items, whole.items[offset:offset+1]) || !reflect.DeepEqual(page.body["total"], whole.body["total"]) {
					t.Errorf("%s, %s: the page of one from %d holds %v of %v, want the item there of the whole read", name, caller.Name, offset, page.items, page.body["total"])
				}
			}
			return len(whole.items)
		}
		held := same(rig.CutCaller(t, cut), query)
		for _, caller := range callers {
			named := url.Values{"as_of": {cut.String()}}
			if limit := query.Get("max_chars"); limit != "" {
				named.Set("max_chars", limit)
			}
			held = max(held, same(caller, named))
		}
		if held < 2 {
			t.Errorf("%s: the answers hold %d items at the cut, want two or more", name, held)
		}
	}
	for name, named := range map[string]struct {
		asOf    string
		refused bool
	}{
		"a time in the future":            {cut.Time().Add(24 * time.Hour).Format(time.RFC3339), true},
		"no time":                         {apitest.MalformedAsOf, true},
		"a time with no offset":           {"2026-12-31T00:00:00", true},
		"a time before the history began": {"2001-01-01T00:00:00Z", false},
		"an empty time":                   {"", false},
	} {
		query := "?as_of=" + url.QueryEscape(named.asOf)
		old, answer := rig.Read(t, callers[1], "/api/v1"+pastAnswers+query, false), rig.Read(t, callers[1], "/api/v2"+pastAnswers+query, false)
		var was, is apitest.RefusalAnswer
		_, _ = json.Unmarshal(old.Body, &was), json.Unmarshal(answer.Body, &is)
		if answer.Status != old.Status || is.Code != was.Code || named.refused != (is.Code == contracts.DispatchInvalidAsOf) {
			t.Errorf("as of %s /api/v2 answers %d %s, want the %d %s of /api/v1, refused: %t", name, answer.Status, apitest.AbbreviateAnswer(answer.Body),
				old.Status, apitest.AbbreviateAnswer(old.Body), named.refused)
		}
	}
}

func TestTheV2AnswersAtACutAreTheSameAfterALaterMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	fromTheCut := func(distance time.Duration) string {
		return "/api/v2" + pastAnswers + "?from=" + url.QueryEscape(cut.Time().Add(distance).UTC().Format(time.RFC3339Nano))
	}
	targets := map[string]int{"/api/v2" + pastAnswers: http.StatusOK, fromTheCut(time.Hour): http.StatusOK, fromTheCut(-8 * 24 * time.Hour): http.StatusBadRequest}
	first := map[string]apitest.AsOfAnswer{}
	for target, status := range targets {
		first[target] = apitest.DocumentRead(t, rig.Handler, testserver.WithAsOf(t, target, cut))
		if first[target].Status != status {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want %d", target, first[target].Status, first[target].Body, status)
		}
	}
	sent := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.Parent+"/messages",
		map[string]any{"body": "Sent after the first reads.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"}, "alice"))
	testserver.SettledMessageDelivery(t, rig.Database, sent.ID, 1)
	rig.Settle(t)
	for target := range targets {
		if again := apitest.DocumentRead(t, rig.Handler, testserver.WithAsOf(t, target, cut)); !reflect.DeepEqual(again, first[target]) {
			t.Errorf("GET %s as of the cut changed with a later message: first %+v, again %+v", target, first[target], again)
		}
	}
}

func TestTheV2AnswersWindowCountsFromTheServersClock(t *testing.T) {
	t.Parallel()
	ahead := 100 * time.Hour
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(ahead) }),
	})
	read := apitest.DocumentRead(t, handler, "/api/v2"+pastAnswers)
	var answer struct {
		From time.Time `json:"from"`
	}
	if err := json.Unmarshal(read.Body, &answer); err != nil || read.Status != http.StatusOK {
		t.Fatalf("the answers: status=%d body=%s (%v)", read.Status, read.Body, err)
	}
	if want := time.Now().Add(ahead - conversations.SessionAnswersWindowForTest); answer.From.Sub(want).Abs() > time.Hour {
		t.Errorf("from is %s, want 72 hours before the server's clock, about %s", answer.From, want)
	}
}
