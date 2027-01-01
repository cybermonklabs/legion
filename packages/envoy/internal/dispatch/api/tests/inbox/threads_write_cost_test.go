//go:build testhooks

package inbox_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMeasureAReplyInAThreadOfAHundredPeople(t *testing.T) {
	rig := newSeenRig(t)
	issue := rig.issue(t, countsPublicProject)
	path := "/api/v1/issues/" + issue + "/comments"
	comment := func(body map[string]any) string {
		written := apitest.DispatchRequest(t, rig.handler, http.MethodPost, path, body, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("comment: %d %s", written.Code, written.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, written).ID
	}
	root := comment(map[string]any{"body": "Is the lamp lit?"})
	measureSeed(t, rig.database,
		`insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, subject_project)
			select 'p' || p || '@example.com', '`+root+`', 'comment', '`+countsPublicProject+`', '`+issue+`', now(), '`+countsPublicProject+`' from generate_series(1, 100) p`,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, subject_project)
			select 'p' || p || '@example.com', md5('other ' || n)::uuid, 'ask', '`+countsPublicProject+`', now(), '`+countsPublicProject+`' from generate_series(1, 100) p, generate_series(1, 2000) n`)
	const create = `create index if not exists user_threads_login_thread_project on public.user_threads (login, thread_id) include (project_key)`
	const drop = `drop index public.user_threads_login_thread_project`
	took, wal := map[bool][]time.Duration{}, map[bool][]float64{}
	var built int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from pg_indexes where indexname = 'user_threads_login_thread_project'`).Scan(&built); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURE|the migrated store holds the index %d times", built)
	for round := range 12 {
		with := round%2 == 0
		statement := drop
		if with {
			statement = create
		}
		for _, step := range []string{statement, `vacuum analyze user_threads`, `checkpoint`} {
			if err := testdb.ExecSetupMaintenance(t.Context(), rig.database.Pool, step); err != nil {
				t.Fatal(err)
			}
		}
		for n := range 50 {
			var from, size float64
			if err := rig.database.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn() - '0/0'`).Scan(&from); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			comment(map[string]any{"body": fmt.Sprintf("It burns, %d %d.", round, n), "reply_to": root})
			spent := time.Since(started)
			if err := rig.database.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn() - '0/0'`).Scan(&size); err != nil {
				t.Fatal(err)
			}
			if n >= 5 {
				took[with], wal[with] = append(took[with], spent), append(wal[with], size-from)
			}
		}
	}
	var told int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from user_threads where thread_id = $1 and replied_at is not null`, root).Scan(&told); err != nil {
		t.Fatal(err)
	}
	for _, with := range []bool{false, true} {
		slices.Sort(took[with])
		slices.Sort(wal[with])
		half := len(took[with]) / 2
		t.Logf("MEASURE|a reply in a thread of %d people|index %t|%d replies|median %.2f ms|p90 %.2f ms|best %.2f ms|WAL median %.0f bytes", told, with, len(took[with]),
			took[with][half].Seconds()*1000, took[with][len(took[with])*9/10].Seconds()*1000, took[with][0].Seconds()*1000, wal[with][half])
	}
}
