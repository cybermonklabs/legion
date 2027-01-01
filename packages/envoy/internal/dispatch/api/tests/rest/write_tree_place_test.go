//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const (
	treeIssue       = apitest.BrokerTestProject + "-6"
	treeClosedIssue = apitest.BrokerTestProject + "-7"

	treeDocument = "Tree notes"
	treeQuoted   = "The passage a thread of the tree starts at."
)

type treeNode struct{ issue, kind, words string }

func (node treeNode) address(id string) string {
	return "dispatch://" + node.issue + "/" + node.kind + "/" + id
}

var treeNodes = map[string]treeNode{
	"post":      {treeIssue, graphstore.KindComment, "A post at the top of the tree."},
	"reply":     {treeIssue, graphstore.KindComment, "A reply right under the post."},
	"deleted":   {treeIssue, graphstore.KindComment, ""},
	"hidden":    {treeIssue, graphstore.KindComment, "A remark under the post that another person keeps."},
	"own":       {treeIssue, graphstore.KindComment, "A remark that the person keeps."},
	"under-own": {treeIssue, graphstore.KindComment, "A reply that every reader reads, under the remark that the person keeps."},
	"quoting":   {treeIssue, graphstore.KindComment, "A thread that starts at a passage."},
	"question":  {treeIssue, graphstore.KindAsk, "Which way does the tree grow?"},
	"answer":    {treeIssue, graphstore.KindComment, "A reply right under the question."},
	"message":   {treeIssue, graphstore.KindMessage, "A message of the issue."},
	"elsewhere": {apitest.WriteIssueOwnP0, graphstore.KindComment, "A post of another issue."},
}

func treePlacesFixture(t *testing.T) storetest.Filled {
	t.Helper()
	base := testserver.WriteFixture(t)
	return storetest.Filled{Key: "api write calls (treePlacesFixture)", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database})
		defer stop()
		fill := writeMatrixFill{ctx: ctx, database: database, handler: handler}
		for _, key := range []string{treeIssue, treeClosedIssue} {
			created := apitest.CreatedIssue(t, "file "+key, fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": apitest.BrokerTestProject, "title": "The conversation tree of " + key, "force": true,
			}))
			if created.Key != key {
				t.Fatalf("filed %s, want %s", created.Key, key)
			}
		}
		write := func(name string, body map[string]any) string {
			t.Helper()
			node := treeNodes[name]
			member, words := "body", node.words
			switch {
			case node.kind == graphstore.KindAsk:
				member = "question"
			case words == "":
				words = "A reply under the post that its author deletes."
			}
			body[member] = words
			response := fill.AsPerson(t, http.MethodPost, "/api/v2/issues/"+node.issue+"/"+node.kind+"s", body)
			apitest.RequireTaken(t, "write "+name, response, http.StatusCreated)
			return node.address(apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID)
		}
		idOf := func(address string) string { return address[strings.LastIndex(address, "/")+1:] }
		top := "dispatch://" + treeIssue
		post := write("post", map[string]any{"under": top})
		write("reply", map[string]any{"under": post})
		deleted := write("deleted", map[string]any{"under": post})
		apitest.RequireTaken(t, "delete the reply", fill.AsPerson(t, http.MethodDelete, "/api/v1/comments/"+idOf(deleted), nil), http.StatusOK)
		question := write("question", map[string]any{"under": top})
		write("answer", map[string]any{"under": question})
		write("message", map[string]any{})
		write("elsewhere", map[string]any{})
		document := testserver.CreateIssueDocument(t, handler, treeIssue, "tree.md", "# Tree\n\n"+treeQuoted+"\n")
		write("quoting", map[string]any{"anchor": map[string]any{"artifact": document.ID, "quote": treeQuoted}})
		testserver.CreateProjectDocument(t, handler, apitest.BrokerTestProject, treeDocument, "# Tree notes\n\nA note of the project.\n")

		hidden := testserver.SeedAuthorOnlyComment(t, database, treeIssue, model.Actor{Kind: "user", ID: "carol@example.com"}, treeNodes["hidden"].words)
		if err := fill.Exec("the hidden remark's place under the post", `update comments set reply_to = $1::uuid where id = $2::uuid`, idOf(post), hidden); err != nil {
			return err
		}
		own := testserver.SeedAuthorOnlyComment(t, database, treeIssue, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, treeNodes["own"].words)
		write("under-own", map[string]any{"under": treeNodes["own"].address(own)})
		apitest.RequireTaken(t, "close "+treeClosedIssue, fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+treeClosedIssue, map[string]any{"status": "done"}), http.StatusOK)
		return nil
	}}
}

type treePlaceRig struct {
	testserver.WriteRig
	addresses map[string]string
	document  string
}

func newTreePlaceRig(t *testing.T) treePlaceRig {
	t.Helper()
	rig := treePlaceRig{
		WriteRig: testserver.NewWriteRigOn(t, treePlacesFixture(t), testserver.TestServerOptions{}),
		addresses: map[string]string{
			"top": "dispatch://" + treeIssue, "words": "a thought",
			"missing": treeNodes["post"].address(writeMissingID),
		},
	}
	for name, node := range treeNodes {
		statement := `select id::text from ` + node.kind + `s where issue_key = '` + node.issue + `' and `
		switch {
		case node.words == "":
			statement += `deleted_at is not null`
		case node.kind == graphstore.KindAsk:
			statement += `question = '` + node.words + `'`
		default:
			statement += `body = '` + node.words + `'`
		}
		rig.addresses[name] = node.address(rig.RowID(t, statement))
	}
	rig.document = rig.RowID(t, `select id::text from artifacts where issue_key is null and name = '`+treeDocument+`'`)
	return rig
}

type treePlace struct {
	name         string
	places       map[string]string
	policy       map[string]any
	added        map[string]any
	onDocument   bool
	onClosed     bool
	comment, ask *apitest.CallWant
	readers      []string
}

var (
	treePlaceTaken   = new(apitest.CallTaken())
	treePlaceRefused = new(apitest.CallRefused("UNDER_INPUT"))
	treePlaceComment = new(apitest.CallRefused("INVALID_COMMENT"))
	treePlaceAsk     = new(apitest.CallRefused("INVALID_ASK"))
	treePlaceNoAsk   = new(apitest.CallRefused("TURN_REQUIRES_ASK"))
)

var treePlaces = []treePlace{
	{name: "under the issue", places: map[string]string{"under": "top"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "under a post", places: map[string]string{"under": "post"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "under a question", places: map[string]string{"under": "question"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "under a message", places: map[string]string{"under": "message"}, ask: treePlaceTaken},
	{name: "under a thread that starts at a passage", places: map[string]string{"under": "quoting"},
		comment: new(apitest.CallAnswers(http.StatusCreated, "")), ask: treePlaceTaken},
	{name: "under a remark that its author keeps", places: map[string]string{"under": "own"},
		comment: treePlaceTaken, ask: treePlaceTaken, readers: []string{"browser", "project-scoped"}},
	{name: "right after a post", places: map[string]string{"under": "top", "after": "post"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "first under a post", places: map[string]string{"under": "post", "after": "post"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "right after a deleted reply", places: map[string]string{"under": "post", "after": "deleted"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "beside the post it responds to", places: map[string]string{"responds_to": "post"}, comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "beside the reply it responds to, under that reply's node", places: map[string]string{"under": "post", "responds_to": "reply"},
		comment: treePlaceTaken, ask: treePlaceTaken},
	{name: "beside a reply under a remark that its author keeps", places: map[string]string{"responds_to": "under-own"},
		comment: treePlaceTaken, ask: treePlaceTaken, readers: []string{"browser", "project-scoped"}},

	{name: "after a node under another parent", places: map[string]string{"under": "top", "after": "reply"}, comment: treePlaceRefused, ask: treePlaceRefused},
	{name: "responds to a node under another parent", places: map[string]string{"under": "top", "responds_to": "reply"},
		comment: treePlaceRefused, ask: treePlaceRefused},
	{name: "responds to a message", places: map[string]string{"responds_to": "message"}, comment: treePlaceRefused, ask: treePlaceRefused},
	{name: "responds to a reply under no node", places: map[string]string{"under": "missing", "responds_to": "reply"},
		comment: treePlaceRefused, ask: treePlaceRefused},

	{name: "after with no under", places: map[string]string{"after": "post"}, comment: treePlaceComment, ask: treePlaceAsk},
	{name: "under beside a quote", places: map[string]string{"under": "top"}, policy: map[string]any{"anchor": map[string]any{"artifact": "tree.md", "quote": treeQuoted}},
		ask: treePlaceAsk},
	{name: "under beside a quote", places: map[string]string{"under": "top"}, policy: map[string]any{"artifact": "tree.md", "quote": treeQuoted},
		comment: treePlaceComment},
	{name: "under beside a reply", places: map[string]string{"under": "top"}, policy: map[string]any{"reply_to": writeMissingID}, comment: treePlaceComment},
	{name: "responds_to beside a reply", places: map[string]string{"responds_to": "post"}, policy: map[string]any{"reply_to": writeMissingID}, comment: treePlaceComment},
	{name: "under on a project document", onDocument: true, places: map[string]string{"under": "top"}, comment: treePlaceComment, ask: treePlaceAsk},
	{name: "after on a project document", onDocument: true, places: map[string]string{"after": "top"}, comment: treePlaceComment, ask: treePlaceAsk},
	{name: "responds_to on a project document", onDocument: true, places: map[string]string{"responds_to": "post"}, comment: treePlaceComment, ask: treePlaceAsk},

	{name: "a turn under a question", places: map[string]string{"under": "question"}, policy: map[string]any{"turn": "agent"}, comment: treePlaceTaken},
	{name: "a turn under a post", places: map[string]string{"under": "post"}, policy: map[string]any{"turn": "agent"},
		comment: treePlaceNoAsk},
	{name: "a turn beside a reply under a question", places: map[string]string{"responds_to": "answer"}, policy: map[string]any{"turn": "agent"}, comment: treePlaceTaken},
	{name: "a turn beside a reply under a post", places: map[string]string{"responds_to": "reply"}, policy: map[string]any{"turn": "agent"},
		comment: treePlaceNoAsk},

	{name: "a turn under a post, after no node", places: map[string]string{"under": "post", "after": "missing"}, policy: map[string]any{"turn": "agent"},
		comment: treePlaceNoAsk},
	{name: "under no node, with a mention of no form", places: map[string]string{"under": "missing"}, policy: map[string]any{"mentions": []any{"nobody"}},
		added: map[string]any{"mentions": []any{map[string]any{"target": "nobody"}}}, comment: new(apitest.CallRefused("MENTION_INPUT"))},
	{name: "responds to no node, with a mention of no form", places: map[string]string{"responds_to": "missing"}, policy: map[string]any{"mentions": []any{"nobody"}},
		added: map[string]any{"mentions": []any{map[string]any{"target": "nobody"}}}, comment: treePlaceRefused},
	{name: "under no node of a closed issue", onClosed: true, places: map[string]string{"under": "missing"},
		comment: treePlaceRefused, ask: new(apitest.CallRefused("ISSUE_CLOSED"))},
	{name: "after with no under on a closed issue", onClosed: true, places: map[string]string{"after": "missing"}, comment: treePlaceComment, ask: treePlaceAsk},
}

func (rig treePlaceRig) requirePlace(t *testing.T, command, class string, place treePlace) string {
	t.Helper()
	want := place.comment
	words := "body"
	if command == "dispatch_ask" {
		want, words = place.ask, "question"
	}
	if want == nil {
		return ""
	}
	if place.readers != nil && !slices.Contains(place.readers, class) {
		want = treePlaceRefused
	}
	what := command + " " + place.name + " as " + class
	arguments := map[string]any{words: "Which way does this one grow?", "issue": treeIssue}
	switch {
	case place.onDocument:
		delete(arguments, "issue")
		arguments["artifact"] = rig.document
	case place.onClosed:
		arguments["issue"] = treeClosedIssue
	}
	maps.Copy(arguments, place.policy)
	for input, node := range place.places {
		arguments[input] = rig.addresses[node]
	}
	for member := range place.added {
		delete(arguments, member)
	}
	call := rig.MakeCall(t, rig.Class(t, class), command, arguments, place.added)
	apitest.RequireCall(t, what, call, *want)
	var refusal apitest.RefusalAnswer
	if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
		t.Fatalf("%s: read its answer %s: %v", what, call.Body, err)
	}
	said := refusal.Error
	for _, input := range []string{"after", "responds_to"} {
		if node, named := place.places[input]; named {
			said = strings.ReplaceAll(said, rig.addresses[node], "<"+input+">")
		}
	}
	return said
}

func runTreePlaces(t *testing.T, command string) {
	storetest.OpenFilled(t, treePlacesFixture(t))
	t.Parallel()
	for _, class := range []string{"browser", "project-scoped", "shared-agent"} {
		t.Run(class, func(t *testing.T) {
			t.Parallel()
			rig := newTreePlaceRig(t)
			everyCase := class == "browser"
			for _, place := range treePlaces {
				if everyCase || place.readers != nil {
					rig.requirePlace(t, command, class, place)
				}
			}
			for _, input := range []struct {
				name, under string
				nodes       []string
			}{
				{"under", "", []string{"missing", "hidden", "deleted", "elsewhere", "words"}},
				{"after", "post", []string{"missing", "hidden", "elsewhere", "words"}},
				{"responds_to", "", []string{"missing", "hidden", "deleted", "elsewhere", "words"}},
			} {
				said := map[string]string{}
				for _, node := range input.nodes {
					if !everyCase && node != "missing" && node != "hidden" {
						continue
					}
					places := map[string]string{input.name: node}
					if input.under != "" {
						places["under"] = input.under
					}
					said[node] = rig.requirePlace(t, command, class, treePlace{
						name: input.name + " naming the node " + node, places: places, comment: treePlaceRefused, ask: treePlaceRefused,
					})
				}
				for node, words := range said {
					if words != said["missing"] {
						t.Errorf("%s with %s naming the node %s, as %s, answers %q, and a missing node %q: the answer says which case it was",
							command, input.name, node, class, words, said["missing"])
					}
				}
			}
		})
	}
}

func TestACommentTakesItsPlaceInTheTree(t *testing.T) {
	runTreePlaces(t, "dispatch_comment")
}

func TestAnAskTakesItsPlaceInTheTree(t *testing.T) {
	runTreePlaces(t, "dispatch_ask")
}

func TestAReplyToAMessageOfTheTree(t *testing.T) {
	storetest.OpenFilled(t, treePlacesFixture(t))
	t.Parallel()
	rig := newTreePlaceRig(t)
	message := rig.addresses["message"]
	call := rig.MakeCall(t, rig.Class(t, "browser"), "dispatch_message", map[string]any{
		"issue": treeIssue, "body": "A reply to the message.", "in_reply_to": message[strings.LastIndex(message, "/")+1:],
	}, nil)
	apitest.RequireCall(t, "a reply to the message", call, apitest.CallTaken())
}

func TestAPlaceInAHiddenIssuesTreeAnswersAsForAMissingIssue(t *testing.T) {
	storetest.OpenFilled(t, treePlacesFixture(t))
	t.Parallel()
	rig := newTreePlaceRig(t)
	rig.RequireRowsHeld(t, "the hidden issue", apitest.WriteIssuePrivate)
	for _, class := range []string{"project-scoped", "shared-agent"} {
		caller := rig.Class(t, class)
		for command, words := range map[string]string{"dispatch_comment": "body", "dispatch_ask": "question"} {
			for _, input := range []string{"under", "after", "responds_to"} {
				answers := map[string]string{}
				for _, issue := range []string{apitest.WriteIssuePrivate, apitest.MissingIssue} {
					call := rig.MakeCall(t, caller, command, map[string]any{"issue": issue, words: "Who reads this?", input: rig.addresses["post"]}, nil)
					if call.Status < http.StatusBadRequest || call.Status >= http.StatusInternalServerError {
						t.Errorf("%s on %s with %s as %s answered %d %s, want a refusal", command, issue, input, class, call.Status, call.Body)
					}
					answers[issue] = strings.ReplaceAll(call.Body, issue, "<issue>")
				}
				if hidden, missing := answers[apitest.WriteIssuePrivate], answers[apitest.MissingIssue]; hidden != missing {
					t.Errorf("%s with %s as %s: a hidden issue answers %s, and a missing one %s", command, input, class, hidden, missing)
				}
			}
		}
	}
}
