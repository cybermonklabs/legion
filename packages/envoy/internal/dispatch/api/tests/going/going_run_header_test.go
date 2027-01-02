//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type runReads struct {
	to, from    []string
	issueCount  int
	personCount int
	bodies      []string
}

func TestTheReferencesReadAnswersARunToThePersonWhoseRunItWas(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RUN", "The issue a run writes on")
	issueRef := "dispatch://" + issue
	const alice, bob = "alice", "bob"
	const words = "Which plan holds the rollback step of the cutover — the step that moves every reader of the" +
		" store back to the tables it read before, in the order the deploy section gives, with the census" +
		" run after each move and the backfill run once the roll is done, so that nobody reads a node the" +
		" older build cannot address?"
	whole := []rune(words)
	if len(whole) <= 240 {
		t.Fatalf("the run's words are %d runes, want more than the 240 an excerpt keeps, so the cut proves something", len(whole))
	}
	excerpt := string(whole[:240])

	read := func(login string) runReads {
		t.Helper()
		var kept runReads
		for _, direction := range []string{"to", "from"} {
			response := apitest.ReferencesAt(t, handler, direction, issueRef, login)
			t.Logf("%s's ?%s=%s: status=%d body=%s", login, direction, issueRef, response.Code, response.Body.String())
			if response.Code != http.StatusOK {
				t.Fatalf("%s's ?%s= of the issue answers %d %s", login, direction, response.Code, response.Body.String())
			}
			kept.bodies = append(kept.bodies, response.Body.String())
			ends := apitest.EdgeEnds(apitest.DecodeBody[model.GraphReferences](t, response).Edges)
			if direction == "to" {
				kept.to = ends
			} else {
				kept.from = ends
			}
		}
		issueRead := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue, nil, login)
		if issueRead.Code != http.StatusOK {
			t.Fatalf("%s's read of the issue answers %d %s", login, issueRead.Code, issueRead.Body.String())
		}
		kept.bodies = append(kept.bodies, issueRead.Body.String())
		kept.issueCount = apitest.DecodeBody[struct {
			ReferencedByCount int `json:"referenced_by_count"`
		}](t, issueRead).ReferencedByCount
		counts, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: login}, graphstore.KindPerson, []string{alice}, nil)
		if err != nil {
			t.Fatalf("count the backlinks of alice's person node as %s: %v", login, err)
		}
		kept.personCount = counts[alice]
		t.Logf("%s reads the issue's backlink count %d and alice's person node's %d", login, kept.issueCount, kept.personCount)
		return kept
	}
	answered := apitest.CreateIssueAsk(t, handler, issue, "Does the rollback step stay in the plan?")
	followed := apitest.CreateIssueAsk(t, handler, issue, "Does the census run after each move?")
	reworded := apitest.CreateIssueAsk(t, handler, issue, "Does the backfill run once the roll is done?")
	described := apitest.CreateIssueAsk(t, handler, issue, "Does the older build keep its tables?")
	remark := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A second remark, written for no run."}, alice)
	if remark.Code != http.StatusCreated {
		t.Fatalf("write the second comment with no run header: status=%d body=%s", remark.Code, remark.Body.String())
	}
	second := apitest.DecodeBody[apitest.WrittenRecord](t, remark).ID
	thread := apitest.CreateReferenceAPIComment(t, handler, issue, "A third remark, whose thread is followed for the run.").ID

	before := map[string]runReads{alice: read(alice), bob: read(bob)}

	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: alice}, "", words)
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)
	frames := []going.Event{going.Text("The rollback "), going.Text("is in the plan.")}
	for index, frame := range frames {
		if sequence, err := apigoing.AppendGoingEventForTest(ctx, database.Pool, run.ID, frame); err != nil || sequence != index+1 {
			t.Fatalf("append frame %d of the run: sequence %d, %v", index+1, sequence, err)
		}
	}
	written := apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The run's comment on the issue."}, alice, run.ID)
	if written.Code != http.StatusCreated {
		t.Fatalf("write the comment under the run's header: status=%d body=%s", written.Code, written.Body.String())
	}
	comment := apitest.DecodeBody[apitest.WrittenRecord](t, written).ID
	labels := []string{"run-changed"}
	patched := apitest.RequestForRun(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": labels}, alice, run.ID)
	t.Logf("alice's PATCH of the issue's labels under the run: status=%d body=%s", patched.Code, patched.Body.String())
	if patched.Code != http.StatusOK {
		t.Fatalf("change the issue's labels under the run's header: status=%d body=%s", patched.Code, patched.Body.String())
	}
	if got := apitest.DecodeBody[model.Issue](t, patched).Labels; !slices.Equal(got, labels) {
		t.Fatalf("the PATCH under the run left the issue's labels %v, want %v", got, labels)
	}
	for _, write := range []struct {
		what, method, target string
		body                 any
		status               int
	}{
		{"answer the ask " + answered, http.MethodPost, "/api/v1/asks/" + answered + "/answer",
			map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK},
		{"follow the ask " + followed, http.MethodPut, "/api/v1/asks/" + followed + "/followers/run-follower", nil, http.StatusNoContent},
		{"edit the words of the ask " + reworded, http.MethodPatch, "/api/v1/asks/" + reworded,
			map[string]any{"question": "Does the backfill run once, after the roll is done?"}, http.StatusOK},
		{"describe an option of the ask " + described, http.MethodPatch, "/api/v1/asks/" + described,
			map[string]any{"options": []map[string]string{{"label": "Yes", "description": "Until the roll is done."}, {"label": "No"}}}, http.StatusOK},
		{"edit the words of the comment " + second, http.MethodPatch, "/api/v1/comments/" + second,
			map[string]any{"body": "A second remark, its words edited for the run."}, http.StatusOK},
		{"follow the thread of the comment " + thread, http.MethodPut, "/api/v1/comments/" + thread + "/followers/run-follower", nil, http.StatusNoContent},
	} {
		response := apitest.RequestForRun(t, handler, write.method, write.target, write.body, alice, run.ID)
		t.Logf("alice's %s under run %s: status=%d body=%s", write.what, run.ID, response.Code, response.Body.String())
		if response.Code != write.status {
			t.Fatalf("%s under run %s's header: status=%d body=%s, want %d", write.what, run.ID, response.Code, response.Body.String(), write.status)
		}
	}
	terminal := going.End(6, 0)
	if _, err := apigoing.EndGoingRunForTest(ctx, database.Pool, run.ID, terminal); err != nil {
		t.Fatalf("end the run: %v", err)
	}
	frames = append(frames, terminal)
	commentRef := "dispatch://" + issue + "/comment/" + comment
	interactionRef := "dispatch://interaction/" + run.ID
	changedNodes := []struct{ what, kind, id, ref string }{
		{"comment", graphstore.KindComment, comment, commentRef},
		{"issue", graphstore.KindIssue, issue, issueRef},
		{"answered ask", graphstore.KindAsk, answered, issueRef + "/ask/" + answered},
		{"followed ask", graphstore.KindAsk, followed, issueRef + "/ask/" + followed},
		{"edited ask", graphstore.KindAsk, reworded, issueRef + "/ask/" + reworded},
		{"ask with a new description", graphstore.KindAsk, described, issueRef + "/ask/" + described},
		{"edited comment", graphstore.KindComment, second, issueRef + "/comment/" + second},
	}

	after := map[string]runReads{}
	for _, login := range []string{alice, bob} {
		after[login] = read(login)
		for _, changed := range changedNodes {
			for _, direction := range []string{"to", "from"} {
				response := apitest.ReferencesAt(t, handler, direction, changed.ref, login)
				t.Logf("%s's ?%s=%s: status=%d body=%s", login, direction, changed.ref, response.Code, response.Body.String())
				if response.Code != http.StatusOK {
					t.Fatalf("%s's ?%s= of the %s %s answers %d %s", login, direction, changed.what, changed.id, response.Code, response.Body.String())
				}
				reads := after[login]
				reads.bodies = append(reads.bodies, response.Body.String())
				after[login] = reads
				edges := apitest.DecodeBody[model.GraphReferences](t, response).Edges
				byRun := slices.DeleteFunc(slices.Clone(edges), func(edge model.GraphEdge) bool {
					return edge.Kind != graphstore.TupleChangedByRun && edge.Node.Kind != graphstore.KindInteraction
				})
				switch {
				case login == bob && len(byRun) != 0:
					t.Errorf("bob's ?%s= of the %s %s answers %+v, want no changed_by_run and no interaction, of run %s or any other",
						direction, changed.what, changed.id, byRun, run.ID)
				case login == alice && direction == "to" && len(byRun) != 0:
					t.Errorf("alice's ?to= of the %s %s answers %+v: the changed_by_run to run %s points away from it",
						changed.what, changed.id, byRun, run.ID)
				case login == alice && direction == "from":
					if len(byRun) != 1 || byRun[0].Kind != graphstore.TupleChangedByRun || byRun[0].Direction != "out" {
						t.Fatalf("alice's references of the %s %s hold %+v, want its one changed_by_run to the interaction of run %s",
							changed.what, changed.id, byRun, run.ID)
					}
					node := byRun[0].Node
					if node.Kind != graphstore.KindInteraction || node.ID != run.ID || node.Ref != interactionRef {
						t.Errorf("the changed_by_run of the %s %s ends at %+v, want the interaction of run %s at %s",
							changed.what, changed.id, node, run.ID, interactionRef)
					}
					if byRun[0].Excerpt == nil || byRun[0].Excerpt.Text != excerpt {
						t.Errorf("the interaction of run %s at the changed_by_run of the %s %s answers the excerpt %+v, want the run's words cut at 240 runes, %q, character for character",
							run.ID, changed.what, changed.id, byRun[0].Excerpt, excerpt)
					}
				}
			}
		}
	}

	for _, changed := range changedNodes {
		held, err := graphstore.CurrentOut(ctx, database.Pool, changed.kind, changed.id, []string{graphstore.TupleChangedByRun})
		if err != nil {
			t.Fatalf("read the changed_by_run of the %s %s: %v", changed.what, changed.id, err)
		}
		t.Logf("the changed_by_run of the %s %s in the store: %+v", changed.what, changed.id, held)
		if len(held) != 1 || held[0].ToKind != graphstore.KindInteraction || held[0].ToID != run.ID {
			t.Fatalf("the %s %s holds the changed_by_run %+v, want one to the interaction of run %s", changed.what, changed.id, held, run.ID)
		}
	}

	if marks := apitest.ChangedByRunCount(t, database, graphstore.KindComment, thread, run.ID); marks != 0 {
		t.Errorf("the comment whose thread was followed for the run states %d changed_by_run, want none: a follow changes no comment", marks)
	}
	references := apitest.ReferencesAt(t, handler, "from", issueRef+"/comment/"+thread, alice)
	if references.Code != http.StatusOK {
		t.Fatalf("read the references of the comment whose thread is followed: status=%d body=%s", references.Code, references.Body.String())
	}
	if edges := apitest.DecodeBody[model.GraphReferences](t, references).Edges; slices.ContainsFunc(
		edges, func(edge model.GraphEdge) bool { return edge.Kind == graphstore.TupleFollowedBy }) {
		t.Errorf("the references of a comment whose thread is followed answer %+v, want no followed_by", edges)
	}

	for _, direction := range []string{"to", "from"} {
		interaction := apitest.ReferencesAt(t, handler, direction, interactionRef, alice)
		t.Logf("alice's ?%s=%s: status=%d body=%s", direction, interactionRef, interaction.Code, interaction.Body.String())
		if interaction.Code != http.StatusOK {
			t.Fatalf("alice's ?%s= of her run's interaction answers %d %s", direction, interaction.Code, interaction.Body.String())
		}
		answer := apitest.DecodeBody[model.GraphReferences](t, interaction)
		if answer.Node.Kind != graphstore.KindInteraction || answer.Node.Ref != interactionRef {
			t.Errorf("alice's ?%s= of %s answers the node %+v", direction, interactionRef, answer.Node)
		}
		if answer.Node.Text != words {
			t.Errorf("alice's ?%s= of %s answers the text %q, %d runes, want the run's whole words, %d runes, character for character",
				direction, interactionRef, answer.Node.Text, len([]rune(answer.Node.Text)), len(whole))
		}
		if direction == "to" {
			continue
		}
		authored := slices.DeleteFunc(slices.Clone(answer.Edges), func(edge model.GraphEdge) bool { return edge.Kind != graphstore.TupleAuthoredBy })
		if len(authored) != 1 || authored[0].Node.Kind != graphstore.KindPerson || authored[0].Node.ID != alice {
			t.Errorf("alice's run answers the authored_by %+v, want one to her person node", authored)
		}
		if len(answer.Node.Frames) < len(frames) {
			t.Fatalf("alice's run answers the frames %+v, want at least the %d it stored", answer.Node.Frames, len(frames))
		}
		for index, want := range frames {
			got := answer.Node.Frames[index]
			data, err := json.Marshal(got.Data)
			if err != nil {
				t.Fatalf("encode frame %d's data: %v", index+1, err)
			}
			wantData, err := json.Marshal(want.Data)
			if err != nil {
				t.Fatalf("encode the stored frame %d's data: %v", index+1, err)
			}
			if got.Sequence != index+1 || got.Name != want.Name || !apitest.JsonEqual(t, data, string(wantData)) {
				t.Errorf("frame value %d of the run is %d %s %s, want %d %s %s", index+1, got.Sequence, got.Name, data, index+1, want.Name, wantData)
			}
		}
	}

	into, err := refs.Edges(ctx, database.Pool, apitest.RecordedReader(t, database.Pool, model.Actor{Kind: "user", ID: alice}),
		refs.Query{Direction: "in", Kind: graphstore.KindPerson, ID: alice})
	if err != nil {
		t.Fatalf("read alice's ?to= of her person node: %v", err)
	}
	t.Logf("alice's ?to= of her person node answers %d edge(s)", len(into))
	byAuthor := slices.DeleteFunc(into, func(edge refs.Edge) bool {
		return edge.Kind != graphstore.TupleAuthoredBy || edge.Node.Kind != graphstore.KindInteraction || edge.Node.ID != run.ID
	})
	if len(byAuthor) != 1 {
		t.Fatalf("alice's ?to= of her person node answers %+v, want the run %s once at the far end of its authored_by", byAuthor, run.ID)
	}
	if byAuthor[0].Excerpt == nil || byAuthor[0].Excerpt.Text != excerpt {
		t.Errorf("the run at the far end of alice's authored_by answers the excerpt %+v, want her words cut at 240 runes, %q", byAuthor[0].Excerpt, excerpt)
	}
	if len(byAuthor[0].Node.Frames) != 0 {
		t.Errorf("the run at the far end of alice's authored_by answers %d frame(s) %+v, want none: a run's frames are its own address's alone",
			len(byAuthor[0].Node.Frames), byAuthor[0].Node.Frames)
	}

	moved := func(login string) int { return after[login].issueCount - before[login].issueCount }
	if moved(alice) != moved(bob) {
		t.Errorf("the issue's backlink count moved by %d for alice and by %d for bob, want the same", moved(alice), moved(bob))
	}
	if after[alice].personCount != before[alice].personCount+1 || after[bob].personCount != before[bob].personCount ||
		after[alice].personCount != after[bob].personCount+1 {
		t.Errorf("alice's person node counts %d then %d for her and %d then %d for bob, want one more for her alone, the authored_by of run %s",
			before[alice].personCount, after[alice].personCount, before[bob].personCount, after[bob].personCount, run.ID)
	}
	for _, direction := range []struct {
		name          string
		before, after []string
	}{{"to", before[bob].to, after[bob].to}, {"from", before[bob].from, after[bob].from}} {
		if slices.ContainsFunc(direction.after, func(end string) bool { return strings.Contains(end, graphstore.KindInteraction) }) {
			t.Errorf("bob's ?%s= of the issue answers %v, which names an interaction", direction.name, direction.after)
		}
	}
	for _, body := range after[bob].bodies {
		if strings.Contains(body, excerpt) || strings.Contains(body, run.ID) {
			t.Errorf("bob read the run in %s", body)
		}
	}

	earlier, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: alice}, "", "Make a notes document on the issue.")
	if err != nil {
		t.Fatalf("record alice's earlier run: %v", err)
	}
	const notes = "run-notes.md"
	made := apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": notes}, alice, earlier.ID)
	if made.Code != http.StatusCreated {
		t.Fatalf("make the document under the earlier run %s's header: status=%d body=%s", earlier.ID, made.Code, made.Body.String())
	}
	removed := apitest.DecodeBody[apitest.UploadedArtifact](t, made).Artifact
	documents := apitest.RunDocumentRig{Handler: handler, Database: database, Issue: issue, Run: earlier.ID}
	if got, want := documents.OutOfDocument(t, "before the removal", removed.ID), []string{graphstore.KindInteraction + "/" + earlier.ID}; !slices.Equal(got, want) {
		t.Fatalf("before the removal alice's references of the document %s (node artifact/%s) hold the changed_by_run %v, want %v, to the earlier run %s",
			removed.ID, removed.RefKey, got, want, earlier.ID)
	}
	if state, held := documents.StoredNode(t, "before the removal", removed.RefKey); state != graphstore.StateLive || len(held) != 1 ||
		held[0].ToKind != graphstore.KindInteraction || held[0].ToID != earlier.ID {
		t.Fatalf("before the removal the node artifact/%s is %s and states the changed_by_run %+v, want it live and stating one, to the earlier run %s",
			removed.RefKey, state, held, earlier.ID)
	}
	removal := apitest.RequestForRun(t, handler, http.MethodDelete, "/api/v2/artifacts/"+removed.ID, nil, alice, run.ID)
	if removal.Code != http.StatusNoContent {
		t.Fatalf("remove the document %s under run %s's header: status=%d body=%s, want 204", removed.ID, run.ID, removal.Code, removal.Body.String())
	}
	again := apitest.EmptyDocument(t, handler, issue, notes)
	if again.RefKey != removed.RefKey || again.ID == removed.ID {
		t.Fatalf("the document made again is %s at %s, want a new document at the removed one's %s, so it is the same node",
			again.ID, again.RefKey, removed.RefKey)
	}
	for _, document := range []struct{ what, id string }{{"removed document", removed.ID}, {"document made again under its title", again.ID}} {
		if held := documents.OutOfDocument(t, "after the removal and the remake", document.id); len(held) != 0 {
			t.Errorf("alice's references of the %s %s (node artifact/%s) hold the changed_by_run %v, want none, to run %s or to the earlier run %s",
				document.what, document.id, removed.RefKey, held, run.ID, earlier.ID)
		}
	}
	if state, held := documents.StoredNode(t, "after the removal and the remake", again.RefKey); state != graphstore.StateLive || len(held) != 0 {
		t.Errorf("the node artifact/%s of the document made again is %s and states the changed_by_run %+v, want it live and stating none, to run %s or to the earlier run %s",
			again.RefKey, state, held, run.ID, earlier.ID)
	}
}

func TestDeleteAndRestoreKeepTheRunThatMadeTheDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := testserver.CreateTestIssue(t, handler, "RUN", "A document written under an earlier run")
	server := testserver.DirectServer(deps)
	record := func(prompt string) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(server, t.Context(), apitest.RunDocumentAuthor, "", prompt)
		if err != nil {
			t.Fatalf("record run: %v", err)
		}
		apitest.RunWindowAhead(t, database, run.ID)
		return run.ID
	}
	first := record("Make a notes document.")
	second := record("Delete the notes and restore them.")
	rig := apitest.RunDocumentRig{Handler: handler, Database: database, Issue: issue, Run: first}
	document := rig.MadeForRun(t)
	path := "/api/v1/artifacts/" + document.ID
	for _, write := range []struct {
		method, target string
		status         int
	}{
		{http.MethodDelete, path, http.StatusNoContent},
		{http.MethodPost, path + "/restores", http.StatusOK},
	} {
		response := apitest.RequestForRun(t, handler, write.method, write.target, nil, "alice", second)
		if response.Code != write.status {
			t.Fatalf("%s %s: status=%d body=%s, want %d", write.method, write.target, response.Code, response.Body.String(), write.status)
		}
		if got, want := rig.OutOfDocument(t, write.method, document.ID), []string{"interaction/" + first}; !slices.Equal(got, want) {
			t.Errorf("%s changed_by_run = %v, want only %v", write.method, got, want)
		}
		if state, held := rig.StoredNode(t, write.method, document.RefKey); state != "live" || len(held) != 1 ||
			held[0].ToKind != "interaction" || held[0].ToID != first {
			t.Errorf("%s node state=%s changed_by_run=%+v, want live with the one edge to %s", write.method, state, held, first)
		}
	}
}

func TestAWriteNamingARunItMayNotWriteForStoresNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RFS", "The issue no refused run writes on")
	record := func(asker string) apigoing.GoingRequestForTest {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: asker}, "", "What may "+asker+" write for?")
		if err != nil {
			t.Fatalf("record %s's run: %v", asker, err)
		}
		apitest.RunWindowAhead(t, database, run.ID)
		return run
	}
	bobs := record("bob")
	ended := record("alice")
	facts.Exec(t, database.Pool, `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, ended.ID)
	comments := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from comments where issue_key = $1`, issue).Scan(&count); err != nil {
			t.Fatalf("count the issue's comments: %v", err)
		}
		return count
	}
	held := comments()
	for _, refused := range []struct{ name, run string }{
		{"bob's run", bobs.ID},
		{"alice's run past its window", ended.ID},
		{"a run the record does not hold", uuid.NewString()},
		{"a header that is no uuid", "not-a-run"},
	} {
		response := apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A comment written for " + refused.name + "."}, "alice", refused.run)
		t.Logf("a comment written for %s: status=%d body=%s", refused.name, response.Code, response.Body.String())
		if response.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != apicode.GoingRequestNotFound.V1Name() {
			t.Errorf("a comment written for %s answers %d %s, want 404 %s", refused.name, response.Code, response.Body.String(), apicode.GoingRequestNotFound.V1Name())
		}
		if count := comments(); count != held {
			t.Errorf("a comment written for %s left the issue with %d comments, want the %d it held", refused.name, count, held)
		}
		if _, err := uuid.Parse(refused.run); err == nil {
			if tuples := apitest.TuplesIntoRun(t, database, refused.run); tuples != 0 {
				t.Errorf("a comment written for %s left %d tuples pointing at the run, want none", refused.name, tuples)
			}
		}
	}

	const key = "run-refused-claims-no-key"
	keyed := func(run string) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(map[string]any{"body": "A comment under a key."})
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue+"/comments", bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if run != "" {
			request.Header.Set(contracts.GoingRunHeader, run)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if refused := keyed(bobs.ID); refused.Code != http.StatusNotFound {
		t.Fatalf("a keyed comment written for bob's run answers %d %s, want 404", refused.Code, refused.Body.String())
	}
	if written := keyed(""); written.Code != http.StatusCreated {
		t.Fatalf("the same keyed comment written for no run answers %d %s, want 201: the refusal claims no key", written.Code, written.Body.String())
	}
}

// A request whose run WithinGoingRun refused reaches the key layer only to be answered from its
// the time the layer reads it: WithinGoingRun's look at the key and the layer's are two
// refusal put on each refused request's context as WithinGoingRun puts it there.
func TestTheKeyLayerNeverRunsTheHandlerOfARefusedRun(t *testing.T) {
	t.Parallel()
	running := make(chan struct{})
	release, releaseOnce := apitest.HeldUntilReleased(t)
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		if run == 1 {
			close(running)
			<-release
		}
		testserver.AnswerRun(run, w, r)
	})
	run := uuid.NewString()
	send := func(key string, refused bool) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/test/a/writes", http.NoBody)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		request.Header.Set(contracts.GoingRunHeader, run)
		if refused {
			request = request.WithContext(context.WithValue(request.Context(), requestkit.GoingRunRefusedKeyForTest{}, *requestkit.NewGoingRunRefusedForTest(requestkit.GoingRunRefusedFieldsForTest{Login: "alice", Key: key})))
		}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	refusedAs := func(what string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		t.Logf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		if got, _ := testserver.RefusalOf(t, response); response.Code != status || got != code {
			t.Errorf("%s answers %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
	}
	attempt := func(key string) int {
		t.Helper()
		var attempt int
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select attempt from request_keys where login = 'alice' and idempotency_key = $1`, key).Scan(&attempt); err != nil {
			t.Fatalf("read the attempt key %s holds: %v", key, err)
		}
		return attempt
	}

	refusedAs("a refused run under a key that holds nothing", send("released", true), http.StatusNotFound, apicode.GoingRequestNotFound.V1Name())
	if rows := rig.Rows(t); rows != 0 {
		t.Errorf("a refused run under a key that holds nothing left %d request_keys rows, want none: it claims no key", rows)
	}

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send("held", false) }()
	<-running
	refusedAs("a refused run under a key whose first request still runs", send("held", true), http.StatusConflict, contracts.IdempotencyKeyInFlight)
	if _, err := rig.Database.Pool.Exec(context.Background(), `update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	refusedAs("a refused run under a key whose holder's lease lapsed with nothing committed", send("held", true), http.StatusNotFound, apicode.GoingRequestNotFound.V1Name())
	if held := attempt("held"); held != 1 {
		t.Errorf("a refused run took over the key its holder's lapsed lease left: it holds attempt %d, want the holder's 1", held)
	}
	releaseOnce()
	first := apitest.AwaitResponse(t, answered)
	if first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"run":1`) {
		t.Fatalf("the first request under the key: status=%d body=%s, want run 1", first.Code, first.Body.String())
	}
	repeat := send("held", true)
	t.Logf("a refused run under a key whose first request answered: status=%d replayed=%t body=%s", repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Errorf("a refused run under a key whose first request answered: status=%d replayed=%t body=%s, want the first answer %s replayed",
			repeat.Code, apitest.Replayed(repeat), repeat.Body.String(), first.Body.String())
	}
	if runs := rig.Runs.Load(); runs != 1 {
		t.Errorf("the handler ran %d times, want the first request's once: a refused run never runs it", runs)
	}
}

// admitted exactly as one naming that id is. WithinGoingRun sends the parsed uuid's own spelling
func TestAWriteNamingARunInAnotherUuidSpellingIsAdmittedAsTheCanonicalID(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RUU", "The issue a run named in every spelling writes on")
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Write for me, however my run is spelled.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)
	for _, spelling := range []struct{ name, header string }{
		{"the canonical id", run.ID},
		{"the URN form", "urn:uuid:" + run.ID},
		{"the braced form", "{" + run.ID + "}"},
		{"upper case", strings.ToUpper(run.ID)},
	} {
		response := apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A comment written for the run named in " + spelling.name + "."}, "alice", spelling.header)
		t.Logf("a comment written for the run named in %s (%s): status=%d body=%s", spelling.name, spelling.header, response.Code, response.Body.String())
		if response.Code != http.StatusCreated {
			t.Errorf("a comment written for the run named in %s (%s) answers %d %s, want 201, as one naming the canonical id is answered",
				spelling.name, spelling.header, response.Code, response.Body.String())
			continue
		}
		comment := apitest.DecodeBody[apitest.WrittenRecord](t, response).ID
		if held := apitest.ChangedByRunCount(t, database, graphstore.KindComment, comment, run.ID); held != 1 {
			t.Errorf("the comment written for the run named in %s holds %d changed_by_run tuples to the canonical id %s, want the one its write appended",
				spelling.name, held, run.ID)
		}
		if spelling.header == run.ID {
			continue
		}
		if stray := apitest.TuplesIntoRun(t, database, spelling.header); stray != 0 {
			t.Errorf("%d tuples point at the run as %s spells it (%s), want none: a changed_by_run names the canonical id",
				stray, spelling.name, spelling.header)
		}
	}
}

func TestAVersionWrittenForARunNamesTheBlocksItChanged(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "RVB", "A spec a run edits",
		":::requirement{#kept}\nThe kept words stay.\n:::\n\n:::requirement{#edited}\nThe first words.\n:::\n\n:::requirement{#dropped}\nThe dropped words.\n:::\n")
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Edit the spec for me.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)
	edited := apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
		"ops": []map[string]any{
			{"op": "replace", "find": "The first words.", "with": "The second words."},
			{"op": "delete", "block": "dropped"},
		},
	}, "alice", run.ID)
	t.Logf("the edit written for the run: status=%d body=%s", edited.Code, edited.Body.String())
	if edited.Code != http.StatusOK && edited.Code != http.StatusCreated {
		t.Fatalf("edit the spec under the run's header: status=%d body=%s", edited.Code, edited.Body.String())
	}
	spec := issue.Key + "/spec"
	for _, block := range []struct {
		id   string
		want int
	}{{"edited", 1}, {"dropped", 1}, {"kept", 0}} {
		if got := apitest.ChangedByRunCount(t, database, refs.BlockNodeKind, spec+"#"+block.id, run.ID); got != block.want {
			t.Errorf("block %s holds %d changed_by_run tuples to the run, want %d", block.id, got, block.want)
		}
	}
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2`,
		refs.BlockNodeKind, spec+"#dropped").Scan(&state); err != nil || state != graphstore.StateGone {
		t.Fatalf("the dropped block's node is %q (%v), want gone: the edit did not drop it", state, err)
	}
}

func TestAKeptKeyRepeatedAfterItsRunEndedAnswersAsAnIDNoRowHoldsOnceItsCallerNoLongerReadsTheRow(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := testserver.DirectServer(deps)
	ctx := context.Background()
	issue := testserver.CreateTestIssue(t, handler, "RUK", "Rows a run writes under kept keys")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	created := func(what, path string, body map[string]any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("write %s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.WrittenRecord](t, response).ID
	}
	writes := []struct {
		kind, method, path string
		body               map[string]any
		id                 string
	}{
		{"comment", http.MethodPatch, "/api/v2/comments/{id}", map[string]any{"body": "Edited under the run."},
			created("the comment", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark the run edits."})},
		{"message", http.MethodPatch, "/api/v2/messages/{id}", map[string]any{"body": "Edited under the run."},
			created("the message", "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A note the run edits."})},
		{"ask", http.MethodPut, "/api/v2/asks/{id}/state", map[string]any{"state": "resolved", "reason": "Settled under the run."},
			testserver.OpenAskAs(t, handler, issue, "session-asking", "Which way does the run settle?")},
		{"result", http.MethodPut, "/api/v2/results/{id}/state", map[string]any{"state": "retracted", "reason": "Retracted under the run."},
			apitest.RecordResultAsSession(t, handler, issue, "ses_run_recorder", apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)).ID},
	}
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Write for me under kept keys.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)
	send := func(method, path, id, run, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		request := httptest.NewRequest(method, strings.Replace(path, "{id}", id, 1), bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		if run != "" {
			request.Header.Set(contracts.GoingRunHeader, run)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	keys := make([]string, len(writes))
	for index, write := range writes {
		keys[index] = uuid.NewString()
		if first := send(write.method, write.path, write.id, run.ID, keys[index], write.body); first.Code != http.StatusOK {
			t.Fatalf("the %s's write under alice's live run: status=%d body=%s, want 200", write.kind, first.Code, first.Body.String())
		}
	}
	facts.Exec(t, database.Pool, `update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid`, run.ID)
	for index, write := range writes {
		kept := send(write.method, write.path, write.id, run.ID, keys[index], write.body)
		if kept.Code != http.StatusOK || kept.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
			t.Errorf("the %s's write repeated under its kept key once the run ended, while alice reads the row: %d (Idempotency-Replayed %q) %s, want the stored 200 replayed",
				write.kind, kept.Code, kept.Header().Get(contracts.IdempotencyReplayedHeader), strings.TrimSpace(kept.Body.String()))
		}
	}
	const carol = "carol-owns-the-run-keys-project@example.com"
	apitest.SeedExec(t, database, "carol, a full member", `insert into people (email, member_kind) values ($1, 'full') on conflict (email) do nothing`, carol)
	apitest.AccessWrite(t, database, "give RUK to carol and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "RUK", carol, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "RUK", model.ProjectPrivate, by)
		return err
	})
	for index, write := range writes {
		hidden := send(write.method, write.path, write.id, run.ID, keys[index], write.body)
		absent := uuid.NewString()
		missing := send(write.method, write.path, absent, "", uuid.NewString(), write.body)
		if want := strings.ReplaceAll(missing.Body.String(), absent, write.id); missing.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != want {
			t.Errorf("the %s's write repeated under its kept key once the run ended and alice no longer reads the row: %d %s, and a write of an id no row holds %d %s: want the missing id's answer, not the stored one",
				write.kind, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		}
	}
}
