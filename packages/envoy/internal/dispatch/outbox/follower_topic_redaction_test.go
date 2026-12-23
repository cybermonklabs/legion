package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestFollowerTopicRedactionPublicOwnerCopies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	var artifactID string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifactID); err != nil {
		t.Fatalf("create public document: %v", err)
	}

	const (
		hidden  = "private-project-follower"
		visible = "public-project-follower"
		itemID  = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	)
	participant := model.Actor{Kind: "user", ID: "restricted-participant"}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, visibility)
		values ('PVT', 'Private work', 'alice', 'private'), ('OPEN', 'Other public work', 'alice', 'public')`); err != nil {
		t.Fatalf("create follower projects: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'restricted')`, participant.ID); err != nil {
		t.Fatalf("create restricted participant: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('TT', 'person', $1, '{"kind":"user","id":"alice"}'),
		       ('PVT', 'person', $1, '{"kind":"user","id":"alice"}')`, participant.ID); err != nil {
		t.Fatalf("grant access to the restricted participant: %v", err)
	}
	publicView, err := access.RecordedViewer(t.Context(), database.Pool, model.Actor{})
	if err != nil {
		t.Fatal(err)
	}
	participantView, err := access.RecordedViewer(t.Context(), database.Pool, participant)
	if err != nil {
		t.Fatal(err)
	}
	if publicView.Restricted || !slices.Contains(publicView.Sees, "OPEN") || slices.Contains(publicView.Sees, "PVT") ||
		!participantView.Restricted || !slices.Contains(participantView.Sees, "TT") ||
		!slices.Contains(participantView.Sees, "PVT") || slices.Contains(participantView.Sees, "OPEN") {
		t.Fatalf("public-only viewer sees %v (restricted=%t), participant sees %v (restricted=%t)",
			publicView.Sees, publicView.Restricted, participantView.Sees, participantView.Restricted)
	}
	projectOf := map[string]string{hidden: "PVT", visible: "OPEN"}
	pub := &recordingPublisher{}
	deps := Deps{
		Store: database, Publisher: pub, Broker: broker,
		WriterJudge: func(_ context.Context, writer model.Actor, _, _ *string) func(model.Route) (bool, error) {
			view := publicView
			if writer.ID == participant.ID {
				view = participantView
			}
			return func(target model.Route) (bool, error) {
				return target.Kind == "session" && slices.Contains(view.Sees, projectOf[target.ID]), nil
			}
		},
		FollowerTopicVisible: func(_ context.Context, session string) (bool, error) {
			project, ok := projectOf[session]
			if !ok {
				return false, fmt.Errorf("unexpected follower session %q", session)
			}
			return slices.Contains(publicView.Sees, project), nil
		},
	}
	holder := holding(t, deps).instance

	for _, owner := range []struct {
		name   string
		issue  *string
		doc    *string
		topics []string
	}{
		{"issue", new("T-1"), nil, []string{"notifications.dispatch.issue.T-1.", "notifications.dispatch.issue.TT.T-1."}},
		{"document", nil, &artifactID, []string{"notifications.dispatch.document.TT.notes-md."}},
	} {
		for _, row := range []struct {
			kind, session         string
			wantTopic, wantDirect bool
			publicWriter          bool
		}{
			{"ask.follower_added", hidden, false, true, false},
			{"ask.follower_added", visible, true, false, false},
			{"ask.follower_removed", hidden, false, true, false},
			{"ask.follower_removed", visible, true, false, false},
			{"thread.follower_added", hidden, false, true, false},
			{"thread.follower_added", visible, true, false, false},
			{"thread.follower_removed", hidden, false, true, false},
			{"thread.follower_removed", visible, true, false, false},
			{"ask.follower_added", visible, true, true, true},
			// This event also names the private session, but is not a follower event.
			{"subscription.removed", hidden, true, true, false},
		} {
			writer := participant
			if row.publicWriter {
				writer = model.Actor{Kind: "user", ID: "alice"}
			}
			t.Run(owner.name+"/"+row.kind+"/"+row.session+"/"+writer.ID, func(t *testing.T) {
				var payload any
				switch row.kind {
				case "ask.follower_added", "ask.follower_removed":
					payload = model.AskFollowerEventPayload{AskID: itemID, SessionID: row.session, By: writer}
				case "thread.follower_added", "thread.follower_removed":
					payload = model.ThreadFollowerEventPayload{CommentID: itemID, SessionID: row.session, By: writer}
				case "subscription.removed":
					payload = map[string]any{"session_id": row.session, "by": writer}
				}
				event := appendEvent(t, database, broker, model.Event{
					IssueKey: owner.issue, ArtifactID: owner.doc, Type: row.kind, Actor: writer, Payload: payload,
				})
				if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
					t.Fatalf("scan event %d: %v", event.ID, err)
				}
				var published bool
				var storedSession string
				if err := database.Pool.QueryRow(t.Context(), `
					select published_at is not null, payload->>'session_id' from events where id = $1`, event.ID).
					Scan(&published, &storedSession); err != nil {
					t.Fatalf("read event %d: %v", event.ID, err)
				}
				if !published || storedSession != row.session {
					t.Errorf("event %d: completed = %t, stored session = %q; want completed with %q", event.ID, published, storedSession, row.session)
				}

				var want, got []string
				if row.wantTopic {
					for _, prefix := range owner.topics {
						want = append(want, prefix+row.kind)
					}
				}
				if row.wantDirect {
					want = append(want, "notifications.agent."+row.session)
				}
				source := fmt.Sprint(event.ID)
				for _, sent := range pub.all() {
					if sent.SourceEventID != source {
						continue
					}
					got = append(got, sent.Topic)
					var carried struct {
						Type    string `json:"type"`
						Payload struct {
							SessionID string `json:"session_id"`
						} `json:"payload"`
					}
					if err := json.Unmarshal([]byte(sent.Payload), &carried); err != nil || carried.Type != row.kind || carried.Payload.SessionID != row.session {
						t.Errorf("%s: event %d did not carry %s for %s: %s (%v)", sent.Topic, event.ID, row.kind, row.session, sent.Payload, err)
					}
				}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("event %d published to %v, want %v", event.ID, got, want)
				}
			})
		}
	}
}

func TestFollowerTopicVisibilityErrorRetriesWithoutOvertakingOrResending(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	const session = "public-project-follower"
	seedIssue(t, database, "T-1", new("session:"+session))
	stored := appendEvents(t, database, broker,
		model.Event{
			IssueKey: new("T-1"), Type: "ask.follower_added", Notify: true,
			Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.AskFollowerEventPayload{
				AskID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", SessionID: session,
			},
		},
		model.Event{
			IssueKey: new("T-1"), Type: "subscription.removed", Notify: true,
			Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"session_id": session},
		},
	)
	pub := &recordingPublisher{}
	answered := false
	deps := Deps{
		Store: database, Publisher: pub, Broker: broker,
		FollowerTopicVisible: func(_ context.Context, id string) (bool, error) {
			if id != session || !answered {
				return false, fmt.Errorf("unanswered visibility for %q", id)
			}
			return true, nil
		},
	}
	holder := holding(t, deps).instance
	scan := func() {
		t.Helper()
		if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
			t.Fatalf("scan batch: %v", err)
		}
	}
	scan()
	first, later := stored[0].ID, stored[1].ID
	var attempts int
	if err := database.Pool.QueryRow(t.Context(), `select attempt_count from events where id = $1`, first).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	direct := "notifications.agent." + session
	if got := reachTopicsOf(pub, first); attempts != 1 || publishedAt(t, database, first) != nil || !slices.Equal(got, []string{direct}) {
		t.Fatalf("unanswered visibility: attempts %d, subjects %v; want a retry with only the direct copy sent", attempts, got)
	}
	if got := reachTopicsOf(pub, later); len(got) != 0 {
		t.Fatalf("later event overtook unanswered owner topics: %v", got)
	}
	answered = true
	if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = any($1::bigint[])`, []int64{first, later}); err != nil {
		t.Fatalf("make both events due: %v", err)
	}
	scan()
	want := []string{
		direct,
		"notifications.dispatch.issue.T-1.ask.follower_added",
		"notifications.dispatch.issue.TT.T-1.ask.follower_added",
	}
	if got := reachTopicsOf(pub, first); publishedAt(t, database, first) == nil || !slices.Equal(got, want) {
		t.Errorf("answered visibility: subjects %v, want %v in order and no repeat of the direct copy", got, want)
	}
	if publishedAt(t, database, later) == nil {
		t.Error("later event stayed pending after the earlier owner topics were sent")
	}
}

func TestFollowerTopicRedactionKeepsOnlyPublicAskReplySessions(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "T-1", nil)
	broker := events.NewBroker()
	pub := &recordingPublisher{}
	issue := "T-1"
	const private, public = "private-follower", "public-follower"
	ids := []string{private, public}
	ask := seedAsk(t, db, issue, model.Actor{Kind: "user", ID: "alice"}, "Which release?")
	for _, id := range ids {
		seedFollower(t, db, ask, id)
	}
	var audienceReads int
	available := false
	deps := Deps{Store: db, Publisher: pub, Broker: broker,
		PublicAskSessions: func(_ context.Context, owners []string) ([]string, error) {
			audienceReads++
			if !slices.Equal(owners, ids) {
				return nil, fmt.Errorf("unexpected ask owners %v", owners)
			}
			if !available {
				return nil, fmt.Errorf("session registry cannot answer")
			}
			return []string{public}, nil
		},
	}
	event := appendEvent(t, db, broker, model.Event{
		IssueKey: &issue, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"id": "reply", "ask_id": ask, "body": "Ship.", "ask_sessions": ids},
	})
	holder := holding(t, deps).instance
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
		t.Fatal(err)
	}
	if audienceReads != 1 || publishedAt(t, db, event.ID) != nil || len(pub.all()) != 0 {
		t.Fatalf("unreadable audience was read %d times and produced %d sends; want one read, no sends and a pending event",
			audienceReads, len(pub.all()))
	}
	available = true
	if _, err := db.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = $1`, event.ID); err != nil {
		t.Fatal(err)
	}
	audienceReads = 0
	if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
		t.Fatal(err)
	}
	if audienceReads != 1 {
		t.Errorf("resolved the public audience %d times; want once for the reply", audienceReads)
	}
	wantTopics := map[string][]string{
		"notifications.dispatch.issue.T-1.comment.created":    {public},
		"notifications.dispatch.issue.TT.T-1.comment.created": {public},
		"notifications.agent." + private:                      {private, public},
		"notifications.agent." + public:                       {public},
	}
	for _, sent := range pub.all() {
		if sent.SourceEventID != fmt.Sprint(event.ID) {
			continue
		}
		expected, ok := wantTopics[sent.Topic]
		if !ok {
			t.Errorf("unexpected reply copy on %s", sent.Topic)
			continue
		}
		delete(wantTopics, sent.Topic)
		var wire struct {
			Payload struct {
				Sessions []string `json:"ask_sessions"`
				Body     string   `json:"body"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(sent.Payload), &wire); err != nil || wire.Payload.Body != "Ship." ||
			!slices.Equal(wire.Payload.Sessions, expected) {
			t.Errorf("%s got %s (%v); want reply body and ask owners %v", sent.Topic, sent.Payload, err, expected)
		}
	}
	if len(wantTopics) != 0 {
		t.Errorf("missing reply copies: %v", wantTopics)
	}
	var stored []string
	if err := db.Pool.QueryRow(t.Context(), `select array(select jsonb_array_elements_text(payload->'ask_sessions'))
		from events where id = $1`, event.ID).Scan(&stored); err != nil || !slices.Equal(stored, ids) {
		t.Errorf("stored event owners = %v (%v), want the original two owners", stored, err)
	}
}
