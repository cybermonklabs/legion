package onesource_test

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheOpenStepsOfTheStoredKeysCountAsEndedOnlyWhereTheRowsHaveKeys(t *testing.T) {
	t.Parallel()
	const begun = `update key_fills set started_at = now(), done_at = now();`
	for name, c := range map[string]struct {
		before string
		ended  []string
		paused bool
	}{
		"a migration opens steps and pauses them": {
			before: begun + `update key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('asks', 'comments'); insert into key_fills (table_name) values ('a_new_step'); update key_fill_control set paused = true`,
			ended:  []string{"a_new_step", "asks", "comments"},
		},
		"a server opens a step, and the fill stops itself": {
			before: begun + `insert into key_fills (table_name) values ('a_new_step'); update key_fill_control set paused = true, stopped_because = 'a-planted-word'`,
			ended:  []string{"a_new_step"},
		},
		"no step is open": {before: begun + `update key_fill_control set paused = true`, paused: true},
		"a copy without keys": {
			before: `update key_fills set started_at = null, done_at = null; update key_fill_control set paused = true`, paused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			conn := connectedTo(t, database)
			if err := database.NameKeyFillSteps(t.Context()); err != nil {
				t.Fatal(err)
			}
			mustExec(t, conn, `set session_replication_role = replica;
				insert into projects (key, name, default_assignee) values ('ONE', 'one', 'alice');
				insert into issues (key, project_key, number, title, rank, created_by) values ('ONE-1', 'ONE', 1, 'One', 'a', '{"kind": "user", "id": "alice"}');
				insert into comments (issue_key, author, body) values ('ONE-1', '{"kind": "user", "id": "alice"}', 'one');
				reset session_replication_role`)
			mustExec(t, conn, c.before)
			var log bytes.Buffer
			for _, want := range [][]string{c.ended, nil} {
				ended, err := onesource.KeysEnded(t.Context(), onesource.NewLog(&log, time.Now), conn)
				if err != nil || !slices.Equal(ended, want) {
					t.Errorf("the program ends %q, %v; want %q", ended, err, want)
				}
			}
			if strings.Contains(log.String(), "planted") || strings.Count(log.String(), `"step":"`) != len(c.ended) {
				t.Errorf("the log says\n%s", log.String())
			}
			var paused bool
			if err := conn.QueryRow(t.Context(), `select paused from key_fill_control`).Scan(&paused); err != nil || paused != c.paused {
				t.Errorf("the fill is paused: %v, %v; want %v", paused, err, c.paused)
			}
			if c.paused {
				return
			}
			var unbegun int
			if err := conn.QueryRow(t.Context(), `select count(*) from key_fills where started_at is null`).Scan(&unbegun); err != nil || unbegun != 0 {
				t.Errorf("%d steps have ended and never began, %v", unbegun, err)
			}
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("the server takes the keys for whole: %v, %v", done, err)
			}
			works := func() (key *string) {
				if err := database.FillKeysInBackground(t.Context(), slog.New(slog.DiscardHandler), clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
					t.Fatal(err)
				}
				if err := conn.QueryRow(t.Context(), `select project_key from comments`).Scan(&key); err != nil {
					t.Fatal(err)
				}
				return key
			}
			if key := works(); key != nil {
				t.Errorf("the worker fills a step that the program has ended: %s", *key)
			}
			mustExec(t, conn, `update key_fills set next_block = 0, stale = 0, done_at = null where table_name = 'comments'`)
			if key := works(); key == nil || *key != "ONE" {
				t.Error("the worker fills no open step either, so this test shows nothing")
			}
		})
	}
}
