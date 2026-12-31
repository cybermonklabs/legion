package sessionanswers

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/answerswindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestEachReaderOfARecordedNameReadsBothForms records a person's comments as the outbox published
// them: one copy of the session's under its old-form agent subject and one under the row's form. The
// answers read (List) and the after read (Changes) each list both copies, read the same way. The
// after read's copies are two that were published after the cursor of an event below it, and two
// written after it. The answers window's sessions (answerswindow.SessionsQuery) name the session
// once, with both deliveries counted.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = answersReader
	for name, form := range map[string]string{
		"under its project":  contracts.AgentSubject("TEST", session),
		"under no project":   contracts.AgentSubject(contracts.NoProject, session),
		"on Dispatch's form": native.DispatchAgentPrefix + "TEST." + session,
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

			items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, session, f.now.Add(-72*time.Hour), false)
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
			rows, err := f.database.Pool.Query(t.Context(), answerswindow.SessionsQuery, f.now.Add(-answerswindow.Length))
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
				f.exec(`update events set published_at = null, published_destinations = '{}' where type = 'comment.created' and payload->>'id' = $1`, late[index].ID)
			}
			f.send()
			cursor := f.position(t)
			wanted := make([]model.SessionAnswerRef, 0, 2*len(forms))
			for index, form := range forms {
				f.exec(`update events set published_at = clock_timestamp() - interval '2 seconds', published_destinations = array[$2, $3] where type = 'comment.created' and payload->>'id' = $1`,
					late[index].ID, late[index].owner.topicStem+"comment.created", form)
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

// TestACopyUnderAProjectDispatchDoesNotHoldIsTheWholeNamesAlone records a person's comments under a
// project that projects does not hold and under the wildcard. List and Changes bind a session's
// names by the projects Dispatch holds, so each copy is in the answers of the id that is the whole
// name after the agent prefix, and not in those of the session the name's last token is.
func TestACopyUnderAProjectDispatchDoesNotHoldIsTheWholeNamesAlone(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "A project Dispatch does not hold", nil, nil)
	cursor := f.position(t)
	wanted := map[string][]string{answersReader: {}}
	for _, project := range []string{"ZZ", "*"} {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the flaky test next.", at: f.now.Add(-time.Hour)})
		f.commentCreated(comment, contracts.AgentSubject(project, answersReader))
		wanted[project+"."+answersReader] = []string{comment.ID}
	}
	f.send()
	for session, want := range wanted {
		items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, session, f.now.Add(-72*time.Hour), false)
		if err != nil {
			t.Fatal(err)
		}
		if got := answerIDs(items); !slices.Equal(got, want) {
			t.Errorf("the answers read of %s lists %v, want %v", session, got, want)
		}
		if got := answerIDs(f.changesSince(t, session, cursor).Changed); !slices.Equal(got, want) {
			t.Errorf("the after read of %s names %v, want %v", session, got, want)
		}
	}
}

func answerIDs(items []model.SessionAnswer) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func equalAnswers(a, b model.SessionAnswer) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}
