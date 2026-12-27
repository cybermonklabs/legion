package store

import (
	"context"
	"fmt"
)

// HasTable reports whether the public schema has the named table in q's snapshot.
func (s *Store) HasTable(ctx context.Context, q Queryer, table string) (bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select exists (
		select from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relname = $1
		  and c.relkind in ('r', 'p'))`, table).Scan(&exists); err != nil {
		return false, fmt.Errorf("read public table catalog: %w", err)
	}
	return exists, nil
}

// HasColumn reports whether a public table has the named column in q's snapshot.
func (s *Store) HasColumn(ctx context.Context, q Queryer, table, column string) (bool, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select `+columnExistsSQL(`$1`, `$2`), table, column).Scan(&exists); err != nil {
		return false, fmt.Errorf("read public column catalog: %w", err)
	}
	return exists, nil
}

// SendColumns reports, from one read of q's snapshot, whether the later release's columns of a
// post's sends are there: witness is message_deliveries.comment_target, and keyForm is
// comments.send_key_form.
func (s *Store) SendColumns(ctx context.Context, q Queryer) (witness, keyForm bool, err error) {
	if err := q.QueryRow(ctx, `select `+columnExistsSQL(`'message_deliveries'`, `'comment_target'`)+`, `+
		columnExistsSQL(`'comments'`, `'send_key_form'`)).Scan(&witness, &keyForm); err != nil {
		return false, false, fmt.Errorf("read the column catalog of a post's sends: %w", err)
	}
	return witness, keyForm, nil
}

func columnExistsSQL(table, column string) string {
	return `exists (
		select from pg_catalog.pg_attribute a
		join pg_catalog.pg_class c on c.oid = a.attrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relname = ` + table + `
		  and c.relkind in ('r', 'p') and a.attname = ` + column + `
		  and a.attnum > 0 and not a.attisdropped)`
}

// CommentSendKeyForm returns the stored form, or an empty string for a null or absent column.
// Once the column exists, a missing comment returns pgx.ErrNoRows.
func (s *Store) CommentSendKeyForm(ctx context.Context, q Queryer, commentID string) (string, error) {
	exists, err := s.HasColumn(ctx, q, "comments", "send_key_form")
	if err != nil || !exists {
		return "", err
	}
	var form string
	err = q.QueryRow(ctx, `select coalesce(send_key_form, '') from public.comments where id = $1`, commentID).Scan(&form)
	return form, err
}
