package onesource_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheUpkeepOfTheSearchIsWaitedForUntilTheOlderOneIsGone(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `delete from schema_migrations where version >= 20270101114500; drop table if exists embedding_issue_sources cascade; create table embedding_issue_sources (key text)`)
	upkept := func(within time.Duration) (bool, string) {
		t.Helper()
		var log bytes.Buffer
		whole, err := onesource.Upkept(t.Context(), onesource.NewLog(&log, time.Now), conn, within, time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		return whole, log.String()
	}
	const began = "2026-12-31T09:00:00Z"
	for _, c := range []struct {
		name, sql string
		within    time.Duration
		whole     bool
		says      string
	}{
		{"it has not begun, and nobody waits", `update search_upkeep_state set activated_at = null`, 0, false, `"has_begun":false,"the_older_one_still_stands":false`},
		{"it has not begun in time", `select`, 20 * time.Millisecond, false, `"has_begun":false,"the_older_one_still_stands":false`},
		{"it has begun, and this build leaves the older one", `update search_upkeep_state set activated_at = '` + began + `'`, 20 * time.Millisecond, true, `"has_begun":true,"the_older_one_still_stands":false`},
		{"a later build has not removed the older one in time", `insert into schema_migrations (version, name, checksum) values (20270101114500, '20270101114500_later.up.sql', 'a')`, 20 * time.Millisecond, false, `"has_begun":true,"the_older_one_still_stands":true`},
		{"the older one is gone", `drop table embedding_issue_sources`, 20 * time.Millisecond, true, `"since":"` + began + `"`},
		{"the build has none", `alter table search_upkeep_state rename to aside`, 20 * time.Millisecond, true, `"this_build_has_it":false`},
	} {
		mustExec(t, conn, c.sql)
		if whole, said := upkept(c.within); whole != c.whole || !strings.Contains(said[strings.LastIndex(strings.TrimSpace(said), "\n")+1:], c.says) {
			t.Errorf("%s: %v, %s; want %v and %s", c.name, whole, said, c.whole, c.says)
		}
	}
	mustExec(t, conn, `alter table aside rename to search_upkeep_state; update search_upkeep_state set activated_at = null`)
	later, err := pgx.ConnectConfig(t.Context(), conn.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = later.Close(t.Context()) })
	begun := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() {
		_, err := later.Exec(t.Context(), `update search_upkeep_state set activated_at = now()`)
		begun <- err
	})
	if whole, said := upkept(time.Minute); !whole || strings.Count(said, `"has_begun":false`) != 1 || strings.Count(said, `"has_begun":true`) != 1 {
		t.Errorf("it begins while the program waits: %v, %s", whole, said)
	}
	if err := <-begun; err != nil {
		t.Error(err)
	}
}

func TestHoursThatCountAreRefusedWhileTheFillOfTheVectorsCouldRun(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	for _, c := range []struct {
		name, sql string
		refused   bool
		says      string
	}{
		{"it is done", `update meaning_vectors_fill set done = true, paused = false`, false, `"done":true,"paused":false`},
		{"it is paused", `update meaning_vectors_fill set done = false, paused = true`, false, `"done":false,"paused":true`},
		{"it could run", `update meaning_vectors_fill set done = false, paused = false, backup_ref = 'a-backup'`, true, `"done":false,"paused":false`},
		{"this build has none", `alter table meaning_vectors_fill rename to aside`, false, ``},
	} {
		mustExec(t, conn, c.sql)
		for _, counts := range []bool{true, false} {
			var log bytes.Buffer
			err := onesource.Meanings(t.Context(), onesource.NewLog(&log, time.Now), conn, counts)
			if (err != nil) != (c.refused && counts) || !strings.Contains(log.String(), c.says) || (c.says == "") != (log.Len() == 0) {
				t.Errorf("%s, and the hours count: %v; it says %v and %s", c.name, counts, err, &log)
			}
		}
	}
}
