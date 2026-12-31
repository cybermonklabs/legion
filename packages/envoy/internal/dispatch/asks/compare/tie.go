package compare

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Tie is what the create of a question says of its comparison. Comparison is the id that the command
// started, or with Force the refusal that it was told of, whole or its first eight digits. Unread is
// true where the command could not read the result. Ask is the created question, Project reads its
// project, and the other fields are of it and of who creates it, as in New.
type Tie struct {
	Comparison           string
	Force, Unread        bool
	Ask                  string
	Session              string
	Project              func(ctx context.Context, tx store.Tx) (string, error)
	IssueKey, ArtifactID *string
	AskedOf              *string
	Viewer               model.Viewer
}

// Tied is how the create left the row of a comparison.
type Tied struct {
	ID             string `json:"id"`
	Outcome        string `json:"outcome" enum:"no_match,agent_only,not_made,forced"`
	Reason         string `json:"reason,omitempty" closedset:"ask_comparison_reason"`
	RefusalUnknown bool   `json:"refusal_unknown,omitempty"`

	logged *line
}

// TieToAsk ends the comparison of a question that tx creates and names the question in its row, or
// writes a row of its own where the create names no comparison that can be ended. It refuses
// nothing, and an error leaves tx as it was. A create that names no comparison and does not force one
// writes no row, and the answer is nil. The caller gives the answer to LogTied once tx is committed.
func (c *Comparisons) TieToAsk(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	if !tie.Force && tie.Comparison == "" {
		return nil, nil
	}
	if tied, err := c.tieStanding(ctx, tx, tie); tied != nil || err != nil {
		return tied, err
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	tied, err := c.tieByRow(ctx, savepoint, tie)
	if err != nil {
		return nil, err
	}
	return tied, savepoint.Commit(ctx)
}

const standing = "ask_comparison_tie"

func (c *Comparisons) tieStanding(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	id, valid := access.CanonicalID(tie.Comparison)
	if tie.Force || !valid {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, "savepoint "+standing); err != nil {
		return nil, err
	}
	tied, err := c.endStanding(ctx, tx, id, tie, "release savepoint "+standing)
	if err != nil {
		_, lost := tx.Exec(ctx, "rollback to savepoint "+standing+"; release savepoint "+standing)
		return nil, errors.Join(err, lost)
	}
	return tied, nil
}

func (c *Comparisons) tieByRow(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	if tie.Force {
		return c.force(ctx, tx, tie)
	}
	id, valid := access.CanonicalID(tie.Comparison)
	if !valid {
		return c.write(ctx, tx, uuid.NewString(), tie, notMade(reasonStart))
	}
	before, err := readHeld(ctx, tx, heldRow+` for update`, id, tie.Session)
	if errors.Is(err, ErrNotFound) {
		var tied *Tied
		if tied, err = c.write(ctx, tx, id, tie, notMade(reasonStart)); tied != nil || err != nil {
			return tied, err
		}
		before, err = readHeld(ctx, tx, heldRow+` for update`, id, tie.Session)
	}
	if errors.Is(err, ErrNotFound) || before.tied {
		return c.write(ctx, tx, uuid.NewString(), tie, notMade(reasonStart))
	}
	if err != nil {
		return nil, err
	}
	if before.outcome == outcomeRefused {
		return c.endRefused(ctx, tx, id, before, tie)
	}
	return c.endStanding(ctx, tx, id, tie)
}

const endStanding = `
	with before as (
		select id, outcome from ask_comparisons
		where id = $1 and session = $2 and ask_id is null
			and outcome is distinct from '` + outcomeRefused + `' and outcome is distinct from '` + outcomeForced + `'
		for update
	)
	update ask_comparisons tied
	set outcome = case when $4 or before.outcome is null then '` + outcomeNotMade + `' else before.outcome end,
		reason = case when $4 then '` + reasonUnread + `' when before.outcome is null then '` + reasonTime + `' else reason end,
		finished_at = coalesce(finished_at, $5), ask_id = $3
	from before
	where tied.id = before.id
	returning tied.outcome, coalesce(reason, ''), $4 or before.outcome is null, coalesce(project_key, ''), search_ms, model_ms`

func (c *Comparisons) endStanding(ctx context.Context, tx store.Tx, id string, tie Tie, then ...string) (*Tied, error) {
	var tied *Tied
	batch := &pgx.Batch{}
	batch.Queue(endStanding, id, tie.Session, tie.Ask, tie.Unread, c.Clock.Now()).QueryRow(func(row pgx.Row) error {
		var changed bool
		of := line{id: id}
		if err := row.Scan(&of.outcome, &of.reason, &changed, &of.project, &of.searchMS, &of.modelMS); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		tied = &Tied{ID: id, Outcome: of.outcome, Reason: of.reason}
		if changed {
			tied.logged = &of
		}
		return nil
	})
	for _, statement := range then {
		batch.Queue(statement)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, fmt.Errorf("end the ask comparison %s: %w", id, err)
	}
	return tied, nil
}

func (c *Comparisons) endRefused(ctx context.Context, tx store.Tx, id string, before held, tie Tie) (*Tied, error) {
	end := notMade(reasonUnread)
	if !tie.Unread {
		named, err := readAnswered(ctx, tx, tie.Viewer, before.named)
		if err != nil {
			return nil, err
		}
		end = endingOf(named, notMade(reasonTime))
	}
	if _, err := tx.Exec(ctx, endByCreate, id, end.outcome, end.reason, tie.Ask); err != nil {
		return nil, fmt.Errorf("end the ask comparison %s: %w", id, err)
	}
	return &Tied{ID: id, Outcome: end.outcome, Reason: end.reason, logged: &line{
		id: id, outcome: end.outcome, reason: end.reason, project: before.project, searchMS: before.searchMS, modelMS: before.modelMS,
	}}, nil
}

const refusalOf = `
	select id::text from ask_comparisons
	where session = $1 and outcome = '` + outcomeRefused + `' and $2 in (id::text, left(id::text, 8))
	limit 2`

func (c *Comparisons) force(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	named, whole := access.CanonicalID(tie.Comparison)
	if !whole {
		named = strings.ToLower(tie.Comparison)
	}
	found, err := tx.Query(ctx, refusalOf, tie.Session, named)
	if err != nil {
		return nil, fmt.Errorf("find the refusal that a create goes past: %w", err)
	}
	refusals, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("find the refusal that a create goes past: %w", err)
	}
	var refusal *string
	if len(refusals) == 1 {
		refusal = &refusals[0]
	}
	return c.write(ctx, tx, uuid.NewString(), tie, forced(tie.Comparison != "", refusal))
}

func (c *Comparisons) write(ctx context.Context, tx store.Tx, id string, tie Tie, end ending) (*Tied, error) {
	project, err := tie.Project(ctx, tx)
	if err != nil {
		return nil, err
	}
	of := subject{session: tie.Session, project: project, issue: tie.IssueKey, artifact: tie.ArtifactID, askedOf: tie.AskedOf}
	inserted, err := c.insert(ctx, tx, id, of, &tie.Ask, c.Clock.Now(), end)
	if err != nil || !inserted {
		return nil, err
	}
	return &Tied{
		ID: id, Outcome: end.outcome, Reason: end.reason, RefusalUnknown: end.refusalUnknown,
		logged: &line{id: id, outcome: end.outcome, reason: end.reason, project: project},
	}, nil
}

// LogTied writes the log line of an outcome that a create set. It writes none where tied is nil or
// where the create left the outcome as it was.
func (c *Comparisons) LogTied(ctx context.Context, tied *Tied) {
	if tied != nil && tied.logged != nil {
		c.log(ctx, *tied.logged)
	}
}
