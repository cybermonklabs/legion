package benchtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
)

type Subjects struct {
	Project          string
	Issue            string
	AnchoredDocument string
	Sessions         []string
	EmbeddingModel   string
	QueryVector      string
	RareWord         string
	MediumWord       string
	CommonWord       string
	ProbeLexemes     []string
	AnswersSince     time.Time
	AnswerSessions   []AnswerSession
}

type AnswerSession struct {
	Name string
	answerswindow.Subject
}

func (s AnswerSession) String() string {
	return s.Name + ": " + s.Subject.String()
}

const (
	rareWordFloor    = 100
	mediumWordFloor  = 1000
	probeLexemeCount = 20
)

func (s Subjects) String() string {
	sessions := make([]string, 0, len(s.AnswerSessions))
	for _, session := range s.AnswerSessions {
		sessions = append(sessions, session.String())
	}
	return fmt.Sprintf(
		"project=%s issue=%s anchored_document=%s sessions=%s model=%s query_vector=%d bytes of %s's embedding words=%s/%s/%s probe_lexemes=%d answers_since=%s answer_sessions=[%s]",
		s.Project, s.Issue, s.AnchoredDocument, strings.Join(s.Sessions, ","),
		s.EmbeddingModel, len(s.QueryVector), s.Issue, s.RareWord, s.MediumWord, s.CommonWord,
		len(s.ProbeLexemes), s.AnswersSince.Format(time.RFC3339Nano), strings.Join(sessions, "; "))
}

func bindSubjects(t *testing.T, conn *pgx.Conn) Subjects {
	t.Helper()
	ctx := context.Background()
	var subjects Subjects
	subjects.Project = one[string](t, conn, "the project holding the most issues", `
		select i.project_key from issues i group by i.project_key order by count(*) desc, i.project_key limit 1`)
	subjects.Issue = one[string](t, conn, "the most heavily linked issue of "+subjects.Project, `
		select i.key from issues i
		where i.project_key = $1
		order by (select count(*) from issues c where c.parent_key = i.key)
		       + (select count(*) from issue_links l where l.issue_key = i.key) desc, i.key
		limit 1`, subjects.Project)
	subjects.AnchoredDocument = one[string](t, conn, "the document carrying the most anchored comments", `
		select (c.anchor->>'artifact_id')::uuid::text
		from comments c
		where c.anchor is not null and c.anchor->>'artifact_id' is not null
		group by 1 order by count(*) desc limit 1`)
	rows, err := conn.Query(ctx, `
		select distinct e.actor->>'id'
		from events e where e.actor->>'kind' = 'session'
		order by 1 limit 5`)
	if err != nil {
		t.Fatalf("read the sessions the agents list reads: %v", err)
	}
	subjects.Sessions, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the sessions the agents list reads: %v", err)
	}
	if len(subjects.Sessions) == 0 {
		t.Fatal("the database holds no event written by a session, so the agents list has no subject")
	}
	if err := conn.QueryRow(ctx, `
		select e.embedding::text, e.model
		from embeddings e
		where e.kind = 'issue' and e.id = $1 and e.embedding is not null and e.model is not null`,
		subjects.Issue).Scan(&subjects.QueryVector, &subjects.EmbeddingModel); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s has no embedding, so no meaning arm has a query vector", subjects.Issue)
		}
		t.Fatalf("read %s's embedding: %v", subjects.Issue, err)
	}
	subjects.RareWord = word(t, conn, subjects.Project, "the rarest", `
		select s.lexeme from search_term_stats s
		where s.project_key = $1 and s.ndoc >= $2 order by s.ndoc, s.lexeme limit 1`, rareWordFloor)
	subjects.MediumWord = word(t, conn, subjects.Project, "a middling", `
		select s.lexeme from search_term_stats s
		where s.project_key = $1 and s.ndoc >= $2 order by s.ndoc, s.lexeme limit 1`, mediumWordFloor)
	subjects.CommonWord = word(t, conn, subjects.Project, "the commonest", `
		select s.lexeme from search_term_stats s
		where s.project_key = $1 and s.ndoc >= $2 order by s.ndoc desc, s.lexeme limit 1`, 0)
	probeRows, err := conn.Query(ctx, `
		select s.lexeme from search_term_stats s
		where s.project_key = $1 and s.ndoc >= $2 order by s.ndoc, s.lexeme limit $3`,
		subjects.Project, rareWordFloor, probeLexemeCount)
	if err != nil {
		t.Fatalf("read %s's rarest words: %v", subjects.Project, err)
	}
	subjects.ProbeLexemes, err = pgx.CollectRows(probeRows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's rarest words: %v", subjects.Project, err)
	}
	if len(subjects.ProbeLexemes) < probeLexemeCount {
		t.Fatalf("%s holds %d words in at least %d of its items, and the probe's subject is %d: the term statistics of this database are not the seed's",
			subjects.Project, len(subjects.ProbeLexemes), rareWordFloor, probeLexemeCount)
	}
	subjects.AnswersSince, subjects.AnswerSessions = answerSubjects(t, conn)
	return subjects
}

func (r *Runner) AnswerSubjects(t *testing.T) (time.Time, []AnswerSession) {
	t.Helper()
	since, sessions := answerSubjects(t, r.conn)
	t.Logf("measurement subjects: answers_since=%s answer_sessions=%v", since.Format(time.RFC3339Nano), sessions)
	return since, sessions
}

func answerSubjects(t *testing.T, conn *pgx.Conn) (time.Time, []AnswerSession) {
	t.Helper()
	answers, err := answerswindow.Read(context.Background(), conn)
	if err != nil {
		t.Fatalf("read the agents' answers read's window and sessions: %v", err)
	}
	if answers.Since.IsZero() {
		t.Fatal("the database holds no event that delivers a person's words to a session, so the agents' answers read has no window: " +
			"it was seeded before cmd/dispatch-seed wrote deliveries, or by another tool; seed it again with this checkout's cmd/dispatch-seed")
	}
	sessions := []AnswerSession{
		{Name: "the session with old deliveries", Subject: answers.Old},
		{Name: "the session with the most deliveries in the window", Subject: answers.Most},
		{Name: "the session with the fewest deliveries in the window", Subject: answers.Fewest},
	}
	for _, session := range sessions {
		if session.Session == "" {
			t.Fatalf("%s for the agents' answers read is missing: the database was seeded before cmd/dispatch-seed wrote deliveries, or at a scale too small for three sessions; seed it again with this checkout's cmd/dispatch-seed",
				session.Name)
		}
	}
	return answers.Since, sessions
}

func word(t *testing.T, conn *pgx.Conn, project, which, statement string, floor int) string {
	t.Helper()
	return one[string](t, conn,
		fmt.Sprintf("%s word of %s, one in at least %d of its items", which, project, floor),
		statement, project, floor)
}

func one[T any](t *testing.T, conn *pgx.Conn, what, statement string, args ...any) T {
	t.Helper()
	var value T
	if err := conn.QueryRow(context.Background(), statement, args...).Scan(&value); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("the database answers no row for %s; is it the database cmd/dispatch-seed filled?", what)
		}
		t.Fatalf("read %s: %v", what, err)
	}
	return value
}
