package compare

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	stateRunning = "running"
	stateClear   = "clear"
	stateRepeat  = "repeat"

	outcomeRefused   = "refused"
	outcomeNoMatch   = "no_match"
	outcomeAgentOnly = "agent_only"
	outcomeNotMade   = "not_made"
	outcomeForced    = "forced"

	reasonTime    = "time"
	reasonUnread  = "unread"
	reasonSearch  = "search"
	reasonModel   = "model"
	reasonStart   = "start"
	reasonPrivate = "private"
	reasonOff     = "off"
)

// Reasons are the reasons why a comparison is not made.
var Reasons = []string{reasonTime, reasonUnread, reasonSearch, reasonModel, reasonStart, reasonPrivate, reasonOff}

type ending struct {
	outcome, reason   string
	question, refusal *string
	refusalUnknown    bool
}

func refused(question Question) ending {
	lines := []credentialtext.Masked{question.Text}
	for _, option := range question.Options {
		lines = append(lines, option.Labelled("- "))
	}
	return ending{outcome: outcomeRefused, question: new(credentialtext.Join("\n", lines...).String())}
}

func noMatch() ending { return ending{outcome: outcomeNoMatch} }

func agentOnly() ending { return ending{outcome: outcomeAgentOnly} }

func notMade(reason string) ending { return ending{outcome: outcomeNotMade, reason: reason} }

func forced(named bool, refusal *string) ending {
	return ending{outcome: outcomeForced, refusal: refusal, refusalUnknown: named && refusal == nil}
}

type subject struct {
	session, project         string
	issue, artifact, askedOf *string
}

const insertRow = `
	insert into ask_comparisons (id, created_at, session, project_key, issue_key, artifact_id, asked_of, build_commit, ask_id,
		outcome, reason, question, refusal_id, refusal_unknown, finished_at)
	values ($1, $2, $3, nullif($4, ''), $5, $6, $7, nullif($8, ''), $9,
		nullif($10, ''), nullif($11, ''), $12, $13, $14, case when $10 <> '' then $2::timestamptz end)
	on conflict (id) do nothing`

type writer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (c *Comparisons) insert(ctx context.Context, w writer, id string, of subject, ask *string, at time.Time, end ending) (inserted bool, err error) {
	tag, err := w.Exec(ctx, insertRow, id, at, of.session, of.project, of.issue, of.artifact, of.askedOf, c.Build, ask,
		end.outcome, end.reason, end.question, end.refusal, end.refusalUnknown)
	if err != nil {
		return false, fmt.Errorf("write the ask comparison %s: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

const endByRun = `
	update ask_comparisons
	set outcome = $2, reason = nullif($3, ''), question = $4, finished_at = $5, earlier = $6, named = $7,
		model = nullif($8, ''), prompt_version = nullif($9, ''), search_ms = $10, model_ms = $11
	where id = $1 and outcome is null`

const endByCreate = `
	update ask_comparisons
	set outcome = $2, reason = nullif($3, ''), question = null, finished_at = coalesce(finished_at, $4), ask_id = $5
	where id = $1`

type held struct {
	subject
	created           time.Time
	outcome, reason   string
	named             []string
	tied              bool
	searchMS, modelMS *int64
}

const heldRow = `
	select session, coalesce(project_key, ''), issue_key, artifact_id::text, asked_of, created_at, coalesce(outcome, ''),
		coalesce(reason, ''), named::text[], ask_id is not null, search_ms, model_ms
	from ask_comparisons
	where id = $1 and session = $2 and outcome is distinct from '` + outcomeForced + `'`

func readHeld(ctx context.Context, q store.Queryer, statement, id, session string) (held, error) {
	var h held
	err := q.QueryRow(ctx, statement, id, session).Scan(&h.session, &h.project, &h.issue, &h.artifact, &h.askedOf, &h.created, &h.outcome,
		&h.reason, &h.named, &h.tied, &h.searchMS, &h.modelMS)
	if errors.Is(err, pgx.ErrNoRows) {
		return held{}, ErrNotFound
	}
	if err != nil {
		return held{}, fmt.Errorf("read the ask comparison %s: %w", id, err)
	}
	return h, nil
}

type line struct {
	id, outcome, reason, project string
	searchMS, modelMS            *int64
}

func (c *Comparisons) log(ctx context.Context, l line) {
	attrs := []slog.Attr{
		slog.String("id", l.id), slog.String("outcome", l.outcome), slog.String("reason", l.reason),
		slog.String("project", l.project), slog.String("build", c.Build),
	}
	if l.searchMS != nil {
		attrs = append(attrs, slog.Int64("search_ms", *l.searchMS))
	}
	if l.modelMS != nil {
		attrs = append(attrs, slog.Int64("model_ms", *l.modelMS))
	}
	c.Log.LogAttrs(ctx, slog.LevelInfo, "dispatch: ask comparison", attrs...)
}
