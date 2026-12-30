//go:build testhooks

package graph_test

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (f underFixture) respond(t *testing.T, kind string, body map[string]any) (address string, written writtenUnder) {
	t.Helper()
	response := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/"+kind+"s", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the %s %v: status=%d body=%s", kind, body, response.Code, response.Body.String())
	}
	written = apitest.DecodeBody[writtenUnder](t, response)
	return "dispatch://" + f.issue + "/" + kind + "/" + written.ID, written
}

func (f underFixture) respondsTo(t *testing.T, kind, id string) []placedUnder {
	t.Helper()
	rows, err := f.database.Pool.Query(context.Background(), `select to_kind, to_id from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and asserted order by seq`, kind, id, graphstore.TupleRespondsTo)
	if err != nil {
		t.Fatalf("read the links of %s %s: %v", kind, id, err)
	}
	defer rows.Close()
	var links []placedUnder
	for rows.Next() {
		var link placedUnder
		if err := rows.Scan(&link.Kind, &link.ID); err != nil {
			t.Fatalf("read a link of %s %s: %v", kind, id, err)
		}
		links = append(links, link)
	}
	return links
}

func (f underFixture) conversation(t *testing.T, login string) map[string]displaymodel.IssueTreeNode {
	t.Helper()
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/issues/"+f.issue+"/tree?view=conversation", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read the conversation as %s: status=%d body=%s", login, response.Code, response.Body.String())
	}
	nodes := map[string]displaymodel.IssueTreeNode{}
	for _, node := range apitest.DecodeBody[displaymodel.IssueTreeRead](t, response).Nodes {
		nodes["dispatch://"+f.issue+"/"+node.Kind+"/"+node.ID] = node
	}
	return nodes
}

// placesUnder is the order of the nodes of want under the node under names, by their places.
func (f underFixture) placesUnder(t *testing.T, under string, want ...string) []string {
	t.Helper()
	kind, id := treeKeyOf(f.issue, under)
	siblings, err := graphstore.Siblings(context.Background(), f.database.Pool, kind, id)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(siblings, func(a, b graphstore.Sibling) int { return strings.Compare(a.Place, b.Place) })
	var order []string
	for _, sibling := range siblings {
		if address := "dispatch://" + f.issue + "/" + sibling.Kind + "/" + sibling.ID; slices.Contains(want, address) {
			order = append(order, address)
		}
	}
	return order
}

func TestAnAskOrACommentThatRespondsToARowBesideItStoresTheLinkAndTheReadSendsIt(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	top := "dispatch://" + f.issue
	post, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Which format should the export write?", "under": top})
	for _, write := range []struct {
		name, kind string
		body       map[string]any
		under      string
		target     string
	}{
		{"a comment without under", graphstore.KindComment, map[string]any{"body": "Also: the files are UTF-8."}, top, post},
		{"an ask without under", graphstore.KindAsk, map[string]any{"question": "Should the CSV have a header row?"}, top, post},
		{"a comment with its under", graphstore.KindComment, map[string]any{"body": "And the dates are ISO 8601.", "under": top}, top, post},
	} {
		t.Run(write.name, func(t *testing.T) {
			write.body["responds_to"] = write.target
			address, written := f.respond(t, write.kind, write.body)
			if written.Under == nil || *written.Under != write.under {
				t.Errorf("the answer carries under %v, want %q", written.Under, write.under)
			}
			_, id := treeKeyOf(f.issue, address)
			_, targetID := treeKeyOf(f.issue, write.target)
			if links := f.respondsTo(t, write.kind, id); !slices.Equal(links, []placedUnder{{graphstore.KindComment, targetID}}) {
				t.Errorf("the store holds the links %v, want exactly the one to the post", links)
			}
			if placed := currentPartOf(t, f.database, write.kind, id); !slices.Equal(placed, []placedUnder{{graphstore.KindIssue, f.issue}}) {
				t.Errorf("the row stands under %v, want the issue the post stands under", placed)
			}
			nodes := f.conversation(t, "alice")
			if got := nodes[address].RespondsTo; got != write.target {
				t.Errorf("the conversation read sends responds_to %q, want %q", got, write.target)
			}
			if got := nodes[post].RespondsTo; got != "" {
				t.Errorf("the post that responds to nothing reads responds_to %q", got)
			}
		})
	}

	question, _ := f.respond(t, graphstore.KindAsk, map[string]any{"question": "Which delimiter?", "under": post})
	reply, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A comma.", "under": post})
	for _, write := range []struct {
		name, kind, target string
	}{
		{"a comment to a reply", graphstore.KindComment, reply},
		{"a comment to an ask under a post", graphstore.KindComment, question},
		{"an ask to a reply", graphstore.KindAsk, reply},
	} {
		t.Run(write.name, func(t *testing.T) {
			body := map[string]any{"body": "One more thought.", "responds_to": write.target}
			if write.kind == graphstore.KindAsk {
				body = map[string]any{"question": "One more question?", "responds_to": write.target}
			}
			address, _ := f.respond(t, write.kind, body)
			kind, id := treeKeyOf(f.issue, address)
			nodes := f.conversation(t, "alice")
			node := nodes[address]
			if node.RespondsTo != write.target {
				t.Errorf("the conversation read sends responds_to %q, want %q", node.RespondsTo, write.target)
			}
			if _, postID := treeKeyOf(f.issue, post); node.Parent == nil || node.Parent.Kind != graphstore.KindComment || node.Parent.ID != postID {
				t.Errorf("the %s %s stands under %+v, want the post its target stands under", kind, id, node.Parent)
			}
		})
	}
	apitest.RequireTheCensusAgreesOver(t, f.database, "over asks and comments that respond to a row beside them")
}

func TestARowThatRespondsToARowStandsAfterThatRowAndWhatRespondsToIt(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	top := "dispatch://" + f.issue
	post, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "The export writes CSV.", "under": top})
	next, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A later post.", "under": top})
	want := func(what string, order ...string) {
		t.Helper()
		if got := f.placesUnder(t, top, order...); !slices.Equal(got, order) {
			t.Fatalf("%s: the rows stand as\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(order, "\n"))
		}
	}
	first, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Its files are UTF-8.", "responds_to": post})
	want("a response stands right after its row", post, first, next)
	deeper, _ := f.respond(t, graphstore.KindAsk, map[string]any{"question": "With a BOM?", "responds_to": first})
	want("a response to a response stands right after it", post, first, deeper, next)
	second, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Its dates are ISO 8601.", "responds_to": post})
	want("a second response to the post stands after the post's branch", post, first, deeper, second, next)
	placed, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Placed by after.", "responds_to": post, "under": top, "after": post})
	want("after places a response where it names", post, placed, first, deeper, second, next)
	lone, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "To the later post.", "responds_to": next})
	want("a response to the last row stands after it", post, placed, first, deeper, second, next, lone)

	reply, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A reply.", "under": post})
	later, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A later reply.", "under": post})
	inner, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "To the reply.", "responds_to": reply})
	if got, order := f.placesUnder(t, post, reply, later, inner), []string{reply, inner, later}; !slices.Equal(got, order) {
		t.Fatalf("under a post: the replies stand as %v, want %v", got, order)
	}
}

func TestRespondsToThatNamesNoRowBesideTheWriteIsRefusedAlike(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	hidden := testserver.SeedAuthorOnlyComment(t, f.database, f.issue, model.Actor{Kind: "user", ID: "carol"}, "A remark carol keeps.")
	top := "dispatch://" + f.issue
	post, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A post.", "under": top})
	other, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Another post.", "under": top})
	requirement := seedUnderNode(t, f.database, f.issue, graphstore.KindRequirement, "CORE", graphstore.VisibilityProject, graphstore.StateProposed, nil, true)
	for _, route := range []struct {
		name, path string
		body       map[string]any
	}{
		{"an ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{"question": "Which one?"}},
		{"a comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "This one."}},
	} {
		t.Run(route.name, func(t *testing.T) {
			var first string
			links := `select count(*) from graph_tuples where kind = '` + graphstore.TupleRespondsTo + `'`
			before := apitest.CountRows(t, f.database, links)
			for _, target := range []struct{ name, respondsTo, under string }{
				{"missing", f.missingCommentRef, ""},
				{"deleted comment", f.deletedCommentRef, ""},
				{"a message", f.messageRef, ""},
				{"of another issue", f.otherCommentRef, ""},
				{"the issue itself", top, ""},
				{"a requirement", "dispatch://requirement/" + requirement, ""},
				{"of another project", f.privateCommentRef, ""},
				{"kept for its author alone", "dispatch://" + f.issue + "/comment/" + hidden, ""},
				{"no address", "a thought", ""},
				{"a comment's id in capitals", "dispatch://" + f.issue + "/comment/" + strings.ToUpper(f.comment), ""},
				{"a row under another node than under", post, other},
				{"a row at the top under a post's address", post, post},
			} {
				body := map[string]any{"responds_to": target.respondsTo}
				if target.under != "" {
					body["under"] = target.under
				}
				for key, value := range route.body {
					body[key] = value
				}
				response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "bob")
				if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"UNDER_INPUT"`) {
					t.Errorf("%s: status=%d body=%s, want 400 UNDER_INPUT", target.name, response.Code, response.Body.String())
					continue
				}
				said := strings.Replace(response.Body.String(), "responds_to "+target.respondsTo+" names", "responds_to <sent> names", 1)
				switch {
				case first == "":
					first = said
				case said != first:
					t.Errorf("%s answers %s, unlike %s: a refusal says which case it was", target.name, said, first)
				}
			}
			if rows := apitest.CountRows(t, f.database, links); rows != before {
				t.Errorf("the refusals left %d links, and %d were there before", rows, before)
			}
			body := map[string]any{"responds_to": post}
			for key, value := range route.body {
				body[key] = value
			}
			if response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "bob"); response.Code != http.StatusCreated {
				t.Errorf("the same writer responding to the post: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
		})
	}
}

func TestRespondsToIsRefusedWhereNoTreeTakesIt(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	document := testserver.CreateProjectDocument(t, f.handler, "CORE", "Notes", "# Notes\n\nA note.\n")
	for _, refused := range []struct {
		name, path string
		body       map[string]any
		code       string
	}{
		{"an anchored ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{
			"question": "Quoted?", "responds_to": f.commentRef, "anchor": map[string]any{"artifact": f.spec, "quote": "A spec"},
		}, "INVALID_ASK"},
		{"an anchored comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Quoted.", "responds_to": f.commentRef, "anchor": map[string]any{"artifact": f.spec, "quote": "A spec"},
		}, "INVALID_COMMENT"},
		{"a reply by reply_to", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Twice.", "responds_to": f.commentRef, "reply_to": f.comment,
		}, "INVALID_COMMENT"},
		{"a reply by ask_id", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Twice.", "responds_to": f.commentRef, "ask_id": f.ask,
		}, "INVALID_COMMENT"},
		{"an ask on a project document", "/api/v2/artifacts/" + document.ID + "/asks", map[string]any{
			"question": "Noted?", "responds_to": f.commentRef,
		}, "INVALID_ASK"},
		{"a comment on a project document", "/api/v2/artifacts/" + document.ID + "/comments", map[string]any{
			"body": "Noted.", "responds_to": f.commentRef,
		}, "INVALID_COMMENT"},
	} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodPost, refused.path, refused.body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refused.code+`"`) {
			t.Errorf("%s: status=%d body=%s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
}

// TestRespondsToDeliversAsTheSameWriteWithItsUnder holds the event of a write that names only
// responds_to to the event of the same write that names the under its row stands under, and no
// responds_to: the same thread_logins, deliveries, under and reply fields.
func TestRespondsToDeliversAsTheSameWriteWithItsUnder(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	top := "dispatch://" + f.issue
	post, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "Which format should the export write?", "under": top})
	if response := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
		map[string]any{"body": "CSV, I think.", "under": post}, "bob"); response.Code != http.StatusCreated {
		t.Fatalf("bob replies: status=%d body=%s", response.Code, response.Body.String())
	}
	reply, _ := f.respond(t, graphstore.KindComment, map[string]any{"body": "A comma between fields.", "under": post})
	fields := func(eventType, id string) map[string]any {
		t.Helper()
		var payload []byte
		if err := f.database.Pool.QueryRow(context.Background(), `
			select jsonb_build_object('thread_logins', payload->'thread_logins', 'deliveries', payload->'deliveries',
				'under', payload->'under', 'reply_to', payload->'reply_to', 'answers', payload->'answers', 'ask_id', payload->'ask_id')
			from events where type = $1 and payload->>'id' = $2 order by id desc limit 1`, eventType, id).Scan(&payload); err != nil {
			t.Fatalf("read the %s event of %s: %v", eventType, id, err)
		}
		return fingerprintJSON(t, payload).(map[string]any)
	}
	for _, write := range []struct {
		name, kind, event, target, under string
		body                             map[string]any
	}{
		{"a comment at the top", graphstore.KindComment, "comment.created", post, top, map[string]any{"body": "And UTF-8."}},
		{"a comment beside a reply", graphstore.KindComment, "comment.created", reply, post, map[string]any{"body": "And a header row."}},
		{"an ask at the top", graphstore.KindAsk, "ask.opened", post, top, map[string]any{"question": "Which encoding?"}},
		{"an ask beside a reply", graphstore.KindAsk, "ask.opened", reply, post, map[string]any{"question": "Which quote mark?"}},
	} {
		t.Run(write.name, func(t *testing.T) {
			withUnder, linked := map[string]any{"under": write.under}, map[string]any{"responds_to": write.target}
			for key, value := range write.body {
				withUnder[key], linked[key] = value, value
			}
			_, plain := f.respond(t, write.kind, withUnder)
			_, responding := f.respond(t, write.kind, linked)
			want, got := fields(write.event, plain.ID), fields(write.event, responding.ID)
			if !reflect.DeepEqual(want, got) {
				t.Errorf("the write with responds_to wrote %s with %v, and the same write with its under %v", write.event, got, want)
			}
		})
	}
}

// hiddenParent is an ask and a comment that every reader of the issue reads, which alice writes
// under a comment she keeps for herself (testserver.SeedAuthorOnlyComment), a root of the issue's
// tree: bob reads the two rows, and never the comment they stand under. The comment is seeded: no
// route writes a comment reserved for its author.
type hiddenParent struct {
	parent, ask, comment string
	parentID             string
}

func seedHiddenParent(t *testing.T, handler http.Handler, database *store.Store, issue string) hiddenParent {
	t.Helper()
	id := testserver.SeedAuthorOnlyComment(t, database, issue, model.Actor{Kind: "user", ID: "alice"}, "A remark alice keeps for herself.")
	apitest.SeedExec(t, database, "place alice's own comment under the issue", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('comment', $1, 'part_of', 'issue', $2, statement_timestamp(), '{"kind":"user","id":"alice"}', 0, true)`, id, issue)
	h := hiddenParent{parent: "dispatch://" + issue + "/comment/" + id, parentID: id}
	write := func(kind string, body map[string]any) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/"+kind+"s", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("alice writes the %s under her own comment: status=%d body=%s", kind, response.Code, response.Body.String())
		}
		return "dispatch://" + issue + "/" + kind + "/" + apitest.DecodeBody[writtenUnder](t, response).ID
	}
	h.ask = write(graphstore.KindAsk, map[string]any{"question": "Which way do the writes go?", "under": h.parent})
	h.comment = write(graphstore.KindComment, map[string]any{"body": "They go this way.", "under": h.parent})
	return h
}

// bob may not learn, by a write, the address of the comment alice keeps for herself. A responds_to
// to her ask or her comment under it is refused with one answer whatever under bob sends: her
// comment, a comment that does not exist, the issue, or none. alice, who reads her comment, responds
// to her ask with no under, and the new row stands under her comment.
func TestRespondsToARowUnderANodeTheWriterMayNotReadIsRefusedAlike(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	h := seedHiddenParent(t, f.handler, f.database, f.issue)
	bobs := f.conversation(t, "bob")
	if _, held := bobs[h.parent]; held {
		t.Fatalf("bob reads alice's own comment %s", h.parent)
	}
	for _, row := range []string{h.ask, h.comment} {
		if _, held := bobs[row]; !held {
			t.Fatalf("bob does not read %s, which every reader reads", row)
		}
	}
	top := "dispatch://" + f.issue
	for _, route := range []struct {
		name, path string
		body       map[string]any
	}{
		{"an ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{"question": "Which one?"}},
		{"a comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "This one."}},
	} {
		t.Run(route.name, func(t *testing.T) {
			var first string
			for _, target := range []string{h.ask, h.comment} {
				for _, under := range []struct{ name, under string }{
					{"under her own comment", h.parent},
					{"under a comment that does not exist", f.missingCommentRef},
					{"under the issue", top},
					{"with no under", ""},
				} {
					body := map[string]any{"responds_to": target}
					if under.under != "" {
						body["under"] = under.under
					}
					maps.Copy(body, route.body)
					name := "responds_to " + target + " " + under.name
					response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "bob")
					if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"UNDER_INPUT"`) {
						t.Errorf("%s: status=%d body=%s, want 400 UNDER_INPUT", name, response.Code, response.Body.String())
						continue
					}
					said := strings.Replace(response.Body.String(), "responds_to "+target+" names", "responds_to <sent> names", 1)
					switch {
					case strings.Contains(said, h.parentID):
						t.Errorf("%s names alice's own comment: %s", name, said)
					case first == "":
						first = said
					case said != first:
						t.Errorf("%s answers %s, unlike %s: the refusal tells bob which case it was", name, said, first)
					}
				}
			}
			body := maps.Clone(route.body)
			body["responds_to"] = h.ask
			response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "alice")
			if response.Code != http.StatusCreated || !strings.Contains(response.Body.String(), h.parentID) {
				t.Errorf("alice responds to her ask: status=%d body=%s, want 201 under her own comment", response.Code, response.Body.String())
			}
		})
	}
}
