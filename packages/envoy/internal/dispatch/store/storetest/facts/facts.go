// Package facts lets a test write a row of the command bar by hand. The database refuses such a row
// where the graph does not hold its facts, so the helpers here write the facts of the rows in the
// same transaction. The package imports nothing of Dispatch, so that the tests of the packages store
// and graphstore can use it.
package facts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database is a pool, or a transaction, in which the helpers write in one step.
type Database interface {
	Begin(context.Context) (pgx.Tx, error)
}

// Exec runs a statement that adds or changes rows of the command bar, and makes the graph say what
// the rows say then. It fails the test where the statement changes no row.
func Exec(t testing.TB, database Database, statement string, args ...any) {
	t.Helper()
	write(t, database, func(tx pgx.Tx) error {
		changed, err := tx.Exec(t.Context(), statement, args...)
		if err == nil && changed.RowsAffected() == 0 {
			return errors.New("the statement changed no row")
		}
		return err
	})
}

// Row does what Exec does, and scans the row that the statement returns into into.
func Row(t testing.TB, database Database, into any, statement string, args ...any) {
	t.Helper()
	write(t, database, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), statement, args...).Scan(into)
	})
}

func write(t testing.TB, database Database, change func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database, func(tx pgx.Tx) error {
		if err := change(tx); err != nil {
			return err
		}
		return Follow(t.Context(), tx)
	}); err != nil {
		t.Fatalf("write a row by hand with its facts: %v", err)
	}
}

// Execer is a pool, a connection or a transaction.
type Execer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// Follow makes the graph say what the rows of the command bar say. A caller that writes the rows
// itself runs it in the same transaction.
func Follow(ctx context.Context, database Execer) error {
	_, err := database.Exec(ctx, followTheRows)
	return err
}

// RowWithoutFacts stores a row that the guard refuses, one that has no node or that differs from it,
// and scans what the statement returns into into. The guard is off for that statement alone.
func RowWithoutFacts(t testing.TB, database Database, into any, statement string, args ...any) {
	t.Helper()
	guard := func(tx pgx.Tx, state string) error {
		for _, table := range []string{"going_requests", "going_runs"} {
			if _, err := tx.Exec(t.Context(), `alter table `+table+` `+state+` trigger item_guard_insert, `+state+` trigger item_guard_update`); err != nil {
				return err
			}
		}
		return nil
	}
	if err := pgx.BeginFunc(t.Context(), database, func(tx pgx.Tx) error {
		if err := guard(tx, "disable"); err != nil {
			return err
		}
		if err := tx.QueryRow(t.Context(), statement, args...).Scan(into); err != nil {
			return err
		}
		return guard(tx, "enable")
	}); err != nil {
		t.Fatalf("store a row that the guard refuses: %v", err)
	}
}

// Request is a request of the command bar. The graph alone holds its words and its times.
type Request struct {
	// Author is a JSON text.
	Author, Project, Words string
	CreatedAt, EndsAt      time.Time
}

// AddRequest stores a request as the server does and returns its id.
func AddRequest(t testing.TB, database Database, request Request) string {
	t.Helper()
	var id string
	if err := pgx.BeginFunc(t.Context(), database, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('interaction', gen_random_uuid()::text, 'interaction', 'author', 'live',
				jsonb_build_object('source', 'going_requests', 'words', $1::text, 'ends_at', `+storedTime("$2")+`), $3, $4::text::jsonb, 0, nullif($5, ''))
			returning id`, request.Words, request.EndsAt, request.CreatedAt, request.Author, request.Project).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into going_requests (id) values ($1::text::uuid)`, id)
		return err
	}); err != nil {
		t.Fatalf("store a request of the command bar: %v", err)
	}
	return id
}

// EndRequest sets the time at which a request ends.
func EndRequest(t testing.TB, database Execer, id string, at time.Time) {
	t.Helper()
	changeRequest(t, database, `attributes = attributes || jsonb_build_object('ends_at', `+storedTime("$2")+`)`, id, at)
}

// BeginRequest sets the time at which a request was made.
func BeginRequest(t testing.TB, database Execer, id string, at time.Time) {
	t.Helper()
	changeRequest(t, database, `made_at = $2`, id, at)
}

func changeRequest(t testing.TB, database Execer, change, id string, at time.Time) {
	t.Helper()
	changed, err := database.Exec(t.Context(), `update graph_nodes set `+change+` where kind = 'interaction' and id = $1`, id, at)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change the request %s: %d rows, %v", id, changed.RowsAffected(), err)
	}
}

func storedTime(value string) string {
	return `to_char(` + value + `::timestamptz at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`
}

// AddPart stores a part of a request's answer. Its data is a JSON text.
func AddPart(t testing.TB, database Execer, requestID string, sequence int, name, data string) {
	t.Helper()
	if _, err := database.Exec(t.Context(), `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('interaction', $1, 'frame', 'value', jsonb_build_object('sequence', $2::int, 'name', $3::text, 'data', $4::text::jsonb)::text,
			now(), '{"kind":"system","id":"going"}', 0)`, requestID, sequence, name, data); err != nil {
		t.Fatalf("store a part of a request's answer: %v", err)
	}
}

const followTheRows = `
create temporary view command_bar_rows as
select r.id::text as id, r.author as made_by, coalesce(node.made_at, now()) as made_at, nullif(r.project, '') as project_key,
  '{"source":"going_requests"}'::jsonb as attributes
from going_requests r left join graph_nodes node on node.kind = 'interaction' and node.id = r.id::text
union all
select r.id::text, jsonb_build_object('kind', 'user', 'id', r.author_login), r.created_at, nullif(r.context ->> 'project', ''),
  jsonb_build_object('source', 'going_runs', 'conversation', coalesce(r.conversation_id, r.id)::text)
from going_runs r where r.author_login is not null;

insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
select 'interaction', r.id, 'interaction', 'author', 'live', r.attributes, r.made_at, r.made_by, 0, r.project_key
from command_bar_rows r
where not exists (select from graph_nodes node where node.kind = 'interaction' and node.id = r.id);

update graph_nodes node
set made_by = r.made_by, made_at = r.made_at, project_key = r.project_key, attributes = node.attributes || r.attributes
from command_bar_rows r
where node.kind = 'interaction' and node.id = r.id
  and (case when r.attributes ->> 'source' = 'going_runs' then node.made_by - 'proven' else node.made_by end,
      node.made_at, node.project_key, node.attributes ->> 'conversation')
    is distinct from (r.made_by, r.made_at, r.project_key, (node.attributes || r.attributes) ->> 'conversation');

insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
select 'interaction', r.id, 'conversation', 'value', r.attributes ->> 'conversation', r.made_at, r.made_by, 0
from command_bar_rows r
where r.attributes ->> 'conversation' is distinct from (
  select fact.to_id from graph_tuples fact
  where fact.from_kind = 'interaction' and fact.from_id = r.id and fact.kind = 'conversation' and fact.to_kind = 'value'
  order by fact.seq desc limit 1);

drop view command_bar_rows`
