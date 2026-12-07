package graphstore

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestATurnsFactsHoldItsSourceAndConversationAndNoneOfItsWords holds AgentInteractionFacts to the
// one shape of a turn of a History conversation: an interaction node, live and reserved for its
// author, made by the person its going_runs row's author_login names (AgentRunAuthor, the login
// canonical) at the moment the turn was started and under no event, in the project its page named,
// carrying its source going_runs and its conversation and nothing else; then that person's own
// node; then the source and the conversation as value tuples, and the authored_by to the person.
// No words, no ends_at and no frame is stated, as an attribute of the node or as a tuple of it. A
// turn started on no project's page names no project.
func TestATurnsFactsHoldItsSourceAndConversationAndNoneOfItsWords(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 30, 0, 123456000, time.UTC)
	const (
		turn         = "0b0c2f47-5f6e-4d7a-9a51-2f2c4f6a0b11"
		conversation = "0b0c2f47-5f6e-4d7a-9a51-2f2c4f6a0b10"
	)
	author := AgentRunAuthor(" Alice ")
	if want := (model.Actor{Kind: "user", ID: "alice", Proven: true}); author.Kind != want.Kind || author.ID != want.ID ||
		author.Proven != want.Proven || author.Owner != nil || author.Service != nil || author.Act != nil {
		t.Fatalf("the author of a turn whose author_login is \" Alice \" is %+v, want %+v", author, want)
	}
	if !SameAuthor(author, model.Actor{Kind: "user", ID: "alice"}) || SameAuthor(author, model.Actor{Kind: "user", ID: "bob"}) {
		t.Errorf("the author of alice's turn is not alice's alone under the one rule: %+v", author)
	}

	for _, started := range []struct{ name, project string }{{"on a page of CORE", "CORE"}, {"on no project's page", ""}} {
		t.Run(started.name, func(t *testing.T) {
			nodes, tuples := AgentInteractionFacts(AgentInteraction{
				ID: turn, Author: author, Project: started.project, Conversation: conversation, At: at,
			})
			if len(nodes) != 2 {
				t.Fatalf("the turn's facts hold %d nodes %+v, want its interaction and alice's person", len(nodes), nodes)
			}
			node := nodes[0]
			if node.Kind != KindInteraction || node.ID != turn || node.Supertag != KindInteraction ||
				node.Visibility != VisibilityAuthor || node.State != StateLive || node.Project != started.project ||
				!node.MadeAt.Equal(at) || node.MadeBy.Kind != "user" || node.MadeBy.ID != "alice" || !node.MadeBy.Proven ||
				node.SourceEvent != NoEvent {
				t.Errorf("the turn's node is %+v, want interaction %s live, reserved for alice, in %q, made by her at %s under no event",
					node, turn, started.project, at)
			}
			if len(node.Attributes) != 2 || node.Attributes[AttributeSource] != InteractionSourceAgentRun ||
				node.Attributes[AttributeConversation] != conversation {
				t.Errorf("the turn's node carries %v, want its source %s and its conversation %s and nothing else",
					node.Attributes, InteractionSourceAgentRun, conversation)
			}
			if person := nodes[1]; person.Kind != KindPerson || person.ID != "alice" {
				t.Errorf("the turn's second node is %+v, want person alice", person)
			}

			var stated []string
			for _, tuple := range tuples {
				if slices.Contains([]string{AttributeWords, AttributeEndsAt, AttributeFrame}, tuple.Kind) {
					t.Errorf("the turn states %s %s, which a turn holds none of", tuple.Kind, tuple.ToID)
				}
				if tuple.FromKind != KindInteraction || tuple.FromID != turn || !tuple.At.Equal(at) || tuple.Who.ID != "alice" ||
					tuple.SourceEvent != NoEvent || !tuple.Asserted {
					t.Errorf("the turn states %+v, want a tuple out of its node, asserted by alice at %s under no event", tuple, at)
				}
				stated = append(stated, tuple.Kind+" "+tuple.ToKind+":"+tuple.ToID)
			}
			want := []string{
				AttributeSource + " " + KindValue + ":" + InteractionSourceAgentRun,
				AttributeConversation + " " + KindValue + ":" + conversation,
				TupleAuthoredBy + " " + KindPerson + ":alice",
			}
			if !slices.Equal(stated, want) {
				t.Errorf("the turn states %v, want %v", stated, want)
			}
		})
	}
}
