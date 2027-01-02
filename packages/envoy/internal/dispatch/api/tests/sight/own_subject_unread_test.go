//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testwait"
)

func updatesSent(publisher *apitest.RecordingOutboxPublisher, issue string) []contracts.Envelope {
	publisher.Mu.Lock()
	defer publisher.Mu.Unlock()
	var sent []contracts.Envelope
	for _, item := range publisher.Items {
		if item.Topic == contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, "issue.updated") {
			sent = append(sent, item)
		}
	}
	return sent
}

func titlesSent(publisher *apitest.RecordingOutboxPublisher, issue string) []string {
	titles := []string{}
	for _, item := range updatesSent(publisher, issue) {
		var event struct{ Payload struct{ Title string } }
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			titles = append(titles, err.Error())
			continue
		}
		titles = append(titles, event.Payload.Title)
	}
	return titles
}

func TestAMessageOnItsOwnSubjectWaitsUntilItsTextCanBeRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	names, author := hiddenNeighbours(t, rig, "An issue")
	issue, other := names.owner, rig.Issue(t, apitest.BrokerTestProject, "Another issue", nil)
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	store := func(issue, title string) {
		recordedEvent{recording: title, kind: "issue.updated", actor: json.RawMessage(author),
			payload: json.RawMessage(fmt.Sprintf(`{"key": %q, "title": %q, "parent": %[3]q, "blocked_by": [%[3]q], "changed": ["title"]}`,
				issue, title, names.issue))}.store(t, rig, issue)
	}
	titles := []string{"The first title", "The second title"}
	store(issue, titles[0])
	store(other, "The other issue's title")
	store(issue, titles[1])

	publisher := &apitest.RecordingOutboxPublisher{}
	var failed atomic.Int32
	testserver.RunOutboxBeside(t, rig.Deps, publisher, func(deps *outbox.Deps) {
		answers := deps.OwnSubjectEvents
		deps.OwnSubjectEvents = func(ctx context.Context, events []model.Event) (map[int64]model.Event, error) {
			namesIssue := slices.ContainsFunc(events, func(event model.Event) bool { return event.IssueKey != nil && *event.IssueKey == issue })
			if !namesIssue || failed.Load() > 0 && len(titlesSent(publisher, other)) != 0 {
				return answers(ctx, events)
			}
			failed.Add(1)
			if sent := titlesSent(publisher, issue); len(sent) != 0 {
				t.Errorf("while the text of its messages could not be read, the issue's subject got %q", sent)
			}
			return nil, errors.New("the events of this issue cannot be read now")
		}
	})
	testwait.Until(t, "the outbox to send the events of both issues", func() (string, bool) {
		sent, beside := titlesSent(publisher, issue), titlesSent(publisher, other)
		return fmt.Sprintf("%q and %q after %d failed reads", sent, beside, failed.Load()), len(sent) >= len(titles) && len(beside) != 0
	})
	if sent := titlesSent(publisher, issue); !slices.Equal(sent, titles) {
		t.Errorf("the issue's subject got %q, want %q", sent, titles)
	}
	for _, item := range updatesSent(publisher, issue) {
		envelope := item
		envelope.Payload = ""
		told := names.counted(encoded(envelope) + item.Payload)
		delete(told, hiddenAgentLabel)
		for what, count := range told {
			if count != 0 {
				t.Errorf("after a failed read the issue's subject names %s %d times: %s", what, count, item.Payload)
			}
		}
	}
}

func TestAnEventThatNoListCanReadHoldsUpNoMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue, other := rig.Issue(t, apitest.BrokerTestProject, "An issue", nil), rig.Issue(t, apitest.BrokerTestProject, "Another issue", nil)
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	author := json.RawMessage(`{"kind":"user","id":"alice"}`)
	unreadable := map[int64]recordedEvent{}
	for _, event := range []recordedEvent{
		{kind: "issue.closed", payload: json.RawMessage(`{"close": 5}`)},
		{kind: "issue.updated", payload: json.RawMessage(`{"title": "A title beside a citation that is a number", "references_changed": [5]}`)},
		{kind: "issue.updated", payload: json.RawMessage(`{"title": "A title beside a citation of no kind", "references_changed": [{"kind": 5}]}`)},
		{kind: "issue.role_holders_changed", payload: json.RawMessage(`{"holders": 5}`)},
		{kind: "check.state_changed", payload: json.RawMessage(`{"results": 5}`)},
		{kind: "child.added", payload: json.RawMessage(`{"child_key": 5}`)},
		{kind: "comment.created", payload: json.RawMessage(`{"deliveries": 5}`)},
	} {
		event.recording, event.actor = event.kind+" "+string(event.payload), author
		unreadable[event.store(t, rig, issue)] = event
	}
	for _, key := range []string{issue, other} {
		recordedEvent{recording: "a title", kind: "issue.updated", actor: author,
			payload: json.RawMessage(fmt.Sprintf(`{"key": %q, "title": "A later title", "changed": ["title"]}`, key))}.store(t, rig, key)
	}

	publisher := &apitest.RecordingOutboxPublisher{}
	testserver.RunOutboxBeside(t, rig.Deps, publisher)
	testwait.Until(t, "the outbox to send the later event of each issue", func() (string, bool) {
		sent, beside := titlesSent(publisher, issue), titlesSent(publisher, other)
		return fmt.Sprintf("%q and %q went out", sent, beside), slices.Contains(sent, "A later title") && slices.Contains(beside, "A later title")
	})
	publisher.Mu.Lock()
	defer publisher.Mu.Unlock()
	for _, item := range publisher.Items {
		id, err := strconv.ParseInt(item.SourceEventID, 10, 64)
		if event, found := unreadable[id]; err == nil && found && item.Topic == contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, event.kind) {
			t.Errorf("the issue's subject got an event that no list can read, %s: %s", event.recording, item.Payload)
		}
	}
}
