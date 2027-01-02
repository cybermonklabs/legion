// Package tablecopytest takes the steps of a store.TableCopyJob in a test and checks the rules of the
// job after each of them, since a process can stop behind every step.
package tablecopytest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Database is the database that holds table_copies, such as a store.Pool.
type Database interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Job is a store.TableCopyJob.
type Job interface {
	Step(ctx context.Context) (more bool, err error)
}

// Steps takes the steps of one copy.
type Steps struct {
	database Database
	name     string
	newJob   func() Job
	job      Job
	place    string
}

const recordMarks = `
	create table if not exists marked_by_statement (writer xid8, copy text, kind text, id text, primary key (writer, copy, kind, id));
	create or replace function record_mark() returns trigger language plpgsql security definer set search_path = pg_catalog, pg_temp as $$
	declare stack text;
	begin
		get diagnostics stack = pg_context;
		if array_length(string_to_array(stack, 'PL/pgSQL function'), 1) = 2 then
			insert into public.marked_by_statement values (pg_current_xact_id(), new.copy, new.kind, new.id) on conflict do nothing;
		end if;
		return null;
	end $$;
	create or replace trigger record_mark after insert or update on table_copy_open
		for each row when (new.why <> 'failed') execute function record_mark();`

// Of makes the Steps of the copy name. One database can have the Steps of several copies. newJob makes a
// job as a process does that starts.
func Of(t testing.TB, database Database, name string, newJob func() Job) *Steps {
	t.Helper()
	if _, err := database.Exec(t.Context(), recordMarks); err != nil {
		t.Fatalf("record who marks a text of %s: %v", name, err)
	}
	return &Steps{database: database, name: name, newJob: newJob}
}

// Take takes one step and then checks two rules, and its error says which one is broken:
//
//   - While the place of the copy says that the running comparison cannot end equal, compared_at is empty.
//     A mark in table_copy_open is not enough, since the next save of its text can take it away.
//   - A transaction marks one text, apart from the texts that the function of the triggers marks. That
//     function runs under the locks of a save, and the job's own statement need not.
//
// Each step that saved the place of the copy is the last one of its job, and the next one takes a new job
// as after a restart. A job that only tried an open text again goes on, since it alone knows which texts
// it tried.
func (s *Steps) Take(ctx context.Context) (more bool, err error) {
	if s.job == nil {
		s.job = s.newJob()
	}
	more, err = s.job.Step(ctx)
	return more, errors.Join(err, s.check(ctx))
}

// Run begins with a new job and takes steps until none is due.
func (s *Steps) Run(ctx context.Context) error {
	s.job = nil
	for {
		if more, err := s.Take(ctx); err != nil || !more {
			return err
		}
	}
}

func (s *Steps) check(ctx context.Context) error {
	var place, together string
	var early bool
	err := s.database.QueryRow(ctx, `
		select place::text,
			compared_at is not null and coalesce((place ->> 'unequal')::boolean, false),
			coalesce((select string_agg(m.texts, '; ') from (
				select string_agg(kind || ' ' || id, ', ' order by kind, id) as texts from marked_by_statement
				where copy = c.copy group by writer having count(*) > 1) m), '')
		from table_copies c where copy = $1`, s.name).Scan(&place, &early, &together)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the copy %s behind a step: %w", s.name, err)
	case early:
		return fmt.Errorf("behind a step the copy %s keeps compared_at, and its place says that it is not equal: %s", s.name, place)
	case together != "":
		return fmt.Errorf("one transaction of the copy %s marked more than one text: %s", s.name, together)
	}
	if place != s.place {
		s.job, s.place = nil, place
	}
	return nil
}
