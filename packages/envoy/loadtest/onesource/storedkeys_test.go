package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

type keysControl struct {
	paused, stopped bool
	duty            float64
	bytes           int64
	open            string
}

func keysControlOf(t *testing.T, conn *pgx.Conn) (now keysControl) {
	t.Helper()
	if err := conn.QueryRow(t.Context(), `select paused, stopped_because is not null, duty, wal_bytes_per_second, (select coalesce(string_agg(table_name, ' ' order by table_name), '') from key_fills where done_at is null) from key_fill_control`).
		Scan(&now.paused, &now.stopped, &now.duty, &now.bytes, &now.open); err != nil {
		t.Fatal(err)
	}
	return now
}

const twoBuilds = `insert into server_processes (instance, commit, owner_lock_protocol) values ('00000000-0000-4000-8000-000000000001', 'older', 1), ('00000000-0000-4000-8000-000000000002', 'newer', 1)`

func neverAgain(context.Context) error {
	return errors.New("nobody may run the migrate step once more")
}

func TestTheWorkersFillTheStepsThatAMigrationOpensAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	conn, looks := connectedTo(t, database), connectedTo(t, database)
	quiet := slog.New(slog.DiscardHandler)
	if err := database.FillKeys(t.Context(), quiet); err != nil {
		t.Fatal(err)
	}
	usual := keysControlOf(t, conn)
	mustExec(t, conn, `
`+twoBuilds+`;
		insert into server_process_session_recording (instance, session_recording) select instance, 1 from server_processes;
		update key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('asks', 'comments', 'messages');
		update key_fill_control set paused = true, watched_until = now() - interval '1 day'`)
	ctx, stop := context.WithCancel(t.Context())
	type pace struct {
		duty  float64
		bytes int64
	}
	var paces []pace
	worked := make(chan struct{})
	go func() {
		defer close(worked)
		for ctx.Err() == nil {
			_ = database.FillKeysInBackground(ctx, quiet, clock.Real(), func(duty float64, bytes int64, _ time.Duration, _ int64) time.Duration {
				paces = append(paces, pace{duty, bytes})
				return 0
			})
			time.Sleep(20 * time.Millisecond)
		}
	}()
	left := make(chan keysControl, 1)
	time.AfterFunc(500*time.Millisecond, func() {
		left <- keysControlOf(t, looks)
		mustExec(t, looks, `delete from server_processes where commit = 'older'`)
	})
	var log bytes.Buffer
	filled, err := onesource.KeysFilled(t.Context(), onesource.NewLog(&log, time.Now), conn, []string{"messages", "graph_nodes"}, 20*time.Second, 20*time.Millisecond, neverAgain)
	stop()
	testwait.Receive(t, "the worker to stop", worked)
	if err != nil || !filled {
		t.Fatalf("the fill ends with %v, and something was filled: %v\n%s", err, filled, log.String())
	}
	if beside := testwait.Receive(t, "the look beside the older build", left); !beside.paused || beside.open != "asks comments messages" {
		t.Errorf("beside a server of the older build the fill stands at %+v; want it paused", beside)
	}
	if now := keysControlOf(t, conn); now.paused || now.open != "" || now.duty != usual.duty || now.bytes != usual.bytes {
		t.Errorf("afterwards the fill stands at %+v; want no open step and the pace of %+v", now, usual)
	}
	for _, one := range paces {
		if one.duty != 1 || one.bytes != 1<<30 {
			t.Errorf("a batch ran at the pace %+v", one)
		}
	}
	for _, want := range []string{
		`"what":"a step of the fill of the stored keys is open","step":"asks"`, `"what":"the fill of the stored keys goes on","it_was_paused":true`,
		`"what":"the program ends this step of the fill of the stored keys itself","step":"messages"`, `"what":"a step of the fill of the stored keys has ended","step":"asks"`, `"what":"a step of the fill of the stored keys has ended","step":"comments"`,
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %s:\n%s", want, log.String())
		}
	}
	if len(paces) == 0 || strings.Count(log.String(), "has ended") != 2 || strings.Count(log.String(), "itself") != 1 {
		t.Errorf("%d batches ran, and the log names other steps than the two:\n%s", len(paces), log.String())
	}
}

func TestTheFillOfTheStoredKeysEndsOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	const begun = `update key_fills set started_at = now(), done_at = now(); update key_fill_control set paused = true;`
	for name, c := range map[string]struct {
		before, again  string
		filled, paused bool
		asked, quiets  int
		fails          string
	}{
		"a copy without keys keeps its pause": {before: `update key_fills set started_at = null, done_at = null; update key_fill_control set paused = true`, paused: true, quiets: 1},
		"no step is open":                     {before: begun, paused: true, quiets: 1},
		"a pass of the migrate step ends the last one": {
			before: begun + `insert into key_fills (table_name) values ('moved_post_writers'), ('direct_posts') on conflict (table_name) do update set done_at = null`,
			again:  `update key_fills set done_at = now() where done_at is null`, filled: true, asked: 1, quiets: 2,
		},
		"the fill stopped itself": {
			before: begun + `update key_fills set done_at = null where table_name = 'asks'; update key_fill_control set stopped_because = 'a-planted-word'`, filled: true, paused: true, quiets: 1,
			fails: "the fill of the stored keys has stopped itself, and key_fill_control.stopped_because says why",
		},
		"the migrate step fails": {
			before: begun + `insert into key_fills (table_name) values ('moved_post_writers') on conflict (table_name) do update set done_at = null`, again: `select 1 / 0`, filled: true, asked: 1, quiets: 1,
			fails: "the migrate step once more, for the fill of the stored keys",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			conn := connectedTo(t, database)
			if err := database.NameKeyFillSteps(t.Context()); err != nil {
				t.Fatal(err)
			}
			mustExec(t, conn, c.before)
			var log bytes.Buffer
			asked, quiets := 0, 0
			err := onesource.QuietAfterTheFill(t.Context(), onesource.NewLog(&log, time.Now), conn, nil, func(ctx context.Context) error {
				asked++
				_, err := conn.Exec(ctx, c.again)
				return err
			}, func() error { quiets++; return nil })
			if (err != nil) != (c.fails != "") || err != nil && !strings.Contains(err.Error(), c.fails) || strings.Contains(log.String(), "planted") {
				t.Errorf("it ends with %v; want %q\n%s", err, c.fails, log.String())
			}
			now := keysControlOf(t, conn)
			if asked != c.asked || quiets != c.quiets || now.paused != c.paused || now.stopped != strings.Contains(c.before, "stopped_because") {
				t.Errorf("the migrate step ran %d times more, the indexes were waited for %d times, and the fill stands at %+v; want %d and %d, paused %v", asked, quiets, now, c.asked, c.quiets, c.paused)
			}
		})
	}
}

func TestAFillThatDoesNotMoveNamesItsOpenSteps(t *testing.T) {
	t.Parallel()
	for name, beside := range map[string]string{
		"nobody works on it":               ``,
		"a server of another build stands": twoBuilds,
	} {
		database := storetest.Open(t)
		conn := connectedTo(t, database)
		if err := database.NameKeyFillSteps(t.Context()); err != nil {
			t.Fatal(err)
		}
		mustExec(t, conn, `update key_fills set started_at = now(), done_at = case when table_name not in ('asks', 'comments') then now() end; update key_fill_control set paused = true;`+beside)
		var log bytes.Buffer
		if _, err := onesource.KeysFilled(t.Context(), onesource.NewLog(&log, time.Now), conn, nil, 200*time.Millisecond, 10*time.Millisecond, neverAgain); err == nil || err.Error() != "the fill of the stored keys does not move, and these steps are still open: asks comments" {
			t.Errorf("%s: it ends with %v", name, err)
		}
		if now := keysControlOf(t, conn); now.paused != (beside != "") {
			t.Errorf("%s: the fill stands at %+v", name, now)
		}
	}
}
