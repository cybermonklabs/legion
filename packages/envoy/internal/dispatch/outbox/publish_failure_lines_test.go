package outbox

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The outbox's publish failure lines are the ones the alert on publish failures selects, by
// severity ERROR and the exact message, reading event_id and error. One scan of an event whose
// legacy issue subject NATS refuses, with its stand-in, and whose role route fails writes all
// three through their real writers, under the handler Dispatch logs through
// (logging.NewCloudHandler): each is one JSON object with severity ERROR, its message, event_id
// a JSON number and error a string.
//
// Not parallel: it swaps the default logger (logtest.SetDefault).
func TestThePublishFailureLinesAreTheFormTheAlertReads(t *testing.T) {
	const (
		issueTopic = "notifications.dispatch.issue.T-1.message.created"
		roleTopic  = "notifications.role.reviewer"
	)
	var logged lockedBuffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Too large for NATS"},
	})
	publisher := &refusingPublisher{
		refuse: issueTopic, fail: roleTopic, failure: errors.New("the server answered with an error"),
		attempts: map[string]int{},
	}
	deps := withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker})

	holding(t, deps).scan(context.Background(), unfenced{})
	text := func(value jsontext.Value) string {
		var decoded string
		if value.Kind() != '"' || jsonv2.Unmarshal(value, &decoded) != nil {
			return ""
		}
		return decoded
	}
	for _, message := range []string{
		"dispatch outbox: publish event",
		"dispatch outbox: destination refused",
		"dispatch outbox: the stand-in was refused too",
	} {
		var found []map[string]jsontext.Value
		for line := range strings.Lines(logged.String()) {
			var entry map[string]jsontext.Value
			if err := jsonv2.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("a line of the log is not one JSON object that names each member once: %v\n%s", err, line)
			}
			if text(entry["message"]) == message {
				found = append(found, entry)
			}
		}
		if len(found) != 1 {
			t.Errorf("logged %d lines with message %q, want one:\n%s", len(found), message, logged.String())
			continue
		}
		entry := found[0]
		if got := text(entry["severity"]); got != "ERROR" {
			t.Errorf("%q: severity = %q, want ERROR: %v", message, got, entry)
		}
		if got := entry["event_id"]; got.Kind() != '0' || got.String() != strconv.FormatInt(event.ID, 10) {
			t.Errorf("%q: event_id = %s, want the event's id %d as a JSON number: %v", message, got, event.ID, entry)
		}
		if got := text(entry["error"]); got == "" {
			t.Errorf("%q: error = %s, want a string naming the failure: %v", message, entry["error"], entry)
		}
	}
}
