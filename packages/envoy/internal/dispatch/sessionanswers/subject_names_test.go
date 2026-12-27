package sessionanswers

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestTheNameReadersAndTheirSQLAgree holds each reader of a recorded name in Go and its SQL twin
// to the same name for the same subject, the twin run on Postgres over the subject bound as a
// parameter: a session's agent subject in the old form, under a project and under NoProject, and
// Dispatch's form of its copy, name the session (subjectnames.AgentSession, AgentSessionSQL), and a
// subject with more tokens, an empty session, a wildcard session, a malformed form or another family
// names none; each role row of
// subjectnames' TestTheRoleReaderReadsTheClaimKey names the claim the listener reads it by, or
// none (subjectnames.RoleClaim, RoleClaimSQL).
func TestTheNameReadersAndTheirSQLAgree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const session, legion, freeForm = "session-named", "legion-test-x-planner", "lead-reviewer"
	type reader struct {
		name string
		goes func(string) (string, bool)
		sql  func(string) string
	}
	agent := reader{"the agent subject's session", subjectnames.AgentSession, subjectnames.AgentSessionSQL}
	role := reader{"the role topic's claim", subjectnames.RoleClaim, subjectnames.RoleClaimSQL}
	for _, row := range []struct {
		reader  reader
		subject string
		want    string
		names   bool
	}{
		{agent, contracts.LegacyAgentSubject(session), session, true},
		{agent, contracts.AgentSubject("TEST", session), session, true},
		{agent, contracts.AgentSubject(contracts.NoProject, session), session, true},
		{agent, contracts.AgentTopicPrefix + "*." + session, session, true},
		{agent, native.DispatchAgentPrefix + "TEST." + session, session, true},
		{agent, native.DispatchAgentPrefix + contracts.NoProject + "." + session, session, true},
		{agent, native.DispatchAgentPrefix + "TEST." + strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("s", native.NativeSessionIDMaxBytes), true},
		{agent, native.DispatchAgentPrefix + "TEST." + strings.Repeat("s", native.NativeSessionIDMaxBytes+1), "", false},
		{agent, native.DispatchAgentPrefix + "test." + session, "", false},
		{agent, native.DispatchAgentPrefix + "TEST.bad~session", "", false},
		{agent, native.DispatchAgentPrefix + "TEST." + session + ".more", "", false},
		{agent, contracts.AgentTopicPrefix + "INFRA.a.b", "", false},
		{agent, contracts.AgentTopicPrefix, "", false},
		{agent, contracts.AgentTopicPrefix + "INFRA.", "", false},
		{agent, contracts.AgentTopicPrefix + ">", "", false},
		{agent, contracts.DispatchIssueSubject("TEST", "TEST-1", "comment.created"), "", false},
		{role, contracts.RoleTopicPrefix + legion, legion, true},
		{role, contracts.RoleSubject("TEST", legion), legion, true},
		{role, contracts.RoleTopicPrefix + freeForm, freeForm, true},
		{role, contracts.RoleSubject(contracts.NoProject, freeForm), freeForm, true},
		{role, contracts.RoleSubject("PRIV", freeForm), "PRIV." + freeForm, true},
		{role, contracts.RoleSubject("OTHER", legion), legion, true},
		{role, contracts.RoleTopicPrefix + "*", "", false},
		{role, contracts.RoleSubject("TEST", ">"), "", false},
		{role, contracts.RoleTopicPrefix, "", false},
	} {
		t.Run(row.reader.name+" of "+row.subject, func(t *testing.T) {
			t.Parallel()
			got, names := row.reader.goes(row.subject)
			if got != row.want || names != row.names {
				t.Errorf("in Go, %s of %q is %q, %v, want %q, %v", row.reader.name, row.subject, got, names, row.want, row.names)
			}
			var read *string
			if err := database.Pool.QueryRow(t.Context(), `select `+row.reader.sql(`$1::text`), row.subject).Scan(&read); err != nil {
				t.Fatalf("read %s of %q in SQL: %v", row.reader.name, row.subject, err)
			}
			if (read != nil) != row.names || (read != nil && *read != row.want) {
				t.Errorf("in SQL, %s of %q is %s, want %q, %v", row.reader.name, row.subject, quoted(read), row.want, row.names)
			}
		})
	}
}

func quoted(value *string) string {
	if value == nil {
		return "null"
	}
	return `"` + *value + `"`
}

// TestEachReaderOfARecordedNameReadsBothForms records a person's comments as an older build's outbox
// published them, with no row of event_recipients: one copy of the session's under its old-form
// agent subject and one under the row's form. The catch-up pass (store.CatchUpRecipients) writes the
// rows that the answers read (List) and the after read (Changes) list, so each lists both copies,
// read the same way, and no copy is in the answers of the project and the session joined. The after
// read's copies are two that were published after the cursor of an event below it, and two written
// after it. The answers window's sessions (answerswindow.SessionsQuery) name the session once, with
// both deliveries counted.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = answersReader
	for name, form := range map[string]string{
		"under its project":                      contracts.AgentSubject("TEST", session),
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
			f.rowless = true
			catchUp := func() {
				t.Helper()
				if _, err := f.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
					t.Fatal(err)
				}
			}
			written := make([]*writtenComment, len(forms))
			for index, form := range forms {
				written[index] = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "Take the flaky test next.", at: at})
				f.commentCreated(written[index], form)
			}
			f.send()
			catchUp()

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
			joined := strings.TrimPrefix(strings.TrimPrefix(form, contracts.AgentTopicPrefix), native.DispatchAgentPrefix)
			if others, err := List(t.Context(), f.database.Pool, *model.ServerViewer, joined, f.now.Add(-72*time.Hour), false); err != nil || len(others) != 0 {
				t.Errorf("the answers read of %s lists %+v (%v), want none: the copy under %s is %s's", joined, others, err, form, session)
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
			catchUp()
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
