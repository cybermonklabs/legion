//go:build testhooks

package store

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (p *tableCopyProbe) newRealJob() *TableCopyJob {
	return p.database.NewTableCopyJob("probe", p.probeCopy, slog.New(slog.NewTextHandler(p.logged, nil)), clock.Real(), time.Millisecond)
}

func (p *tableCopyProbe) end(wantOpen int, calls ...string) {
	p.t.Helper()
	p.calls = nil
	open, err := p.newRealJob().End(testwait.Context(p.t))
	if err != nil || open != wantOpen || !reflect.DeepEqual(p.calls, calls) {
		p.t.Fatalf("the end of the copy called %q and leaves %d texts open (%v), want %q and %d\n%s", p.calls, open, err, calls, wantOpen, p.logged)
	}
}

func (p *tableCopyProbe) open(id, why string) {
	p.t.Helper()
	p.exec(`insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', $1, $2, '')`, id, why)
}

func TestMigrateEndsATableCopyThatNeverBegan(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	probe.fill = func(ctx context.Context, tx pgx.Tx, place string) (string, int, bool, error) {
		if place == "" {
			_, err := tx.Exec(ctx, `insert into table_copy_open (copy, kind, id, why, detail) values ('probe', 'comment', 'c1', 'to_build', 'large')`)
			return `1`, 1, false, err
		}
		return `2`, 1, true, nil
	}
	parts := 0
	probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
		if parts++; parts < 3 {
			return true, nil
		}
		return false, CloseTableCopyOpen(ctx, tx, "probe", item)
	}
	probe.end(0, "fill ", "fill 1", "again c1", "again c1", "again c1")
	probe.row(`copied_at is not null, compare_started_at is null`, "t t")
	probe.end(0)
}

func TestMigrateLeavesTheTextsOpenThatNoTryMends(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	probe.exec(`update table_copies set copied_at = now()`)
	for id, why := range map[string]string{"c1": "failed", "c2": "to_build", "c3": "to_build", "c4": "differs"} {
		probe.open(id, why)
	}
	probe.again = func(ctx context.Context, tx pgx.Tx, item OpenTableCopyItem) (bool, error) {
		switch item.ID {
		case "c1":
			_, err := tx.Exec(ctx, `select 'the secret words of a person'::int`)
			return false, err
		case "c2":
			return false, nil
		}
		return false, CloseTableCopyOpen(ctx, tx, "probe", item)
	}
	probe.end(2, "again c1", "again c2", "again c3", "again c1", "again c2")
	if logged := probe.logged.String(); !strings.Contains(logged, "22P02") || strings.Contains(logged, "secret") {
		t.Errorf("the log has to name the code of the error and no word of a text:\n%s", logged)
	}
}

func TestMigrateTriesAStepOfATableCopyAgainAndThenGivesUp(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	failures := tableCopyEndTries - 1
	probe.fill = func(ctx context.Context, tx pgx.Tx, _ string) (string, int, bool, error) {
		if failures--; failures >= 0 {
			_, err := tx.Exec(ctx, `select 1 / 0`)
			return "", 0, false, err
		}
		return `1`, 1, true, nil
	}
	probe.end(0, strings.Split(strings.Repeat("fill |", tableCopyEndTries-1)+"fill ", "|")...)

	probe.exec(`update table_copies set copied_at = null, place = '{}'`)
	failures = tableCopyEndTries
	if _, err := probe.newRealJob().End(testwait.Context(t)); !ReadSQLState(err).Is("22012") {
		t.Errorf("the end of a copy whose step fails %d times answers %v, want its error", tableCopyEndTries, err)
	}
}

func TestMigrateEndsNothingWhereNoCopyIsLeft(t *testing.T) {
	t.Parallel()
	probe := newTableCopyProbe(t)
	probe.exec(`delete from table_copies where copy = 'probe'`)
	probe.end(0)
}

func TestMigrateWaitsForTheStepThatAServerTakes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	probe := newTableCopyProbe(t)
	held, err := probe.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Rollback(ctx)
	if _, err := HoldTableCopy(ctx, held, "probe"); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := probe.newRealJob().End(ctx)
		ended <- err
	}()
	if err, done := testwait.Within(ended, 100*time.Millisecond); done {
		t.Fatalf("the end of the copy did not wait for the step of the server: %v", err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	probe.row(`copied_at is not null`, "t")
}
