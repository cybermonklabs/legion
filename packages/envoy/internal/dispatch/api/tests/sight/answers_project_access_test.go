//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	answersOpenProject   = "OPEN"
	answersHiddenProject = "HUSH"
	answersLeaver        = "leaver@example.com"
	answersKeeper        = "keeper@example.com"
	answersAskingSession = "session-answers-access"
)

const answersAccessPath = "/api/v2/me/answers"

type answersAccessReader func(t *testing.T, target string) *httptest.ResponseRecorder

func answersBrowser(handler http.Handler, login string) answersAccessReader {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
}

func answersToken(handler http.Handler, token string) answersAccessReader {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, token)
	}
}

type answersAccessFixture struct {
	handler         http.Handler
	database        *store.Store
	hidden          []string
	hiddenEvents    map[int64]bool
	keeperOpenMark  int64
	keeperOpen      string
	keeperHidden    string
	keeperMark      int64
	keeperBoth      string
	keeperOpenOnly  string
	leaverOpenAsk   string
	leaverOpenEvent int64
	leaverHiddenAsk string
	openIssue       string
	hiddenIssue     string
}

func answersAccessPage(t *testing.T, read answersAccessReader, target string) ([]json.RawMessage, int) {
	t.Helper()
	response := read(t, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(page["items"], &items); err != nil {
		t.Fatalf("decode %s's items: %v (%s)", target, err, response.Body.String())
	}
	var total int
	if err := json.Unmarshal(page["total"], &total); err != nil {
		t.Fatalf("decode %s's total: %v (%s)", target, err, response.Body.String())
	}
	return items, total
}

func answersEventsOf(t *testing.T, items []json.RawMessage) []int64 {
	t.Helper()
	var events []int64
	for _, item := range items {
		var row struct {
			EventID   *int64 `json:"event_id"`
			Agreement *struct {
				Change *struct {
					AnswerEventID int64 `json:"answer_event_id"`
				} `json:"change"`
			} `json:"agreement"`
		}
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("decode an item %s: %v", item, err)
		}
		if row.EventID != nil {
			events = append(events, *row.EventID)
		}
		if row.Agreement != nil && row.Agreement.Change != nil {
			events = append(events, row.Agreement.Change.AnswerEventID)
		}
	}
	return events
}

func (f answersAccessFixture) heldOfHidden(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	var held []string
	for _, item := range items {
		for _, marker := range f.hidden {
			if strings.Contains(string(item), marker) {
				held = append(held, marker)
			}
		}
	}
	for _, event := range answersEventsOf(t, items) {
		if f.hiddenEvents[event] {
			held = append(held, "answer event "+strconv.FormatInt(event, 10))
		}
	}
	return held
}

func newAnswersAccessFixture(t *testing.T) answersAccessFixture {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issueIn := func(project string) string {
		return apitest.CreatedIssue(t, "file "+project+"'s issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": project + " work", "spec": "A spec",
		}, "alice")).Key
	}
	openIssue, hiddenIssue := issueIn(answersOpenProject), issueIn(answersHiddenProject)
	document := testserver.CreateProjectDocument(t, handler, answersHiddenProject, "hush-notes.md", "# Notes\n")
	documentAsked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which HUSH note stays?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    map[string]any{"kind": "session", "id": answersAskingSession},
	})
	if documentAsked.Code != http.StatusCreated {
		t.Fatalf("ask on HUSH's document: status=%d body=%s", documentAsked.Code, documentAsked.Body.String())
	}
	hiddenDocumentAsk := apitest.DecodeBody[model.Ask](t, documentAsked).ID
	asked := func(issue, question string) string {
		return testserver.OpenAskAs(t, handler, issue, answersAskingSession, question)
	}
	open1, hidden1, open2 := asked(openIssue, "First OPEN question?"), asked(hiddenIssue, "First HUSH question?"), asked(openIssue, "Second OPEN question?")
	open3, hiddenReplied := asked(openIssue, "Third OPEN question?"), asked(hiddenIssue, "A HUSH question replied to?")
	keeperOpen, keeperHidden := asked(openIssue, "The keeper's OPEN question?"), asked(hiddenIssue, "The keeper's HUSH question?")

	testserver.MakeProjectPrivate(t, database, deps, answersHiddenProject)
	testserver.SeedMember(t, database, deps, answersLeaver, "full", answersHiddenProject)
	testserver.SeedMember(t, database, deps, answersKeeper, "full", answersHiddenProject)

	answer := func(login, ask string) int64 {
		return answerForAccess(t, handler, database, login, ask)
	}
	reply := func(login, issue, ask, body string) string {
		replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]string{
			"ask_id": ask, "body": body,
		}, login)
		if replied.Code != http.StatusCreated {
			t.Fatalf("%s replies on ask %s: status=%d body=%s", login, ask, replied.Code, replied.Body.String())
		}
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, replied).ID
	}
	f := answersAccessFixture{handler: handler, database: database, hiddenEvents: map[int64]bool{}, keeperOpen: keeperOpen, keeperHidden: keeperHidden,
		leaverOpenAsk: open1, leaverHiddenAsk: hidden1, openIssue: openIssue, hiddenIssue: hiddenIssue}
	leaverOpenMark := answer(answersLeaver, open1)
	f.leaverOpenEvent = leaverOpenMark
	hidden1Event := answer(answersLeaver, hidden1)
	answer(answersLeaver, open2)
	hiddenDocumentEvent := answer(answersLeaver, hiddenDocumentAsk)
	answer(answersLeaver, open3)
	hiddenReply := reply(answersLeaver, hiddenIssue, hiddenReplied, "The leaver's reply on HUSH.")
	reply(answersLeaver, openIssue, open2, "The leaver's reply on OPEN.")
	markAnswerForAccess(t, handler, answersLeaver, open1, leaverOpenMark)
	markAnswerForAccess(t, handler, answersLeaver, hidden1, hidden1Event)

	f.keeperOpenMark = answer(answersKeeper, keeperOpen)
	f.keeperMark = answer(answersKeeper, keeperHidden)
	markAnswerForAccess(t, handler, answersKeeper, keeperOpen, f.keeperOpenMark)
	markAnswerForAccess(t, handler, answersKeeper, keeperHidden, f.keeperMark)
	mint := func(name string, projects ...string) string {
		minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects,
		}, answersKeeper)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint the keeper's %q token: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	}
	f.keeperOpenOnly = mint("keeper-open-only", answersOpenProject)
	f.keeperBoth = mint("keeper-open-and-private", answersOpenProject, answersHiddenProject)

	f.hidden = []string{answersHiddenProject, hidden1, hiddenDocumentAsk, hiddenReplied, keeperHidden, hiddenReply, document.ID, document.Slug}
	f.hiddenEvents = map[int64]bool{hidden1Event: true, hiddenDocumentEvent: true, f.keeperMark: true}

	leaver := answersBrowser(handler, answersLeaver)
	items, _ := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) == 0 {
		t.Fatalf("UNKNOWN: while on HUSH's list the leaver reads nothing of HUSH: %s", items)
	}
	if removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/"+answersHiddenProject+"/access/persons/"+answersLeaver,
		nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("take the leaver off HUSH's list: status=%d body=%s", removed.Code, removed.Body.String())
	}
	return f
}

func TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	items, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) != 0 {
		t.Errorf("the leaver reads %v of HUSH: %s", held, items)
	}
	if len(items) != 4 || total != 4 {
		t.Errorf("the leaver reads %d items with total %d, want the 4 of OPEN", len(items), total)
	}
}

func TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	token := answersToken(f.handler, f.keeperOpenOnly)
	items, total := answersAccessPage(t, token, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) != 0 {
		t.Errorf("the keeper's OPEN-only token reads %v of HUSH: %s", held, items)
	}
	events := answersEventsOf(t, items)
	if len(items) != 1 || total != 1 || len(events) != 1 || events[0] != f.keeperOpenMark {
		t.Errorf("the keeper's OPEN-only token reads %d items with total %d and answer events %v, want the OPEN answer %d alone",
			len(items), total, events, f.keeperOpenMark)
	}
}

// The browser and a token listing HUSH are positive controls for the token listing OPEN alone.
func TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	for name, read := range map[string]answersAccessReader{
		"browser":                     answersBrowser(f.handler, answersKeeper),
		"token listing OPEN and HUSH": answersToken(f.handler, f.keeperBoth),
	} {
		items, total := answersAccessPage(t, read, answersAccessPath+"?limit=200")
		events := answersEventsOf(t, items)
		if joined, _ := json.Marshal(items); len(items) != 2 || total != 2 || !strings.Contains(string(joined), f.keeperHidden) {
			t.Errorf("the keeper's %s reads %d items with total %d, want both answers, the HUSH one among them: %s",
				name, len(items), total, items)
		}
		if !slices.Contains(events, f.keeperMark) || !slices.Contains(events, f.keeperOpenMark) {
			t.Errorf("the keeper's %s reads answer events %v, want %d and %d", name, events, f.keeperMark, f.keeperOpenMark)
		}
		for _, item := range items {
			var answer struct {
				EventID   int64            `json:"event_id"`
				Agreement *json.RawMessage `json:"agreement"`
			}
			if err := json.Unmarshal(item, &answer); err != nil {
				t.Fatalf("decode %s: %v", item, err)
			}
			if answer.Agreement == nil {
				t.Errorf("the keeper's %s reads answer event %d with no mark, want the mark the keeper made", name, answer.EventID)
			}
		}
	}
}

// HUSH rows fall between OPEN rows so a filter applied after paging leaves gaps.
func TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	whole, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if total != 4 || len(whole) != 4 {
		t.Errorf("the leaver's whole read holds %d items with total %d, want the 4 of OPEN", len(whole), total)
	}
	for _, size := range []int{1, 2} {
		for offset := 0; offset <= len(whole); offset += size {
			page, pageTotal := answersAccessPage(t, leaver, answersAccessPath+"?limit="+strconv.Itoa(size)+"&offset="+strconv.Itoa(offset))
			if held := f.heldOfHidden(t, page); len(held) != 0 {
				t.Errorf("at limit %d offset %d the leaver reads %v of HUSH", size, offset, held)
			}
			got, _ := json.Marshal(page)
			want, _ := json.Marshal(whole[offset:min(offset+size, len(whole))])
			if string(got) != string(want) || pageTotal != total {
				t.Errorf("at limit %d offset %d the leaver reads %s with total %d, want %s with total %d",
					size, offset, got, pageTotal, want, total)
			}
		}
	}
}

// An item passes two rules, and this test holds each rule apart from the other: the project that the
// item's person_answers row names (access.ProjectClause) and the owner of its ask (access.ItemClause).
// The triggers keep the two in step, so the test sets a row's project apart from its ask's to stand
// for a row that one rule alone hides.
func TestARowThatEitherRuleOfTheAnswersReadHidesStaysHidden(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	if items, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200"); len(items) != 4 || total != 4 ||
		!slices.Contains(answersEventsOf(t, items), f.leaverOpenEvent) {
		t.Fatalf("UNKNOWN: before a row moves, the leaver reads %d items with total %d, want the 4 of OPEN with answer event %d: %s",
			len(items), total, f.leaverOpenEvent, items)
	}
	moveRow := func(ask, project string) {
		t.Helper()
		moved, err := f.database.Pool.Exec(context.Background(), `update person_answers set project_key = $2 where ask_id = $1`, ask, project)
		if err != nil || moved.RowsAffected() != 1 {
			t.Fatalf("set the project of ask %s's row to %s: %v (%d rows)", ask, project, err, moved.RowsAffected())
		}
	}
	moveRow(f.leaverHiddenAsk, answersOpenProject)
	items, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) != 0 || len(items) != 4 || total != 4 {
		t.Errorf("the ask's rule alone: with the row of HUSH's ask %s naming OPEN, the leaver reads %v of HUSH in %d items with total %d, want none in the 4 of OPEN: %s",
			f.leaverHiddenAsk, held, len(items), total, items)
	}
	moveRow(f.leaverOpenAsk, answersHiddenProject)
	items, total = answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if events := answersEventsOf(t, items); slices.Contains(events, f.leaverOpenEvent) || len(items) != 3 || total != 3 {
		t.Errorf("the row's rule alone: with the row of OPEN's ask %s naming HUSH, the leaver reads answer events %v in %d items with total %d, want the 3 others of OPEN: %s",
			f.leaverOpenAsk, events, len(items), total, items)
	}
}

// A mark passes two rules of its ask, and this test holds each rule apart from the other: the ask's
// sight (rows.Sight, which reads the project from the row of the ask's issue) and its owner
// (access.ItemClause, which reads the project from the issue's key). The trigger
// issues_key_has_project_prefix keeps the two in step, so the test turns it off and swaps the projects
// of the two issues under their keys: each rule alone then hides one of the leaver's two marks. No
// trigger on issues writes person_answers, so the leaver's answer to OPEN's ask stays on the v2 list,
// where its mark must not show either. Both lists of marks are asked.
func TestAMarkThatEitherRuleOfItsAskHidesStaysHidden(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver, keeper := answersBrowser(f.handler, answersLeaver), answersBrowser(f.handler, answersKeeper)
	marksPaths := []string{"/api/v1/me/agreements?limit=200", "/api/v2/me/marks?kind=answer&limit=200"}
	type mark struct {
		AskID string `json:"ask_id"`
	}
	marksOf := func(read answersAccessReader, marksPath string) ([]string, int) {
		t.Helper()
		response := read(t, marksPath)
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", marksPath, response.Code, response.Body.String())
		}
		var page struct {
			Rows  []mark `json:"rows"`
			Items []mark `json:"items"`
			Total int    `json:"total"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v (%s)", marksPath, err, response.Body.String())
		}
		var asks []string
		for _, row := range append(page.Rows, page.Items...) {
			asks = append(asks, row.AskID)
		}
		slices.Sort(asks)
		return asks, page.Total
	}
	openAnswer := func() (listed, marked bool, items []json.RawMessage) {
		t.Helper()
		items, _ = answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
		for _, item := range items {
			var answer struct {
				EventID   *int64           `json:"event_id"`
				Agreement *json.RawMessage `json:"agreement"`
			}
			if err := json.Unmarshal(item, &answer); err != nil {
				t.Fatalf("decode %s: %v", item, err)
			}
			if answer.EventID != nil && *answer.EventID == f.leaverOpenEvent {
				return true, answer.Agreement != nil, items
			}
		}
		return false, false, items
	}
	keepers := []string{f.keeperOpen, f.keeperHidden}
	slices.Sort(keepers)
	for _, path := range marksPaths {
		if asks, total := marksOf(leaver, path); !slices.Equal(asks, []string{f.leaverOpenAsk}) || total != 1 {
			t.Fatalf("UNKNOWN: before the issues move, the leaver reads marks on %v with total %d at %s, want OPEN's ask %s alone", asks, total, path, f.leaverOpenAsk)
		}
		if asks, total := marksOf(keeper, path); !slices.Equal(asks, keepers) || total != 2 {
			t.Fatalf("UNKNOWN: before the issues move, the keeper reads marks on %v with total %d at %s, want %v", asks, total, path, keepers)
		}
	}
	if listed, marked, items := openAnswer(); !listed || !marked {
		t.Fatalf("UNKNOWN: before the issues move, the leaver's v2 list holds answer event %d: %v, with its mark: %v, want both: %s",
			f.leaverOpenEvent, listed, marked, items)
	}
	ctx := context.Background()
	if _, err := f.database.Pool.Exec(ctx, `alter table issues disable trigger issues_key_has_project_prefix`); err != nil {
		t.Fatalf("turn off the key-prefix guard, which refuses the move of an issue's project under its old key: %v", err)
	}
	// Both issues are number 1, and the unique (project_key, number) is checked row by row: the swap
	// gives them a number that neither project holds.
	moved, err := f.database.Pool.Exec(ctx, `update issues set project_key = case key when $1 then $3 else $4 end, number = 1000 where key in ($1, $2)`,
		f.openIssue, f.hiddenIssue, answersHiddenProject, answersOpenProject)
	if err != nil || moved.RowsAffected() != 2 {
		t.Fatalf("move OPEN's issue %s to HUSH and HUSH's issue %s to OPEN: %v (%d rows)", f.openIssue, f.hiddenIssue, err, moved.RowsAffected())
	}
	for _, path := range marksPaths {
		asks, total := marksOf(leaver, path)
		for _, ask := range asks {
			switch ask {
			case f.leaverOpenAsk:
				t.Errorf("the sight rule alone: with OPEN's issue %s in HUSH, the leaver reads the mark on its ask %s at %s (marks on %v, total %d), want none",
					f.openIssue, ask, path, asks, total)
			case f.leaverHiddenAsk:
				t.Errorf("the ask's rule alone: with HUSH's issue %s in OPEN, the leaver reads the mark on its ask %s at %s (marks on %v, total %d), want none",
					f.hiddenIssue, ask, path, asks, total)
			default:
				t.Errorf("the leaver reads a mark on ask %s at %s, which is neither of the leaver's two (marks on %v)", ask, path, asks)
			}
		}
		if len(asks) == 0 && total != 0 {
			t.Errorf("the leaver reads no mark with total %d at %s, want 0", total, path)
		}
		if asks, total := marksOf(keeper, path); !slices.Equal(asks, keepers) || total != 2 {
			t.Errorf("the keeper, who reads both projects, reads marks on %v with total %d at %s after the issues move, want %v", asks, total, path, keepers)
		}
	}
	if listed, marked, items := openAnswer(); !listed {
		t.Errorf("the leaver's v2 list lost answer event %d, whose row and whose ask's key both name OPEN: %s", f.leaverOpenEvent, items)
	} else if marked {
		t.Errorf("the sight rule alone: with OPEN's issue %s in HUSH, the leaver's v2 item of answer event %d carries its mark, want agreement null: %s",
			f.openIssue, f.leaverOpenEvent, items)
	}
}
