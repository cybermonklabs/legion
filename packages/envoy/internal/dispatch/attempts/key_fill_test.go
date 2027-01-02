//go:build testhooks

package attempts_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// keyFillColumns are the columns of an attempt that the key fill may write without its lock: its access keys, the
// projects that they copy from the writer of its error, and that writer. No write of this package decides one of them.
var keyFillColumns = slices.Concat(store.RowSecurityClasses.KeyColumns("comment_deliveries"), []string{"copied_project_keys", "error_author"})

// refillsTheKeys takes its keys from each attempt, as a server from before the keys left them, and runs the key fill.
func (r rig) refillsTheKeys() {
	r.Helper()
	r.in(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comment_deliveries set project_key = null, target_project_keys = null`)
		return err
	})
	if err := r.db.FillKeys(r.Context(), slog.New(slog.DiscardHandler)); err != nil {
		r.Fatalf("fill the keys: %v", err)
	}
}

// oldRows are the rows of the two old tables, each with the transaction that wrote it, so a write of the same values shows.
func (r rig) oldRows() (rows string) {
	r.Helper()
	if err := r.db.Pool.QueryRow(r.Context(), `select string_agg(written || ' ' || held, E'\n' order by held) from (
			select xmin::text as written, to_jsonb(i)::text as held from delivery_intents i
			union all
			select xmin::text, to_jsonb(k)::text from kept_delivery_expiries k
			union all
			select xmin::text, to_jsonb(f)::text from kept_delivery_forwards f
		) old`).Scan(&rows); err != nil {
		r.Fatal(err)
	}
	return rows
}

func TestTheKeyFillWritesOnlyTheKeysOfAnAttempt(t *testing.T) {
	r := newRig(t)
	attempt := r.queued(r.post("SENDS-1"), reviewer)
	var others string
	if err := r.db.Pool.QueryRow(t.Context(), `select string_agg(quote_ident(attname), ', ') from pg_attribute
		where attrelid = 'comment_deliveries'::regclass and attnum > 0 and not attisdropped and attname <> all($1)`, keyFillColumns).Scan(&others); err != nil {
		t.Fatal(err)
	}
	const refusal = "a write of more than the keys of an attempt"
	r.exec(`create function refuse_more_than_keys() returns trigger language plpgsql as $$ begin raise exception '` + refusal + `'; end $$`)
	r.exec(`create trigger refuse_more_than_keys before insert or delete or update of ` + others + ` on comment_deliveries
		for each statement execute function refuse_more_than_keys()`)
	if _, err := r.db.Pool.Exec(t.Context(), `update comment_deliveries set send_tries = send_tries`); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("control: a write of a column of the sending answers %v, want its refusal", err)
	}

	written := r.row(attempt)
	r.refillsTheKeys()
	r.wants("the key fill", written, r.row(attempt))
}

func TestTheKeysOfAnAttemptWriteNoOldTable(t *testing.T) {
	r := newRig(t)
	post := r.post("SENDS-1")
	attempt := r.queued(post, reviewer)
	r.exec(`update comment_deliveries set state = 'queued', envelope_id = 'envelope-1' where comment_id = $1`, post)
	kept := attempts.KeptCopy{PostID: post, Role: "reviewer", EnvelopeID: "envelope-1"}
	r.keptEnds(kept, attempts.CopyEnd{})
	r.keptReaches(kept, "s-1")

	old, written := r.oldRows(), r.row(attempt)
	if rows := strings.Count(old, "\n") + 1; rows != 3 {
		t.Fatalf("the old tables hold %d rows, want one in each:\n%s", rows, old)
	}
	r.refillsTheKeys()
	r.wants("the key fill", written, r.row(attempt))
	if got := r.oldRows(); got != old {
		t.Errorf("the key fill of an attempt wrote an old table:\n%s\nwant\n%s", got, old)
	}

	for _, control := range []struct {
		name  string
		write func()
	}{
		{"a try", func() { r.exec(`update comment_deliveries set send_tries = send_tries + 1`) }},
		{"the end of a kept copy", func() { r.keptEnds(kept, attempts.CopyEnd{ForwardUnconfirmed: true}) }},
	} {
		before := strings.Split(r.oldRows(), "\n")
		control.write()
		after := strings.Split(r.oldRows(), "\n")
		if same := slices.DeleteFunc(after, func(row string) bool { return !slices.Contains(before, row) }); len(same) != 2 {
			t.Errorf("control: after %s %d of the three old rows are as before, want two:\n%s", control.name, len(same), strings.Join(before, "\n"))
		}
	}
}
