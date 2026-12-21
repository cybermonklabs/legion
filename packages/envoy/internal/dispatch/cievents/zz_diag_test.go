package cievents

import (
	"testing"
	"time"
)

func TestZZDiagGiveUp(t *testing.T) {
	w := newWorld(t)
	sha := headSHA(31)
	w.exec(`insert into projects (key, name, default_assignee) values ('GVUP', 'GVUP', 'alice') on conflict do nothing`)
	w.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('GVUP-1', 'GVUP', 1, 'GVUP-1', 'todo', '{"kind":"system","id":"test"}', 'GVUP-1')`)
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 31, $2, 'open', 'GVUP-1')`, testRepo, sha)
	w.openRun(31, 531, sha, otherApp, mins(0))
	for _, at := range []int{12, 24, 48, 96, 192, 384, 744, 1104} {
		w.readRun(31, mins(at), 200)
	}
	rows, err := w.pool.Query(t.Context(), `select kind, repo, head_sha, object_id, need, origin, read_at, gave_up_at from ci_repair_needs where head_sha = $1`, sha)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind, repo, h string
		var id int64
		var need int32
		var origin time.Time
		var readAt, gaveUp *time.Time
		if err := rows.Scan(&kind, &repo, &h, &id, &need, &origin, &readAt, &gaveUp); err != nil {
			t.Fatal(err)
		}
		t.Logf("need row: %s %s %d need %d origin %s read_at %v gave_up_at %v (mins(1500)=%s)", kind, repo, id, need, origin, readAt, gaveUp, mins(1500))
	}
	rows.Close()
	var n int
	if err := w.pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = 'GVUP-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	t.Logf("owed before: %d", n)
	if err := oweHead(t.Context(), w.pool, testRepo, sha); err != nil {
		t.Fatal(err)
	}
	if err := w.pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = 'GVUP-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	t.Logf("owed after oweHead: %d", n)
	step := w.step()
	for _, m := range []int{60, 1500} {
		if err := step.noteGaveUp(t.Context(), mins(m)); err != nil {
			t.Fatal(err)
		}
		_ = w.pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = 'GVUP-1'`).Scan(&n)
		t.Logf("owed after noteGaveUp(%d): %d, gauge %+v", m, n, step.gaveUp)
	}
	t.Fail()
}
