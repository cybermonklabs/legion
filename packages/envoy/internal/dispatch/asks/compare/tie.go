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
// true where the command could not read the result. Ask is the created question, and the other
// fields are of it and of who creates it, as in New.
type Tie struct {
	Comparison           string
	Force, Unread        bool
	Ask                  string
	Session, Project     string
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
// nothing. A create that names no comparison and does not force one writes no row, and the answer is
// nil. The caller gives the answer to LogTied once tx is committed.
func (c *Comparisons) TieToAsk(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	if tie.Force {
		return c.force(ctx, tx, tie)
	}
	if tie.Comparison == "" {
		return nil, nil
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
	return c.end(ctx, tx, id, before, tie)
}

func (c *Comparisons) end(ctx context.Context, tx store.Tx, id string, before held, tie Tie) (*Tied, error) {
	end := ending{outcome: before.outcome, reason: before.reason}
	switch {
	case tie.Unread:
		end = notMade(reasonUnread)
	case before.outcome == "":
		end = notMade(reasonTime)
	case before.outcome == outcomeRefused:
		named, err := readAnswered(ctx, tx, tie.Viewer, before.named)
		if err != nil {
			return nil, err
		}
		end = endingOf(named, notMade(reasonTime))
	}
	if _, err := tx.Exec(ctx, endByCreate, id, end.outcome, end.reason, c.Clock.Now(), tie.Ask); err != nil {
		return nil, fmt.Errorf("end the ask comparison %s: %w", id, err)
	}
	tied := &Tied{ID: id, Outcome: end.outcome, Reason: end.reason}
	if end.outcome != before.outcome || end.reason != before.reason {
		tied.logged = &line{
			id: id, outcome: end.outcome, reason: end.reason, project: before.project, searchMS: before.searchMS, modelMS: before.modelMS,
		}
	}
	return tied, nil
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
	of := subject{session: tie.Session, project: tie.Project, issue: tie.IssueKey, artifact: tie.ArtifactID, askedOf: tie.AskedOf}
	inserted, err := c.insert(ctx, tx, id, of, &tie.Ask, c.Clock.Now(), end)
	if err != nil || !inserted {
		return nil, err
	}
	return &Tied{
		ID: id, Outcome: end.outcome, Reason: end.reason, RefusalUnknown: end.refusalUnknown,
		logged: &line{id: id, outcome: end.outcome, reason: end.reason, project: tie.Project},
	}, nil
}

// LogTied writes the log line of an outcome that a create set. It writes none where tied is nil or
// where the create left the outcome as it was.
func (c *Comparisons) LogTied(ctx context.Context, tied *Tied) {
	if tied != nil && tied.logged != nil {
		c.log(ctx, *tied.logged)
	}
}
