//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The body names the party, and the comment is delivered to it in the mode the request asks for:
// nothing but the text said who it was for. A word typed straight after a mention's `)` is the
// link's next word, as every renderer draws it, so that mention names s1 all the same: text reads
// a link's address to the link's own `)`. The send is the relay's, behind the create's
// own answer, so the attempt is read once it has settled (settledCommentDeliveries) rather than
// off the 201, which carries it pending.
func TestCommentBodyMentionDelivers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
	}{
		{"a mention and its sentence", "[planner](dispatch://agent/s1) please look."},
		{"a word typed straight after a mention's address", "[@Bob](dispatch://agent/s1)hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, sends := apitest.PartyListener(t)
			defer listener.Close()
			handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Body mention", "before")

			created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": tc.body, "delivery": "btw",
			}))
			read := apitest.ReadCommentThread(t, handler, created.ID).Comment
			if read.Body != tc.body {
				t.Fatalf("%s: stored body = %q, want %q", tc.name, read.Body, tc.body)
			}
			if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" ||
				created.Mentions[0].Delivery != "btw" {
				t.Fatalf("%s: body mention = %#v, want one btw mention of session:s1", tc.name, created.Mentions)
			}
			attempts := testserver.SettledCommentDeliveries(t, database, created.ID)
			if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" ||
				attempts[0].Delivery != "btw" {
				t.Fatalf("%s: body delivery = %#v, want one sent btw attempt of session:s1", tc.name, attempts)
			}
			if len(sends()) != 1 {
				t.Fatalf("%s: sends = %#v, want one", tc.name, sends())
			}
		})
	}
}

// A body that names one party twice names one party: the repeat is dropped before any rule reads
// the set, so the comment is delivered once and nothing is refused.
func TestCommentBodyMentionRepeatDeliversOnce(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Repeated party", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "[planner](dispatch://agent/s1) and [planner](dispatch://agent/s1) again.",
	}))
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" {
		t.Fatalf("repeated party = %#v, want one mention", created.Mentions)
	}
	if attempts := testserver.SettledCommentDeliveries(t, database, created.ID); len(attempts) != 1 {
		t.Fatalf("repeated party deliveries = %#v, want one", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

// The request's array and the body name the same party: it is one party, and no "must not repeat
// a target" refusal, which is about an array that repeats one of its own.
func TestCommentArrayAndBodyNameOneParty(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Array and body", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "[planner](dispatch://agent/s1) please look.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	attempts := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(created.Mentions) != 1 || len(attempts) != 1 || len(sends()) != 1 {
		t.Fatalf("array and body = %#v / %#v / %#v, want one of each",
			created.Mentions, attempts, sends())
	}
}

// A caller that still sends an array alone is served exactly as before: the field is not going
// away, and nothing but the dashboard composer ever sent one.
func TestCommentMentionsArrayStillServed(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Array caller", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body":     "Nothing in these words names anybody.",
		"mentions": []map[string]any{{"target": "session:s1"}},
		"delivery": "aside",
	}))
	attempts := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(created.Mentions) != 1 || created.Mentions[0].Delivery != "aside" ||
		len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("array caller = %#v / %#v", created.Mentions, attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

// A person does not count toward the cap either: ten delivering parties and a person is ten.
func TestCommentBodyPersonDoesNotCountTowardTheCap(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Person and the cap", "before")

	words := []string{"[Alice](dispatch://person/alice@example.com)"}
	for index := range 10 {
		words = append(words, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	response := apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": strings.Join(words, " "),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("ten parties and a person: status=%d body=%s", response.Code, response.Body.String())
	}
}

// Each refusal keyed on the party set, with the code and the reason it has always answered, and
// with nothing written and nothing sent. The first of them is the one the dashboard never asks
// for: the composer's send carries `delivery` only while the draft's own words name a party
// (`draftParties(body).named` in `attempt`, web/src/features/conversation/send-request.ts), so a
// typed `/btw` with no mention reaches the server as the reader's own first word, and the
// server's side of that - `delivery requires mentions` in validateCommentMentions - stands here.
func TestCommentPartySetRefusals(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Party refusals", "before")

	eleven := make([]string, 0, 11)
	for index := range 11 {
		eleven = append(eleven, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	for _, tc := range []struct {
		name   string
		input  map[string]any
		reason string
	}{
		{
			"a delivery mode with no party named anywhere",
			map[string]any{"body": "Nobody at all.", "delivery": "btw"},
			"delivery requires mentions",
		},
		{
			"more delivering parties in the body than the cap",
			map[string]any{"body": strings.Join(eleven, " ")},
			"mentions allow at most 10 targets",
		},
		{
			"a delivery mode outside the three, on a party the body names",
			map[string]any{"body": "[planner](dispatch://agent/s1)", "delivery": "interrupt"},
			"delivery must be one of btw, aside, steer",
		},
		{
			"an array target of no known form, beside a party the body names",
			map[string]any{
				"body":     "[planner](dispatch://agent/s1)",
				"mentions": []map[string]any{{"target": "agent:s1"}},
			},
			"mention target must be role:",
		},
		{
			"an array that repeats one of its own targets",
			map[string]any{
				"body":     "[planner](dispatch://agent/s1)",
				"mentions": []map[string]any{{"target": "role:reviewer"}, {"target": "role:reviewer"}},
			},
			"mentions must not repeat a target",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := apitest.PostMentionedComment(t, handler, issue.Key, tc.input)
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) ||
				!strings.Contains(response.Body.String(), tc.reason) {
				t.Fatalf("%s: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
			if rows := apitest.CountCommentRows(t, handler, issue.Key); rows != 0 {
				t.Fatalf("%s: the issue holds %d comments, want none", tc.name, rows)
			}
			if len(sends()) != 0 {
				t.Fatalf("%s: sends = %#v, want none", tc.name, sends())
			}
		})
	}
}

// A role reference always names a route the server takes: text reads a role token by the charset
// model.ParseRoute reads `role:<token>` by, so the two readers agree and no role address can earn
// the refusal an agent address of the wider grammar earns (partyTarget writes `role:` and the id).
// If this test fails because it is brittle, delete it.
func TestCommentBodyRoleTokensAreTheRouteRoleTokens(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"reviewer", "rev-2", "r", "9", "Reviewer", "sre_oncall", "rev.2", ""} {
		found := text.Extract("Waiting on dispatch://role/"+token+" today.", text.Origins{})
		named := len(found) == 1 && found[0].Kind == "role" && found[0].ID == token
		_, err := model.ParseRoute("role:" + token)
		if named != (err == nil) {
			t.Errorf("role token %q: the grammar names a role %v, ParseRoute takes the route %v",
				token, named, err == nil)
		}
	}
}

// An edit changes who the record names, because the record's parties are in its text, and the
// target its new body adds is delivered: the edit writes that mention's comment_mentions row,
// its attempt and its delivery intent, in the mode a create with no delivery member gets
// (dispatch://INFRA-7343, plan v9, R1; comment_mentions is the delivery ledger, and the edit is
// a delivery writer like the create). The edit's own request sends nothing, as no write of this
// build does: the one send the listener is given is the relay's, of the intent the edit
// committed.
func TestCommentEditChangesWhoItNamesAndCommitsTheAddedMentionsIntent(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edited mention", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Nobody yet.",
	}))
	if len(sends()) != 0 {
		t.Fatalf("sends before the edit = %#v, want none", sends())
	}
	body := "[planner](dispatch://agent/s1) please look."
	read := editMentionedComment(t, handler, created.ID, body)
	if read.Body != body {
		t.Fatalf("edited body = %q", read.Body)
	}
	if len(read.Mentions) != 1 || read.Mentions[0].Target != "session:s1" ||
		read.Mentions[0].Delivery != "steer" {
		t.Fatalf("the edit's mentions = %#v, want one steer mention of session:s1", read.Mentions)
	}
	if len(read.Deliveries) != 1 || read.Deliveries[0].Target != "session:s1" ||
		read.Deliveries[0].Attempt != 1 {
		t.Fatalf("the edit's attempts = %#v, want attempt 1 of session:s1", read.Deliveries)
	}
	intents := testserver.IntentsOf(t, database, created.ID)
	if len(intents) != 1 || intents[0].Target != "session:s1" || intents[0].Attempt != 1 ||
		intents[0].Reason != model.IntentReasonMention || intents[0].PostKind != model.IntentPostComment {
		t.Fatalf("the edit's delivery intents = %#v, want one mention intent of session:s1, attempt 1", intents)
	}
	attempts := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" {
		t.Fatalf("the edited comment's attempts = %#v, want one sent attempt of session:s1", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends after the edit = %#v, want the relay's one send of the mention the edit added", sends())
	}
}

// A party reference a code context holds names nobody: the body is showing the address rather
// than naming its party, which is how every renderer of the record draws it. The three contexts
// are a fenced code block, an indented code block and a code span; nothing is listed, nothing is
// resolved and nothing is sent for any of them.
func TestCommentBodyMentionInCodeIsNeverDelivered(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Party in code", "before")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"a fenced code block", "Run this:\n\n```\ndispatch://agent/s1\n```"},
		{"an indented code block", "Run this:\n\n    dispatch://agent/s1\n"},
		{"a code span", "The address `dispatch://agent/s1` names the planner."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key,
				map[string]any{"body": tc.body}))
			if len(created.Mentions) != 0 || len(created.Deliveries) != 0 {
				t.Fatalf("%s = %#v / %#v, want neither", tc.name, created.Mentions, created.Deliveries)
			}
			if read := apitest.ReadCommentThread(t, handler, created.ID).Comment; len(read.Deliveries) != 0 {
				t.Fatalf("%s deliveries = %#v, want none", tc.name, read.Deliveries)
			}
		})
	}
	if len(sends()) != 0 {
		t.Fatalf("sends = %#v, want none", sends())
	}
}

// A body whose only party is in code names nobody at all, so a delivery mode beside it is the
// refusal a body naming nobody has always earned - for a person written there as well, a person
// in prose being somebody named.
func TestCommentBodyMentionInCodeNamesNobodyForDelivery(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Code and delivery", "before")

	for _, tc := range []struct {
		name string
		body string
	}{
		{"an agent in a fenced block", "```\ndispatch://agent/s1\n```"},
		{"a role in a code span", "Write `dispatch://role/reviewer` here."},
		{"a person in a code span", "Write `dispatch://person/alice@example.com` here."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := apitest.PostMentionedComment(t, handler, issue.Key,
				map[string]any{"body": tc.body, "delivery": "btw"})
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) ||
				!strings.Contains(response.Body.String(), "delivery requires mentions") {
				t.Fatalf("%s: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
		})
	}
}

// A party in code does not count toward the cap either: eleven party references with one of them
// in a code span is ten delivering parties.
func TestCommentBodyMentionInCodeDoesNotCountTowardTheCap(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Code and the cap", "before")

	words := []string{"`dispatch://role/spelled-out`"}
	for index := range 10 {
		words = append(words, fmt.Sprintf("[r%d](dispatch://role/r%d)", index, index))
	}
	response := apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": strings.Join(words, " "),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("ten parties and one in code: status=%d body=%s", response.Code, response.Body.String())
	}
}

// The same party written in code and outside it is named by the occurrence outside: the code one
// decides nothing but its own delivery, and the worded link is the ordinary mention it always was.
func TestCommentBodyMentionOutsideCodeStillDelivers(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Code and prose", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The address is `dispatch://agent/s1`, so [planner](dispatch://agent/s1) please look.",
	}))
	if len(created.Mentions) != 1 || created.Mentions[0].Target != "session:s1" {
		t.Fatalf("code and prose = %#v, want one mention of session:s1", created.Mentions)
	}
	attempts := testserver.SettledCommentDeliveries(t, database, created.ID)
	if len(attempts) != 1 || attempts[0].Target != "session:s1" || attempts[0].State != "sent" {
		t.Fatalf("code and prose deliveries = %#v, want one sent attempt of session:s1", attempts)
	}
	if len(sends()) != 1 {
		t.Fatalf("sends = %#v, want one", sends())
	}
}

func TestQuotedBodyPartiesRemainCitations(t *testing.T) {
	t.Parallel()
	body := "> [Earlier reader](dispatch://agent/s1)\n" +
		"continued without a marker to dispatch://role/earlier\n\n" +
		"- > Nested citation to dispatch://role/witness\n\n" +
		"Please reply, [current reviewer](dispatch://role/reviewer)."
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences(body, text.Origins{}))
	if err != nil || !core.CommentPartiesNamedForTest(&parties) || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"role:reviewer"}) {
		t.Fatalf("quoted citation produced unexpected recipients: %+v, %v", parties, err)
	}
	indexed := text.Indexed(pmdoc.ReadBodyReferences(body, text.Origins{}))
	if len(indexed) != 4 || indexed[0].Kind != "session" || indexed[0].ID != "s1" {
		t.Fatalf("the quoted agent citation is missing from the references: %+v", indexed)
	}
	parties, err = core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences("> dispatch://agent/s1", text.Origins{}))
	if err != nil || core.CommentPartiesNamedForTest(&parties) || len(core.CommentPartiesTargetsForTest(&parties)) != 0 {
		t.Fatalf("a comment containing only a quoted address: %+v, %v", parties, err)
	}
}

func TestQuotedBodyPartiesInDelimitedPreambleAreNotRecipients(t *testing.T) {
	t.Parallel()
	const body = "---\n> Earlier witness: dispatch://agent/s1\n---\n\nPlease reply, dispatch://agent/s2."
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences(body, text.Origins{}))
	if err != nil || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"session:s2"}) {
		t.Fatalf("preamble citation produced unexpected recipients: %+v, %v", parties, err)
	}
	indexed := text.Indexed(pmdoc.ReadBodyReferences(body, text.Origins{}))
	if len(indexed) != 2 || indexed[0].ID != "s1" {
		t.Fatalf("the preamble citation is missing from the references: %+v", indexed)
	}
}

func TestQuotedTableOverflowNamesNobody(t *testing.T) {
	t.Parallel()
	const body = "> | Witness |\n> | --- |\n> | earlier | dispatch://agent/s1 |\n\nPlease reply, dispatch://agent/s2."
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences(body, text.Origins{}))
	if err != nil || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"session:s2"}) {
		t.Fatalf("quoted excess table cell produced unexpected recipients: %+v, %v", parties, err)
	}
}

func TestBodyPartyRangesKeepAuthoredTableAndListRecipients(t *testing.T) {
	t.Parallel()
	const body = "| Current reader |\n| --- |\n| dispatch://role/reviewer | dispatch://role/discarded |\n\n" +
		"- Also ask dispatch://role/owner"
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences(body, text.Origins{}))
	if err != nil || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"role:reviewer", "role:owner"}) {
		t.Fatalf("table and list recipients: %+v, %v", parties, err)
	}
}

func TestBodyPartyRangesExcludeFootnoteDefinitions(t *testing.T) {
	t.Parallel()
	const body = "Please ask dispatch://role/reviewer.[^x]\n\n[^x]: dispatch://role/footnote"
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, pmdoc.ReadBodyPartyReferences(body, text.Origins{}))
	if err != nil || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"role:reviewer"}) {
		t.Fatalf("footnote definition produced unexpected recipients: %+v, %v", parties, err)
	}
}

func TestOverBudgetBodyCannotInferRecipients(t *testing.T) {
	t.Parallel()
	block := strings.TrimSpace(strings.Repeat("a  \n", 6_000))
	body := "> Earlier witness: dispatch://agent/s1\n\n" + strings.Join([]string{block, block, block}, "\n\n")
	if _, err := pmdoc.Parse(body); !errors.Is(err, pmdoc.ErrTooManyElements) {
		t.Fatalf("fixture must exceed the parse element limit: %v", err)
	}
	if err := itemblocks.Check("body", body); err != nil {
		t.Fatalf("fixture must fit the comment write limits: %v", err)
	}
	references := pmdoc.ReadBodyPartyReferences(body, text.Origins{})
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, references)
	if err != nil || core.CommentPartiesNamedForTest(&parties) || len(core.CommentPartiesTargetsForTest(&parties)) != 0 {
		t.Fatalf("an over-budget body nominated recipients: %+v, %v", parties, err)
	}
	var explicit core.CommentInputForTest
	if err := json.Unmarshal([]byte(`{"mentions":[{"target":"session:s2"}]}`), &explicit); err != nil {
		t.Fatal(err)
	}
	parties, err = core.CommentPartiesOfForTest(explicit, references)
	if err != nil || !slices.Equal(core.CommentPartiesTargetsForTest(&parties), []string{"session:s2"}) {
		t.Fatalf("explicit recipient was lost: %+v, %v", parties, err)
	}
}

// A person is named by kind, not by elimination. A non-routable agent address is refused,
// rather than treated as a person. An address in code names nobody.
func TestCommentPartiesOfNamesThePersonByKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		body    string
		targets []string
		people  []string
		named   bool
		refused bool
	}{
		{"an agent", "[p](dispatch://agent/s1) please look.", []string{"session:s1"}, nil, true, false},
		{"a role", "[r](dispatch://role/reviewer) please look.", []string{"role:reviewer"}, nil, true, false},
		{"a person mention", "[@Alice](dispatch://person/alice@example.com) should see this.", nil, []string{"alice@example.com"}, true, false},
		{"a person citation", "[Alice](dispatch://person/alice@example.com) wrote this.", nil, nil, true, false},
		{"an agent address no route reaches", "[x](dispatch://agent/a.b) please look.", nil, nil, false, true},
		{"an agent address in a code span", "`dispatch://agent/s1` names nobody.", nil, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, text.ExtractAt(tc.body, text.Origins{}))
			if (err != nil) != tc.refused {
				t.Fatalf("commentPartiesOf(%q) error = %v, want refusal: %v", tc.body, err, tc.refused)
			}
			if err != nil {
				return
			}
			if !slices.Equal(core.CommentPartiesTargetsForTest(&parties), tc.targets) || !slices.Equal(core.CommentPartiesPeopleForTest(&parties), tc.people) ||
				core.CommentPartiesNamedForTest(&parties) != tc.named {
				t.Errorf("commentPartiesOf(%q) = %#v / people %#v / named %v, want %#v / people %#v / named %v",
					tc.body, core.CommentPartiesTargetsForTest(&parties), core.CommentPartiesPeopleForTest(&parties), core.CommentPartiesNamedForTest(&parties), tc.targets, tc.people, tc.named)
			}
		})
	}
}

// Person mentions keep their login in first-mention order without making a session delivery.
func TestCommentPartiesOfKeepsEachPersonsLoginOnceInOrder(t *testing.T) {
	t.Parallel()
	body := "[Bob wrote this](dispatch://person/bob@example.com), [@Bob](dispatch://person/bob@example.com), " +
		"[@Alice](dispatch://person/alice@example.com) and [@Bob again](dispatch://person/bob@example.com) should see this."
	parties, err := core.CommentPartiesOfForTest(core.CommentInputForTest{}, text.ExtractAt(body, text.Origins{}))
	if err != nil {
		t.Fatalf("commentPartiesOf(%q) = %v", body, err)
	}
	if want := []string{"bob@example.com", "alice@example.com"}; !slices.Equal(core.CommentPartiesPeopleForTest(&parties), want) {
		t.Fatalf("people = %#v, want %#v: each login once, in the order the body names them", core.CommentPartiesPeopleForTest(&parties), want)
	}
	if len(core.CommentPartiesTargetsForTest(&parties)) != 0 {
		t.Fatalf("targets = %#v, want none: nothing is delivered to a person", core.CommentPartiesTargetsForTest(&parties))
	}
}

// Person mentions never enter the session delivery machinery, even with a delivery mode.
func TestCommentBodyNamingTwoPeopleDeliversToNeither(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.PartyListener(t)
	defer listener.Close()
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Two people", "before")

	created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "[@Bob](dispatch://person/bob@example.com), [@Alice](dispatch://person/alice@example.com) " +
			"and [@Bob again](dispatch://person/bob@example.com) should see this.",
		"delivery": "btw",
	}))
	if len(created.Mentions) != 0 || len(created.Deliveries) != 0 {
		t.Fatalf("two people = %#v / %#v, want neither delivered to", created.Mentions, created.Deliveries)
	}
	if len(sends()) != 0 {
		t.Fatalf("sends = %#v, want none", sends())
	}
}
