//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const otherReceiver = "session:the-other-agent"

// deliver adds to the list a comment that went to two agents. Its first attempt to the first agent has an event; the second one to it
// and the one to the other agent have none, so no record says what had become of them at a past time.
func (f *listedComments) deliver(t *testing.T) (id string, receivers []string) {
	t.Helper()
	first := "session:" + apitest.AsOfListenerSession
	id = f.write(t, "the delivered one", "ben", map[string]any{"body": "Look here.", "mentions": []map[string]any{{"target": first}}, "delivery": "btw"})
	testserver.AwaitBackgroundWrites(t, f.rig.Served)
	written, err := f.rig.Database.Pool.Exec(t.Context(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		select sent.comment_id, other.target, other.attempt, 'btw', substr(other.target, 9), 'sent', sent.created_at
		from comment_deliveries sent cross join (values ($2, 2), ($3, 1)) other(target, attempt)
		where sent.comment_id = $1 and sent.target = $2`, id, first, otherReceiver)
	if err != nil || written.RowsAffected() != 2 {
		t.Fatalf("write two attempts with no event: %d, %v", written.RowsAffected(), err)
	}
	receivers = []string{first, otherReceiver}
	slices.Sort(receivers)
	return id, receivers
}

// TestTheCommentListGivesDeliveriesOnlyToWhoAsksForThem: a row has no member deliveries unless the query includes them, and then each
// row has one, with an entry for each receiver and its attempts in their order.
func TestTheCommentListGivesDeliveriesOnlyToWhoAsksForThem(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	delivered, receivers := f.deliver(t)
	plain, whole := f.page(t, f.address("")).Items, f.page(t, f.address("&include=deliveries")).Items
	if len(plain) != 8 || len(whole) != len(plain) {
		t.Fatalf("the list has %d comments, and %d with their deliveries, want 8 of both", len(plain), len(whole))
	}
	for index, item := range whole {
		if _, given := plain[index]["deliveries"]; given {
			t.Errorf("%q has deliveries that nobody asked for: %v", f.names[fmt.Sprint(item["id"])], plain[index])
		}
		deliveries, _ := item["deliveries"].([]any)
		delete(item, "deliveries")
		if deliveries == nil || !reflect.DeepEqual(item, plain[index]) {
			t.Errorf("with its deliveries %v the row is %v, want a list of them and the row without them, %v", deliveries, item, plain[index])
		}
		got := []string{}
		for _, delivery := range deliveries {
			to := delivery.(map[string]any)
			for _, attempt := range to["attempts"].([]any) {
				got = append(got, fmt.Sprint(to["id"], " ", to["target"], " ", attempt.(map[string]any)["attempt"]))
			}
		}
		want := []string{}
		if item["id"] == delivered {
			for _, receiver := range receivers {
				want = append(want, delivered+":"+receiver+" "+receiver+" 1")
				if receiver != otherReceiver {
					want = append(want, delivered+":"+receiver+" "+receiver+" 2")
				}
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q went to %q, want %q", f.names[fmt.Sprint(item["id"])], got, want)
		}
	}
}

type pastReading func(target string) apitest.AsOfAnswer

// pastReadings are the ways to read at cut: each kind of caller with as_of, a token that carries the cut, and a person who wants the
// trees of the texts.
func (f *listedComments) pastReadings(t *testing.T, cut asof.Cut) map[string]pastReading {
	t.Helper()
	readings := map[string]pastReading{}
	for _, caller := range f.rig.Callers(t) {
		readings[caller.Name] = func(target string) apitest.AsOfAnswer {
			return f.rig.Read(t, caller, testserver.WithAsOf(t, target, cut), false)
		}
	}
	token := f.rig.CutCaller(t, cut)
	readings[token.Name] = func(target string) apitest.AsOfAnswer { return f.rig.Read(t, token, target, false) }
	readings["a person who wants the trees"] = func(target string) apitest.AsOfAnswer {
		request := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "ana")
		request.Header.Set("Dispatch-Trees", "1")
		response := f.rig.Serve(request)
		return apitest.AsOfAnswer{Status: response.Code, Header: response.Header().Clone(), Body: response.Body.Bytes()}
	}
	return readings
}

func absentMembers(answer apitest.AsOfAnswer) []string {
	members := []string{}
	for member := range strings.SplitSeq(strings.Join(answer.Header.Values(contracts.DispatchAsOfAbsentHeader), ","), ",") {
		if member = strings.TrimSpace(member); member != "" {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

func decodedPast(t *testing.T, answer apitest.AsOfAnswer) map[string]any {
	t.Helper()
	value, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil {
		t.Fatalf("decode %s: %v", apitest.AbbreviateAnswer(answer.Body), err)
	}
	return value.(map[string]any)
}

// pastRow is the comment of GET /api/v1/comments/{id} at a past time in the form of a row, and the members that its header names absent as
// the list's header names them. Each attempt stands below its receiver there.
func pastRow(comment map[string]any, absent []string) (row map[string]any, left []string) {
	row = map[string]any{"deliveries": []any{}}
	for _, name := range []string{"id", "issue_key", "artifact_id", "author", "body", "body_tree", "anchor", "reply_to", "answers", "ask_id", "turn", "resolved_by",
		"resolved_at", "created_at", "edited_at", "deleted_at", "deleted_by", "suggestion", "reply_block", "question_document"} {
		if value, given := comment[name]; given {
			row[name] = value
		}
	}
	row["state"] = nil
	if comment["reply_to"] == nil && comment["ask_id"] == nil {
		row["state"] = map[bool]string{false: "open", true: "resolved"}[comment["resolved"] == true]
	}
	mentions := []any{}
	for _, mention := range comment["mentions"].([]any) {
		from := mention.(map[string]any)
		mentions = append(mentions, map[string]any{"target": from["target"], "delivery": from["delivery"], "agent": from["session_id"]})
	}
	row["mentions"] = mentions
	for _, sent := range comment["deliveries"].([]any) {
		attempt := map[string]any{}
		for name, value := range sent.(map[string]any) {
			attempt[name] = value
		}
		target := attempt["target"]
		delete(attempt, "target")
		delete(attempt, "comment_id")
		if agent, given := attempt["session_id"]; given {
			attempt["agent"] = agent
			delete(attempt, "session_id")
		}
		deliveries := row["deliveries"].([]any)
		at := slices.IndexFunc(deliveries, func(one any) bool { return one.(map[string]any)["target"] == target })
		if at < 0 {
			at = len(deliveries)
			deliveries = append(deliveries, map[string]any{"id": fmt.Sprint(comment["id"], ":", target), "target": target, "attempts": []any{}})
		}
		to := deliveries[at].(map[string]any)
		to["attempts"] = append(to["attempts"].([]any), attempt)
		row["deliveries"] = deliveries
	}
	left = []string{"/items/*/words_revision"}
	for _, member := range absent {
		name, own := strings.CutPrefix(member, "/comment/")
		if !own || strings.HasPrefix(name, "anchor_") {
			continue
		}
		if member, attempt := strings.CutPrefix(name, "deliveries/*/"); attempt {
			name = "deliveries/*/attempts/*/" + map[bool]string{false: member, true: "agent"}[member == "session_id"]
		}
		left = append(left, "/items/*/"+name)
	}
	return row, left
}

// TestTheCommentListAtAPastTimeGivesEachCommentAsItsOwnReadDoes changes the comments of an issue after a time and reads the list at it,
// as each kind of caller. Each row is the comment that GET /api/v1/comments/{id} gives that caller at that time, and the list names absent
// what these reads name. Its pages keep the time.
func TestTheCommentListAtAPastTimeGivesEachCommentAsItsOwnReadDoes(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.deliver(t)
	f.write(t, "on the text too", "ben", map[string]any{"body": "And why paint?", "anchor": map[string]any{"artifact": f.document, "quote": "Paint"}})
	then := []string{
		"on the text", "an agent's", "an agent's reply", "under the question", "the reply", "the edited one", "the deleted one", "the delivered one", "on the text too",
	}
	f.rig.Settle(t)
	cut := f.rig.Cut(t)
	apitest.AwaitDatabasePast(t, f.rig.Database, cut.Time())

	comment := func(name string) string { return "/api/v2/comments/" + f.ids[name] }
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodPatch, comment("on the text"), map[string]any{"body": "Why not blue?"}, "ana")
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodPatch, comment("the edited one"), map[string]any{"body": "Which shade?"}, "ana")
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodPut, comment("an agent's")+"/state", map[string]any{"state": "resolved"}, "ana")
	apitest.AsOfWrite(t, f.rig.Handler, http.MethodDelete, comment("the reply"), nil, "ben")
	f.write(t, "a later reply", "ana", map[string]any{"body": "It was not.", "reply_to": f.ids["on the text"]})
	f.write(t, "a later one", "ben", map[string]any{"body": "Done."})
	later := apitest.AsOfIssue(t, f.rig.Handler, map[string]any{"project": "RLST", "title": "An issue made later"}).Key
	f.rig.Settle(t)

	readings := f.pastReadings(t, cut)
	for how, read := range readings {
		answer := read(f.address("&include=deliveries"))
		if answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Errorf("%s: the list answers %d as of %q, want 200 as of %s: %s", how, answer.Status, answer.Header.Get(contracts.DispatchAsOfHeader), cut, apitest.AbbreviateAnswer(answer.Body))
			continue
		}
		want, left := []any{}, []string{}
		for _, name := range then {
			one := read("/api/v1/comments/" + f.ids[name])
			row, absent := pastRow(decodedPast(t, one)["comment"].(map[string]any), absentMembers(one))
			want, left = append(want, row), append(left, absent...)
		}
		slices.Sort(left)
		left = slices.Compact(left)
		list := decodedPast(t, answer)
		items := list["items"].([]any)
		if fmt.Sprint(list["total"]) != strconv.Itoa(len(want)) || list["next"] != nil || len(items) != len(want) {
			t.Errorf("%s: the list has %d rows, %v in all and the next %v, want %d and no next", how, len(items), list["total"], list["next"], len(want))
			continue
		}
		for index, item := range items {
			if !reflect.DeepEqual(item, want[index]) {
				t.Errorf("%s: a row is\n%v\nwant what its own read gives\n%v", how, item, want[index])
			}
		}
		if got := absentMembers(answer); !slices.Equal(got, left) {
			t.Errorf("%s: the list names %q absent, want %q", how, got, left)
		}

		ids := func(items []any) (ids []string) {
			for _, item := range items {
				ids = append(ids, fmt.Sprint(item.(map[string]any)["id"]))
			}
			return ids
		}
		paged := []string{}
		for address, pages := f.address("&limit=4"), 0; address != ""; pages++ {
			page := decodedPast(t, read(address))
			if fmt.Sprint(page["total"]) != strconv.Itoa(len(want)) || pages > len(want) {
				t.Fatalf("%s: page %d counts %v comments, want %d", how, pages+1, page["total"], len(want))
			}
			paged = append(paged, ids(page["items"].([]any))...)
			address, _ = page["next"].(string)
		}
		if !slices.Equal(paged, ids(items)) {
			t.Errorf("%s: the pages have %q, want %q", how, paged, ids(items))
		}
		if missing := read("/api/v2/comments?issue=" + later); missing.Status != http.StatusNotFound {
			t.Errorf("%s: the list of an issue made later answers %d, want 404", how, missing.Status)
		}
	}

	first := apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, testserver.WithAsOf(t, f.address("&limit=4"), cut), nil, "ana")
	next, err := url.Parse(*apitest.DecodeBody[listedPage](t, first).Next)
	if err != nil {
		t.Fatal(err)
	}
	if kept := next.Query().Get("as_of"); kept != cut.String() {
		t.Errorf("the next page is of %q, want the time of the first, %s", kept, cut)
	}
	now := next.Query()
	now.Del("as_of")
	apitest.RequireRefused(t, apitest.DispatchRequest(t, f.rig.Handler, http.MethodGet, next.Path+"?"+now.Encode(), nil, "ana"), http.StatusBadRequest, "PAGE_TOKEN_FILTERS")
}

// TestAPastListIsForWhoMayReadTheIssueNow makes the project private after a time at which everybody could read it: the list at that
// time is refused to whoever may not read the issue now, as the older address refuses it.
func TestAPastListIsForWhoMayReadTheIssueNow(t *testing.T) {
	t.Parallel()
	f := newListedComments(t)
	f.rig.Settle(t)
	cut := f.rig.Cut(t)
	apitest.AwaitDatabasePast(t, f.rig.Database, cut.Time())
	readings := f.pastReadings(t, cut)
	older := "/api/v1/issues/" + f.issue + "/comments"
	for how, read := range readings {
		if answer := read(f.address("")); answer.Status != http.StatusOK {
			t.Errorf("%s: while the project is public the list answers %d, want 200", how, answer.Status)
		}
	}
	testserver.MakeProjectPrivateFor(t, f.rig.Database, f.rig.Deps, "RLST", "ana")
	answered := map[int]int{}
	for how, read := range readings {
		answer, before := read(f.address("")), read(older)
		answered[answer.Status]++
		if answer.Status != before.Status || answer.Status != http.StatusOK && strings.Contains(string(answer.Body), "green") {
			t.Errorf("%s: the list answers %d %s, and the older address %d", how, answer.Status, apitest.AbbreviateAnswer(answer.Body), before.Status)
		}
	}
	if answered[http.StatusOK] == 0 || answered[http.StatusNotFound] == 0 {
		t.Errorf("the callers were answered %v, want the comments for one or more and 404 for one or more", answered)
	}
}
