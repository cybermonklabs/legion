//go:build testhooks

package routes_test

import (
	"encoding/json"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var openAPIMembersOfOtherSets = map[string]string{
	"AcceptDeliveryStateInput.state":  "the state that a write asks for a post's delivery",
	"AcceptedCommentDelivery.state":   "a delivery attempt's state",
	"AcceptedMessageDeliveryV2.state": "a delivery attempt's state",
	"AgentRow.state":                  "an agent session's state",
	"AnswerAskStateInput.state":       "the change that a write asks for, which its operation's oneOf lists",
	"ArtifactApproval.state":          "a document's approval state",
	"ArtifactApprovalWithTrees.state": "a document's approval state",
	"ArtifactReview.state":            "a review's verdict",
	"ArtifactReviewRead.state":        "a review's verdict",
	"ArtifactReviewV2Input.state":     "a review's verdict",
	"AskThread.route_status":          "how far a route reaches",
	"BlockPin.state":                  "how a pinned block stands now",
	"BlockPinRead.state":              "how a pinned block stands now",
	"BuildTestCase.status":            "a Bazel test case's status",
	"CommentDelivery.state":           "a delivery attempt's state",
	"CommentStateInput.state":         "the change that a write asks for, which its operation's oneOf lists",
	"CommentTakeInput.state":          "the state that a write asks for a post's delivery",
	"CommentWriteReceiptInput.state":  "the state that a write asks for a post's delivery",
	"DeclineAskStateInput.state":      "the change that a write asks for, which its operation's oneOf lists",
	"DefinitionAgent.state":           "how a definition's agent stands",
	"DefinitionAnswerRead.state":      "how a definition's agent stands",
	"HostedCICensusAnswer.state":      "a census answer's state: produce, complete, pending or unavailable",
	"HostedCIFacts.state":             "how far the stored copy vouches for a run or job: terminal, pending or unknown",
	"HostedCIJobFact.status":          "a workflow job's status as GitHub sent it",
	"HostedCIRunFact.status":          "a workflow run's status as GitHub sent it",
	"IssueClaimLiveness.holder_state": "a claim holder's liveness",
	"IssueListItemV2.route_status":    "how far a route reaches",
	"IssuePullRequestV2.state":        "a pull request's state",
	"IssueReachV2.holder_state":       "a claim holder's liveness",
	"IssueReachV2.route_status":       "how far a route reaches",
	"KeepDecisionStateInput.state":    "the state that a write asks for a decision",
	"LegionRoleClaim.state":           "a role claim's state",
	"MergeBotRunV2.status":            "a workflow run's status",
	"MergeBotShadowRunV2.status":      "a workflow run's status",
	"MessageDelivery.state":           "a delivery attempt's state",
	"MyReviewRow.state":               "a review's verdict",
	"PassRecord.state":                "a reconcile pass's state",
	"Priority.state":                  "a priority's state",
	"PriorityRow.state":               "a priority's state",
	"RecordResponse.state":            "a credential request's state",
	"ResolveAskStateInput.state":      "the change that a write asks for, which its operation's oneOf lists",
	"ResolveCommentStateInput.state":  "the change that a write asks for, which its operation's oneOf lists",
	"RetractResultStateInput.state":   "the state that a write asks for a result",
	"SearchRecordRead.status":         "how a search ended",
	"StopGoingRunStateInput.state":    "the state that a write asks for a Going run",
	"Subscriber.state":                "an agent session's state",
	"TailEntry.state":                 "a merge queue entry's state",
	"TaskCheck.state":                 "a check's state",
	"TaskPull.state":                  "a pull request's state",
	"TextRewrite.state":               "a rewrite's state",
	"TextRewriteWithTrees.state":      "a rewrite's state",
	"WriteRecipient.state":            "how a write reached a recipient",
	"WriteRecipientAttempt.state":     "a delivery attempt's state",
}

// An issue's status, an ask's state and an urgency are closed sets that Go holds as plain strings,
// so a field of one that has no closedset tag reaches a client as any string. A member named for
// one of them lists that set, lists values that are none of the set's, or is named here. A member
// lists null only where the server takes a null. The sets are also read against each check in the
// table below, since a check with a list of its own would refuse a value that the document offers.
// The /api/v1 document is not read: it lists a set only where the field's tag ends in ",v1".
func TestEveryMemberOfAClosedSetListsTheValuesTheServerTakes(t *testing.T) {
	t.Parallel()
	type check struct {
		name  string
		takes func(string) bool
		also  []string
	}
	type closedSet struct {
		values []string
		checks []check
	}
	sets := map[string]closedSet{
		"status": {values: model.IssueStatuses, checks: []check{{name: "an issue's status", takes: model.IsIssueStatus}}},
		"state": {values: pmdoc.AskStateChoices, checks: []check{{name: "an ask's state", takes: func(value string) bool {
			return new(asks.NodeAnswer).Read(graphstore.TupleAnswerState, value) == nil
		}}}},
		"urgency": {values: pmdoc.AskUrgencyChoices, checks: []check{
			{name: "a message's urgency", takes: conversationkit.ValidMessageUrgencyForTest},
			{name: "an ask's urgency, where a blank one is none given", also: []string{""}, takes: func(value string) bool {
				_, err := askroutes.NewAskOf(askroutes.CreateAskInput{Urgency: value}, false)
				return err == nil
			}},
			{name: "the Inbox's urgency filter", also: []string{core.QueryNone}, takes: func(value string) bool {
				_, err := inbox.ParseInboxScopeFiltersForTest(inbox.InboxScopeFiltersForTest{Urgency: []string{value}})
				return err == nil
			}},
		}},
	}
	otherNames := map[string]string{"IssueStateInput.state": "status", "WorkflowStatus.value": "status"}
	listsOfTheirOwn := map[string]bool{
		"InvocationStep.state": true, "IssueCloseState.state": true, "IssuePullRequest.state": true,
		"TimelineOutput/oneOf/0.state": true, "TimelineChildStatusSpan.status": true,
	}
	alsoLists := map[string]any{
		"InboxThreadFilters.urgency": core.QueryNone,
		"CreateMessageInput.urgency": nil,
		"DirectPostInput.urgency":    nil,
		"DecisionEntry.answer_state": nil,
		"DecisionEntry.urgency":      nil,
		"EditAskV2Input.urgency":     nil,
		"PatchIssueV2Input.status":   nil,
	}

	documents, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatalf("render the documents: %v", err)
	}
	seen, offered, listing := map[string]bool{}, map[string]bool{"": true}, map[string]int{}
	readMembers := func(path string, node map[string]any) {
		enum, _ := node["enum"].([]any)
		for _, entry := range enum {
			if value, isString := entry.(string); isString {
				offered[value] = true
			}
		}
		properties, _ := node["properties"].(map[string]any)
		for name, declared := range properties {
			member, _ := declared.(map[string]any)
			if items, isList := member["items"].(map[string]any); isList {
				member = items
			}
			if !openAPITypeHolds(member["type"], "string") {
				continue
			}
			key := strings.TrimPrefix(path, "/components/schemas/") + "." + name
			word := name[strings.LastIndex(name, "_")+1:]
			if other, renamed := otherNames[key]; renamed {
				word = other
			}
			set, named := sets[word]
			if !named {
				continue
			}
			seen[key] = true
			listed, _ := member["enum"].([]any)
			want := openAPIEnumOf(set.values)
			if also, more := alsoLists[key]; more {
				want = append(want, also)
			}
			holds, elsewhere := openAPIMembersOfOtherSets[key]
			switch {
			case elsewhere && len(listed) > 0:
				t.Errorf("%s lists %v, and openAPIMembersOfOtherSets says that it holds %s and lists nothing", key, listed, holds)
			case elsewhere:
			case listsOfTheirOwn[key] && len(listed) > 0:
			case slices.Equal(listed, want):
				listing[word]++
			case len(listed) == 0 || slices.ContainsFunc(want, func(value any) bool { return slices.Contains(listed, value) }):
				t.Errorf("%s lists %v, want %v: give its Go field the closedset tag, with required:\"true\" where the server refuses a null, "+
					"name in alsoLists the value that it takes beside the set's, or say in openAPIMembersOfOtherSets what it holds", key, listed, want)
			}
		}
	}
	for _, document := range documents {
		if document.Path == api.OpenAPIDocumentPath {
			continue
		}
		var tree any
		if err := json.Unmarshal(document.Bytes, &tree); err != nil {
			t.Fatalf("read %s: %v", document.Path, err)
		}
		apitest.WalkOpenAPI(tree, "", readMembers)
	}
	for _, keys := range []iter.Seq[string]{maps.Keys(openAPIMembersOfOtherSets), maps.Keys(otherNames), maps.Keys(listsOfTheirOwn), maps.Keys(alsoLists)} {
		for key := range keys {
			if !seen[key] {
				t.Errorf("the documents have no string member %s, which this test names", key)
			}
		}
	}
	for word, set := range sets {
		if listing[word] == 0 {
			t.Errorf("no member of the documents lists the values of a %s, so this test proves nothing for it", word)
		}
		for _, check := range set.checks {
			want := slices.Concat(set.values, check.also)
			for value := range offered {
				if took, wanted := check.takes(value), slices.Contains(want, value); took != wanted {
					t.Errorf("the check of %s takes %q: %v, want %v", check.name, value, took, wanted)
				}
			}
		}
	}
}

func TestEachAskListTakesTheStatesInItsOwnOrder(t *testing.T) {
	t.Parallel()
	for _, list := range []struct {
		query any
		want  []string
	}{
		{askroutes.AskListV2Query{}, slices.Concat(pmdoc.AskStateChoices, []string{asks.StateAll})},
		{askroutes.IssueAsksV2Query{}, slices.Concat([]string{asks.StateAll}, pmdoc.AskStateChoices)},
	} {
		schema, err := core.CompileV2Query(list.query)
		if err != nil {
			t.Fatalf("compile %T: %v", list.query, err)
		}
		if state, _ := schema.Field("state"); !slices.Equal(state.Enum, list.want) {
			t.Errorf("the state key of %T takes %v, want %v", list.query, state.Enum, list.want)
		}
	}
}

func TestAStateWriteTakesEachStateOfItsSet(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		route       string
		states      []string
		never, also []string
	}{
		{route: "PUT /api/v2/issues/{key}/state", states: model.IssueStatuses},
		{
			route: "PUT /api/v2/asks/{id}/state", states: pmdoc.AskStateChoices,
			never: []string{asks.StateOpen}, also: []string{model.AskResolutionDeclined, "retracted"},
		},
	} {
		want := slices.DeleteFunc(slices.Clone(write.states), func(state string) bool { return slices.Contains(write.never, state) })
		want = append(want, write.also...)
		slices.Sort(want)
		if arms := slices.Sorted(maps.Keys(testserver.TableRoute(t, write.route).Body.Arms)); !slices.Equal(arms, want) {
			t.Errorf("%s takes the states %v, want %v: every state of the set but %v, and the changes %v", write.route, arms, want, write.never, write.also)
		}
	}
}

func openAPIEnumOf(values []string) []any {
	enum := make([]any, len(values))
	for index, value := range values {
		enum[index] = value
	}
	return enum
}
