package outbox

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An event on a file an agent's conversation holds is published on no subject of the file:
// nobody can follow such a file, so the topic its envelope must carry, the document form under
// the no-project token, is no destination, and its summary names the file by its slug. A project
// document's event, the control, is published on its document's topic and summarised under its
// project. Were ownerSubjects to return the envelope's topic for the file, the first row would
// list that topic and fail.
func TestAnEventOnAConversationsFileIsPublishedOnNoSubjectOfTheFile(t *testing.T) {
	t.Parallel()
	file := "0b6f1c1e-4b7e-4c55-9a77-5d3c1b9e2f10"
	for _, row := range []struct {
		name, project, topic, summary string
		owners                        []string
	}{
		{"a conversation's file", "", "notifications.dispatch.document._.cover-png.ask.answered",
			"cover-png ask answered: The second one.", nil},
		{"a project's document", "CORE", "notifications.dispatch.document.CORE.cover-png.ask.answered",
			"CORE/cover-png ask answered: The second one.", []string{"notifications.dispatch.document.CORE.cover-png.ask.answered"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := model.Event{
				ID: 7, ArtifactID: &file, Project: row.project, Seq: 2, Type: "ask.answered", Notify: true,
				Actor: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: time.Unix(1_766_880_000, 0),
				Payload: map[string]any{"id": "3f1d2c4b-5a6e-4f70-8b9c-0d1e2f3a4b5c", "answer": map[string]any{"user": "alice", "text": "The second one."}},
			}
			item, owners, err := Envelope(event, "cover-png")
			if err != nil {
				t.Fatalf("the envelope of an answer on %s: %v", row.name, err)
			}
			if item.Topic != row.topic || item.PayloadSummary != row.summary || !slices.Equal(owners, row.owners) {
				t.Errorf("the answer on %s has topic %q, summary %q and owner subjects %v; want %q, %q and %v",
					row.name, item.Topic, item.PayloadSummary, owners, row.topic, row.summary, row.owners)
			}
		})
	}
}
