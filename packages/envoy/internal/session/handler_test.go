package session_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	session "github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func readRecord(t *testing.T, sessions *session.SessionRegistry, sessionID string) error {
	t.Helper()
	_, err := sessions.Refresh(testwait.Context(t), sessionID)
	return err
}

// If this test fails because it is brittle, delete it.
func TestHandleAgentMessageDecidesOnTheRowAndTheRecord(t *testing.T) {
	t.Parallel()
	client := session.SetupNATS(t)
	sessions := session.GivenUpRegistry(t, client)
	if err := sessions.Put("ses_recorded", session.SessionEntry{MachineID: "test-machine", Dir: "/test"}); err != nil {
		t.Fatalf("register ses_recorded: %v", err)
	}
	agent := []string{"notifications.agent.ses_target"}
	here := &store.Interest{SessionID: "ses_target", MachineID: "test-machine", Topics: agent}
	elsewhere := &store.Interest{SessionID: "ses_target", MachineID: "other-machine", Topics: agent}
	emptiedElsewhere := &store.Interest{SessionID: "ses_target", MachineID: "other-machine", Topics: []string{}}
	stopped := &store.Interest{SessionID: "ses_target", Stopped: true}
	unanswered := fmt.Errorf("read session ses_unread from the bucket: %w", context.DeadlineExceeded)
	recordElsewhere := readRecord(t, sessions, "ses_recorded")
	if recordElsewhere != nil {
		t.Fatalf("the read of ses_recorded for the row elsewhere answered %v, want a record", recordElsewhere)
	}
	unknownElsewhere := readRecord(t, sessions, "ses_unknown")
	if !errors.Is(unknownElsewhere, nats.ErrKeyNotFound) {
		t.Fatalf("the read of ses_unknown for the row elsewhere answered %v, want %v", unknownElsewhere, nats.ErrKeyNotFound)
	}

	for _, tc := range []struct {
		name      string
		interest  *store.Interest
		readErr   error
		consumers bool
		want      session.AgentOutcome
	}{
		{"a record and no row", nil, readRecord(t, sessions, "ses_recorded"), true, session.AgentHasRecord},
		{"a record and a row here", here, readRecord(t, sessions, "ses_recorded"), true, session.AgentHasRecord},
		{"a record and a row elsewhere", elsewhere, recordElsewhere, true, session.AgentOwnedElsewhere},
		{"a record and a row elsewhere, and no consumer read", elsewhere, recordElsewhere, false, session.AgentOwnedElsewhere},
		{"a record and an emptied row elsewhere", emptiedElsewhere, readRecord(t, sessions, "ses_recorded"), true, session.AgentHasRecord},
		{"no record and no row", nil, readRecord(t, sessions, "ses_unknown"), true, session.AgentNoRecord},
		{"no record and no row, and no consumer read", nil, readRecord(t, sessions, "ses_unknown"), false, session.AgentNoRecord},
		{"no record and a row here", here, readRecord(t, sessions, "ses_unknown"), true, session.AgentNoRecord},
		{"no record and a row here, and no consumer read", here, readRecord(t, sessions, "ses_unknown"), false, session.AgentNoRecord},
		{"no record and a row elsewhere", elsewhere, unknownElsewhere, true, session.AgentNoRecord},
		{"no record and a row elsewhere, and no consumer read", elsewhere, unknownElsewhere, false, session.AgentOwnedElsewhere},
		{"no record and an emptied row elsewhere", emptiedElsewhere, readRecord(t, sessions, "ses_unknown"), false, session.AgentNoRecord},
		{"no record and a row naming no listener", &store.Interest{SessionID: "ses_target", Topics: agent}, readRecord(t, sessions, "ses_unknown"), false, session.AgentNoRecord},
		{"a record and a stopped row", stopped, readRecord(t, sessions, "ses_recorded"), true, session.AgentHasRecord},
		{"no record and a stopped row", stopped, readRecord(t, sessions, "ses_unknown"), false, session.AgentNoRecord},
		{"an unanswered read and no row", nil, unanswered, true, session.AgentRecordUnread},
		{"an unanswered read and a row here", here, unanswered, true, session.AgentRecordUnread},
		{"an unanswered read and a row elsewhere", elsewhere, unanswered, true, session.AgentRecordUnread},
		{"an unanswered read and a row elsewhere, and no consumer read", elsewhere, unanswered, false, session.AgentOwnedElsewhere},
		{"an unanswered read and an emptied row elsewhere", emptiedElsewhere, unanswered, false, session.AgentRecordUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := session.HandleAgentMessage("test-machine", tc.interest, tc.readErr, func() bool { return tc.consumers }); got != tc.want {
				t.Fatalf("HandleAgentMessage(row %+v, read %v, reads consumers %t) = %d, want %d", tc.interest, tc.readErr, tc.consumers, got, tc.want)
			}
		})
	}
	if err := readRecord(t, sessions, "ses_unknown"); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the read of a session the bucket holds no record of answered %v, want %v", err, nats.ErrKeyNotFound)
	}
}
