package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A person's node.changed reaches whom a person's comment on the issue reaches - its topic, the
// session that holds its claim, or with no claim and no route the sessions its spec credits - and
// the author session of each node it names, which holds no claim; an agent's reaches the issue's
// topic alone, which it marks quiet, so it wakes nobody, its own author and the claimant included.
func TestANodeChangedReachesTheClaimantTheSpecAndEachNodesAuthorForAPersonsActAlone(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	proposer := model.Actor{Kind: "session", ID: "session-proposer"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	const (
		issueTopic    = "notifications.dispatch.issue.T-1.node.changed"
		claimantTopic = "notifications.agent.session-claimant"
		proposerTopic = "notifications.agent.session-proposer"
		writerTopic   = "notifications.agent.session-writer"
	)
	issue := new("T-1")
	changed := func(actor model.Actor, act string, authors ...model.Actor) model.Event {
		nodes := make([]model.ChangedNode, len(authors))
		for index, author := range authors {
			nodes[index] = model.ChangedNode{
				Address: "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c1" + strconv.Itoa(index), Kind: "requirement",
				Text: "Writes keep their order.", Under: "dispatch://T-1/message/5a660655-04ad-4ce0-8a9b-93dd03c412b7",
				StateBefore: new("proposed"), StateAfter: "settled", Act: act, Author: author,
			}
		}
		payload := model.NodeChangedEventPayload{Nodes: nodes, ByPerson: actor.Kind == "user"}
		return model.Event{IssueKey: issue, Type: model.NodeChangedEventType, Actor: actor, Payload: payload}
	}

	for _, tc := range []struct {
		name    string
		claim   *model.Actor
		spec    bool
		event   model.Event
		want    []string
		quieted bool
	}{
		{
			name:  "a person's accept of a proposal reaches the claimant and the proposal's author",
			claim: &claimant,
			event: changed(alice, model.NodeActAccepted, proposer),
			want:  []string{issueTopic, claimantTopic, proposerTopic},
		},
		{
			name:  "a person's accept of two proposals of one session reaches that session once",
			claim: &claimant,
			event: changed(alice, model.NodeActAccepted, proposer, proposer),
			want:  []string{issueTopic, claimantTopic, proposerTopic},
		},
		{
			name:  "a person's edit of her own requirement reaches the claimant alone",
			claim: &claimant,
			event: changed(alice, model.NodeActEdited, alice),
			want:  []string{issueTopic, claimantTopic},
		},
		{
			name:  "a person's reject of the claimant's own proposal reaches the claimant once",
			claim: &claimant,
			event: changed(alice, model.NodeActRejected, claimant),
			want:  []string{issueTopic, claimantTopic},
		},
		{
			name:  "a person's accept on an unclaimed issue reaches the writer of its spec and the proposal's author",
			spec:  true,
			event: changed(alice, model.NodeActAccepted, proposer),
			want:  []string{issueTopic, writerTopic, proposerTopic},
		},
		{
			name:  "a person's accept on a claimed issue reaches the claimant, the writer of its spec and the proposal's author",
			claim: &claimant,
			spec:  true,
			event: changed(alice, model.NodeActAccepted, proposer),
			want:  []string{issueTopic, claimantTopic, writerTopic, proposerTopic},
		},
		{
			name:    "an agent's proposal reaches the issue's topic alone, quiet",
			claim:   &claimant,
			event:   changed(proposer, model.NodeActProposed, proposer),
			want:    []string{issueTopic},
			quieted: true,
		},
		{
			name:    "the claimant's own edit of another session's proposal reaches the issue's topic alone, quiet",
			claim:   &claimant,
			event:   changed(claimant, model.NodeActEdited, proposer),
			want:    []string{issueTopic},
			quieted: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			if tc.claim != nil {
				claimIssue(t, database, "T-1", *tc.claim)
			}
			if tc.spec {
				spec := seedDocument(t, database, issue, "spec", writer, []model.Actor{writer})
				if _, err := database.Pool.Exec(context.Background(), `update artifacts set is_primary = true where id = $1`, spec); err != nil {
					t.Fatalf("make the spec the issue's primary document: %v", err)
				}
			}
			event := tc.event
			event.ID = 100
			event.CreatedAt = fixtureTime
			event.Notify = events.NewBroker().Notify(event)
			if got := events.Quiet(event); got != tc.quieted {
				t.Fatalf("events.Quiet = %v, want %v", got, tc.quieted)
			}
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatalf("encode payload: %v", err)
			}
			if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			var holder string
			if tc.claim != nil {
				holder = tc.claim.ID
			}
			publisher := &recordingPublisher{}
			if err := publish(context.Background(), Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}, event, "",
				routing{claimant: holder}, map[string]struct{}{}); err != nil {
				t.Fatalf("publish node.changed: %v", err)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics = %#v, want %#v", got, tc.want)
			}
			requireRecordedAsLookedUp(t, database, tc.event, tc.want)
		})
	}
}

// The outbox reads the authors of the changed nodes from the payload it decodes, and the write from
// the payload it encodes: both name the acting session of each author once, in the nodes' order.
func TestTheWriteReadsTheAuthorsOfChangedNodesAsTheOutboxDoes(t *testing.T) {
	t.Parallel()
	authors := []model.Actor{
		{Kind: "session", ID: "session-first"},
		{Kind: "user", ID: "alice"},
		{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "session-acting"}},
		{Kind: "user", ID: "bob", Act: &model.ActorAct{TokenName: "a token of no session"}},
		{Kind: "session", ID: "session-own", Act: &model.ActorAct{Session: "session-of-its-credential"}},
		{Kind: "session", ID: "session-first"},
		{},
	}
	var payload model.NodeChangedEventPayload
	for _, author := range authors {
		payload.Nodes = append(payload.Nodes, model.ChangedNode{Author: author})
	}
	want := []string{"session-first", "session-acting", "session-own"}
	event := model.Event{Type: model.NodeChangedEventType, Payload: payload}
	written := writtenEvent(t, event).Payload.NodeAuthors
	if published := changedNodeAuthors(event); !slices.Equal(written, want) || !slices.Equal(published, want) {
		t.Errorf("the write reads the authors %q and the outbox %q, want %q from both", written, published, want)
	}
}
