package compare

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/credentialtext"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	outcomePassed  = "passed"
	outcomeRefused = "refused"
	outcomeNotMade = "not_made"
	outcomeForced  = "forced"

	reasonTime       = "time"
	reasonUnread     = "unread"
	reasonSearch     = "search"
	reasonModel      = "model"
	reasonPrivate    = "private"
	reasonOff        = "off"
	reasonDay        = "day"
	reasonUnrecorded = "unrecorded"
)

// Reasons are the reasons why a comparison is not made.
var Reasons = []string{reasonTime, reasonUnread, reasonSearch, reasonModel, reasonPrivate, reasonOff, reasonDay, reasonUnrecorded}

type ending struct{ outcome, reason string }

func notMade(reason string) ending { return ending{outcome: outcomeNotMade, reason: reason} }

type row struct {
	id      string
	who     model.Actor
	project string
	issue   *string
	ending
	detail detail
}

type detail struct {
	Artifact       *string  `json:"artifact,omitempty"`
	AskedOf        *string  `json:"asked_of,omitempty"`
	Ask            string   `json:"ask,omitempty"`
	Question       *string  `json:"question,omitempty"`
	Compared       []string `json:"compared,omitempty"`
	Named          []string `json:"named,omitempty"`
	ByAgent        bool     `json:"by_agent,omitempty"`
	Refusal        string   `json:"refusal,omitempty"`
	RefusalUnknown bool     `json:"refusal_unknown,omitempty"`
	Model          string   `json:"model,omitempty"`
	Prompt         string   `json:"prompt,omitempty"`
	Waited
}

func (q Question) kept() *string {
	lines := []credentialtext.Masked{q.Text}
	for _, option := range q.Options {
		lines = append(lines, option.Labelled("- "))
	}
	return new(credentialtext.Join("\n", lines...).String())
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const insertRow = issues.InsertNearCopyCheck + `nothing`

func (c *Comparisons) insert(ctx context.Context, q execer, r row) (inserted bool, err error) {
	tag, err := q.Exec(ctx, insertRow, r.id, "ask", r.project, r.who.Kind, r.who.ID, r.outcome, r.reason, r.outcome == outcomeForced, "", nil, "",
		nil, r.issue, "[]", 0.0, 0.0, c.Build, nil, nil, r.detail)
	if err != nil {
		return false, fmt.Errorf("write the ask comparison %s: %w", r.id, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (c *Comparisons) log(ctx context.Context, r row) {
	attrs := []slog.Attr{
		slog.String("id", r.id), slog.String("outcome", r.outcome), slog.String("reason", r.reason),
		slog.String("project", r.project), slog.String("build", c.Build),
	}
	c.Log.LogAttrs(ctx, slog.LevelInfo, "dispatch: ask comparison", append(attrs, r.detail.Attrs()...)...)
}
