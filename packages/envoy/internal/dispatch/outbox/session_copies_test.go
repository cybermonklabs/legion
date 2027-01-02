package outbox

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

const copiesQuestion = "CopiesOutOfSight"

type copiesQuestions struct {
	storetest.StatementArgsRecorder
	fail bool
}

func (q *copiesQuestions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = q.StatementArgsRecorder.TraceQueryStart(ctx, conn, data)
	if !q.fail || !strings.Contains(data.SQL, copiesQuestion) {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

const (
	tieToMember   = `insert into session_owners (session_id, login) values ($1, 'alice')`
	tieToOutsider = `insert into session_owners (session_id, login) values ($1, 'outsider')`
	projectClosed = `update projects set visibility = 'private', owner = 'alice' where key = 'TT'`
	outsiderLetIn = `insert into project_access (project_key, principal_kind, principal, added_by) values ('TT', 'person', 'outsider', '{"kind":"user","id":"alice"}')`
)

func execAll(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func placeSessions(t *testing.T, database *store.Store, placed map[string][]string) []string {
	t.Helper()
	for session, statements := range placed {
		for _, statement := range statements {
			if _, err := database.Pool.Exec(t.Context(), statement, session); err != nil {
				t.Fatalf("place %s: %s: %v", session, statement, err)
			}
		}
	}
	names := make([]string, 0, len(placed))
	for session := range placed {
		names = append(names, session)
	}
	slices.Sort(names)
	return names
}

func sessionsReached(publisher *recordingPublisher, ids ...int64) []string {
	var reached []string
	for _, item := range publisher.all() {
		id, err := strconv.ParseInt(item.SourceEventID, 10, 64)
		if session, ok := subjectnames.AgentSession(item.Topic); ok && err == nil && slices.Contains(ids, id) {
			reached = append(reached, session)
		}
	}
	slices.Sort(reached)
	return slices.Compact(reached)
}

func sessionsAnswered(t *testing.T, database *store.Store, ids ...int64) []string {
	t.Helper()
	answered, err := SelectWriteDestinations(t.Context(), t.Context, Deps{Store: database}, ids)
	if err != nil {
		t.Fatalf("read whom the events reach: %v", err)
	}
	return sessionsNamed(answered)
}

func sessionsNamed(answers []model.WriteEventDestinations) []string {
	var named []string
	for _, answer := range answers {
		for _, recipient := range answer.Items {
			if recipient.Kind == "session" {
				named = append(named, recipient.ID)
			}
		}
	}
	slices.Sort(named)
	return slices.Compact(named)
}

func without(all []string, left ...string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(name string) bool { return slices.Contains(left, name) })
}

func wholeOwnSubjects(_ context.Context, events []model.Event) (map[int64]model.Event, error) {
	whole := make(map[int64]model.Event, len(events))
	for _, event := range events {
		whole[event.ID] = event
	}
	return whole, nil
}

func TestAFollowersCopyLeavesOnlyWhileItsPersonMaySeeTheProject(t *testing.T) {
	t.Parallel()
	tied := func(login, at string) string {
		return `insert into session_owners (session_id, login, first_at) values ($1, '` + login + `', '` + at + `')`
	}
	placed := map[string][]string{
		"of-a-member":            {tieToMember},
		"of-an-outsider":         {tieToOutsider},
		"used-by-an-outsider":    {`insert into agent_sessions (id, person) values ($1, 'outsider')`},
		"of-a-limited-member":    {`insert into session_owners (session_id, login) values ($1, 'limited')`},
		"of-a-service":           {`insert into agent_sessions (id) values ($1)`},
		"of-nobody-known":        nil,
		"first-an-outsiders":     {tied("outsider", "2026-01-01"), tied("alice", "2026-01-02")},
		"now-an-outsiders":       {tied("alice", "2026-01-01"), tied("outsider", "2026-01-02")},
		"of-two-people-at-once":  {tied("alice", "2026-01-01"), tied("outsider", "2026-01-01")},
		"outsiders-own-use-only": {tieToMember, `insert into agent_sessions (id, person) values ($1, 'outsider')`},
	}
	const limitMember = `insert into people (email, member_kind) values ('limited', 'restricted')`
	outsiders := []string{"of-an-outsider", "used-by-an-outsider", "now-an-outsiders", "of-two-people-at-once"}
	for _, test := range []struct {
		name      string
		states    []string
		left      []string
		questions int
	}{
		{name: "everything is public"},
		{name: "another project is private", states: []string{
			`insert into projects (key, name, default_assignee, owner, visibility) values ('OTHER', 'Other', 'alice', 'alice', 'private')`}},
		{name: "the project is private", states: []string{projectClosed, limitMember},
			left: append([]string{"of-a-limited-member"}, outsiders...), questions: 1},
		{name: "the outsider is let in", states: []string{projectClosed, limitMember, outsiderLetIn}, left: []string{"of-a-limited-member"}, questions: 1},
		{name: "everything is public and a member is limited", states: []string{limitMember}, left: []string{"of-a-limited-member"}, questions: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			all := placeSessions(t, database, placed)
			alice := model.Actor{Kind: "user", ID: "alice"}
			root := seedThreadComment(t, database, "T-1", "", alice, nil)
			for _, session := range all {
				chooseThread(t, database, root, session, true)
			}
			reply := seedThreadComment(t, database, "T-1", "", alice, &root)
			event := appendCommentEvent(t, database, events.NewBroker(), "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root})
			execAll(t, database, test.states...)

			questions, publisher := &copiesQuestions{}, &recordingPublisher{}
			deps := Deps{Store: tracedStore(t, database, questions), Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			if asked := len(questions.Matching(copiesQuestion)); asked != test.questions {
				t.Errorf("the batch asked %d times whose person may see the project, want %d", asked, test.questions)
			}
			want := without(all, test.left...)
			if reached := sessionsReached(publisher, event.ID); !slices.Equal(reached, want) {
				t.Errorf("the reply reached %q, want %q", reached, want)
			}
			answers, err := SelectWriteDestinations(t.Context(), t.Context, Deps{Store: database}, []int64{event.ID})
			if err != nil {
				t.Fatalf("read whom the reply reaches: %v", err)
			}
			if answered := sessionsNamed(answers); !slices.Equal(answered, want) {
				t.Errorf("the reply's writer is told %q, want %q", answered, want)
			}
			missed := ""
			if test.questions > 0 {
				missed = "TT"
			}
			if got := answers[0].MissedProject; got != missed {
				t.Errorf("the answer says that some person may not see %q, want %q", got, missed)
			}
			if readEventRow(t, database, event.ID).publishedAt == nil {
				t.Error("the reply stays unpublished")
			}
		})
	}
}

func TestEachPlaceThatNamesASessionForAnEventAsksForItsPerson(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		states []string
		want   []string
	}{
		"everything is public":   {want: []string{"the-asker", "the-author", "the-claimant", "the-route"}},
		"the project is private": {states: []string{projectClosed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database, broker := storetest.Open(t), events.NewBroker()
			placeSessions(t, database, map[string][]string{
				"the-asker": {tieToOutsider}, "the-author": {tieToOutsider}, "the-claimant": {tieToOutsider}, "the-route": {tieToOutsider},
			})
			alice := model.Actor{Kind: "user", ID: "alice"}
			session := func(id string) model.Actor { return model.Actor{Kind: "session", ID: id} }
			seedIssue(t, database, "T-1", new("session:the-route"))
			claimIssue(t, database, "T-1", session("the-claimant"))
			seedSecondIssue(t, database, "T-2")
			ask := seedAsk(t, database, "T-1", session("the-asker"), "Which way?")
			document := seedDocument(t, database, new("T-2"), "notes", session("the-author"), []model.Actor{session("the-author")})
			ids := []int64{
				appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: seedThreadComment(t, database, "T-1", "", alice, nil), AskID: &ask}).ID,
				appendIssueCommentEvent(t, database, broker, "T-2", "comment.created", alice, model.Comment{
					ID: seedThreadComment(t, database, "T-2", document, alice, nil), Anchor: &model.Anchor{ArtifactID: document}}).ID,
			}
			execAll(t, database, test.states...)

			publisher := &recordingPublisher{}
			deps := Deps{Store: database, Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects}
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holding(t, deps).instance); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
			if reached := sessionsReached(publisher, ids...); !slices.Equal(reached, test.want) {
				t.Errorf("the comments reached %q, want %q", reached, test.want)
			}
			if answered := sessionsAnswered(t, database, ids...); !slices.Equal(answered, test.want) {
				t.Errorf("the comments' writer is told %q, want %q", answered, test.want)
			}
		})
	}
}

func TestAQuestionThatFailsHoldsTheCopiesItWasAskedForAlone(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	placeSessions(t, database, map[string][]string{"of-a-member": {tieToMember}, "of-an-outsider": {tieToOutsider}, "of-another-member": {tieToMember}, "elsewhere": {tieToMember}})
	execAll(t, database, projectClosed, outsiderLetIn,
		`insert into projects (key, name, default_assignee) values ('OTHER', 'Other', 'alice')`,
		`insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('OTHER-1', 'OTHER', 1, 'Other issue', 'session:elsewhere', '{"kind":"user","id":"alice"}', 'U')`)
	alice := model.Actor{Kind: "user", ID: "alice"}
	root, second := seedThreadComment(t, database, "T-1", "", alice, nil), seedThreadComment(t, database, "T-1", "", alice, nil)
	chooseThread(t, database, root, "of-a-member", true)
	chooseThread(t, database, root, "of-an-outsider", true)
	chooseThread(t, database, second, "of-a-member", true)
	chooseThread(t, database, second, "of-another-member", true)
	reply := func(root string) model.Event {
		return appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: seedThreadComment(t, database, "T-1", "", alice, &root), ReplyTo: &root})
	}
	held, next := reply(root), reply(root)
	toRole := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
		Payload: answeredPayload(model.Ask{ID: "00000000-0000-0000-000a-000000000001"}, "role:reviewer"),
	})
	other := appendIssueCommentEvent(t, database, broker, "OTHER-1", "comment.created", alice, model.Comment{ID: seedThreadComment(t, database, "OTHER-1", "", alice, nil)})

	questions, publisher := &copiesQuestions{fail: true}, &recordingPublisher{}
	deps := withHeldRoles(Deps{Store: tracedStore(t, database, questions), Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects})
	holder := holding(t, deps).instance
	scan := func() {
		t.Helper()
		if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
			t.Fatalf("scan the batch: %v", err)
		}
	}
	scan()
	if reached := sessionsReached(publisher, held.ID, next.ID); len(reached) != 0 {
		t.Errorf("the replies reached %q though nothing says who may see them", reached)
	}
	for _, event := range []model.Event{held, next} {
		if row := readEventRow(t, database, event.ID); row.publishedAt != nil || row.nextAttempt == nil {
			t.Errorf("reply %d is published at %v and tried again at %v, want it to wait for another try", event.ID, row.publishedAt, row.nextAttempt)
		}
	}
	if row := readEventRow(t, database, toRole.ID); row.publishedAt == nil || !slices.Contains(row.destinations, roleTopic) {
		t.Errorf("a later event for a role is published at %v to %q, want it to wait for no session's copy", row.publishedAt, row.destinations)
	}
	if reached := sessionsReached(publisher, other.ID); !slices.Equal(reached, []string{"elsewhere"}) || readEventRow(t, database, other.ID).publishedAt == nil {
		t.Errorf("the public project's comment reached %q, want its route", reached)
	}

	execAll(t, database, `update event_delivery_state set next_attempt_at = now() + interval '1 hour' where published_at is null`)
	questions.fail = false
	later := reply(second)
	scan()
	if reached := sessionsReached(publisher, later.ID); !slices.Equal(reached, []string{"of-another-member"}) {
		t.Errorf("a later reply in another thread reached %q, want the session that waits for no earlier one alone", reached)
	}

	execAll(t, database, `delete from project_access where principal = 'outsider'`, `update event_delivery_state set next_attempt_at = now() where published_at is null`)
	scan()
	for _, event := range []model.Event{held, next} {
		if reached := sessionsReached(publisher, event.ID); !slices.Equal(reached, []string{"of-a-member"}) {
			t.Errorf("once the outsider lost the project the stored reply %d reached %q, want the member's session alone", event.ID, reached)
		}
	}
	if reached := sessionsReached(publisher, later.ID); !slices.Equal(reached, []string{"of-a-member", "of-another-member"}) {
		t.Errorf("behind the stored replies the later one reached %q, want both sessions", reached)
	}

	execAll(t, database, outsiderLetIn)
	last := reply(root)
	scan()
	if reached := sessionsReached(publisher, last.ID); !slices.Equal(reached, []string{"of-a-member", "of-an-outsider"}) {
		t.Errorf("once the outsider is let in again the next reply reached %q, want both sessions", reached)
	}
}

// A recorded recipient whose person may not see the project by the time of the send gets no copy, its row stays, and the event is
// published without it. While that cannot be read, the later event waits behind the first for their session, with no failed try of
// its own. The session's answers list the event only to a reader who may see the project.
func TestARecordedRecipientGetsItsCopyOnlyWhileItsPersonMaySeeTheProject(t *testing.T) {
	t.Parallel()
	const member, outsider = "of-a-member", "of-an-outsider"
	for name, failures := range map[string]int{"the question is answered": 0, "the question fails once": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			placeSessions(t, database, map[string][]string{member: {tieToMember}, outsider: {tieToOutsider}})
			alice := model.Actor{Kind: "user", ID: "alice"}
			comments := map[int64]string{}
			write := func(recorded ...string) int64 {
				comment := seedThreadComment(t, database, "T-1", "", alice, nil)
				event := insertUnmarkedEvent(t, database, model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
					Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Author: alice}}}).ID
				var rows []storetest.RecipientRow
				for index, session := range recorded {
					rows = append(rows, storetest.RecipientRow{Kind: model.RecipientKindSession, Addressee: session,
						Reason: model.RecipientReasonFollower, Place: int64(index + 1)})
				}
				storetest.MarkWithRows(t, database, event, model.PersonWordsEventTypesSQL, rows)
				comments[event] = comment
				return event
			}
			both, outsiderAlone := write(outsider, member), write(outsider)
			execAll(t, database, projectClosed)

			questions, publisher := &copiesQuestions{fail: failures != 0}, &recordingPublisher{}
			deps := Deps{Store: tracedStore(t, database, questions), Publisher: publisher, OwnSubjectEvents: wholeOwnSubjects}
			holder := holding(t, deps).instance
			scan := func() {
				t.Helper()
				if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
					t.Fatalf("scan the batch: %v", err)
				}
			}
			scan()
			if questions.fail {
				for _, event := range []int64{both, outsiderAlone} {
					if row := readEventRow(t, database, event); row.publishedAt != nil || row.nextAttempt == nil {
						t.Errorf("event %d is published at %v and tried again at %v, want it to wait for another try", event, row.publishedAt, row.nextAttempt)
					}
				}
				if reached := sessionsReached(publisher, both, outsiderAlone); len(reached) != 0 {
					t.Errorf("the events reached %q though nothing says who may see them", reached)
				}
				questions.fail = false
				execAll(t, database, `update event_delivery_state set next_attempt_at = now() where published_at is null`)
				scan()
			}

			for _, sent := range []struct {
				event          int64
				recorded, want []string
				failures       int
			}{{both, []string{outsider, member}, []string{member}, failures}, {outsiderAlone, []string{outsider}, nil, 0}} {
				if reached := sessionsReached(publisher, sent.event); !slices.Equal(reached, sent.want) {
					t.Errorf("event %d reached %q, want %q", sent.event, reached, sent.want)
				}
				if answered := sessionsAnswered(t, database, sent.event); !slices.Equal(answered, sent.want) {
					t.Errorf("the writer of event %d is told %q, want %q", sent.event, answered, sent.want)
				}
				if row := readEventRow(t, database, sent.event); row.publishedAt == nil || row.attempts != sent.failures {
					t.Errorf("event %d is published at %v after %d failed tries, want it published after %d", sent.event, row.publishedAt, row.attempts, sent.failures)
				}
				var kept []string
				for _, row := range storetest.ReadRecipientRows(t, database, []int64{sent.event})[sent.event] {
					kept = append(kept, row.Addressee)
				}
				if !slices.Equal(kept, sent.recorded) {
					t.Errorf("event %d keeps the rows of %q, want %q", sent.event, kept, sent.recorded)
				}
			}

			for _, reader := range []struct {
				login string
				sees  []string
				want  []string
			}{{"alice", []string{"TT"}, []string{comments[both], comments[outsiderAlone]}}, {"outsider", nil, nil}} {
				items, err := sessionanswers.List(t.Context(), database.Pool, model.Viewer{Person: reader.login, Open: true, AnyPrivate: true, Sees: reader.sees},
					outsider, time.Now().Add(-time.Hour), false, false)
				if err != nil {
					t.Fatalf("%s reads the answers of %s: %v", reader.login, outsider, err)
				}
				var listed []string
				for _, item := range items {
					listed = append(listed, item.ID)
				}
				slices.Sort(listed)
				slices.Sort(reader.want)
				if !slices.Equal(listed, reader.want) {
					t.Errorf("%s reads %q in the answers of %s, want %q", reader.login, listed, outsider, reader.want)
				}
			}
		})
	}
}
