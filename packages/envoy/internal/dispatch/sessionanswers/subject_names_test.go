package sessionanswers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms records a person's published comments, each with the
// row of its session: one copy of the session's under its old-form
// agent subject and one under the row's form. The answers read (List) and the after read (Changes)
// each list both copies,
// read the same way, and no copy is in the answers of the project and the session joined. The after
// read's copies are two that were published after the cursor of an event below it, and two written
// after it. The answers window's sessions (answerswindow.SessionsQuery) name the session once, with
// both deliveries counted.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = answersReader
	for name, form := range map[string]string{
		"under its project":                      contracts.AgentSubject("TEST", session),
		"under no project":                       contracts.AgentSubject(contracts.NoProject, session),
		"under a project projects does not hold": contracts.AgentSubject("ZZ", session),
		"under a wildcard project":               contracts.AgentTopicPrefix + "*." + session,
		"on Dispatch's form":                     native.DispatchAgentPrefix + "TEST." + session,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCommandAnswersFixture(t)
			at := f.now.Add(-time.Hour)
			f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice'), ('TEST', 'Test', 'alice')`)
			f.issue("AN-1", 1, "Both forms", nil, nil)
			forms := []string{contracts.LegacyAgentSubject(session), form}
			written := make([]*writtenComment, len(forms))
			for index, form := range forms {
				written[index] = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the flaky test next.", at: at})
				f.commentCreated(written[index], form)
			}
			f.send()

			items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, session, f.now.Add(-72*time.Hour), false, false)
			if err != nil {
				t.Fatal(err)
			}
			byID := map[string]model.SessionAnswer{}
			for _, item := range items {
				byID[item.ID] = item
			}
			var readings []model.SessionAnswer
			for index, form := range forms {
				item, listed := byID[written[index].ID]
				if !listed {
					t.Errorf("the answers read of %s lists %d items and not the comment recorded under %s: %+v", session, len(items), form, items)
					continue
				}
				item.ID, item.Ref, item.Href = "", nil, ""
				readings = append(readings, item)
			}
			if len(readings) == len(forms) && !equalAnswers(readings[0], readings[1]) {
				t.Errorf("the answers read reads the copy recorded under %s as %+v and the one under %s as %+v, want the same",
					forms[0], readings[0], forms[1], readings[1])
			}
			joined := strings.TrimPrefix(strings.TrimPrefix(form, contracts.AgentTopicPrefix), native.DispatchAgentPrefix)
			if others, err := List(t.Context(), f.database.Pool, *model.ServerViewer, joined, f.now.Add(-72*time.Hour), false, false); err != nil || len(others) != 0 {
				t.Errorf("the answers read of %s lists %+v (%v), want none: the copy under %s is %s's", joined, others, err, form, session)
			}

			rows, err := f.database.Pool.Query(t.Context(), answerswindow.SessionsQuery("event_delivery"), f.now.Add(-answerswindow.Length))
			if err != nil {
				t.Fatalf("read the answers window's sessions: %v", err)
			}
			var subjects []answerswindow.Subject
			for rows.Next() {
				var subject answerswindow.Subject
				if err := rows.Scan(&subject.Session, &subject.InWindow, &subject.BeforeWindow); err != nil {
					t.Fatalf("read the answers window's sessions: %v", err)
				}
				subjects = append(subjects, subject)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the answers window's sessions: %v", err)
			}
			if want := []answerswindow.Subject{{Session: session, InWindow: len(forms)}}; !slices.Equal(subjects, want) {
				t.Errorf("the answers window's sessions are %+v, want %+v: one session, every delivery counted", subjects, want)
			}
			chosen, err := answerswindow.Read(t.Context(), f.database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			if chosen.Most.Session != session || chosen.Most.InWindow != len(forms) {
				t.Errorf("the answers window chooses %+v as the session with the most deliveries, want %s with %d", chosen.Most, session, len(forms))
			}

			late := make([]*writtenComment, len(forms))
			for index := range forms {
				late[index] = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The flaky test is fixed.", at: f.now.Add(-30 * time.Minute)})
				f.commentCreated(late[index])
				f.exec(`update event_delivery_state set published_at = null, published_destinations = '{}' where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)`, late[index].ID)
			}
			f.send()
			cursor := f.position(t)
			wanted := make([]model.SessionAnswerRef, 0, 2*len(forms))
			for index, form := range forms {
				f.exec(`update event_delivery_state set published_at = clock_timestamp() - interval '2 seconds', published_destinations = array[$2, $3] where id in (select id from events where type = 'comment.created' and payload->>'id' = $1)`,
					late[index].ID, late[index].owner.topicStem+"comment.created", form)
				f.recipient("comment.created", late[index].ID, model.RecipientKindSession, session, model.RecipientReasonPublished, 1, false)
				next := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the next flaky test.", at: f.now.Add(-20 * time.Minute)})
				f.commentCreated(next, form)
				wanted = append(wanted, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: late[index].ID},
					model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: next.ID})
			}
			f.send()
			change := f.changesSince(t, session, cursor)
			f.requireChanged(t, session, change.Changed, wanted...)
			if len(change.Removed) > 0 {
				t.Errorf("the after read names %v removed, want none", change.Removed)
			}
		})
	}
}

func equalAnswers(a, b model.SessionAnswer) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}
