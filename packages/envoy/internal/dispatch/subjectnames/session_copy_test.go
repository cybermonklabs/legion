package subjectnames_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func TestASessionsCopyIsPlacedByTheSwitchAndItsEventsProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		on               subjectnames.SessionCopyForm
		project, session string
		public           bool
		subject, topic   string
		sendProject      string
		unnamed          bool
	}{
		{name: "off", project: "TT", session: "s1", public: true, subject: "notifications.agent.s1", topic: "notifications.agent.s1"},
		{name: "off, no project", session: "s1", subject: "notifications.agent.s1", topic: "notifications.agent.s1"},
		{name: "off, a session that the form cannot name", project: "TT", session: "ses~x", public: true, subject: "notifications.agent.ses~x", topic: "notifications.agent.ses~x"},
		{name: "on", on: true, project: "TT", session: "s1", public: true, subject: "notifications.dispatch.agent.TT.s1", topic: "notifications.agent.TT.s1", sendProject: "TT"},
		{name: "on, a project not known to be public", on: true, project: "TT", session: "s1", subject: "notifications.agent.s1", topic: "notifications.agent.s1"},
		{name: "on, no project", on: true, session: "s1", subject: "notifications.agent.s1", topic: "notifications.agent.s1"},
		{name: "on, a session that the form cannot name", on: true, project: "TT", session: "ses~x", public: true, subject: "notifications.agent.ses~x", topic: "notifications.agent.ses~x", sendProject: "TT", unnamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			placed, err := tc.on.Place(tc.project, tc.session, tc.public)
			if placed.Subject != tc.subject || placed.Topic != tc.topic || (err != nil) != tc.unnamed {
				t.Errorf("the copy is placed on %q with topic %q (%v), want %q with topic %q and an error %t", placed.Subject, placed.Topic, err, tc.subject, tc.topic, tc.unnamed)
			}
			if got := tc.on.SendProject(tc.project, tc.public); got != tc.sendProject {
				t.Errorf("a send names the project %q, want %q", got, tc.sendProject)
			}
			if old := subjectnames.OldForm(placed.Subject); old != "notifications.agent."+tc.session {
				t.Errorf("the copy's old name is %q, want the session's agent subject", old)
			}
		})
	}
}
