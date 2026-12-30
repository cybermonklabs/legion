package outbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestTwoSessionsCopiesOfAnEventDifferOnlyInTheirTopic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:session-owner"
	seedIssue(t, database, "T-1", &route)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
	alice := model.Actor{Kind: "user", ID: "alice"}
	id := seedComment(t, database, "T-1", alice, "a comment", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Author: alice, Body: "a comment"}},
	})
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	copies := map[string]contracts.Envelope{}
	for _, item := range publisher.all() {
		copies[item.Topic] = item
	}
	owner, ownerSent := copies[contracts.LegacyAgentSubject("session-owner")]
	claimant, claimantSent := copies[contracts.LegacyAgentSubject("session-claimant")]
	if !ownerSent || !claimantSent {
		t.Fatalf("the scan published on %v, want a copy on each session's agent subject", topicsOf(publisher.all()))
	}
	owner.Topic, claimant.Topic = "", ""
	if !reflect.DeepEqual(owner, claimant) {
		t.Fatalf("the two sessions' copies differ in more than their topic:\nsession-owner:    %+v\nsession-claimant: %+v", owner, claimant)
	}
}

func TestEdgeProjectsStatusSummaryFromOutbox(t *testing.T) {
	t.Parallel()
	const hidden = "PRIV-2"
	body := "Dispatch reopened this issue because " + hidden + " is open."
	author := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
	stored, err := json.Marshal(struct {
		Author model.Actor `json:"author"`
		Body   string      `json:"body"`
		ID     string      `json:"id"`
	}{author, body, "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := model.DecodeEventPayload("comment.created", stored)
	if err != nil {
		t.Fatal(err)
	}
	event := model.Event{ID: 41, IssueKey: new("ALPHA-1"), Project: "ALPHA", Seq: 7, Type: "comment.created", Actor: author, Notify: true,
		CreatedAt: time.Date(2026, time.November, 23, 20, 0, 0, 0, time.UTC), Payload: payload}
	item, _, err := Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(item.PayloadSummary, hidden) {
		t.Fatalf("outbox did not include the issue in the old summary: %q", item.PayloadSummary)
	}
	item.Topic = contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", event.Type)
	const fixture, name = "packages/envoy/cmd/listener/testdata/dispatch-frames.json", "the outbox's copy of a status comment on ALPHA-1 naming PRIV-2 in its summary"
	var written struct {
		Frames map[string]string `json:"frames"`
	}
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), fixture))
	if err == nil {
		err = json.Unmarshal(data, &written)
	}
	if err != nil {
		t.Fatalf("read %s: %v", fixture, err)
	}
	var judged contracts.Envelope
	if err := json.Unmarshal([]byte(written.Frames[name]), &judged); err != nil {
		t.Fatalf("decode %s's frame %q: %v", fixture, name, err)
	}
	if !reflect.DeepEqual(item, judged) {
		t.Fatalf("the outbox writes the status comment as %+v, and the frame the listener's tests read is %+v (internal/dispatch/envoy/listener_fixtures_test.go writes it)", item, judged)
	}
}
