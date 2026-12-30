//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestLegacyCommentEventQuotesRequireEveryProjectVisibility(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, person := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	visibleIssue := f.Project(t, "LEGACY")
	hiddenIssue := f.Project(t, "HIDDEN")
	const quote = "legacy-private-quote-marker"
	const text = "legacy-private-text-marker: " + quote + "; " + quote
	const body = "The visible legacy reply remains readable."
	const occurrence = 1
	source := apitest.CreateThreadComment(t, handler, hiddenIssue, map[string]any{"body": text}, apitest.AccessOwner)
	reply := apitest.CreateThreadComment(t, handler, visibleIssue, map[string]any{"body": body}, apitest.AccessOwner)
	payload := model.CommentEventPayload{Comment: reply}
	payload.ReplyBlock = &model.ReplyBlock{
		Node: "comment/" + source.ID + "#b1", BlockID: "b1", Text: text,
		Quote: new(quote), Occurrence: new(occurrence),
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	legacy, err := deps.Events.Append(t.Context(), tx, core.IssueOwnerForTest(visibleIssue).Event(
		"comment.updated", model.Actor{Kind: "user", ID: apitest.AccessOwner}, payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	storedPayload := func() json.RawMessage {
		t.Helper()
		var raw json.RawMessage
		if err := database.Pool.QueryRow(t.Context(), `select payload::text from events where id = $1`, legacy.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := storedPayload()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(before, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["reply_block_projects"]; present {
		t.Fatalf("legacy fixture names source projects: %s", before)
	}
	assertQuote := func(raw json.RawMessage, authorized bool) {
		t.Helper()
		var got struct {
			ID         string            `json:"id"`
			Body       string            `json:"body"`
			ReplyBlock *model.ReplyBlock `json:"reply_block"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.ID != reply.ID || got.Body != body || got.ReplyBlock == nil || got.ReplyBlock.Node != payload.ReplyBlock.Node || got.ReplyBlock.BlockID != "b1" {
			t.Fatalf("visible legacy event lost its own content or reply address: %s", raw)
		}
		block := got.ReplyBlock
		if authorized {
			if block.Text != text || block.Quote == nil || *block.Quote != quote || block.Occurrence == nil || *block.Occurrence != occurrence {
				t.Fatalf("every-project reader lost the legacy quote: %s", raw)
			}
		} else if block.Text != "" || block.Quote != nil || block.Occurrence != nil || strings.Contains(string(raw), quote) || strings.Contains(string(raw), "legacy-private-text-marker") {
			t.Fatalf("partial reader received the unknown-source quote: %s", raw)
		}
	}
	paths := []string{
		fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", legacy.ID-1),
		fmt.Sprintf("/api/v2/events?after=%d&limit=1000", legacy.ID-1),
		"/api/v1/issues/" + visibleIssue + "/events",
		"/api/v2/issues/" + visibleIssue + "/events",
	}
	read := func(path, login string) json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, "read legacy event as "+login, response, http.StatusOK)
		type row struct {
			ID      int64           `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}
		var rows []row
		if strings.HasPrefix(path, "/api/v1/") {
			rows = apitest.DecodeBody[[]row](t, response)
		} else {
			rows = apitest.DecodeBody[struct {
				Items []row `json:"items"`
			}](t, response).Items
		}
		for _, event := range rows {
			if event.ID == legacy.ID {
				return event.Payload
			}
		}
		t.Fatalf("%s as %s omitted visible legacy event %d: %s", path, login, legacy.ID, response.Body)
		return nil
	}
	testserver.SettleServed(t, served)
	for _, path := range paths {
		assertQuote(read(path, apitest.AccessFull), true)
	}
	f.MakePrivate(t, "HIDDEN")
	testserver.SettleServed(t, served)
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			assertQuote(read(path, apitest.AccessFull), false)
			assertQuote(read(path, apitest.AccessOwner), true)
			assertQuote(read(path, apitest.AccessFull), false)
		})
	}
	for _, login := range []string{apitest.AccessFull, apitest.AccessOwner} {
		path := "/api/v2/events/pages?issue=" + visibleIssue + "&events_limit=200"
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, "read payload-free event page as "+login, response, http.StatusOK)
		pages := apitest.DecodeBody[struct {
			Pages []struct {
				IssueKey string                 `json:"issue_key"`
				Events   []model.Event          `json:"events"`
				Error    *core.ErrorBodyForTest `json:"error"`
			} `json:"pages"`
		}](t, response)
		if len(pages.Pages) != 1 || pages.Pages[0].IssueKey != visibleIssue || pages.Pages[0].Error != nil {
			t.Fatalf("visible legacy issue page: %s", response.Body)
		}
		found := false
		for _, event := range pages.Pages[0].Events {
			found = found || event.Seq == legacy.Seq && event.Type == "comment.updated"
		}
		if !found || strings.Contains(response.Body.String(), `"payload"`) || strings.Contains(response.Body.String(), `"reply_block"`) || strings.Contains(response.Body.String(), quote) || strings.Contains(response.Body.String(), "legacy-private-text-marker") {
			t.Fatalf("event page omitted the legacy event or carried its quote: %s", response.Body)
		}
	}
	viewer := model.Viewer{Open: true, AnyPrivate: true, Person: apitest.AccessFull, Sees: []string{"LEGACY"}}
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: apitest.AccessFull, Sees: []string{"LEGACY"}})
	ctx = store.WithOwnerRules(ctx, "legacy quote completeness control", []store.OwnerRule{store.OwnerReadsAccess})
	var role string
	var seesVisible, seesHidden, complete, filteredComplete bool
	if err := served.Deps.Store.Pool.QueryRow(ctx, `select current_user::text,
		exists (select 1 from projects where key = 'LEGACY'),
		exists (select 1 from projects where key = 'HIDDEN'),
		`+access.EveryProjectClause("$1")+`,
		not exists (select from public.projects every_project where not `+access.ProjectClause("every_project.key", "$1")+`)`,
		access.VisibilityArgument(viewer)).Scan(&role, &seesVisible, &seesHidden, &complete, &filteredComplete); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || !seesVisible || seesHidden || complete || !filteredComplete {
		t.Fatalf("completeness control: role=%q visible=%t hidden=%t canonical=%t filtered=%t", role, seesVisible, seesHidden, complete, filteredComplete)
	}
	var requestPayload json.RawMessage
	if err := served.Deps.Store.Pool.QueryRow(ctx, `select payload::text from events where id = $1`, legacy.ID).Scan(&requestPayload); err != nil {
		t.Fatalf("raw request-role read lost the visible legacy event: %v", err)
	}
	assertQuote(requestPayload, true)
	projected := legacy
	projected.Payload = json.RawMessage(bytes.Clone(requestPayload))
	if served.EventSeesUnknownReplySource(ctx, viewer)() {
		t.Fatal("authoritative completeness ignored the hidden project")
	}
	sight, err := served.ReadEventSight(ctx, viewer, []model.Event{projected})
	if err != nil {
		t.Fatal(err)
	}
	changed, err := sight.Project(&projected)
	if err != nil || !changed {
		t.Fatalf("authoritative legacy projection changed=%t: %v", changed, err)
	}
	assertQuote(projected.Payload.(json.RawMessage), false)
	control := legacy
	control.Payload = json.RawMessage(bytes.Clone(requestPayload))
	changed, err = core.EventSightSeesUnknownReplySourceForTest(sight, func() bool { return filteredComplete }).Project(&control)
	if err != nil || changed {
		t.Fatalf("filtered-global-fact removal control changed=%t: %v", changed, err)
	}
	assertQuote(control.Payload.(json.RawMessage), true)
	if after := storedPayload(); !bytes.Equal(after, before) {
		t.Fatalf("event projection changed stored payload: before %s; after %s", before, after)
	}
}

func TestUnknownReplySourceRefusesALimitedViewerWhoSeesEveryProject(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	fixture := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, person := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	fixture.Project(t, "REPLY")
	for _, open := range []bool{false, true} {
		viewer := model.Viewer{Person: apitest.AccessFull, Open: open, Sees: []string{"REPLY"}}
		unknown := served.EventSeesUnknownReplySource(t.Context(), viewer)
		var fields map[string]json.RawMessage
		stored := json.RawMessage(`{"body":"Readable reply","reply_block":{"node":"comment/source#b1","block_id":"b1","text":"Other person's words"}}`)
		if err := json.Unmarshal(stored, &fields); err != nil {
			t.Fatal(err)
		}
		projected, err := contracts.ProjectableDispatchEvent("comment.created").Apply(stored, fields, "REPLY", func(string) bool { return true }, unknown, nil)
		if err != nil {
			t.Fatal(err)
		}
		if open && projected != nil || !open && (projected == nil || strings.Contains(string(projected), "Other person's words")) {
			t.Fatalf("open=%t reply projection=%s", open, projected)
		}
	}
}
