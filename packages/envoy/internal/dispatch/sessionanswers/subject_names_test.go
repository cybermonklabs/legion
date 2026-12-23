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
)

// TestTheNameReadersAndTheirSQLAgree holds each reader of a recorded name in Go and its SQL twin
// to the same name for the same subject, the twin run on Postgres over the subject bound as a
// parameter: a session's agent subject in the old form, under a project and under NoProject
// names the session (subjectnames.AgentSession, AgentSessionSQL), and a subject with more tokens,
// an empty session, a wildcard session or another family names none; each role row of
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

// quoted is a nullable text as a failure prints it: quoted, or null.
func quoted(value *string) string {
	if value == nil {
		return "null"
	}
	return `"` + *value + `"`
}

// TestEachReaderOfARecordedNameReadsBothForms plants one session's delivery twice, a person's
// comment whose comment.created event the outbox recorded under the session's old-form agent
// subject and another recorded under its form under project TEST, as a build that writes the
// project-token forms records it. The answers read (List) lists both, each read the same way; and
// the answers window's sessions (answerswindow.SessionsQuery, through which Read chooses its
// subjects) name the session once, never TEST.<session>, with both deliveries counted in the
// window. An after read (Changes) names changed, as List renders them, a copy in each form of two
// comments more: one the outbox published to the session after the read's cursor, below the
// cursor's event (touchedQuery's destination arm), and one written after the cursor.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	const session = answersReader
	at := f.now.Add(-time.Hour)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice'), ('TEST', 'Test', 'alice')`)
	f.issue("AN-1", 1, "Both forms", nil, nil)
	forms := []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session)}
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
	if want := []answerswindow.Subject{{Session: session, InWindow: 2}}; !slices.Equal(subjects, want) {
		t.Errorf("the answers window's sessions are %+v, want %+v: one session, both deliveries counted", subjects, want)
	}
	chosen, err := answerswindow.Read(t.Context(), f.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Most.Session != session || chosen.Most.InWindow != 2 {
		t.Errorf("the answers window chooses %+v as the session with the most deliveries, want %s with 2", chosen.Most, session)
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
		f.exec(`update events set published_at = now(), published_destinations = array[$2, $3] where type = 'comment.created' and payload->>'id' = $1`,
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
}

// TestAnOverLongSessionIDReadsItsOldFormAlone holds the forms of a session id from a request's path
// to one when its old form is longer than contracts.SubjectMaxBytes: the bus publishes on no
// longer subject, so no form of it has a copy, and the reads bind the old form alone rather than
// one form per project. An id whose old form is exactly that long still reads every form. List and
// Changes for the over-long id answer no item and no error.
func TestAnOverLongSessionIDReadsItsOldFormAlone(t *testing.T) {
	t.Parallel()
	f := afterReadFixture(t)
	var projects int
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if projects == 0 {
		t.Fatal("the fixture holds no project, so no form is under one")
	}
	atBound := strings.Repeat("s", contracts.SubjectMaxBytes-len(contracts.LegacyAgentSubject("")))
	forms, err := sessionForms(t.Context(), f.database.Pool, atBound)
	if err != nil {
		t.Fatal(err)
	}
	if len(forms) != projects+2 {
		t.Errorf("a session id whose old form is %d bytes has %d forms, want %d: the old form, the form under no project and one per project",
			len(contracts.LegacyAgentSubject(atBound)), len(forms), projects+2)
	}

	session := atBound + "s"
	forms, err = sessionForms(t.Context(), f.database.Pool, session)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{contracts.LegacyAgentSubject(session)}; !slices.Equal(forms, want) {
		t.Errorf("a session id whose old form is %d bytes, over %d, has %d forms, want its old form alone",
			len(contracts.LegacyAgentSubject(session)), contracts.SubjectMaxBytes, len(forms))
	}
	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, session, f.now.Add(-72*time.Hour), false)
	if err != nil {
		t.Fatalf("list the answers of a session id of %d bytes: %v", len(session), err)
	}
	if len(items) != 0 {
		t.Errorf("the answers read of a session id of %d bytes lists %d items, want none", len(session), len(items))
	}
	cursor := f.position(t)
	f.commentCreated(f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The bound is in.", at: time.Now()}), agentTopic(answersReader))
	f.send()
	change := f.changesSince(t, session, cursor)
	if len(change.Changed) != 0 || len(change.Removed) != 0 {
		t.Errorf("the after read of a session id of %d bytes names %d changed and %d removed, want none",
			len(session), len(change.Changed), len(change.Removed))
	}
}

// equalAnswers reports whether two items of the answers read are the same item, as the route
// writes each.
func equalAnswers(a, b model.SessionAnswer) bool {
	encodedA, errA := json.Marshal(a)
	encodedB, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}
