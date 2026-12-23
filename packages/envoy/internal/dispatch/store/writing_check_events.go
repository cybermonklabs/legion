package store

import (
	"context"
	"fmt"
	"time"
)

const WritingCheckRewriteRequested = "rewrite_requested"

var WritingCheckOutcomes = []string{WritingCheckRewriteRequested}

type WritingCheckEvent struct {
	Route      string
	Method     string
	ActorKind  string
	ActorID    string
	ActSession string
	TokenID    string
	Outcome    string
	Rules      []string
	Fields     []string
	Detail     string
	Reader     string
	Project    string
	WriteID    string
	At         time.Time
}

func (s *Store) InsertWritingCheckEvent(ctx context.Context, event WritingCheckEvent) error {
	rules, fields := event.Rules, event.Fields
	if rules == nil {
		rules = []string{}
	}
	if fields == nil {
		fields = []string{}
	}
	tx, err := s.Pool.Begin(WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	defer tx.Rollback(ctx)
	var at *time.Time
	if !event.At.IsZero() {
		at = &event.At
	}
	if _, err := tx.Exec(ctx, `
		insert into writing_check_events (
			route, method, actor_kind, actor_id, act_session, token_id, outcome,
			rules, fields, detail, reader, project, write_id, created_at
		) values ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), $7, $8, $9, nullif($10, ''), nullif($11, ''), nullif($12, ''), nullif($13, ''),
			coalesce($14::timestamptz, now()))
	`, event.Route, event.Method, event.ActorKind, event.ActorID, event.ActSession, event.TokenID, event.Outcome,
		rules, fields, event.Detail, event.Reader, event.Project, event.WriteID, at); err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record writing check event: %w", err)
	}
	return nil
}
