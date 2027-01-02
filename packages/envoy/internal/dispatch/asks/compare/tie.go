package compare

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Tie is what the create of a question says of its comparison. Comparison is the id of it, or with
// Force the refusal that its writer was told of, whole or its first eight digits. Unread is true where
// the writer heard no result of it. Ask is the created question, Project reads its project, and the
// other fields are of it and of who creates it, as in New.
type Tie struct {
	Comparison           string
	Force, Unread        bool
	Ask                  string
	Who                  model.Actor
	Project              func(ctx context.Context, tx store.Tx) (string, error)
	IssueKey, ArtifactID *string
	AskedOf              *string
}

// Tied is how the create left the row of a comparison.
type Tied struct {
	ID             string `json:"id"`
	Outcome        string `json:"outcome" enum:"passed,not_made,forced"`
	Reason         string `json:"reason,omitempty" closedset:"ask_comparison_reason"`
	RefusalUnknown bool   `json:"refusal_unknown,omitempty"`

	logged *row
}

// TieToAsk names the question that tx creates in the row of its comparison, or writes a row of its own
// where the create names none that its writer made for the same issue or document and that stands. It
// refuses nothing, and an error leaves tx as it was, except a failed release of its savepoint, which
// can fail tx. A create that names no comparison and does not force one writes no row, and the answer
// is nil. The caller gives the answer to LogTied once tx is committed.
func (c *Comparisons) TieToAsk(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	if !tie.Force && tie.Comparison == "" {
		return nil, nil
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	tied, err := c.tie(ctx, savepoint, tie)
	if err != nil {
		return nil, err
	}
	return tied, savepoint.Commit(ctx)
}

func (c *Comparisons) tie(ctx context.Context, tx store.Tx, tie Tie) (*Tied, error) {
	if tie.Force {
		refusal, err := c.refusal(ctx, tx, tie)
		if err != nil {
			return nil, err
		}
		return c.write(ctx, tx, tie, row{
			ending: ending{outcome: outcomeForced}, detail: detail{Refusal: refusal, RefusalUnknown: refusal == "" && tie.Comparison != ""},
		})
	}
	id, valid := access.CanonicalID(tie.Comparison)
	if valid {
		if tied, err := c.endStanding(ctx, tx, id, tie); tied != nil || err != nil {
			return tied, err
		}
	}
	r := row{id: id, ending: notMade(reasonUnrecorded)}
	if tie.Unread {
		r.reason = reasonUnread
	}
	return c.write(ctx, tx, tie, r)
}

const madeFor = `issue_key is not distinct from $2::text and detail ->> 'artifact' is not distinct from $3::text
		and kind = 'ask' and actor_kind = $4 and actor_id = $5`

const endStanding = `
	update near_copy_checks
	set outcome = case when $6 or outcome = '` + outcomeRefused + `' then '` + outcomeNotMade + `' else outcome end,
		reason = case when $6 or outcome = '` + outcomeRefused + `' then '` + reasonUnread + `' else reason end,
		detail = detail - 'question' || jsonb_build_object('ask', $7::text)
	where id = $1 and ` + madeFor + ` and outcome <> '` + outcomeForced + `' and not detail ? 'ask'
	returning outcome, coalesce(reason, ''), project_key, detail`

func (c *Comparisons) endStanding(ctx context.Context, tx store.Tx, id string, tie Tie) (*Tied, error) {
	r := row{id: id}
	err := tx.QueryRow(ctx, endStanding, id, tie.IssueKey, tie.ArtifactID, tie.Who.Kind, tie.Who.ID, tie.Unread, tie.Ask).
		Scan(&r.outcome, &r.reason, &r.project, &r.detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("end the ask comparison %s: %w", id, err)
	}
	tied := &Tied{ID: id, Outcome: r.outcome, Reason: r.reason}
	if r.reason == reasonUnread {
		tied.logged = &r
	}
	return tied, nil
}

const refusalOf = `
	select id::text from near_copy_checks
	where id between $1 and $6 and ` + madeFor + ` and outcome = '` + outcomeRefused + `'
	limit 2`

func (c *Comparisons) refusal(ctx context.Context, tx store.Tx, tie Tie) (string, error) {
	first, whole := access.CanonicalID(tie.Comparison)
	last := first
	if !whole {
		var valid bool
		if first, valid = access.CanonicalID(tie.Comparison + "-0000-0000-0000-000000000000"); !valid {
			return "", nil
		}
		last, _ = access.CanonicalID(tie.Comparison + "-ffff-ffff-ffff-ffffffffffff")
	}
	found, err := tx.Query(ctx, refusalOf, first, tie.IssueKey, tie.ArtifactID, tie.Who.Kind, tie.Who.ID, last)
	if err != nil {
		return "", fmt.Errorf("find the refusal that a create goes past: %w", err)
	}
	refusals, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("find the refusal that a create goes past: %w", err)
	}
	if len(refusals) != 1 {
		return "", nil
	}
	return refusals[0], nil
}

func (c *Comparisons) write(ctx context.Context, tx store.Tx, tie Tie, r row) (*Tied, error) {
	var err error
	if r.project, err = tie.Project(ctx, tx); err != nil {
		return nil, err
	}
	r.who, r.issue = tie.Who, tie.IssueKey
	r.detail.Ask, r.detail.Artifact, r.detail.AskedOf = tie.Ask, tie.ArtifactID, tie.AskedOf
	written := false
	if r.id != "" {
		if written, err = c.insert(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	if !written {
		r.id = uuid.NewString()
		if _, err := c.insert(ctx, tx, r); err != nil {
			return nil, err
		}
	}
	return &Tied{ID: r.id, Outcome: r.outcome, Reason: r.reason, RefusalUnknown: r.detail.RefusalUnknown, logged: &r}, nil
}

// LogTied writes the log line of an outcome that a create set. It writes none where tied is nil or
// where the create left the outcome as it was.
func (c *Comparisons) LogTied(ctx context.Context, tied *Tied) {
	if tied != nil && tied.logged != nil {
		c.log(ctx, *tied.logged)
	}
}
