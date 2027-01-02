package sessionanswers

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func limitedMemberFixture(t *testing.T) *answersFixture {
	t.Helper()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice'), ('OTHER', 'Other', 'alice')`)
	f.exec(`insert into people (email, member_kind) values ('bob', 'restricted')`)
	f.exec(`insert into project_access (project_key, principal_kind, principal, added_by) values ('AN', 'person', 'bob', $1)`, f.encode(alice))
	f.exec(`insert into session_owners (session_id, login) values ('session-of-bob', 'bob')`)
	f.issue("AN-1", 1, "The queue's database", nil, nil)
	return f
}

// TestAnAgentListsALimitedMembersWordsOnlyWithALoginThatNamesTheirProject: a person and an agent with a login that names the limited
// member's project list what that member wrote to a session: answers, comments, direct posts, and the comments that were made from
// messages. An agent with no such login lists none of it, and is not told that an item of it went. The agent that asked lists an answer
// to its own words.
func TestAnAgentListsALimitedMembersWordsOnlyWithALoginThatNamesTheirProject(t *testing.T) {
	t.Parallel()
	f := limitedMemberFixture(t)
	at, week, topic := f.now.Add(-time.Hour), f.now.Add(-7*24*time.Hour), agentTopic(answersReader)
	bobsAgent := model.Actor{Kind: "session", ID: "session-of-bob", Owner: new("bob")}
	outOfTheWindow := func(question model.Actor) (*fixtureAsk, []model.SessionAnswerRef) {
		old := week.Add(-24 * time.Hour)
		declined := f.ask(issueOwner("AN-1"), question, "Which database?", old)
		f.decline(declined, alice, "No.", old, topic)
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "A comment.", ask: declined, at: old})
		f.commentCreated(comment, topic)
		return declined, []model.SessionAnswerRef{
			{Kind: model.SessionAnswerKindDeclined, ID: declined.ID}, {Kind: model.SessionAnswerKindComment, ID: comment.ID},
		}
	}
	oldOfAlice, agedOfAlice := outOfTheWindow(alice)
	oldOfAgent, agedOfAgent := outOfTheWindow(bobsAgent)
	f.event(issueOwner("AN-1"), "issue.updated", alice, map[string]any{}, at.Add(-time.Minute))
	f.send()
	before := f.positionFor(t, *model.ServerViewer)

	write := func(person model.Actor) (answered *fixtureAsk, words []string) {
		answered = f.ask(issueOwner("AN-1"), alice, "Which database does "+person.ID+" want?", at)
		declined := f.ask(issueOwner("AN-1"), alice, "Does "+person.ID+" want a second one?", at)
		f.answer(answered, person, "The first.", at.Add(time.Second), topic)
		f.decline(declined, person, "No.", at.Add(time.Second), topic)
		comment := f.comment(fixtureComment{issue: "AN-1", author: person, body: "A comment.", at: at.Add(time.Second)})
		f.commentCreated(comment, topic)
		message := f.message(fixtureMessage{issue: "AN-1", author: person, body: "A message.", at: at.Add(time.Second)})
		f.messageCreated(message, topic)
		direct := f.message(fixtureMessage{author: person, body: "A direct message.", target: new("session:" + answersReader), at: at.Add(time.Second)})
		f.messageCreated(direct)
		f.messageDelivery(direct, answersReader, "btw", "sent", at.Add(time.Second))
		f.event(direct.owner, "message.delivery", person, model.MessageDeliveryEventPayload{
			MessageID: direct.ID, Attempt: 1, Delivery: "btw", SessionID: answersReader, State: "sent",
		}, at.Add(time.Second))
		post := uuid.NewString()
		f.exec(`insert into comments (id, direct_session_id, author, body, created_at) values ($1, $2, $3, 'A direct post.', $4)`,
			post, answersReader, f.encode(person), at.Add(time.Second))
		f.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
			values ($1, $2, 1, 'btw', $3, 'sent', $4)`, post, "session:"+answersReader, answersReader, at.Add(time.Second))
		f.event(eventOwner{}, "comment.created", person, model.CommentEventPayload{Comment: model.Comment{
			ID: post, DirectSessionID: new(answersReader), Author: person, Body: "A direct post.", CreatedAt: at.Add(time.Second),
			Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		}}, at.Add(time.Second))
		f.event(eventOwner{}, "comment.delivery", person, model.CommentDeliveryEventPayload{
			CommentID: post, Target: "session:" + answersReader, Attempt: 1, Delivery: "btw", SessionID: new(answersReader),
			State: "sent", DirectSessionID: new(answersReader),
		}, at.Add(time.Second))
		return answered, []string{answered.ID, declined.ID, comment.ID, message.ID, direct.ID, post}
	}
	ofAlice, full := write(alice)
	ofBob, limited := write(bob)

	answered := f.ask(issueOwner("AN-1"), bobsAgent, "Which database does alice want?", at)
	declined := f.ask(issueOwner("AN-1"), bobsAgent, "Does alice want a second one?", at)
	f.answer(answered, alice, "The first.", at.Add(time.Second), topic)
	f.decline(declined, alice, "No.", at.Add(time.Second), topic)
	inThread := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "A comment.", ask: answered, at: at.Add(time.Second)})
	f.commentCreated(inThread, topic)
	asked := []string{answered.ID, declined.ID, inThread.ID}
	byBob := f.ask(issueOwner("AN-1"), bobsAgent, "Which database does bob want for it?", at)
	f.answer(byBob, bob, "The first.", at.Add(time.Second), topic)
	reworded := f.ask(issueOwner("AN-1"), bobsAgent, "Which database does alice want for it?", at)
	f.rewordAskBy(bob, reworded, "Which database does alice want instead?", at)
	f.answer(reworded, alice, "The first.", at.Add(time.Second), topic)
	untied := model.Actor{Kind: "session", ID: "session-of-nobody", Owner: new("bob")}
	ofUntied := f.ask(issueOwner("AN-1"), untied, "Which database does alice want for them?", at)
	f.answer(ofUntied, alice, "The first.", at.Add(time.Second), topic)
	limited = append(limited, byBob.ID, reworded.ID, ofUntied.ID)
	f.send()

	pool, newest := f.database.Pool, f.newest(t)
	reads := map[string]func(model.Viewer) ([]model.SessionAnswer, error){
		"at the present": func(viewer model.Viewer) ([]model.SessionAnswer, error) {
			return List(t.Context(), pool, viewer, answersReader, week, false, false)
		},
		"at a cut": func(viewer model.Viewer) ([]model.SessionAnswer, error) {
			return List(asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute))), pool, viewer, answersReader, week, false, false)
		},
		"with a cursor": func(viewer model.Viewer) ([]model.SessionAnswer, error) {
			_, items, err := ListAsOf(t.Context(), pool, viewer, answersReader, newest, week, week, false, false)
			return items, err
		},
		"after a cursor": func(viewer model.Viewer) ([]model.SessionAnswer, error) {
			change, err := Changes(t.Context(), pool, viewer, answersReader, false, before, newest, week, false, false)
			return change.Changed, err
		},
	}
	sees := []string{"AN", "OTHER"}
	viewers := []struct {
		name           string
		of             model.Viewer
		limited, asked bool
	}{
		{"a person", model.Viewer{Person: "alice", Open: true, Sees: sees}, true, true},
		{"an agent whose login names the project", model.Viewer{Open: true, Sees: sees, LoginProjects: []string{"AN"}}, true, true},
		{"an agent whose login names another project", model.Viewer{Open: true, Sees: sees, LoginProjects: []string{"OTHER"}}, false, false},
		{"an agent whose login names no project", model.Viewer{Open: true, Sees: sees, LoginProjects: []string{}}, false, false},
		{"the agent that asked, whose login names no project", model.Viewer{Session: bobsAgent.ID, Open: true, Sees: sees, LoginProjects: []string{}}, false, true},
		{"an agent in whose name another person's token asked, whose login names no project",
			model.Viewer{Session: untied.ID, Open: true, Sees: sees, LoginProjects: []string{}}, false, false},
	}
	for name, read := range reads {
		for _, viewer := range viewers {
			items, err := read(viewer.of)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, viewer.name, err)
			}
			var listed []string
			for _, item := range items {
				listed = append(listed, item.ID)
			}
			want := slices.Clone(full)
			if viewer.limited {
				want = append(want, limited...)
			}
			if viewer.asked {
				want = append(want, asked...)
			}
			slices.Sort(listed)
			slices.Sort(want)
			if !slices.Equal(listed, want) {
				t.Errorf("%s, %s lists %v, want %v (the limited member wrote %v, and their agent asked what %v answer)", name, viewer.name, listed, want, limited, asked)
			}
		}
	}

	cursor := f.positionFor(t, *model.ServerViewer)
	f.retract(ofAlice, at.Add(2*time.Minute), topic)
	f.retract(ofBob, at.Add(2*time.Minute), topic)
	f.retract(answered, at.Add(2*time.Minute), topic)
	f.rewordAsk(oldOfAlice, "Which database, please?", at.Add(2*time.Minute), topic)
	f.rewordAsk(oldOfAgent, "Which database, please?", at.Add(2*time.Minute), topic)
	f.send()
	for _, viewer := range viewers {
		change, err := Changes(t.Context(), pool, viewer.of, answersReader, false, cursor, f.newest(t), week, false, false)
		if err != nil {
			t.Fatalf("%s reads what changed: %v", viewer.name, err)
		}
		want := append(slices.Clone(agedOfAlice), model.SessionAnswerRef{Kind: model.SessionAnswerKindAnswer, ID: ofAlice.ID})
		if viewer.limited {
			want = append(want, model.SessionAnswerRef{Kind: model.SessionAnswerKindAnswer, ID: ofBob.ID})
		}
		if viewer.asked {
			want = append(append(want, agedOfAgent...), model.SessionAnswerRef{Kind: model.SessionAnswerKindAnswer, ID: answered.ID})
		}
		slices.SortFunc(want, compareRefs)
		if !slices.Equal(change.Removed, want) {
			t.Errorf("%s is told that %v were removed, want %v", viewer.name, change.Removed, want)
		}
	}
}

func TestACursorCarriesNoTimeOfALimitedMembersEventThatItsReadersLoginDoesNotGet(t *testing.T) {
	t.Parallel()
	f := limitedMemberFixture(t)
	ago := func(minutes int) time.Time { return f.now.Add(-time.Duration(minutes) * time.Minute) }
	for _, unpublished := range []struct {
		by model.Actor
		at time.Time
	}{{bob, ago(10)}, {alice, ago(5)}} {
		f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "message.created", actor: unpublished.by,
			payload: map[string]any{"id": uuid.NewString()}, at: unpublished.at})
	}
	bobsAgent := model.Actor{Kind: "session", ID: "session-of-bob", Owner: new("bob")}
	question, answer := f.ask(issueOwner("AN-1"), bobsAgent, "Which database does alice want?", ago(60)), "The first."
	question.State, question.Answer = "answered", &model.AskAnswer{User: alice.ID, Selected: []string{}, Text: &answer, At: ago(8)}
	f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "ask.answered", actor: alice, at: ago(8),
		payload: model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(question.Ask, model.ReferenceChanges{}, "")}})
	f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "comment.created", actor: alice, at: ago(7),
		payload: model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), IssueKey: new("AN-1"), Author: alice, AskID: &question.ID, CreatedAt: ago(7)}}})
	f.send()
	sees := []string{"AN", "OTHER"}
	for _, reader := range []struct {
		name string
		of   model.Viewer
		want time.Time
	}{
		{"a person", model.Viewer{Person: "alice", Open: true, Sees: sees}, ago(10)},
		{"an agent whose login names the project", model.Viewer{Open: true, Sees: sees, LoginProjects: []string{"AN"}}, ago(10)},
		{"an agent whose login names another project", model.Viewer{Open: true, Sees: sees, LoginProjects: []string{"OTHER"}}, ago(5)},
		{"the agent that asked, whose login names another project", model.Viewer{Session: bobsAgent.ID, Open: true, Sees: sees, LoginProjects: []string{"OTHER"}}, ago(8)},
	} {
		if got := f.positionFor(t, reader.of); !got.Unsettled.Equal(reader.want) {
			t.Errorf("%s gets Unsettled %v, want %v", reader.name, got.Unsettled, reader.want)
		}
	}
}

// TestALimitedMembersAgentReadsTheSameAnswersInARequest: an agent's login holds back the words of other limited members, and a
// limited member's request finds none of them in people.
func TestALimitedMembersAgentReadsTheSameAnswersInARequest(t *testing.T) {
	t.Parallel()
	f := limitedMemberFixture(t)
	f.exec(`insert into people (email, member_kind) values ('carol', 'restricted')`)
	f.exec(`insert into project_access (project_key, principal_kind, principal, added_by) values ('AN', 'person', 'carol', $1)`, f.encode(alice))
	f.exec(`insert into session_owners (session_id, login) values ($1, 'carol')`, answersReader)
	at, week, topic := f.now.Add(-time.Hour), f.now.Add(-7*24*time.Hour), agentTopic(answersReader)
	f.event(issueOwner("AN-1"), "issue.updated", alice, map[string]any{}, at.Add(-time.Minute))
	f.send()
	before := f.positionFor(t, *model.ServerViewer)
	commentOf := map[string]string{}
	wroteAt := map[string]time.Time{bob.ID: at.Add(10 * time.Minute), alice.ID: at.Add(20 * time.Minute)}
	for _, person := range []model.Actor{bob, alice} {
		comment := f.comment(fixtureComment{issue: "AN-1", author: person, body: "A comment.", at: wroteAt[person.ID]})
		f.commentCreated(comment, topic)
		commentOf[person.ID] = comment.ID
	}
	f.send()
	newest := f.newest(t)

	sees := []string{"AN"}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "carol", Session: answersReader, Sees: sees})
	for where, pool := range map[string]*store.Pool{"on the server's pool": f.database.Pool, "in a request": storetest.Request(t, f.database).Pool} {
		for _, login := range []struct {
			names   []string
			authors []string
			first   string
		}{{[]string{"AN"}, []string{alice.ID, bob.ID}, bob.ID}, {[]string{}, []string{alice.ID}, alice.ID}} {
			viewer := model.Viewer{Person: "carol", Session: answersReader, Restricted: true, Sees: sees, LoginProjects: login.names}
			var want []string
			for _, author := range login.authors {
				want = append(want, commentOf[author])
			}
			slices.Sort(want)
			for name, read := range map[string]func() ([]model.SessionAnswer, error){
				"at the present": func() ([]model.SessionAnswer, error) {
					return List(ctx, pool, viewer, answersReader, week, false, false)
				},
				"with a cursor": func() ([]model.SessionAnswer, error) {
					_, items, err := ListAsOf(ctx, pool, viewer, answersReader, newest, week, week, false, false)
					return items, err
				},
				"after a cursor": func() ([]model.SessionAnswer, error) {
					change, err := Changes(ctx, pool, viewer, answersReader, false, before, newest, week, false, false)
					return change.Changed, err
				},
			} {
				items, err := read()
				if err != nil {
					t.Fatalf("%s, %s, a login that names %q: %v", where, name, login.names, err)
				}
				var listed []string
				for _, item := range items {
					listed = append(listed, item.ID)
				}
				slices.Sort(listed)
				if !slices.Equal(listed, want) {
					t.Errorf("%s, %s, a login that names %q lists %v, want the comments %v of %q", where, name, login.names, listed, want, login.authors)
				}
			}
			position, err := PositionAt(ctx, pool, viewer, newest, week)
			if err != nil || !position.Unsettled.Equal(wroteAt[login.first]) {
				t.Errorf("%s, a login that names %q gets Unsettled %v (%v), want %v, the time of %s's comment", where, login.names, position.Unsettled, err, wroteAt[login.first], login.first)
			}
		}
	}
}
