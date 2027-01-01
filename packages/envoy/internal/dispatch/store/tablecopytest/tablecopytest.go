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
	create table marked_by_statement (writer xid8, copy text, kind text, id text, primary key (writer, copy, kind, id));
	create function record_mark() returns trigger language plpgsql security definer as $$
	declare stack text;
	begin
		get diagnostics stack = pg_context;
		if array_length(string_to_array(stack, 'PL/pgSQL function'), 1) = 2 then
			insert into public.marked_by_statement values (pg_current_xact_id(), new.copy, new.kind, new.id) on conflict do nothing;
		end if;
		return null;
	end $$;
	create trigger record_mark after insert or update on table_copy_open
		for each row when (new.why <> 'failed') execute function record_mark();`

// Of makes the Steps of the copy name, once for each database. newJob makes a job as a process does that
// starts.
func Of(t testing.TB, database Database, name string, newJob func() Job) *Steps {
	t.Helper()
	if _, err := database.Exec(t.Context(), recordMarks); err != nil {
		t.Fatalf("record who marks a text of %s: %v", name, err)
	}
	return &Steps{database: database, name: name, newJob: newJob}
}

// Take takes one step and then checks two rules, and its error says which one is broken:
//
//   - While the job knows of a text that it has still to mark, nobody reads that the copy is equal. That
//     is a copied_at, a compared_at that is not before it, and no row in table_copy_open.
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
	var place, unmarked, together string
	err := s.database.QueryRow(ctx, `
		select place::text,
			case when compared_at >= copied_at and not exists (select from table_copy_open o where o.copy = c.copy)
				then concat_ws(' ', place ->> 'differs', place #>> '{fill,left}') else '' end,
			coalesce((select string_agg(m.texts, '; ') from (
				select string_agg(kind || ' ' || id, ', ' order by kind, id) as texts from marked_by_statement
				where copy = c.copy group by writer having count(*) > 1) m), '')
		from table_copies c where copy = $1`, s.name).Scan(&place, &unmarked, &together)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the copy %s behind a step: %w", s.name, err)
	case unmarked != "":
		return fmt.Errorf("behind a step the copy %s reads as equal, and its place still holds %s", s.name, unmarked)
	case together != "":
		return fmt.Errorf("one transaction of the copy %s marked more than one text: %s", s.name, together)
	}
	if place != s.place {
		s.job, s.place = nil, place
	}
	return nil
}
