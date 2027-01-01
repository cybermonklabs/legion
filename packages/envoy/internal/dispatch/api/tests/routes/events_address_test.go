//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type eventsPage struct {
	Items []struct {
		ID      int64           `json:"id"`
		Seq     int64           `json:"seq"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	} `json:"items"`
	Total json.RawMessage `json:"total"`
	Next  *string         `json:"next"`
}

func (page eventsPage) ids() []int64 {
	ids := make([]int64, len(page.Items))
	for index, item := range page.Items {
		ids[index] = item.ID
	}
	return ids
}

func eventsPageOf(t *testing.T, target string, answer apitest.AsOfAnswer) eventsPage {
	t.Helper()
	if answer.Status != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, answer.Status, apitest.AbbreviateAnswer(answer.Body))
	}
	var page eventsPage
	if err := json.Unmarshal(answer.Body, &page); err != nil {
		t.Fatalf("decode GET %s: %v: %s", target, err, apitest.AbbreviateAnswer(answer.Body))
	}
	if string(page.Total) != "null" || page.Items == nil {
		t.Fatalf("GET %s answers total %s and items %v, want null and a list", target, page.Total, page.Items)
	}
	return page
}

func readEventsPage(t *testing.T, handler http.Handler, target string) eventsPage {
	t.Helper()
	return eventsPageOf(t, target, apitest.DocumentRead(t, handler, target))
}

func walkEvents(t *testing.T, handler http.Handler, target string, holds func(next string) bool) eventsPage {
	t.Helper()
	var whole eventsPage
	for pages := 0; ; pages++ {
		page := readEventsPage(t, handler, target)
		whole.Items = append(whole.Items, page.Items...)
		if page.Next == nil {
			return whole
		}
		if target = *page.Next; !strings.HasPrefix(target, "/api/v2/events?") || !holds(target) || pages > 500 {
			t.Fatalf("page %d names %q as the next", pages+1, target)
		}
	}
}

func storedEventIDs(t *testing.T, database *store.Store, sql string, args ...any) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("read the stored events: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the stored events: %v", err)
	}
	return ids
}

// TestTheReadersOfTheWholeLogReadItAsBefore sends the requests of the two programs that read GET
// /api/v2/events without an issue or a document. The daemon asks for one event by its id, and for one
// that the log does not hold yet, where it takes an empty page. The merge bot's check reads down from
// the newest event, with the last id of each page as the next before.
func TestTheReadersOfTheWholeLogReadItAsBefore(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A log with two readers", "A spec\n")
	for index := range 4 {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": fmt.Sprintf("Comment %d.", index)}, "alice")
	}
	testserver.CreateProjectDocument(t, handler, "TEST", "Log notes", "# Log notes\n")
	testserver.SettleServed(t, served)
	stored := storedEventIDs(t, database, `select id from events order by id`)
	if len(stored) < 7 {
		t.Fatalf("the log holds %d events, too few to page", len(stored))
	}

	for _, id := range stored {
		target := fmt.Sprintf("/api/v2/events?after=%d&limit=1", id-1)
		if got := readEventsPage(t, handler, target).ids(); !slices.Equal(got, []int64{id}) {
			t.Errorf("GET %s answers events %v, want %d", target, got, id)
		}
	}
	for _, past := range []int64{0, 1, 1 << 40} {
		target := fmt.Sprintf("/api/v2/events?after=%d&limit=1", stored[len(stored)-1]+past)
		if page := readEventsPage(t, handler, target); len(page.Items) != 0 || page.Next != nil {
			t.Errorf("GET %s answers events %v and next %v, want an empty page", target, page.ids(), page.Next)
		}
	}

	const limit = 3
	var read []int64
	query := url.Values{"sort": {"-id"}, "limit": {strconv.Itoa(limit)}}
	for {
		page := readEventsPage(t, handler, "/api/v2/events?"+query.Encode()).ids()
		read = append(read, page...)
		if len(page) < limit {
			break
		}
		query.Set("before", strconv.FormatInt(page[len(page)-1], 10))
	}
	newestFirst := slices.Clone(stored)
	slices.Reverse(newestFirst)
	if !slices.Equal(read, newestFirst) {
		t.Errorf("the pages down from the newest event hold %v, want %v", read, newestFirst)
	}
	for _, target := range []string{"/api/v2/events?limit=3", "/api/v2/events?limit=3&offset=2", "/api/v2/events?sort=-id&limit=3"} {
		want := stored
		switch {
		case strings.Contains(target, "offset"):
			want = stored[2:]
		case strings.Contains(target, "-id"):
			want = newestFirst
		}
		if got := walkEvents(t, handler, target, func(next string) bool { return !strings.Contains(next, "offset") }).ids(); !slices.Equal(got, want) {
			t.Errorf("the pages of GET %s over next hold %v, want %v", target, got, want)
		}
	}
}

// TestAnOpenWriteHoldsTheWholeLogBackAndNoListOfAnotherIssue keeps the write of an event open while a
// later event of another issue commits. The whole log stops before the open one over two reads and
// gives both once it has committed. The list of the other issue gives its event at once, and so does the
// whole log where ids names the event. It leaves the open one out until that one has committed. A read of the
// log comes before the open write, since one that the write holds back stops at the last end of the log
// that the server proved.
func TestAnOpenWriteHoldsTheWholeLogBackAndNoListOfAnotherIssue(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	slow, quick := testserver.CreatePlainIssue(t, handler, "TEST"), testserver.CreatePlainIssue(t, handler, "OTHER")
	write := func(tx pgx.Tx, issue string) int64 {
		t.Helper()
		event, err := deps.Events.Append(t.Context(), tx, model.IssueUpdated.New(model.Event{IssueKey: &issue}, model.Actor{Kind: "user", ID: "alice"}, model.IssueEventPayload{}))
		if err != nil {
			t.Fatalf("append an event of %s: %v", issue, err)
		}
		return event.ID
	}
	committed := func(issue string) (id int64) {
		t.Helper()
		apitest.AccessWrite(t, database, "append an event of "+issue, func(tx pgx.Tx) error {
			id = write(tx, issue)
			return nil
		})
		return id
	}
	since := apitest.EventHead(t, database)
	settled := committed(quick)
	first := fmt.Sprintf("/api/v2/events?after=%d&limit=2", since)
	page := readEventsPage(t, apitest.UnderTheSharedWait(t, "the log before the open write", handler), first)
	if !slices.Equal(page.ids(), []int64{settled}) {
		t.Fatalf("GET %s before the open write answers %v, want event %d", first, page.ids(), settled)
	}
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the open write: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(t.Context()) })
	low := write(open, slow)
	high := committed(quick)
	if high <= low {
		t.Fatalf("the open event is %d and the later one %d, so the log has nothing to hold back", low, high)
	}

	response := apitest.CutHorizonRead(t, fake, handler, first, "the log while a write is open")
	page = eventsPageOf(t, first, apitest.AsOfAnswer{Status: response.Code, Body: response.Body.Bytes()})
	if !slices.Equal(page.ids(), []int64{settled}) || page.Next != nil {
		t.Errorf("GET %s while event %d is open answers %v and next %v, want event %d alone and no next page", first, low, page.ids(), page.Next, settled)
	}
	for _, query := range []string{"after=" + strconv.FormatInt(since, 10), "after=" + strconv.FormatInt(low, 10), "after=" + strconv.FormatInt(since, 10) + "&limit=1"} {
		want := []int64{settled, high}
		if strings.Contains(query, strconv.FormatInt(low, 10)) {
			want = []int64{high}
		}
		target := "/api/v2/events?issue=" + quick + "&" + query
		if got := walkEvents(t, handler, target, func(string) bool { return true }).ids(); !slices.Equal(got, want) {
			t.Errorf("GET %s while event %d of %s is open answers %v, want %v", target, low, slow, got, want)
		}
	}
	named := fmt.Sprintf("/api/v2/events?ids=%d,%d,%d", high, low, settled)
	const unheld = 5 * time.Second
	answered, inTime := testwait.Within(apitest.StartRead(t, handler, named), unheld)
	if !inTime {
		t.Fatalf("GET %s while event %d is open has no answer after %s, want one that waits for no write", named, low, unheld)
	}
	if got := eventsPageOf(t, named, apitest.AsOfAnswer{Status: answered.Code, Body: answered.Body.Bytes()}).ids(); !slices.Equal(got, []int64{settled, high}) {
		t.Errorf("GET %s while event %d is open answers %v, want %d and %d", named, low, got, settled, high)
	}
	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit the open write: %v", err)
	}
	if got := readEventsPage(t, handler, named).ids(); !slices.Equal(got, []int64{settled, low, high}) {
		t.Errorf("GET %s once event %d has committed answers %v, want %d, %d and %d", named, low, got, settled, low, high)
	}
	second := fmt.Sprintf("/api/v2/events?after=%d&limit=2", settled)
	page = readEventsPage(t, apitest.UnderTheSharedWait(t, "the log after the write", handler), second)
	if !slices.Equal(page.ids(), []int64{low, high}) {
		t.Errorf("GET %s once event %d has committed answers %v, want %d and then %d", second, low, page.ids(), low, high)
	}
}

// TestTheRecordsOfAPlanAndAStepStandInTheWholeLogAlone appends a plan.recorded and a step.recorded
// event, each of which names an issue in its payload and has no owner. The whole log gives both, and
// neither address of that issue's events does.
func TestTheRecordsOfAPlanAndAStepStandInTheWholeLogAlone(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	since, agent := apitest.EventHead(t, database), model.Actor{Kind: "session", ID: "seed"}
	var recorded []int64
	for _, event := range []model.Event{
		model.PlanRecorded.New(model.Event{}, agent, model.PlanRecordedEventPayload{PlanRecord: model.PlanRecord{Issue: issue}}),
		model.StepRecorded.New(model.Event{}, agent, model.StepRecordedEventPayload{StepRecord: model.StepRecord{Issue: issue}}),
	} {
		apitest.AccessWrite(t, database, "append "+event.Type, func(tx pgx.Tx) error {
			appended, err := deps.Events.Append(t.Context(), tx, event)
			recorded = append(recorded, appended.ID)
			return err
		})
	}
	testserver.SettleServed(t, served)
	log := readEventsPage(t, handler, fmt.Sprintf("/api/v2/events?after=%d", since))
	kinds := map[string]bool{}
	for _, item := range log.Items {
		if slices.Contains(recorded, item.ID) {
			kinds[item.Type] = true
		}
	}
	if want := []string{model.PlanRecordedEventType, model.StepRecordedEventType}; !slices.Equal(slices.Sorted(maps.Keys(kinds)), want) {
		t.Errorf("the whole log holds the records %v, want %v", slices.Sorted(maps.Keys(kinds)), want)
	}
	for _, list := range []string{"/api/v2/events?issue=" + issue, "/api/v2/issues/" + issue + "/events"} {
		var page eventsPage
		answer := apitest.DocumentRead(t, handler, list)
		if err := json.Unmarshal(answer.Body, &page); err != nil || answer.Status != http.StatusOK || len(page.Items) == 0 {
			t.Fatalf("GET %s: status=%d (%v) body=%s, want the issue's events", list, answer.Status, err, apitest.AbbreviateAnswer(answer.Body))
		}
		for _, item := range page.Items {
			if item.Type == model.PlanRecordedEventType || item.Type == model.StepRecordedEventType {
				t.Errorf("GET %s holds event %d of type %s, which the whole log alone holds", list, item.ID, item.Type)
			}
		}
	}
}

// TestTheEventsOfAnOwnerHaveOneOrderByIDAndBySeq writes to one issue and one document from several
// callers at once. The ids of each owner's events rise with their seq, since each write holds the
// owner before it takes an id, so a list read by seq is a list read by id.
func TestTheEventsOfAnOwnerHaveOneOrderByIDAndBySeq(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An issue with many writers", "A spec\n").Key
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Many writers", "# Many writers\n\nA passage.\n").ID
	var writers sync.WaitGroup
	for writer := range 6 {
		for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/artifacts/" + document} {
			writers.Go(func() {
				for index := range 5 {
					response := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{"body": fmt.Sprintf("Comment %d of writer %d.", index, writer)}, "alice")
					if response.Code != http.StatusCreated {
						t.Errorf("comment on %s: status=%d body=%s", owner, response.Code, response.Body.String())
					}
				}
			})
		}
	}
	writers.Wait()
	testserver.SettleServed(t, served)
	for address, column := range map[string]string{"issue=" + issue: "issue_key", "artifact=" + document: "artifact_id"} {
		_, owner, _ := strings.Cut(address, "=")
		bySeq := storedEventIDs(t, database, `select id from events where `+column+` = $1 order by seq`, owner)
		if len(bySeq) < 30 || !slices.IsSorted(bySeq) {
			t.Errorf("%s holds %d events with the ids %v by seq, want at least 30, each above the one before", address, len(bySeq), bySeq)
		}
		got := walkEvents(t, handler, "/api/v2/events?limit=7&"+address, func(string) bool { return true }).ids()
		if !slices.Equal(got, bySeq) {
			t.Errorf("the pages of %s hold %v, want %v", address, got, bySeq)
		}
	}
}

// TestTheEventsOfAnOwnerAreReadByItsOwnIndex explains each statement of the two lists of an owner,
// where that owner holds a small part of a long log. Each read of the events goes through an index
// whose condition names the owner, or through the key of the one event that a position names.
func TestTheEventsOfAnOwnerAreReadByItsOwnIndex(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	issue, other := testserver.CreatePlainIssue(t, handler, "TEST"), testserver.CreatePlainIssue(t, handler, "OTHER")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Read by index", "# Read by index\n").ID
	testserver.SettleServed(t, served)
	plant := func(column, kind, owner string, events int) {
		t.Helper()
		apitest.SeedExec(t, database, "plant events of "+owner, `
			insert into events (`+column+`, seq, type, actor, payload, notify)
			select $1::`+kind+`, 1000 + n, 'issue.updated', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false from generate_series(1, $2::int) n`, owner, events)
	}
	plant("issue_key", "text", other, 20000)
	plant("issue_key", "text", issue, 600)
	plant("artifact_id", "uuid", document, 600)
	apitest.SeedExec(t, database, "count the planted events", `update issues set last_seq = 30000 where key = any($1)`, []string{issue, other})
	apitest.SeedExec(t, database, "count the planted events of the document", `update artifacts set last_seq = 30000 where id = $1`, document)
	apitest.SeedExec(t, database, "measure the log", `analyze events`)
	foreign := storedEventIDs(t, database, `select max(id) from events where issue_key = $1`, other)[0]
	for column, address := range map[string]string{"issue_key": "issue=" + issue, "artifact_id": "artifact=" + document} {
		_, owner, _ := strings.Cut(address, "=")
		own := storedEventIDs(t, database, `select id from events where `+column+` = $1 order by seq`, owner)
		middle := strconv.FormatInt(own[len(own)/2], 10)
		for _, question := range []string{"", "&sort=-id", "&after=" + middle, "&before=" + middle, "&after=" + strconv.FormatInt(foreign, 10), "&before=" + strconv.FormatInt(foreign, 10),
			"&after_seq=1300", "&types=issue.updated", "&exclude_types=issue.updated", "&after=" + middle + "&before=" + strconv.FormatInt(own[len(own)-1], 10)} {
			target := "/api/v2/events?limit=20&" + address + question
			before := len(recorder.Matching("from events e", "order by e.seq"))
			readEventsPage(t, handler, target)
			statements := recorder.Matching("from events e", "order by e.seq")[before:]
			if len(statements) == 0 {
				t.Fatalf("GET %s ran no statement over the events", target)
			}
			for _, statement := range statements {
				var raw []byte
				if err := database.Pool.QueryRow(t.Context(), "explain (format json) "+statement.SQL, apitest.DismissedScaleArgs(statement.Args)...).Scan(&raw); err != nil {
					t.Fatalf("explain a statement of GET %s: %v\n%s", target, err, statement.SQL)
				}
				reads := 0
				for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
					if node.Relation != "events" && !strings.HasPrefix(node.Index, "events_") {
						continue
					}
					reads++
					if condition := node.IndexCond + node.RecheckCond; !strings.Contains(condition, column+" = ") && !strings.Contains(condition, "(id = ") {
						t.Errorf("GET %s reads the events by %s with the condition %q, want the index of %s:\n%s", target, node, condition, column, raw)
					}
				}
				if reads == 0 {
					t.Errorf("GET %s: no step of its plan reads the events: %s", target, raw)
				}
			}
		}
	}
}

// TestEachListOfEventsAnswersAPastTime reads the whole log, an issue's events and a document's page by
// page, and then again as of that moment after a comment of each was deleted and others were written.
// The later pages hold the same events, the deleted comment without its body, and each next keeps the
// past time. The whole log leaves the controller feeds out at a past time too.
func TestEachListOfEventsAnswersAPastTime(t *testing.T) {
	t.Parallel()
	const project = "ASEV"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	database := api.ServerDepsForTest(world.Served).Store
	apitest.SeedExec(t, database, "publish the controller record", `
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
		values ($1, null, now(), 1, null)`, project)
	apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "An issue that the controller hears of", "force": true})
	document := apitest.AsOfUpload(t, handler, "/api/v1/projects/"+project, "handbook.md", "# Handbook\n\nThe handbook.\n").ID
	remark := func(body string) string {
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": body}, "alice")).ID
	}
	deleted := map[string]string{world.Comment(t, map[string]any{"body": "Withdrawn later: zebrafinch."}): "zebrafinch", remark("Withdrawn later: plover."): "plover"}
	for index := range 3 {
		world.Comment(t, map[string]any{"body": fmt.Sprintf("Kept comment %d.", index)})
		remark(fmt.Sprintf("Kept remark %d.", index))
	}
	world.Settle(t)
	feeds := storedEventIDs(t, database, `select id from events where type = $1`, model.ControllerFeedEventType)
	if len(feeds) == 0 {
		t.Fatal("no controller.feed event is stored, so a log that holds none shows nothing")
	}
	addresses := []string{"/api/v2/events", "/api/v2/events?issue=" + world.Issue, "/api/v2/events?artifact=" + document}
	then := make([]eventsPage, len(addresses))
	for index, address := range addresses {
		if then[index] = readEventsPage(t, handler, address); len(then[index].Items) < 5 || then[index].Next != nil {
			t.Fatalf("GET %s at the cut holds %d events and next %v, want at least 5 in one page", address, len(then[index].Items), then[index].Next)
		}
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time())
	for id := range deleted {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}
	world.Comment(t, map[string]any{"body": "Written after the cut."})
	remark("Remarked after the cut.")
	world.Settle(t)

	for index, address := range addresses {
		want := then[index]
		if present := readEventsPage(t, handler, address); len(present.Items) <= len(want.Items) {
			t.Errorf("GET %s holds %d events at the present and %d at the cut, so the past time shows nothing", address, len(present.Items), len(want.Items))
		}
		for _, limit := range []int{200, 2} {
			joined := address + "?"
			if strings.Contains(address, "?") {
				joined = address + "&"
			}
			past := testserver.WithAsOf(t, joined+"limit="+strconv.Itoa(limit), cut)
			got := walkEvents(t, handler, past, func(next string) bool {
				parsed, err := url.Parse(next)
				return err == nil && parsed.Query().Get("as_of") == cut.String()
			})
			if !slices.Equal(got.ids(), want.ids()) || slices.ContainsFunc(got.ids(), func(id int64) bool { return slices.Contains(feeds, id) }) {
				t.Errorf("the pages of GET %s hold the events %v, want those at the cut, %v, and none of the controller feeds %v", past, got.ids(), want.ids(), feeds)
				continue
			}
			for place, item := range got.Items {
				var payload map[string]any
				if err := json.Unmarshal(item.Payload, &payload); err != nil {
					t.Fatalf("decode the payload of event %d: %v", item.ID, err)
				}
				id, _ := payload["id"].(string)
				if word := deleted[id]; word == "" {
					continue
				} else if _, holds := payload["body"]; holds || !strings.Contains(string(want.Items[place].Payload), word) {
					t.Errorf("GET %s gives event %d of a comment deleted after the cut as %s, want it without its body", past, item.ID, item.Payload)
				}
			}
		}
		whole := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, address, cut))
		if named, at := whole.Header.Get(contracts.DispatchAsOfAbsentHeader), whole.Header.Get(contracts.DispatchAsOfHeader); named != "/items/*/payload/body" || at != cut.String() {
			t.Errorf("GET %s as of the cut names the absent members %q and the time %q, want /items/*/payload/body and %q", address, named, at, cut)
		}
	}
	newest := then[0].Items[len(then[0].Items)-1].ID
	beyond := testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?after=%d", newest), cut)
	if page := readEventsPage(t, handler, beyond); len(page.Items) != 0 {
		t.Errorf("GET %s holds the events %v, want none: each is later than the cut", beyond, page.ids())
	}
	later := readEventsPage(t, handler, fmt.Sprintf("/api/v2/events?after=%d", newest)).ids()
	if len(later) == 0 {
		t.Fatal("no event is later than the cut, so ids at the cut shows nothing")
	}
	named := testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?ids=%d,%d", later[0], newest), cut)
	if got := readEventsPage(t, handler, named).ids(); !slices.Equal(got, []int64{newest}) {
		t.Errorf("GET %s answers the events %v, want %d alone: the other is later than the cut", named, got, newest)
	}
}

// TestTheEventListOfAnOwnerAnswersItsTagUntilAnEventIsWritten sends each list's ETag back: 304 while
// the list stands, for the same question alone, and a new page once an event is written. The newest
// event alone is asked for too, with an event of the same type before the write and after it, so that
// only the event's own place tells the two pages apart.
func TestTheEventListOfAnOwnerAnswersItsTagUntilAnEventIsWritten(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A list with a tag", "A spec\n").Key
	document := testserver.CreateProjectDocument(t, handler, "TEST", "A tagged document", "# A tagged document\n").ID
	testserver.SettleServed(t, served)
	read := func(target, tag string) (int, string) {
		t.Helper()
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Etag: tag})
		return response.Code, response.Header().Get("ETag")
	}
	for _, owner := range []struct{ parameter, path, field string }{
		{"issue=" + issue, "/api/v1/issues/" + issue, "title"}, {"artifact=" + document, "/api/v1/artifacts/" + document, "name"},
	} {
		whole, newest := "/api/v2/events?"+owner.parameter, "/api/v2/events?"+owner.parameter+"&sort=-id&limit=1"
		apitest.AsOfWrite(t, handler, http.MethodPatch, owner.path, map[string]any{owner.field: "A first name"}, "alice")
		testserver.SettleServed(t, served)
		tags := map[string]string{}
		for _, target := range []string{whole, newest} {
			status, tag := read(target, "")
			if status != http.StatusOK || tag == "" {
				t.Fatalf("GET %s: status=%d ETag=%q, want 200 under a tag", target, status, tag)
			}
			if status, _ := read(target, tag); status != http.StatusNotModified {
				t.Errorf("GET %s with its own tag: status=%d, want 304", target, status)
			}
			tags[target] = tag
		}
		if status, other := read(newest, tags[whole]); status != http.StatusOK || other != tags[newest] {
			t.Errorf("GET %s with the tag of the whole list: status=%d ETag=%q, want 200 under its own tag %s", newest, status, other, tags[newest])
		}
		apitest.AsOfWrite(t, handler, http.MethodPatch, owner.path, map[string]any{owner.field: "Another name"}, "alice")
		testserver.SettleServed(t, served)
		for target, tag := range tags {
			if status, later := read(target, tag); status != http.StatusOK || later == tag {
				t.Errorf("GET %s after a write, with the tag from before it: status=%d ETag=%q, want 200 under another tag", target, status, later)
			}
		}
	}
}
