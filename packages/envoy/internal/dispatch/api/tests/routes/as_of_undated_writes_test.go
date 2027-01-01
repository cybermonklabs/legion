//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commentAnchorEvents(t *testing.T, database *store.Store, id string, afterID int64) []bool {
	t.Helper()
	var orphaned []bool
	for _, event := range apitest.StoredCommentEvents(t, database, id, afterID) {
		if event.EventType != "comment.anchor_refreshed" {
			continue
		}
		anchor, _ := event.Payload["anchor"].(map[string]any)
		flag, _ := anchor["orphaned"].(bool)
		orphaned = append(orphaned, flag)
	}
	return orphaned
}

func TestAnAnchorOrphanedWithNoEventThatDatesItIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	documentService, handler, database, served := testserver.BrowserDocumentServer(t)
	world := &testserver.AsOfThreadWorld{Handler: handler, Served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.Settle(t)
		return apitest.DatabaseCut(t, database)
	}
	orphanedAt := func(t *testing.T, target string, cut asof.Cut, path ...string) (bool, []string) {
		t.Helper()
		doc, absent := world.ReadAt(t, target, cut)
		flag, ok := apitest.MemberOf(doc, path...)
		if !ok {
			t.Fatalf("GET %s at the cut holds no %s: %v", target, strings.Join(path, "/"), doc)
		}
		return flag.(bool), absent
	}

	t.Run("an accept that finds the mark gone dates the orphaning with its event", func(t *testing.T) {
		const words = "zarquonaccept"
		issue := apitest.CreateInteractionIssue(t, handler, "AOAA", "Accepted at a 409", "The "+words+" brown fox")
		apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-accept",
			Attrs: apitest.BrowserSuggestionAttrs("m-accept", "user:alice", "insert"),
		}, words+" ")
		suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body":       "Add this word.",
			"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-accept"},
			"suggestion": map[string]string{"replace_with": words + " "},
		}, "alice")
		apitest.WriteBrowserDocument(t, documentService, issue.PrimaryArtifactID, "The brown fox\n")
		before := takeCut()
		beforeAccept := apitest.LastEventID(t, database)
		accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice")
		if accepted.Code != http.StatusConflict || !strings.Contains(accepted.Body.String(), `"code":"ANCHOR_ORPHANED"`) {
			t.Fatalf("accept a suggestion whose mark is gone: status=%d body=%s, want 409 ANCHOR_ORPHANED", accepted.Code, accepted.Body.String())
		}
		if refreshed := commentAnchorEvents(t, database, suggestion.ID, beforeAccept); !slices.Equal(refreshed, []bool{true}) {
			t.Fatalf("the 409 committed the comment.anchor_refreshed events with orphaned %v, want one, orphaned", refreshed)
		}
		after := takeCut()
		target := "/api/v1/comments/" + suggestion.ID
		if flag, absent := orphanedAt(t, target, before, "comment", "anchor", "orphaned"); flag || apitest.NamedAbsent(absent, "/comment/anchor/orphaned") {
			t.Errorf("at a cut before the 409 the anchor reads orphaned %v, with %v absent; want not orphaned, and given", flag, absent)
		}
		if flag, absent := orphanedAt(t, target, after, "comment", "anchor", "orphaned"); !flag || apitest.NamedAbsent(absent, "/comment/anchor/orphaned") {
			t.Errorf("at a cut after the 409 the anchor reads orphaned %v, with %v absent; want orphaned, and given", flag, absent)
		}
	})

	t.Run("an anchor refresh dates the orphaning with its event", func(t *testing.T) {
		issue := apitest.CreateInteractionIssue(t, handler, "AOAB", "Orphaned by a refresh", "The quick brown fox")
		anchored := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Look here.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
		}, "alice")
		before := takeCut()
		beforeWrite := apitest.LastEventID(t, database)
		if _, err := apitest.ReplaceDocumentText(database, documentService, issue.PrimaryArtifactID, "The quick fox", model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("take the anchored words out of the document: %v", err)
		}
		if refreshed := commentAnchorEvents(t, database, anchored.ID, beforeWrite); !slices.Equal(refreshed, []bool{true}) {
			t.Fatalf("the document write committed the comment.anchor_refreshed events with orphaned %v, want one, orphaned", refreshed)
		}
		after := takeCut()
		target := "/api/v1/issues/" + issue.Key + "/comments"
		if flag, absent := orphanedAt(t, target, before, "0", "anchor", "orphaned"); flag || apitest.NamedAbsent(absent, "/0/anchor/orphaned") {
			t.Errorf("at a cut before the refresh the anchor reads orphaned %v, with %v absent; want not orphaned, and given", flag, absent)
		}
		if flag, absent := orphanedAt(t, target, after, "0", "anchor", "orphaned"); !flag || apitest.NamedAbsent(absent, "/0/anchor/orphaned") {
			t.Errorf("at a cut after the refresh the anchor reads orphaned %v, with %v absent; want orphaned, and given", flag, absent)
		}
	})

	t.Run("an orphaning with no event, then a delete, is named absent", func(t *testing.T) {
		issue := apitest.CreateInteractionIssue(t, handler, "AOAC", "Orphaned by an old 409", "The quick brown fox")
		anchored := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Look here.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
		}, "alice")
		if _, err := database.Pool.Exec(context.Background(), `
			update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
		`, anchored.ID); err != nil {
			t.Fatalf("orphan the anchor as an old 409 did: %v", err)
		}
		cut := takeCut()
		requireLeftOut := func(t *testing.T, when string) {
			t.Helper()
			for _, read := range []struct{ target, member string }{
				{"/api/v1/comments/" + anchored.ID, "/comment/anchor/orphaned"},
				{"/api/v1/issues/" + issue.Key + "/comments", "/0/anchor/orphaned"},
			} {
				doc, absent := world.ReadAt(t, read.target, cut)
				path := strings.Split(strings.TrimPrefix(read.member, "/"), "/")
				if !apitest.NamedAbsent(absent, read.member) {
					t.Errorf("%s: GET %s at the cut names %v absent, want %s among them", when, read.target, absent, read.member)
				}
				if _, held := apitest.MemberOf(doc, path...); held {
					t.Errorf("%s: GET %s at the cut gives %s, which no record dates", when, read.target, read.member)
				}
				if _, held := apitest.MemberOf(doc, path[:len(path)-1]...); !held {
					t.Errorf("%s: GET %s at the cut gives no anchor at %s: %v", when, read.target, read.member, doc)
				}
			}
		}
		requireLeftOut(t, "before the delete")
		apitest.DeleteThreadComment(t, handler, anchored.ID, "alice")
		world.Settle(t)
		requireLeftOut(t, "after the delete")
	})
}

func elementWhere(list any, value string, key ...string) int {
	elements, _ := list.([]any)
	for index, element := range elements {
		if member, _ := apitest.MemberOf(element, key...); member == value {
			return index
		}
	}
	return -1
}

func TestAnAsksWordingARestoreChangedIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	_, handler, database, served := testserver.BrowserDocumentServer(t)
	world := &testserver.AsOfThreadWorld{Handler: handler, Served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.Settle(t)
		return apitest.DatabaseCut(t, database)
	}
	wording := []string{"/ask/question", "/ask/options", "/ask/multiple", "/ask/urgency"}

	issue := apitest.CreateInteractionIssue(t, handler, "AOWR", "Restored wording", "A spec")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	answered := apitest.AnswerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	if tag, err := database.Pool.Exec(context.Background(), `
		update events set published_destinations = array[$2::text], published_at = now()
		where type = 'ask.answered' and payload->>'id' = $1
	`, ask.ID, contracts.LegacyAgentSubject(apitest.AsOfAgentSession)); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the answer delivered to the asking session: %s, %v", tag, err)
	}
	beforeRewording := takeCut()

	reworded := answered
	reworded.Question = "Ship on Tuesday?"
	reworded.Options = []model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}}
	options, err := json.Marshal(reworded.Options)
	if err != nil {
		t.Fatalf("encode the rewording's options: %v", err)
	}
	decided, err := json.Marshal(answered.Options)
	if err != nil {
		t.Fatalf("encode the decided options: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid
	`, ask.ID, reworded.Question, options); err != nil {
		t.Fatalf("reword the decided ask's row: %v", err)
	}
	apitest.AppendAskEventAsAnEarlierRelease(t, database, issue.Key, "ask.edited", model.NewAskEditEventPayload(
		reworded, asks.Ask(answered).Previous(), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, model.ReferenceChanges{}, ""))
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set (question, options) = (select $2::text, $3::jsonb) where id = $1::uuid
	`, ask.ID, answered.Question, decided); err != nil {
		t.Fatalf("restore the decided wording as an earlier release did, with no event: %v", err)
	}
	afterRestore := takeCut()

	target := "/api/v1/asks/" + ask.ID
	doc, absent := world.ReadAt(t, target, afterRestore)
	for _, member := range append(slices.Clone(wording), "/ask/revision", "/ask/options/0/id", "/ask/answer/id") {
		if !apitest.NamedAbsent(absent, member) {
			t.Errorf("at a cut after the restore the ask read names %v absent, want %s among them", absent, member)
		}
	}
	for _, member := range wording {
		if value, held := apitest.MemberOf(doc, strings.Split(strings.TrimPrefix(member, "/"), "/")...); held {
			t.Errorf("at a cut after the restore the ask read gives %s = %v, which no record gives", member, value)
		}
	}
	if apitest.NamedAbsent(absent, "/ask/question_tree") {
		t.Errorf("at a cut after the restore the ask read with no display trees names %v absent, the question's tree among them, which it does not hold", absent)
	}
	if question, _ := apitest.MemberOf(world.ReadNow(t, target), "ask", "question"); question != "Ship on Monday?" {
		t.Errorf("the present ask reads the question %v, want the restored one", question)
	}

	doc, absent = world.ReadAt(t, target, beforeRewording)
	if question, _ := apitest.MemberOf(doc, "ask", "question"); question != "Ship on Monday?" {
		t.Errorf("at a cut before the rewording the ask reads the question %v, want the decided one", question)
	}
	for _, member := range wording {
		if apitest.NamedAbsent(absent, member) {
			t.Errorf("at a cut before the rewording the ask read names %s absent, which the edit's previous wording gives", member)
		}
	}

	t.Run("the ask read with display trees leaves out the question's tree", func(t *testing.T) {
		doc, absent := world.ReadTreesAt(t, target, afterRestore)
		if !apitest.NamedAbsent(absent, "/ask/question_tree") {
			t.Errorf("at a cut after the restore the ask read with trees names %v absent, want /ask/question_tree among them", absent)
		}
		if tree, held := apitest.MemberOf(doc, "ask", "question_tree"); held {
			t.Errorf("at a cut after the restore the ask read with trees gives the question's tree %v, which no record gives", tree)
		}
		doc, absent = world.ReadTreesAt(t, target, beforeRewording)
		if _, held := apitest.MemberOf(doc, "ask", "question_tree"); !held || apitest.NamedAbsent(absent, "/ask/question_tree") {
			t.Errorf("at a cut before the rewording the ask read with trees holds the question's tree %t, with %v absent; want it given", held, absent)
		}
	})

	agentAnswers := func(t *testing.T, answers string) {
		askAt := func(t *testing.T, cut asof.Cut, trees bool) (question any, held bool, tree any, treeHeld bool, at string, absent []string) {
			t.Helper()
			read := world.ReadAt
			if trees {
				read = world.ReadTreesAt
			}
			doc, absent := read(t, answers, cut)
			items, _ := apitest.MemberOf(doc, "items")
			index := elementWhere(items, ask.ID, "ask", "id")
			if index < 0 {
				t.Fatalf("at the cut %s the asking session's answers (trees %t) hold no item on the ask: %v", cut, trees, doc)
			}
			item := strconv.Itoa(index)
			question, held = apitest.MemberOf(doc, "items", item, "ask", "question")
			tree, treeHeld = apitest.MemberOf(doc, "items", item, "ask", "question_tree")
			return question, held, tree, treeHeld, "/items/" + item + "/ask", absent
		}
		if question, held, _, _, at, absent := askAt(t, afterRestore, false); held || !apitest.NamedAbsent(absent, at+"/question") {
			t.Errorf("at a cut after the restore the session's answers give the ask's question %v (%t), with %v absent; want it left out, and %s named",
				question, held, absent, at+"/question")
		} else if apitest.NamedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut after the restore the session's answers with no display trees name %v absent, the question's tree among them, which they do not hold", absent)
		}
		if question, _, _, _, at, absent := askAt(t, beforeRewording, false); question != "Ship on Monday?" || apitest.NamedAbsent(absent, at+"/question") {
			t.Errorf("at a cut before the rewording the session's answers give the ask's question %v, with %v absent; want the decided one, given", question, absent)
		}
		if question, held, tree, treeHeld, at, absent := askAt(t, afterRestore, true); held || treeHeld ||
			!apitest.NamedAbsent(absent, at+"/question") || !apitest.NamedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut after the restore the session's answers with trees give the ask's question %v (%t) and its tree %v (%t), with %v absent; "+
				"want both left out, and %s and %s named", question, held, tree, treeHeld, absent, at+"/question", at+"/question_tree")
		}
		if question, _, tree, treeHeld, at, absent := askAt(t, beforeRewording, true); question != "Ship on Monday?" || !treeHeld ||
			apitest.NamedAbsent(absent, at+"/question") || apitest.NamedAbsent(absent, at+"/question_tree") {
			t.Errorf("at a cut before the rewording the session's answers with trees give the ask's question %v and its tree %v (%t), with %v absent; "+
				"want the decided one and its tree, given", question, tree, treeHeld, absent)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run("an agent's answers leave out the question of the answered ask, "+version, func(t *testing.T) {
			agentAnswers(t, "/api/"+version+"/agents/"+apitest.AsOfAgentSession+"/answers")
		})
	}

	wordSearch := func(t *testing.T, search, hits string) {
		apitest.FillTextVersionsPast(t, database, afterRestore)
		for _, trees := range []bool{false, true} {
			read := world.ReadAt
			if trees {
				read = world.ReadTreesAt
			}
			doc, absent := read(t, search, afterRestore)
			results, _ := apitest.MemberOf(doc, hits)
			index := elementWhere(results, ask.ID, "id")
			if index < 0 {
				t.Fatalf("the search at a cut after the restore (trees %t) does not find the ask by the wording of its newest event: %v", trees, doc)
			}
			hit := strconv.Itoa(index)
			if snippet, held := apitest.MemberOf(doc, hits, hit, "snippet"); held || !apitest.NamedAbsent(absent, "/"+hits+"/"+hit+"/snippet") {
				t.Errorf("the search at a cut after the restore (trees %t) gives the ask hit's snippet %v (%t), with %v absent; want it left out, and named",
					trees, snippet, held, absent)
			}
			tree, held := apitest.MemberOf(doc, hits, hit, "snippet_tree")
			switch named := apitest.NamedAbsent(absent, "/"+hits+"/"+hit+"/snippet_tree"); {
			case trees && (held || !named):
				t.Errorf("the search with trees at a cut after the restore gives the ask hit's snippet tree %v (%t), with %v absent; want it left out, and named",
					tree, held, absent)
			case !trees && named:
				t.Errorf("the search with no trees at a cut after the restore names %v absent, the snippet tree among them, which it does not hold", absent)
			}
		}
	}
	for path, hits := range map[string]string{"/api/v1/search/results": "results", "/api/v2/search-results": "items"} {
		t.Run("a search for a word of the undone wording leaves out the ask hit's snippet, "+path, func(t *testing.T) {
			wordSearch(t, path+"?"+apitest.Keywords("tuesday").Encode(), hits)
		})
	}

	open := apitest.CreatePartAsk(t, handler, issue.Key, "Ship on Wednesday?",
		map[string]string{"label": "Yes"}, map[string]string{"label": "No"})
	beforeEdit := takeCut()
	if edited := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+open.ID, map[string]any{
		"actor": apitest.SessionActor(), "question": "Ship on Thursday?", "urgency": "high",
	}); edited.Code != http.StatusOK {
		t.Fatalf("edit the open ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	world.Settle(t)
	doc, absent = world.ReadAt(t, "/api/v1/asks/"+open.ID, beforeEdit)
	if question, _ := apitest.MemberOf(doc, "ask", "question"); question != "Ship on Wednesday?" {
		t.Errorf("at a cut before the edit the ask reads the question %v, want the one it had then", question)
	}
	if urgency, _ := apitest.MemberOf(doc, "ask", "urgency"); urgency != "med" {
		t.Errorf("at a cut before the edit the ask reads the urgency %v, want the one it had then", urgency)
	}
	for _, member := range wording {
		if apitest.NamedAbsent(absent, member) {
			t.Errorf("at a cut before the edit the ask read names %s absent, which the edit's previous wording gives", member)
		}
	}
	if !apitest.NamedAbsent(absent, "/ask/revision") {
		t.Errorf("at a cut before the edit the ask read names %v absent, want its revision, which the edit changed", absent)
	}
}

func TestAnAnchorsBlockABackfillPinnedIsNamedAbsentAtTheCut(t *testing.T) {
	t.Parallel()
	documentService, handler, database, served := testserver.BrowserDocumentServer(t)
	world := &testserver.AsOfThreadWorld{Handler: handler, Served: served}
	takeCut := func() asof.Cut {
		t.Helper()
		world.Settle(t)
		return apitest.DatabaseCut(t, database)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "AOBF", "Anchors a backfill pinned",
		"Alpha passage.\n\nBravo passage.\n\nCharlie passage.\n\nDelta passage.\n")
	spec := issue.PrimaryArtifactID

	settleSpec := func(t *testing.T) {
		t.Helper()
		documentService.SettleNow(spec)
		testserver.AwaitSettled(t, database, spec)
	}
	anchored := func(t *testing.T, commentQuote, askQuote string) (model.Comment, model.Ask) {
		t.Helper()
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "On this passage.", "anchor": map[string]any{"artifact": "spec", "quote": commentQuote},
		}, "alice")
		ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Is this passage right?", "anchor": map[string]any{"artifact": "spec", "quote": askQuote},
		}))
		for _, anchor := range []*model.Anchor{comment.Anchor, ask.Anchor} {
			if anchor == nil || anchor.NamesNoBlock() {
				t.Fatalf("a create pinned no block of the anchor %+v, so the backfill would have nothing to write", anchor)
			}
		}
		world.Settle(t)
		settleSpec(t)
		return comment, ask
	}
	makeLegacy := func(t *testing.T, commentID, askID string) {
		t.Helper()
		for _, item := range []struct{ table, id string }{{"comments", commentID}, {"asks", askID}} {
			if _, err := database.Pool.Exec(context.Background(),
				`update `+item.table+` set anchor = anchor - 'block_id' where id = $1`, item.id); err != nil {
				t.Fatalf("take the block id off the %s row: %v", item.table, err)
			}
			if _, err := database.Pool.Exec(context.Background(), `
				update events set payload = jsonb_set(payload, '{anchor}', (payload->'anchor') - 'block_id')
				where payload->>'id' = $1 and jsonb_typeof(payload->'anchor') = 'object'
			`, item.id); err != nil {
				t.Fatalf("take the block id out of the events of the %s row: %v", item.table, err)
			}
		}
	}
	backfill := func(t *testing.T, askBlock string) {
		t.Helper()
		world.Settle(t)
		before := apitest.LastEventID(t, database)
		report, err := documentService.BackfillAnchorBlocks(context.Background())
		if err != nil || report.Comments != 1 {
			t.Fatalf("the backfill pinned %+v (%v), want the one comment that names no block", report, err)
		}
		if tag, err := database.Pool.Exec(context.Background(), `
			update asks set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
			where issue_key = $1 and anchor is not null and anchor->>'block_id' is null
		`, issue.Key, askBlock); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("pin the one ask that names no block as an earlier release did, with no event: %v, %v", tag, err)
		}
		if after := apitest.LastEventID(t, database); after != before {
			t.Fatalf("the backfill appended the events %d to %d, want none", before+1, after)
		}
	}
	presentAnchor := func(t *testing.T, target, object string) map[string]any {
		t.Helper()
		anchor, _ := apitest.MemberOf(world.ReadNow(t, target), object, "anchor")
		given, ok := anchor.(map[string]any)
		if !ok {
			t.Fatalf("the present read of %s gives the anchor %s", target, apitest.AbbreviateValue(anchor))
		}
		return given
	}
	eventBlockID := func(t *testing.T, id, kind, want string) {
		t.Helper()
		var blockID *string
		if err := database.Pool.QueryRow(context.Background(), `
			select payload->'anchor'->>'block_id' from events where payload->>'id' = $1 and type = $2 order by id desc limit 1
		`, id, kind).Scan(&blockID); err != nil {
			t.Fatalf("read the anchor of the %s of %s: %v", kind, id, err)
		}
		if got := core.DerefForTest(blockID); got != want {
			t.Fatalf("the %s of %s carries the block id %q, want %q", kind, id, got, want)
		}
	}
	without := func(anchor map[string]any) map[string]any {
		left := maps.Clone(anchor)
		delete(left, "block_id")
		return left
	}
	with := func(anchor map[string]any, blockID any) map[string]any {
		given := maps.Clone(anchor)
		given["block_id"] = blockID
		return given
	}

	type itemRead struct {
		target string
		object string
		list   []string
	}
	commentReads := func(id string) []itemRead {
		return []itemRead{
			{target: "/api/v1/comments/" + id, object: "comment"},
			{target: "/api/v1/issues/" + issue.Key + "/comments"},
		}
	}
	askReads := func(id string, open bool) []itemRead {
		reads := []itemRead{
			{target: "/api/v1/asks/" + id, object: "ask"},
			{target: "/api/v1/issues/" + issue.Key + "/asks"},
		}
		if open {
			reads = append(reads, itemRead{target: "/api/v1/issues/" + issue.Key, list: []string{"open_asks"}})
		}
		return reads
	}
	type blockAtTheCut int
	const (
		blockUnknown blockAtTheCut = iota
		blockGiven
		blockNone
	)
	requireAnchor := func(t *testing.T, cut asof.Cut, read itemRead, id string, want map[string]any, block blockAtTheCut) {
		t.Helper()
		doc, absent := world.ReadAt(t, read.target, cut)
		place := []string{read.object}
		headerPlace := "/" + read.object
		if read.object == "" {
			list, _ := apitest.MemberOf(doc, read.list...)
			index := elementWhere(list, id, "id")
			if index < 0 {
				t.Fatalf("GET %s at the cut lists no item %s: %s", read.target, id, apitest.AbbreviateValue(doc))
			}
			place = append(slices.Clone(read.list), strconv.Itoa(index))
			headerPlace = "/" + strings.Join(append(slices.Clone(read.list), "*"), "/")
		}
		pointer := "/" + strings.Join(place, "/")
		var named []string
		if block == blockUnknown {
			named = append(named, headerPlace+"/anchor/block_id")
		}
		if read.object != "" && block != blockNone {
			named = append(named, headerPlace+"/anchor_block")
		}
		var got []string
		for _, member := range absent {
			if strings.Contains(member, "/anchor") {
				got = append(got, member)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, named) {
			t.Errorf("GET %s at the cut names %v of its anchors absent, want %v", read.target, got, named)
		}
		if anchor, _ := apitest.MemberOf(doc, append(slices.Clone(place), "anchor")...); !reflect.DeepEqual(anchor, want) {
			t.Errorf("GET %s at the cut gives %s/anchor %s, want %s", read.target, pointer, apitest.AbbreviateValue(anchor), apitest.AbbreviateValue(want))
		}
		if read.object == "" {
			return
		}
		if value, held := apitest.MemberOf(doc, read.object, "anchor_block"); held {
			t.Errorf("GET %s at the cut gives %s/anchor_block %s, which only the live document gives", read.target, pointer, apitest.AbbreviateValue(value))
		}
	}

	comment, ask := anchored(t, "Alpha passage", "Bravo passage")
	makeLegacy(t, comment.ID, ask.ID)
	beforeThePin := takeCut()
	backfill(t, *ask.Anchor.BlockID)
	commentAnchor := presentAnchor(t, "/api/v1/comments/"+comment.ID, "comment")
	askAnchor := presentAnchor(t, "/api/v1/asks/"+ask.ID, "ask")
	if commentAnchor["block_id"] != *comment.Anchor.BlockID || askAnchor["block_id"] != *ask.Anchor.BlockID {
		t.Fatalf("after the backfill the rows' anchors read %s and %s, want the blocks %s and %s that the creates pinned",
			apitest.AbbreviateValue(commentAnchor), apitest.AbbreviateValue(askAnchor), *comment.Anchor.BlockID, *ask.Anchor.BlockID)
	}
	for _, read := range []struct{ target, object string }{
		{"/api/v1/comments/" + comment.ID, "comment"},
		{"/api/v1/asks/" + ask.ID, "ask"},
	} {
		if place, _ := apitest.MemberOf(world.ReadNow(t, read.target), read.object, "anchor_block"); place == nil {
			t.Fatalf("the present read of %s gives no place of the pinned block", read.target)
		}
	}

	t.Run("a pin after the cut with no event since", func(t *testing.T) {
		doc, absent := world.ReadAt(t, "/api/v1/comments/"+comment.ID, beforeThePin)
		slices.Sort(absent)
		if want := []string{"/comment/anchor/block_id", "/comment/anchor_block"}; !slices.Equal(absent, want) {
			t.Errorf("the comment's read at the cut names %v absent, want exactly %v", absent, want)
		}
		if body, _ := apitest.MemberOf(doc, "comment", "body"); body != "On this passage." {
			t.Errorf("the comment's read at the cut gives the body %v, want the one it had then", body)
		}
		for _, read := range commentReads(comment.ID) {
			requireAnchor(t, beforeThePin, read, comment.ID, without(commentAnchor), blockUnknown)
		}
		for _, read := range askReads(ask.ID, true) {
			requireAnchor(t, beforeThePin, read, ask.ID, without(askAnchor), blockUnknown)
		}
	})

	afterThePin := takeCut()
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{}, "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	afterTheResolves := takeCut()
	eventBlockID(t, comment.ID, "comment.resolved", *comment.Anchor.BlockID)
	eventBlockID(t, ask.ID, "ask.resolved", *ask.Anchor.BlockID)

	t.Run("a pin before the cut with a resolve after it", func(t *testing.T) {
		for _, cut := range []asof.Cut{beforeThePin, afterThePin} {
			for _, read := range commentReads(comment.ID) {
				requireAnchor(t, cut, read, comment.ID, without(commentAnchor), blockUnknown)
			}
			for _, read := range askReads(ask.ID, true) {
				requireAnchor(t, cut, read, ask.ID, without(askAnchor), blockUnknown)
			}
		}
	})

	t.Run("a cut whose own event names the block", func(t *testing.T) {
		for _, read := range commentReads(comment.ID) {
			requireAnchor(t, afterTheResolves, read, comment.ID, commentAnchor, blockGiven)
		}
		for _, read := range askReads(ask.ID, false) {
			requireAnchor(t, afterTheResolves, read, ask.ID, askAnchor, blockGiven)
		}
	})

	second, secondAsk := anchored(t, "Charlie passage", "Delta passage")
	beforeTheResolves := takeCut()
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/comments/"+second.ID+"/resolve", map[string]any{}, "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+secondAsk.ID+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	settleSpec(t)
	world.Settle(t)
	makeLegacy(t, second.ID, secondAsk.ID)
	eventBlockID(t, second.ID, "comment.resolved", "")
	eventBlockID(t, secondAsk.ID, "ask.resolved", "")
	backfill(t, *secondAsk.Anchor.BlockID)
	secondAnchor := presentAnchor(t, "/api/v1/comments/"+second.ID, "comment")
	secondAskAnchor := presentAnchor(t, "/api/v1/asks/"+secondAsk.ID, "ask")
	if secondAnchor["block_id"] != *second.Anchor.BlockID || secondAskAnchor["block_id"] != *secondAsk.Anchor.BlockID {
		t.Fatalf("after the backfill the rows' anchors read %s and %s, want the blocks %s and %s that the creates pinned",
			apitest.AbbreviateValue(secondAnchor), apitest.AbbreviateValue(secondAskAnchor), *second.Anchor.BlockID, *secondAsk.Anchor.BlockID)
	}

	t.Run("a pin after the next event", func(t *testing.T) {
		for _, read := range commentReads(second.ID) {
			requireAnchor(t, beforeTheResolves, read, second.ID, with(secondAnchor, nil), blockNone)
		}
		for _, read := range askReads(secondAsk.ID, true) {
			requireAnchor(t, beforeTheResolves, read, secondAsk.ID, with(secondAskAnchor, nil), blockNone)
		}
	})
}

func TestAPastListOfCommentsIsSentAgainWhenItLeavesOutAnotherMember(t *testing.T) {
	t.Parallel()
	w := newClearedAnchorWorld(t, "TAGS", "A list of comments that leaves out a member")
	document := testserver.UploadProjectDocument(t, w.handler, "TAGS", "Notes.md", clearedAnchorSpec)
	noted := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": "On Alpha.", "anchor": map[string]any{"artifact": document, "quote": "Alpha"}}, "alice")
	comments := []model.Comment{
		w.comment(t, "Alpha"),
		apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "the comment on the project's document", noted, http.StatusCreated)),
	}
	for _, comment := range comments {
		w.legacy(t, "comments", comment.ID)
	}
	cut := w.cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	read := func(target, etag string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		return response
	}
	lists := map[string]string{
		"/api/v1/issues/" + w.key + "/comments":       "/*",
		"/api/v1/artifacts/" + document + "/comments": "/*",
		"/api/v2/artifacts/" + document + "/comments": "/items/*",
	}
	first := map[string]*httptest.ResponseRecorder{}
	for target := range lists {
		first[target] = apitest.WantStatus(t, "GET "+target+" at the cut", read(target, ""), http.StatusOK)
		if same := read(target, first[target].Header().Get("ETag")); same.Code != http.StatusNotModified {
			t.Errorf("GET %s at the cut with the ETag of its answer: status=%d body=%s, want 304", target, same.Code, same.Body.String())
		}
	}
	for _, comment := range comments {
		w.pinWithNoEvent(t, "comments", comment.ID, *comment.Anchor.BlockID)
	}
	for target, under := range lists {
		again := read(target, first[target].Header().Get("ETag"))
		absent := apitest.AbsentPointers(again.Header().Get(contracts.DispatchAsOfAbsentHeader))
		if again.Code != http.StatusOK || again.Body.String() == first[target].Body.String() || !slices.Contains(absent, under+"/anchor/block_id") {
			t.Errorf("GET %s at the cut with the ETag of an answer that gave %s/anchor/block_id: status=%d, absent %v, body=%s; want 200 without that member",
				target, under, again.Code, absent, again.Body.String())
			continue
		}
		if same := read(target, again.Header().Get("ETag")); same.Code != http.StatusNotModified {
			t.Errorf("GET %s at the cut with the ETag of its second answer: status=%d body=%s, want 304", target, same.Code, same.Body.String())
		}
	}
}

const clearedAnchorSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

type itemAtTheCut struct{ target, object string }

func commentAtTheCut(id string) itemAtTheCut {
	return itemAtTheCut{"/api/v1/comments/" + id, "comment"}
}

func askAtTheCut(id string) itemAtTheCut { return itemAtTheCut{"/api/v1/asks/" + id, "ask"} }

type clearedAnchorWorld struct {
	world     *testserver.AsOfThreadWorld
	documents *docs.Service
	database  *store.Store
	handler   http.Handler
	key, spec string
}

func newClearedAnchorWorld(t *testing.T, project, title string) *clearedAnchorWorld {
	t.Helper()
	documents, handler, database, served := testserver.BrowserDocumentServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, project, title, clearedAnchorSpec)
	return &clearedAnchorWorld{
		world: &testserver.AsOfThreadWorld{Handler: handler, Served: served}, documents: documents,
		database: database, handler: handler, key: issue.Key, spec: issue.PrimaryArtifactID,
	}
}

func (w *clearedAnchorWorld) comment(t *testing.T, quote string) model.Comment {
	t.Helper()
	created := apitest.CreateThreadComment(t, w.handler, w.key, map[string]any{
		"body": "On " + quote + ".", "anchor": map[string]any{"artifact": "spec", "quote": quote},
	}, "alice")
	if created.Anchor.NamesNoBlock() {
		t.Fatalf("the create of the comment on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

func (w *clearedAnchorWorld) ask(t *testing.T, quote string) model.Ask {
	t.Helper()
	created := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, w.handler, http.MethodPost,
		"/api/v1/issues/"+w.key+"/asks", map[string]any{
			"question": "Is " + quote + " right?", "anchor": map[string]any{"artifact": "spec", "quote": quote},
		}))
	if created.Anchor.NamesNoBlock() {
		t.Fatalf("the create of the ask on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

func (w *clearedAnchorWorld) edit(t *testing.T, what string, ops ...map[string]any) {
	t.Helper()
	response := apitest.EditDocument(t, w.handler, w.spec, map[string]any{
		"ops": ops, "precondition": apitest.UploadBase(t, w.handler, w.spec),
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func (w *clearedAnchorWorld) deleteTheBlock(t *testing.T, id string) {
	t.Helper()
	w.edit(t, "delete the anchored block", map[string]any{"op": "delete", "block": id})
}

func (w *clearedAnchorWorld) editBody(t *testing.T, id, body string) {
	t.Helper()
	apitest.AsOfWrite(t, w.handler, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, "alice")
}

func (w *clearedAnchorWorld) settleSpec(t *testing.T) {
	t.Helper()
	w.documents.SettleNow(w.spec)
	testserver.AwaitSettled(t, w.database, w.spec)
}

func (w *clearedAnchorWorld) cut(t *testing.T) asof.Cut {
	t.Helper()
	w.world.Settle(t)
	return apitest.DatabaseCut(t, w.database)
}

func (w *clearedAnchorWorld) peer(t *testing.T) *apitest.SyncedPeer {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, w.documents, w.spec)
	testcleanup.Add(t, peer.Close)
	return peer
}

func (w *clearedAnchorWorld) peerEdit(t *testing.T, peer *apitest.SyncedPeer, change func(*pmdoc.Node) error) {
	t.Helper()
	peer.Edit(t, change)
	peer.Barrier(t)
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the document to owe a settlement for the peer's update (its pending settlement rows)", func() (int, bool) {
			var pending int
			if err := w.database.Pool.QueryRow(context.Background(),
				`select count(*) from doc_settlements_pending where artifact_id = $1`, w.spec).Scan(&pending); err != nil {
				t.Fatalf("count the document's pending settlements: %v", err)
			}
			return pending, pending > 0
		})
	w.settleSpec(t)
}

func (w *clearedAnchorWorld) legacy(t *testing.T, table, id string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = anchor - 'block_id' where id = $1`, id); err != nil {
		t.Fatalf("take the block id off the %s row: %v", table, err)
	}
	if _, err := w.database.Pool.Exec(context.Background(), `
		update events set payload = jsonb_set(payload, '{anchor}', (payload->'anchor') - 'block_id')
		where payload->>'id' = $1 and jsonb_typeof(payload->'anchor') = 'object'
	`, id); err != nil {
		t.Fatalf("take the block id out of the events of the %s row: %v", table, err)
	}
}

func (w *clearedAnchorWorld) orphanWithNoEvent(t *testing.T, table, id string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1`, id); err != nil {
		t.Fatalf("orphan the %s row as an old 409 did: %v", table, err)
	}
}

func (w *clearedAnchorWorld) pinWithNoEvent(t *testing.T, table, id, block string) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(),
		`update `+table+` set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true) where id = $1`,
		id, block); err != nil {
		t.Fatalf("pin the %s row as the base's backfill did: %v", table, err)
	}
}

func (w *clearedAnchorWorld) backfill(t *testing.T) {
	t.Helper()
	w.world.Settle(t)
	before := apitest.LastEventID(t, w.database)
	report, err := w.documents.BackfillAnchorBlocks(context.Background())
	if err != nil || report.Comments != 1 {
		t.Fatalf("the backfill pinned %+v (%v), want the one comment that names no block", report, err)
	}
	if after := apitest.LastEventID(t, w.database); after != before {
		t.Fatalf("the backfill appended the events %d to %d, want none", before+1, after)
	}
}

func (w *clearedAnchorWorld) requireNoBlockAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.ReadAt(t, item.target, cut)
	value, given := apitest.MemberOf(doc, item.object, "anchor", "block_id")
	if !given || value != nil || apitest.NamedAbsent(absent, "/"+item.object+"/anchor/block_id") {
		t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want the null id, given",
			when, item.target, apitest.AbbreviateValue(value), given, absent)
	}
	if place, held := apitest.MemberOf(doc, item.object, "anchor_block"); held {
		t.Errorf("%s: %s names the block %s, want none", when, item.target, apitest.AbbreviateValue(place))
	}
}

func (w *clearedAnchorWorld) requireBlockLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.ReadAt(t, item.target, cut)
	value, given := apitest.MemberOf(doc, item.object, "anchor", "block_id")
	if given || !apitest.NamedAbsent(absent, "/"+item.object+"/anchor/block_id") {
		t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want it left out and named",
			when, item.target, apitest.AbbreviateValue(value), given, absent)
	}
}

func (w *clearedAnchorWorld) requireHeldOrLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut, held string) {
	t.Helper()
	doc, absent := w.world.ReadAt(t, item.target, cut)
	value, given := apitest.MemberOf(doc, item.object, "anchor", "block_id")
	leftOut := apitest.NamedAbsent(absent, "/"+item.object+"/anchor/block_id")
	if (given && value == held) || (!given && leftOut) {
		return
	}
	t.Errorf("%s: %s gives block_id %s (given=%t), with %v absent; want the %q it held then, or the id left out",
		when, item.target, apitest.AbbreviateValue(value), given, absent, held)
}

func (w *clearedAnchorWorld) requireOrphanedAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut, want bool) {
	t.Helper()
	doc, absent := w.world.ReadAt(t, item.target, cut)
	value, given := apitest.MemberOf(doc, item.object, "anchor", "orphaned")
	if !given || value != want || apitest.NamedAbsent(absent, "/"+item.object+"/anchor/orphaned") {
		t.Errorf("%s: %s gives orphaned %v (given=%t), with %v absent; want %t, given",
			when, item.target, value, given, absent, want)
	}
}

func (w *clearedAnchorWorld) requireOrphanedLeftOutAtTheCut(t *testing.T, when string, item itemAtTheCut, cut asof.Cut) {
	t.Helper()
	doc, absent := w.world.ReadAt(t, item.target, cut)
	value, given := apitest.MemberOf(doc, item.object, "anchor", "orphaned")
	if given || !apitest.NamedAbsent(absent, "/"+item.object+"/anchor/orphaned") {
		t.Errorf("%s: %s gives orphaned %v (given=%t), with %v absent; want it left out and named",
			when, item.target, value, given, absent)
	}
}

func markedParagraphs(markID, words string, across bool) func(*pmdoc.Node) error {
	return func(tree *pmdoc.Node) error {
		marked := func(text string) *pmdoc.Node {
			return &pmdoc.Node{Type: "text", Text: text, Marks: []pmdoc.Mark{{
				Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(markID)}},
			}}}
		}
		first := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Restored "}, marked(words),
		}}
		tree.Children = append(tree.Children, first)
		if across {
			tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
				marked("Tail"), {Type: "text", Text: " of the restored words."},
			}})
		}
		return nil
	}
}

func TestAnOrphansClearedBlockIDReadsAtEachCut(t *testing.T) {
	t.Parallel()

	t.Run("the clear, then a callout under the deleted block's id", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCA", "An orphan's cleared block")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		beforeTheClear := world.cut(t)

		world.deleteTheBlock(t, held)
		afterTheClear := world.cut(t)
		world.edit(t, "write a callout under the deleted block's id",
			map[string]any{"op": "insert", "markdown": apitest.CalloutHolding(held, "beta"), "after": "end"})
		afterTheInsert := world.cut(t)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireHeldOrLeftOutAtTheCut(t, "at a cut before the clear", item, beforeTheClear, held)
			world.requireNoBlockAtTheCut(t, "at a cut after the clear", item, afterTheClear)
			world.requireNoBlockAtTheCut(t, "at a cut after the callout was written", item, afterTheInsert)
		}
	})

	t.Run("the clear, then the mark restored", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCB", "A mark restored after the clear")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		afterTheClear := world.cut(t)

		world.peerEdit(t, world.peer(t), markedParagraphs(comment.Anchor.MarkID, "beta", false))

		world.requireNoBlockAtTheCut(t, "at a cut between the clear and the restoration",
			commentAtTheCut(comment.ID), afterTheClear)
	})

	t.Run("a backfill's pin, then the clear", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCC", "A pin a backfill wrote, then the clear")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.legacy(t, "asks", ask.ID)
		world.backfill(t)
		world.pinWithNoEvent(t, "asks", ask.ID, *ask.Anchor.BlockID)
		afterThePin := world.cut(t)

		world.deleteTheBlock(t, held)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin)
		}
	})

	t.Run("a legacy orphan pinned with no event, then the clear", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCD", "A legacy orphan pinned with no event")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		world.pinWithNoEvent(t, "comments", comment.ID, held)
		afterThePin := world.cut(t)

		world.deleteTheBlock(t, held)

		world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear",
			commentAtTheCut(comment.ID), afterThePin)
	})

	t.Run("the clear, a body edit, then the mark restored", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCE", "A body edit after the clear")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		world.editBody(t, comment.ID, "On beta, rewritten.")
		afterTheEdit := world.cut(t)

		world.peerEdit(t, world.peer(t), markedParagraphs(comment.Anchor.MarkID, "beta", false))

		world.requireNoBlockAtTheCut(t, "at a cut after the body edit that names no block",
			commentAtTheCut(comment.ID), afterTheEdit)
	})

	t.Run("the clear, the mark restored across two paragraphs, then their merge", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCF", "A mark restored across two paragraphs")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.deleteTheBlock(t, held)
		peer := world.peer(t)
		world.peerEdit(t, peer, markedParagraphs(comment.Anchor.MarkID, "beta", true))
		afterTheRestoration := world.cut(t)

		world.peerEdit(t, peer, func(tree *pmdoc.Node) error { return apitest.JoinPeerBlock(tree, "Tail", "Restored ") })

		world.requireNoBlockAtTheCut(t, "at a cut after a restoration that wrote no block id",
			commentAtTheCut(comment.ID), afterTheRestoration)
	})

	t.Run("an accept that writes a callout under another id", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCG", "An accept that clears the block")
		created := apitest.SessionRequest(t, world.handler, http.MethodPost, "/api/v1/issues/"+world.key+"/comments", map[string]any{
			"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "quote": "Alpha beta."},
			"actor": apitest.SessionActor(), "suggestion": map[string]string{"replace_with": apitest.CalloutHolding("written-callout", "Replaced.")},
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("create the suggestion over the whole block: status=%d body=%s", created.Code, created.Body.String())
		}
		suggestion := apitest.DecodeBody[model.Comment](t, created)
		world.settleSpec(t)

		apitest.AsOfWrite(t, world.handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{}, "alice")
		afterTheAccept := world.cut(t)

		world.requireNoBlockAtTheCut(t, "at a cut after the accept that replaced the suggestion's block",
			commentAtTheCut(suggestion.ID), afterTheAccept)
	})

	t.Run("a backfill's pin, then the clear of an attached row", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCH", "A clear of an attached row")
		comment := world.comment(t, "Alpha beta")
		ask := world.ask(t, "Alpha beta")
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.legacy(t, "asks", ask.ID)
		world.backfill(t)
		world.pinWithNoEvent(t, "asks", ask.ID, *ask.Anchor.BlockID)
		afterThePin := world.cut(t)

		world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error {
			if err := apitest.SplitPeerBlock(tree, "beta", "later-half"); err != nil {
				return err
			}
			return apitest.RepeatPeerBlockID(tree, "Alpha", "first-half")
		})

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireBlockLeftOutAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin)
			world.requireOrphanedAtTheCut(t, "at a cut between the pin and the clear", item, afterThePin, false)
		}
	})

	t.Run("a peer's deletion, then a body edit before the settlement", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCI", "A body edit before the settlement")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		peer := world.peer(t)
		peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha ") })
		peer.Barrier(t)

		world.editBody(t, comment.ID, "On beta, rewritten.")
		afterTheEdit := world.cut(t)

		world.requireNoBlockAtTheCut(t, "at a cut after the body edit whose refresh cleared the block",
			commentAtTheCut(comment.ID), afterTheEdit)
	})

	t.Run("a legacy orphaning with no event, then a restoration that pins the block", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCJ", "A restoration that pins the block")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		world.legacy(t, "comments", comment.ID)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		world.edit(t, "edit the document elsewhere",
			map[string]any{"op": "replace", "find": "Outro.", "with": "Outro, revised."})

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the restoration",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an undated orphaning, then the mark restored in another block", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCK", "A mark restored in another block")
		comment := world.comment(t, "beta")
		world.settleSpec(t)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error { return apitest.MovePeerMark(tree, "Alpha", "Outro.") })

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the restoration",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an undated orphaning, then the block deleted", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCL", "A clear of an already orphaned row")
		comment := world.comment(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		world.orphanWithNoEvent(t, "comments", comment.ID)
		afterTheOrphaning := world.cut(t)

		world.deleteTheBlock(t, held)

		world.requireOrphanedLeftOutAtTheCut(t, "at a cut between the orphaning and the clear",
			commentAtTheCut(comment.ID), afterTheOrphaning)
	})

	t.Run("an attached anchor, then its block deleted", func(t *testing.T) {
		world := newClearedAnchorWorld(t, "AOCM", "A first orphaning")
		comment := world.comment(t, "beta")
		ask := world.ask(t, "beta")
		held := *comment.Anchor.BlockID
		world.settleSpec(t)
		beforeTheOrphaning := world.cut(t)

		world.deleteTheBlock(t, held)

		for _, item := range []itemAtTheCut{commentAtTheCut(comment.ID), askAtTheCut(ask.ID)} {
			world.requireOrphanedAtTheCut(t, "at a cut before the first orphaning", item, beforeTheOrphaning, false)
		}
	})
}

func TestAnAnchorsBlockMoveIsNotReadAsARestorationAtTheCut(t *testing.T) {
	t.Parallel()
	world := newClearedAnchorWorld(t, "AOBM", "A block id a split moved")
	comment := world.comment(t, "beta")
	world.settleSpec(t)
	beforeTheSplit := world.cut(t)

	world.peerEdit(t, world.peer(t), func(tree *pmdoc.Node) error { return apitest.SplitPeerBlock(tree, "beta", "later-half") })

	if read := testserver.ReadThreadComment(t, world.handler, comment.ID); read.Anchor == nil || read.Anchor.Orphaned {
		t.Fatalf("the comment reads %+v after the split, want it attached on the later half", read.Anchor)
	}
	world.requireOrphanedAtTheCut(t, "at a cut before the split that moved the block id",
		commentAtTheCut(comment.ID), beforeTheSplit, false)
}
