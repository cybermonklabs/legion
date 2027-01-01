package outbox

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

func seedDocument(t *testing.T, database *store.Store, issueKey *string, slug string, creator model.Actor, versions ...[]model.Actor) string {
	t.Helper()
	ctx := context.Background()
	creatorJSON, err := json.Marshal(creator)
	if err != nil {
		t.Fatalf("encode document creator: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'TT', $2, $2 || '.md', 'doc', $3)
		returning id::text
	`, issueKey, slug, creatorJSON).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	for index, authors := range versions {
		encoded, err := json.Marshal(authors)
		if err != nil {
			t.Fatalf("encode version authors: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'Text.', $3)
		`, id, index+1, encoded); err != nil {
			t.Fatalf("create version %d of %s: %v", index+1, slug, err)
		}
	}
	return id
}

func seedDocumentComment(t *testing.T, database *store.Store, artifactID string, author model.Actor) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode comment author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (artifact_id, author, body) values ($1, $2, 'On the document.') returning id::text
	`, artifactID, authorJSON).Scan(&id); err != nil {
		t.Fatalf("create document comment: %v", err)
	}
	return id
}

func agentTopics(topics []string) []string {
	agents := []string{}
	for _, topic := range topics {
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
			agents = append(agents, topic)
		}
	}
	return agents
}

func anchorOn(artifactID string) *model.Anchor {
	return &model.Anchor{ArtifactID: artifactID, MarkID: "mark-1", Quote: "Text", Version: 1}
}

func TestACommentOnADocumentReachesTheSessionsThatWroteIt(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	for _, tc := range []struct {
		name       string
		arrange    func(t *testing.T, database *store.Store) (model.Event, string)
		claimant   string
		deliveries map[string]string
		wantAgents []string
		wantKeys   map[string]string
	}{
		{
			name: "a person's comment on a passage of an issue's document reaches the session that wrote it",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000001", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer"},
		},
		{
			name: "a person's suggestion on an issue's document reaches the session that wrote it",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000002", Anchor: anchorOn(doc), Suggestion: &model.Suggestion{ReplaceWith: "Other text."}}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer"},
		},
		{
			name: "a person's comment on a whole project document reaches the session that wrote it",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, nil, "plan", writer, []model.Actor{writer})
				return model.Event{ArtifactID: new(doc), Project: "TT", Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000003"}}}, "plan"
			},
			wantAgents: []string{"notifications.agent.session-writer"},
		},
		{
			name: "a comment on a project image reaches no document author",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				creator, err := json.Marshal(writer)
				if err != nil {
					t.Fatalf("encode image creator: %v", err)
				}
				var image string
				if err := database.Pool.QueryRow(context.Background(), `
					insert into artifacts (project_key, slug, name, kind, created_by)
					values ('TT', 'diagram', 'diagram.png', 'image', $1)
					returning id::text
				`, creator).Scan(&image); err != nil {
					t.Fatalf("create image: %v", err)
				}
				return model.Event{ArtifactID: new(image), Project: "TT", Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000014"}}}, "diagram"
			},
			wantAgents: []string{},
		},
		{
			name: "every session the document credits is reached once, the creator first",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer,
					[]model.Actor{writer}, []model.Actor{editor, bob}, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000004", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer", "notifications.agent.session-editor"},
		},
		{
			name: "a document only people wrote reaches no session",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", alice, []model.Actor{alice}, []model.Actor{bob})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "carol"}, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000005", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{},
		},
		{
			name: "a version whose authors are JSON null credits no one and stops nothing",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, nil, []model.Actor{editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000013", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer", "notifications.agent.session-editor"},
		},
		{
			name: "a person's edit of their comment on a passage reaches the document's writer",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer})
				return model.Event{IssueKey: new("T-1"), Type: "comment.edited", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000006", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer"},
		},
		{
			name: "a person's delete of their comment on a passage reaches the document's writer",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer})
				return model.Event{IssueKey: new("T-1"), Type: "comment.deleted", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000016", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{"notifications.agent.session-writer"},
		},
		{
			name: "an author the comment mentions is left to the mention that reached it, the other authors reached",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000007", Anchor: anchorOn(doc), Mentions: mentionOf("session-writer")}}}, ""
			},
			deliveries: map[string]string{"session-writer": "sent"},
			wantAgents: []string{"notifications.agent.session-editor"},
		},
		{
			name: "an author whose mention failed is reached by the author route",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000015", Anchor: anchorOn(doc), Mentions: mentionOf("session-writer")}}}, ""
			},
			deliveries: map[string]string{"session-writer": "failed"},
			wantAgents: []string{"notifications.agent.session-writer", "notifications.agent.session-editor"},
		},
		{
			name:     "a credited author whose mention failed is reached on a claimed issue, under the mention's key",
			claimant: "session-claimant",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000016", Anchor: anchorOn(doc), Mentions: mentionOf("session-writer")}}}, ""
			},
			deliveries: map[string]string{"session-writer": "failed"},
			wantAgents: []string{"notifications.agent.session-claimant", "notifications.agent.session-writer"},
			wantKeys: map[string]string{
				"notifications.agent.session-claimant": "dispatch-100",
				"notifications.agent.session-writer": contracts.AgentSendDedupeKey("session-writer",
					model.CommentMentionIdempotencyKey("00000000-0000-0000-0000-000000000016", "session:session-writer", "steer", 1)),
			},
		},
		{
			name:     "a credited author the comment's mention reached is left to that mention on a claimed issue",
			claimant: "session-claimant",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000018", Anchor: anchorOn(doc), Mentions: mentionOf("session-writer")}}}, ""
			},
			deliveries: map[string]string{"session-writer": "sent"},
			wantAgents: []string{"notifications.agent.session-claimant"},
		},
		{
			name:     "a credited author whose mention of the comment failed is reached by its edit on a claimed issue, under the event's own key",
			claimant: "session-claimant",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.edited", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000017", Anchor: anchorOn(doc), Mentions: mentionOf("session-writer")}}}, ""
			},
			deliveries: map[string]string{"session-writer": "failed"},
			wantAgents: []string{"notifications.agent.session-claimant", "notifications.agent.session-writer"},
			wantKeys: map[string]string{
				"notifications.agent.session-claimant": "dispatch-100",
				"notifications.agent.session-writer":   "dispatch-100",
			},
		},
		{
			name: "a reply on a project document reaches its thread's author and the document's writer",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, nil, "plan", writer, []model.Actor{writer})
				root := seedDocumentComment(t, database, doc, model.Actor{Kind: "session", ID: "session-root"})
				return model.Event{ArtifactID: new(doc), Project: "TT", Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000008", ReplyTo: new(root)}}}, "plan"
			},
			wantAgents: []string{"notifications.agent.session-root", "notifications.agent.session-writer"},
		},
		{
			name: "a reply to an ask on a project document reaches the ask's followers, not the document's writer",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, nil, "plan", writer, []model.Actor{writer})
				var askID string
				if err := database.Pool.QueryRow(context.Background(), `
					insert into asks (artifact_id, author, question) values ($1, '{"kind":"session","id":"session-asker"}', 'Ship it?')
					returning id::text
				`, doc).Scan(&askID); err != nil {
					t.Fatalf("create document ask: %v", err)
				}
				seedFollower(t, database, askID, "session-asker")
				return model.Event{ArtifactID: new(doc), Project: "TT", Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000009", AskID: new(askID)}}}, "plan"
			},
			wantAgents: []string{"notifications.agent.session-asker"},
		},
		{
			name: "a comment on the issue's conversation, which names no document, reaches no document's writer",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000010"}}}, ""
			},
			wantAgents: []string{},
		},
		{
			name: "an agent's comment reaches no author, the commenter included",
			arrange: func(t *testing.T, database *store.Store) (model.Event, string) {
				doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
				return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: writer, Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000011", Anchor: anchorOn(doc)}}}, ""
			},
			wantAgents: []string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			event, slug := tc.arrange(t, database)
			event.ID = 100
			event.Project = "TT"
			comment, _ := commentOf(event)
			for sessionID, outcome := range tc.deliveries {
				seedMentionDelivery(t, database, comment.ID, sessionID, outcome)
			}
			event.CreatedAt = fixtureTime
			event.Notify = events.NewBroker().Notify(event)
			if event.Type == "comment.created" && len(tc.deliveries) > 0 {
				seedIntents(t, database, event, comment.ID)
			}
			publisher := &recordingPublisher{}
			if err := publish(context.Background(), Deps{Store: database, Publisher: publisher}, event, slug, routing{claimant: tc.claimant}, map[string]struct{}{}); err != nil {
				t.Fatalf("publish %s: %v", event.Type, err)
			}
			topics := topicsOf(publisher.all())
			if got := agentTopics(topics); !slices.Equal(got, tc.wantAgents) {
				t.Fatalf("sessions reached = %v, want %v (every topic: %v)", got, tc.wantAgents, topics)
			}
			if tc.wantKeys != nil {
				keys := map[string]string{}
				for _, item := range publisher.all() {
					if strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) {
						keys[item.Topic] = item.DedupeKey
					}
				}
				if !maps.Equal(keys, tc.wantKeys) {
					t.Fatalf("dedupe keys by session topic = %#v, want %#v", keys, tc.wantKeys)
				}
			}
		})
	}
}

func TestAddAuthorRoutesSkipsTheCommenterAmongTheDocumentsWriters(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	doc := seedDocument(t, database, new("T-1"), "notes", writer, []model.Actor{writer, editor})
	event := model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    writer,
		Payload:  model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-0000-0000-000000000012", Anchor: anchorOn(doc)}},
	}
	if got := routeTopics(t, database, event, addAuthorRoutes); !slices.Equal(got, []string{"notifications.agent.session-editor"}) {
		t.Fatalf("author routes = %v, want the document's other writer alone", got)
	}
}

func TestAPersonsSpecEditReachesEachSessionThatWroteTheSpecOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer}, []model.Actor{editor, writer}, []model.Actor{alice})
	event := model.Event{
		ID: 100, CreatedAt: fixtureTime, IssueKey: new("T-1"), Project: "TT", Type: "artifact.human_edited", Actor: alice,
		Payload: model.ArtifactHumanEditedEventPayload{
			ArtifactID: spec, Name: "spec.md", FromVersion: 2, ToVersion: 3,
			Editors: []string{alice.ID}, Diff: "--- previous\n+++ current\n",
		},
	}
	event.Notify = events.NewBroker().Notify(event)
	if !event.Notify {
		t.Fatal("a person's artifact.human_edited does not notify, so no route would carry it")
	}
	publisher := &recordingPublisher{}
	if err := publish(context.Background(), withHeldRoles(Deps{Store: database, Publisher: publisher}), event, "", routing{route: &route}, map[string]struct{}{}); err != nil {
		t.Fatalf("publish artifact.human_edited: %v", err)
	}
	topics := topicsOf(publisher.all())
	if got, want := agentTopics(topics), []string{"notifications.agent.session-writer", "notifications.agent.session-editor"}; !slices.Equal(got, want) {
		t.Fatalf("sessions reached = %v, want %v (every topic: %v)", got, want, topics)
	}
	routed := 0
	for _, topic := range topics {
		if topic == subjectnamestest.RoleTopic("reviewer") {
			routed++
		}
		if strings.Contains(topic, alice.ID) {
			t.Fatalf("the person was reached on %q", topic)
		}
	}
	if routed != 1 {
		t.Fatalf("the issue's route was reached %d times, want once (every topic: %v)", routed, topics)
	}
}

func TestAPersonsSpecEditOnAClaimedIssueStillReachesEachSessionThatWroteIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	claimant := model.Actor{Kind: "session", ID: "session-claimant"}
	claimIssue(t, database, "T-1", claimant)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	writer := model.Actor{Kind: "session", ID: "session-writer"}
	editor := model.Actor{Kind: "session", ID: "session-editor"}
	spec := seedDocument(t, database, new("T-1"), "spec", writer, []model.Actor{writer}, []model.Actor{editor})
	event := model.Event{
		ID: 100, CreatedAt: fixtureTime, IssueKey: new("T-1"), Project: "TT", Type: "artifact.human_edited", Actor: alice,
		Payload: model.ArtifactHumanEditedEventPayload{
			ArtifactID: spec, Name: "spec.md", FromVersion: 1, ToVersion: 2,
			Editors: []string{alice.ID}, Diff: "--- previous\n+++ current\n",
		},
	}
	event.Notify = events.NewBroker().Notify(event)
	publisher := &recordingPublisher{}
	deps := Deps{Store: database, Publisher: publisher}
	if err := publish(context.Background(), deps, event, "", routing{claimant: claimant.ID}, map[string]struct{}{}); err != nil {
		t.Fatalf("publish artifact.human_edited: %v", err)
	}
	topics := topicsOf(publisher.all())
	want := []string{"notifications.agent.session-writer", "notifications.agent.session-editor"}
	if got := agentTopics(topics); !slices.Equal(got, want) {
		t.Fatalf("sessions reached = %v, want %v, the document's writers whatever the issue's claim is (every topic: %v)", got, want, topics)
	}
}
