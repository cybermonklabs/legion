//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type eventListOwner struct {
	old, parameter, id string
	events             []listedEvent
}

func (owner eventListOwner) address(query url.Values) string {
	sent := url.Values{owner.parameter: {owner.id}}
	for key, values := range query {
		sent[key] = values
	}
	return "/api/v2/events?" + sent.Encode()
}

type listedEvent struct{ id, seq int64 }

type eventListAnswer struct {
	Items []json.RawMessage `json:"items"`
	Total *int              `json:"total"`
	Next  *string           `json:"next"`
	Limit int               `json:"limit"`
	Code  string            `json:"code"`
	Error string            `json:"error"`
}

func issueEventOwner(t *testing.T, f *routedrives.SightFixture, key string) eventListOwner {
	t.Helper()
	return eventListOwner{old: "/api/v2/issues/" + key + "/events", parameter: "issue", id: key, events: listedEventsOf(t, f, "issue_key = $1", key)}
}

func documentEventOwner(t *testing.T, f *routedrives.SightFixture, id string) eventListOwner {
	t.Helper()
	return eventListOwner{old: "/api/v2/artifacts/" + id + "/events", parameter: "artifact", id: id, events: listedEventsOf(t, f, "artifact_id = $1", id)}
}

func listedEventsOf(t *testing.T, f *routedrives.SightFixture, condition string, owner string) []listedEvent {
	t.Helper()
	rows, err := f.Rig.Database.Pool.Query(t.Context(), `select id, seq from events where `+condition+` order by seq`, owner)
	if err != nil {
		t.Fatalf("read the events of %s: %v", owner, err)
	}
	defer rows.Close()
	var events []listedEvent
	for rows.Next() {
		var event listedEvent
		if err := rows.Scan(&event.id, &event.seq); err != nil {
			t.Fatalf("read the events of %s: %v", owner, err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events of %s: %v", owner, err)
	}
	return events
}

func readEventAddress(t *testing.T, f *routedrives.SightFixture, path string, reader eventReader, trees bool) (*httptest.ResponseRecorder, eventListAnswer) {
	t.Helper()
	request := reader.request(path)
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response, apitest.DecodeBody[eventListAnswer](t, response)
}

func readingToken(jkt string) ciphertoken.Introspection {
	answer := apitest.LiveNamedToken(jkt)
	answer.ProjectScope, answer.Scope = cipheroauth.ProjectScopeReadNamed, cipheroauth.ScopeRead
	return answer
}

func itemTexts(items []json.RawMessage) []string {
	texts := make([]string, len(items))
	for index, item := range items {
		texts[index] = string(item)
	}
	return texts
}

func sameEventItems(t *testing.T, what string, got, want []json.RawMessage) {
	t.Helper()
	if one, other := itemTexts(got), itemTexts(want); !slices.Equal(one, other) {
		t.Errorf("%s answers %d events\n%s\nwant %d\n%s", what, len(one), strings.Join(one, "\n"), len(other), strings.Join(other, "\n"))
	}
}

// TestTheEventsOfAnOwnerAreTheSameAtBothAddresses asks GET /api/v2/events the questions that the list
// of one issue and that of one document take, each as both addresses spell it, and gets the same
// events in the same order, whoever asks, in one page and page by page over next to the end. The
// reader who may not see the owner gets the same refusal at both.
func TestTheEventsOfAnOwnerAreTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	rows := namingEventsOf(t, f)
	for index := range 9 {
		rows = append(rows, namingEvent{plantedEvent: plantedEvent{name: fmt.Sprintf("rename %d of the document", index), document: f.Seen.Document,
			kind: []string{"artifact.renamed", "artifact.version", "comment.created"}[index%3], payload: map[string]any{"id": uuid.NewString(), "place": index}}})
	}
	plantNamingRows(t, f, rows)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events of the document", `update artifacts set last_seq = 2000 where id = $1`, f.Seen.Document)

	readers := []eventReader{
		personReader(t, apitest.SightControl), personReader(t, apitest.SightOutsider), personReader(t, apitest.SightRestricted),
		agentReader(t, f, f.Seen.Key), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key), tokenReader(t, f, readingToken, f.Seen.Key),
	}
	text := func(value int64) []string { return []string{strconv.FormatInt(value, 10)} }
	for _, owner := range []eventListOwner{issueEventOwner(t, f, f.Seen.Issue), documentEventOwner(t, f, f.Seen.Document)} {
		if len(owner.events) < 8 {
			t.Fatalf("%s holds %d events, too few to page", owner.old, len(owner.events))
		}
		low, high, middle := owner.events[1], owner.events[len(owner.events)-2], owner.events[len(owner.events)/2]
		for _, question := range []struct {
			name     string
			old, new url.Values
			trees    bool
		}{
			{name: "every event"},
			{name: "every event with its trees", trees: true},
			{name: "the events above an event", old: url.Values{"after": text(low.seq)}, new: url.Values{"after": text(low.id)}},
			{name: "the events above a seq", old: url.Values{"after": text(low.seq)}, new: url.Values{"after_seq": text(low.seq)}},
			{name: "the events below an event", old: url.Values{"before": text(high.seq)}, new: url.Values{"before": text(high.id)}},
			{name: "a window", old: url.Values{"after": text(low.seq), "before": text(high.seq)}, new: url.Values{"after": text(low.id), "before": text(high.id)}},
			{name: "a window above a seq", old: url.Values{"after": text(low.seq), "before": text(high.seq)}, new: url.Values{"after_seq": text(low.seq), "before": text(high.id)}},
			{name: "newest first", old: url.Values{"sort": {"-seq"}}, new: url.Values{"sort": {"-id"}}},
			{name: "newest first above an event", old: url.Values{"sort": {"-seq"}, "after": text(low.seq)}, new: url.Values{"sort": {"-id"}, "after": text(low.id)}},
			{name: "newest first above a seq", old: url.Values{"sort": {"-seq"}, "after": text(low.seq)}, new: url.Values{"sort": {"-id"}, "after_seq": text(low.seq)}},
			{name: "oldest first below an event", old: url.Values{"sort": {"seq"}, "before": text(high.seq)}, new: url.Values{"sort": {"id"}, "before": text(high.id)}},
			{name: "four events by their ids", old: url.Values{"ids": {fmt.Sprintf("%d,%d,%d,%d", high.id, low.id, middle.id, owner.events[0].id)}},
				new: url.Values{"ids": {fmt.Sprintf("%d,%d,%d,%d", high.id, low.id, middle.id, owner.events[0].id)}}},
			{name: "without two types", old: url.Values{"exclude_types": {"comment.created,issue.updated"}}, new: url.Values{"exclude_types": {"comment.created,issue.updated"}}},
			{name: "the events above the last one", old: url.Values{"after": {"2000"}}, new: url.Values{"after_seq": {"2000"}}},
			{name: "the events below the first place", old: url.Values{"before": {"0"}}, new: url.Values{"before": {"0"}}},
		} {
			for _, reader := range readers {
				old := owner.old + "?" + question.old.Encode()
				response, want := readEventAddress(t, f, old, reader, question.trees)
				apitest.RequireTaken(t, old+" as "+reader.name, response, http.StatusOK)
				cached := response.Header().Get("Cache-Control")

				address := owner.address(question.new)
				what := question.name + ": " + address + " as " + reader.name
				response, got := readEventAddress(t, f, address, reader, question.trees)
				apitest.RequireTaken(t, what, response, http.StatusOK)
				sameEventItems(t, what, got.Items, want.Items)
				if got.Total != nil || got.Next != nil || got.Limit != want.Limit || response.Header().Get("Cache-Control") != cached {
					t.Errorf("%s answers total %v, next %v, limit %d and Cache-Control %q, want no total, no next, %d and %q",
						what, got.Total, got.Next, got.Limit, response.Header().Get("Cache-Control"), want.Limit, cached)
				}

				limit := max(1, (len(want.Items)+2)/3)
				paged := url.Values{"limit": {strconv.Itoa(limit)}}
				for key, values := range question.new {
					paged[key] = values
				}
				var walked []json.RawMessage
				pages, next := 0, owner.address(paged)
				for next != "" && pages <= len(want.Items) {
					response, page := readEventAddress(t, f, next, reader, question.trees)
					apitest.RequireTaken(t, next+" as "+reader.name, response, http.StatusOK)
					walked, next = append(walked, page.Items...), ""
					pages++
					if page.Next != nil {
						if next = *page.Next; !strings.HasPrefix(next, "/api/v2/events?") || len(page.Items) != limit {
							t.Fatalf("%s: page %d holds %d events and names %q as the next", what, pages, len(page.Items), next)
						}
					}
				}
				sameEventItems(t, what+", page by page", walked, want.Items)
				if most := max(1, (len(want.Items)+limit-1)/limit); pages != most {
					t.Errorf("%s: %d events took %d pages of %d, want %d", what, len(want.Items), pages, limit, most)
				}
			}
		}
	}

	stranger := personReader(t, apitest.SightOutsider)
	for _, owner := range []eventListOwner{issueEventOwner(t, f, f.Hidden.Issue), documentEventOwner(t, f, f.Hidden.Document)} {
		member, held := readEventAddress(t, f, owner.address(nil), readers[0], false)
		apitest.RequireTaken(t, owner.address(nil)+" as the member", member, http.StatusOK)
		_, want := readEventAddress(t, f, owner.old, readers[0], false)
		if len(held.Items) == 0 {
			t.Errorf("%s holds no event for the member, so its refusal shows nothing", owner.address(nil))
		}
		sameEventItems(t, owner.address(nil)+" as the member", held.Items, want.Items)
		for _, reader := range append(slices.Clone(readers[1:]), stranger) {
			response, refused := readEventAddress(t, f, owner.address(nil), reader, false)
			old, before := readEventAddress(t, f, owner.old, reader, false)
			if old.Code < http.StatusBadRequest || response.Code != old.Code || refused.Code != before.Code || refused.Error != before.Error {
				t.Errorf("%s as %s answers %d %s %q, and %s %d %s %q, want the same refusal",
					owner.address(nil), reader.name, response.Code, refused.Code, refused.Error, owner.old, old.Code, before.Code, before.Error)
			}
		}
	}
}

// TestTheEventListOfAnOwnerKeepsTheTypesThatItNames holds types to the events whose type the reader is
// shown, alone, beside exclude_types and page by page, and the whole log refuses it.
func TestTheEventListOfAnOwnerKeepsTheTypesThatItNames(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	plantNamingEvents(t, f)
	owner, reader := issueEventOwner(t, f, f.Seen.Issue), personReader(t, apitest.SightControl)
	kindOf := func(item json.RawMessage) string {
		var event struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(item, &event); err != nil {
			t.Fatal(err)
		}
		return event.Type
	}
	_, whole := readEventAddress(t, f, owner.address(nil), reader, false)
	const created, answered = "comment.created", "message.answered"
	for _, row := range []struct {
		query url.Values
		kept  []string
	}{
		{url.Values{"types": {created}}, []string{created}},
		{url.Values{"types": {created + "," + answered}}, []string{created, answered}},
		{url.Values{"types": {created + "," + answered}, "exclude_types": {answered}}, []string{created}},
		{url.Values{"types": {created + "," + answered}, "limit": {"1"}}, []string{created, answered}},
	} {
		want := slices.DeleteFunc(slices.Clone(whole.Items), func(item json.RawMessage) bool { return !slices.Contains(row.kept, kindOf(item)) })
		if len(want) == 0 || len(want) == len(whole.Items) {
			t.Fatalf("%d of %d events are of the types %v, so the row shows nothing", len(want), len(whole.Items), row.kept)
		}
		var got []json.RawMessage
		for next, pages := owner.address(row.query), 0; next != "" && pages <= len(whole.Items); pages++ {
			response, page := readEventAddress(t, f, next, reader, false)
			apitest.RequireTaken(t, next, response, http.StatusOK)
			got, next = append(got, page.Items...), ""
			if page.Next != nil {
				next = *page.Next
			}
		}
		sameEventItems(t, owner.address(row.query), got, want)
	}
	for _, key := range []string{"types", "exclude_types", "after_seq"} {
		response, refused := readEventAddress(t, f, "/api/v2/events?"+key+"=1", reader, false)
		if response.Code != http.StatusBadRequest || refused.Code != "INVALID_INPUT" || !strings.Contains(refused.Error, key+" is taken only with issue or artifact") {
			t.Errorf("the whole log asked with %s answers %d %s %q, want 400 INVALID_INPUT that names it", key, response.Code, refused.Code, refused.Error)
		}
	}
	response, refused := readEventAddress(t, f, "/api/v2/events", personReader(t, apitest.SightRestricted), false)
	if response.Code != http.StatusForbidden || refused.Code != "RESTRICTED_MEMBER" {
		t.Errorf("the whole log as a restricted member answers %d %s, want 403 RESTRICTED_MEMBER", response.Code, refused.Code)
	}
}

// TestTheWholeLogKeepsTheEventsThatItsIDsName asks the whole log for the events of an issue and of a
// document, for one that has neither, for one of a hidden project and for an id that no event has. Each
// reader gets those that they may see, whole and page by page, and no row for another. An id outside
// after or before is left out, and so is the id of a controller.feed event, for each reader.
func TestTheWholeLogKeepsTheEventsThatItsIDsName(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	planted := []plantedEvent{
		{name: "an event of an issue", issue: f.Seen.Issue, kind: "comment.created", payload: map[string]any{}},
		{name: "an event of a hidden issue", issue: f.Hidden.Issue, kind: "comment.created", payload: map[string]any{}},
		{name: "an event of a document", document: f.Seen.Document, kind: "artifact.renamed", payload: map[string]any{}},
		{name: "an event that is not named", issue: f.Seen.Issue, kind: "comment.created", payload: map[string]any{}},
		{name: "an event with no owner", kind: model.PriorityUpdatedEventType, payload: map[string]any{}},
		{name: "a line of the controller's feed", kind: model.ControllerFeedEventType, payload: map[string]any{}},
	}
	plantEvents(t, f, planted)
	ofIssue, hidden, ofDocument, ownerless, feed := planted[0].id, planted[1].id, planted[2].id, planted[4].id, planted[5].id
	const unknown = int64(1) << 40
	named := fmt.Sprintf("/api/v2/events?ids=%d,%d,%d,%d,%d,%d", feed, ownerless, unknown, hidden, ofDocument, ofIssue)
	for _, row := range []struct {
		reader eventReader
		query  string
		want   []int64
	}{
		{personReader(t, apitest.SightOutsider), "", []int64{ofIssue, ofDocument, ownerless}},
		{personReader(t, apitest.SightControl), "", []int64{ofIssue, hidden, ofDocument, ownerless}},
		{personReader(t, apitest.SightOutsider), "&sort=-id", []int64{ownerless, ofDocument, ofIssue}},
		{personReader(t, apitest.SightOutsider), fmt.Sprintf("&after=%d", ofIssue), []int64{ofDocument, ownerless}},
		{personReader(t, apitest.SightOutsider), fmt.Sprintf("&before=%d&sort=id", ownerless), []int64{ofIssue, ofDocument}},
	} {
		for _, limit := range []string{"", "&limit=1"} {
			var got []int64
			for next, pages := named+row.query+limit, 0; next != "" && pages <= len(planted); pages++ {
				if parsed, err := url.Parse(next); err != nil || len(strings.Split(strings.Join(parsed.Query()["ids"], ","), ",")) != 6 {
					t.Fatalf("the next page of %s is %s, want one that names the same ids", named+row.query+limit, next)
				}
				response, page := readEventAddress(t, f, next, row.reader, false)
				apitest.RequireTaken(t, next, response, http.StatusOK)
				for _, item := range page.Items {
					var event struct {
						ID int64 `json:"id"`
					}
					if err := json.Unmarshal(item, &event); err != nil {
						t.Fatal(err)
					}
					got = append(got, event.ID)
				}
				if next = ""; page.Next != nil {
					next = *page.Next
				}
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("%s as %s answers the events %v, want %v", named+row.query+limit, row.reader.name, got, row.want)
			}
		}
	}
}

// TestAListOfEventsDoesNotMixOldAccessWithNewEvents makes a project private, and writes to an issue and
// a document of it, once the request of a person who is no member has read what that person may see.
// No list then gives them an event of the project.
func TestAListOfEventsDoesNotMixOldAccessWithNewEvents(t *testing.T) {
	t.Parallel()
	const project = "EVPRIV"
	for name, list := range map[string]struct {
		parameter string
		status    int
		code      string
	}{
		"the whole log": {status: http.StatusOK},
		"an issue":      {parameter: "issue", status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
		"a document":    {parameter: "artifact", status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			issue := testserver.CreatePlainIssue(t, writer, project)
			document := testserver.CreateProjectDocument(t, writer, project, "A document", "# A document\n").ID
			target := "/api/v2/events"
			if list.parameter != "" {
				target += "?" + url.Values{list.parameter: {map[string]string{"issue": issue, "artifact": document}[list.parameter]}}.Encode()
			}
			namesTheProject := func(body string) bool { return strings.Contains(body, issue) || strings.Contains(body, document) }
			if before := apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, "bob"); before.Code != http.StatusOK || !namesTheProject(before.Body.String()) {
				t.Fatalf("GET %s as bob while the project is public: status=%d body=%s, want its events", target, before.Code, before.Body)
			}

			const body = "Written while the project is private."
			commits.Arm(func() {
				by := model.Actor{Kind: "user", ID: "alice"}
				apitest.AccessWrite(t, database, "make "+project+" private", func(tx pgx.Tx) error {
					if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, project, by.ID, by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, project, model.ProjectPrivate, by)
					return err
				})
				for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/artifacts/" + document} {
					apitest.RequireTaken(t, "comment on "+owner, apitest.DispatchRequest(t, writer, http.MethodPost, owner+"/comments", map[string]any{"body": body}, by.ID), http.StatusCreated)
				}
			})
			response := apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, "bob")
			if !commits.Fired() {
				t.Fatalf("GET %s read no access, so the project did not become private during it", target)
			}
			if answer := apitest.DecodeBody[eventListAnswer](t, response); response.Code != list.status || answer.Code != list.code || namesTheProject(response.Body.String()) {
				t.Errorf("GET %s as bob, whose access was read before the project became private: status=%d body=%s, want %d %s and no event of the project",
					target, response.Code, response.Body, list.status, list.code)
			}
			if member := apitest.DispatchRequest(t, reader, http.MethodGet, target, nil, "alice"); member.Code != http.StatusOK || !strings.Contains(member.Body.String(), body) {
				t.Errorf("GET %s as the project's owner: status=%d body=%s, want the event that was written during the other read", target, member.Code, member.Body)
			}
		})
	}
}
