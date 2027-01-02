package onesource_test

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheRowsThatAreOldEnoughForAJobAreCounted(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	ctx := t.Context()
	owed := func(document int) {
		mustExec(t, conn, `insert into doc_compaction_owed (artifact_id) values (md5($1::text)::uuid)`, strconv.Itoa(document))
	}
	mustExec(t, conn, `set session_replication_role = replica`)
	mustExec(t, conn, `insert into doc_updates (artifact_id, version, update) select md5(d::text)::uuid, v, '' from generate_series(1, 3) d, generate_series(1, 2) v`)
	owed(1)
	owed(2)
	owed(4)
	mustExec(t, conn, `drop table embeddings_write_counts cascade; create table embeddings_write_counts (at timestamptz, class text);
		insert into embeddings_write_counts select date_trunc('hour', now() - interval '5 hours') + n * interval '1 minute', case when n < 3 then 'insert' else 'delete' end from generate_series(0, 3) n;
		insert into embeddings_write_counts select now(), 'insert' from generate_series(1, 5)`)
	since, err := onesource.Now(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	owed(3)
	mustExec(t, conn, `update doc_updates set content_changed = false where artifact_id = md5('2')::uuid and version = 1`)
	mustExec(t, conn, `insert into projects (key, name, next_number, default_assignee) values ('ONE', 'One', 2, 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank) values ('ONE-1', 'ONE', 1, 'One', 'in_progress', '{"kind":"user","id":"alice"}', 'a')`)
	mustExec(t, conn, `create table old_keys as select * from request_keys; drop table request_keys cascade; create table request_keys (created_at timestamptz, recovery jsonb);
		insert into request_keys values (now() - interval '25 hours', null), (now() - interval '25 hours', '{"admission_issue": "ONE-1"}'), (now() - interval '25 hours', '{"admission_issue": "ONE-2"}'), (now() - interval '23 hours', null)`)
	mustExec(t, conn, `insert into embeddings_write_counts select date_trunc('hour', now() - interval '6 hours'), 'insert' from generate_series(1, 2)`)
	var log bytes.Buffer
	all, err := onesource.DueWork(ctx, onesource.NewLog(&log, time.Now), conn, since)
	if err != nil {
		t.Fatal(err)
	}
	for job, want := range map[string]onesource.Due{
		"doc_compaction_owed":           {Due: 1, Rows: 4},
		"request_keys":                  {Due: 2, Rows: 4},
		"embeddings_write_counts, fold": {Due: 3, Rows: 11},
		"dpop_proofs":                   {Fed: true},
		"applied_deliveries":            {},
	} {
		want.Job = job
		if !slices.Contains(all, want) {
			t.Errorf("no job is %+v in %+v", want, all)
		}
	}
	if strings.Contains(log.String(), "does not have one of the jobs") {
		t.Errorf("this tree lacks a job: %s", log.String())
	}
	mustExec(t, conn, `drop table dpop_proofs cascade; alter table applied_deliveries rename column applied_at to gone`)
	fewer, err := onesource.DueWork(ctx, onesource.NewLog(&log, time.Now), conn, since)
	if err != nil || len(fewer) != len(all)-2 || strings.Count(log.String(), "does not have one of the jobs") != 2 {
		t.Errorf("without a table and a column: %v, %d jobs of %d, %s", err, len(fewer), len(all), log.String())
	}
}

func TestTheJobsReadTheDeliveryOfAnEventWhereItsBuildWritesIt(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `set session_replication_role = replica; drop view if exists event_delivery, event_delivery_outstanding, event_delivery_published;
		insert into projects (key, name, default_assignee) values ('ONE', 'one', 'alice');
		insert into events (id, project_key, seq, type, actor, payload, notify, created_at, published_at) overriding system value
			select n, 'ONE', n, 'project.updated', '{"kind": "user", "id": "alice"}', '{}', false, now() - interval '30 hours', case when n = 1 then now() end from generate_series(1, 3) n;
		insert into event_recipients_written (event_id) select n from generate_series(1, 3) n`)
	since, err := onesource.Now(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, sql string
		due       int64
	}{
		{"a build from before the view", `select`, 1},
		{"a build that writes the old column no more", `create view event_delivery as select id, created_at, case when id > 1 then now() end as published_at from events`, 2},
	} {
		mustExec(t, conn, c.sql)
		all, err := onesource.DueWork(t.Context(), onesource.NewLog(&bytes.Buffer{}, time.Now), conn, since)
		if want := (onesource.Due{Job: "event_recipients_written", Due: c.due, Rows: 3}); err != nil || !slices.Contains(all, want) {
			t.Errorf("%s: no job is %+v in %+v, %v", c.name, want, all, err)
		}
	}
}

func TestOldWorkOfTheServersInACountedHourIsNamed(t *testing.T) {
	t.Parallel()
	looks := func(job string, fed bool, dues ...int64) (all [][]onesource.Due) {
		for _, n := range dues {
			all = append(all, []onesource.Due{{Job: job, Due: n, Rows: 90, Fed: fed}})
		}
		return all
	}
	old := []string{"delivery_changes"}
	for name, c := range map[string]struct {
		due      [][]onesource.Due
		recounts map[string]float64
		old      map[string][]string
	}{
		"nothing is due":                   {nil, nil, nil},
		"the job does not run here":        {looks(old[0], false, 80, 80, 80, 80, 80, 81), nil, nil},
		"it ends in the hour before":       {looks(old[0], false, 80, 70, 0, 0, 0, 0), nil, nil},
		"the load feeds it":                {looks("dpop_proofs", true, 80, 80, 20, 10, 20, 0), nil, nil},
		"it goes on in the first hour":     {looks(old[0], false, 80, 70, 20, 10, 10, 10), nil, map[string][]string{"original-1": old}},
		"it goes on in each hour":          {looks(old[0], false, 80, 70, 20, 10, 9, 0), nil, map[string][]string{"original-1": old, "original-2": old, "original-3": old}},
		"it runs in an hour of ours":       {looks(old[0], false, 0, 0, 0, 0, 0, 0, 80, 80, 80, 80, 80, 79), nil, map[string][]string{"graph-3": old}},
		"the search is counted again":      {nil, map[string]float64{"original-2": 1, "graph-1": 2}, map[string][]string{"original-2": {"the count of the search upkeep"}, "graph-1": {"the count of the search upkeep"}}},
		"it is counted in the hour before": {nil, map[string]float64{"original-warm": 1, "graph-warm": 2}, nil},
	} {
		w := newWorld()
		w.due, w.recounts = c.due, c.recounts
		out := w.passes(t, usual())
		result := w.result()
		if w.exit != 0 || len(result.Old) != len(c.old) {
			t.Errorf("%s: the run ends with %d and names %q; want %q", name, w.exit, result.Old, c.old)
		}
		for hour, jobs := range c.old {
			build, place, _ := strings.Cut(hour, "-")
			line := `"what":"old work of the servers ran in a counted hour, which gives no value for the processors of the original build and counts for the head","hour":"` + hour + `","job":"` + jobs[0] + `"`
			if !slices.Equal(result.Old[hour], jobs) || !strings.Contains(out, line) || !strings.Contains(out, `"build":"`+build+`","place":`+place+`,`) {
				t.Errorf("%s: the hour %s has the old work %q; want %q, in the log too", name, hour, result.Old[hour], jobs)
			}
		}
		if marked := strings.Count(out, `"old_work":true`); marked != len(c.old) {
			t.Errorf("%s: %d hours are marked for the judging of the processors; want %d", name, marked, len(c.old))
		}
		if want := append(slices.Repeat([]string{"77"}, 6), slices.Repeat([]string{"78"}, 6)...); !slices.Equal(w.since, want) {
			t.Errorf("%s: it looks since %q; want the transaction before the first server of each clone, six times", name, w.since)
		}
	}
}

func TestTheResultHoldsEachLookAtTheJobs(t *testing.T) {
	t.Parallel()
	w := newWorld()
	for n := range int64(12) {
		w.due = append(w.due, []onesource.Due{{Job: "delivery_changes", Due: 80 + n, Rows: 90}})
	}
	out := w.passes(t, usual())
	for build, from := range map[onesource.Build]int64{onesource.Original: 80, onesource.Graph: 86} {
		name := string(build)
		jobs := w.result().Jobs[build]
		for when, want := range map[string]int64{"before the servers": from, name + "-1": from + 2, name + "-2": from + 3, name + "-3": from + 4, "after the hours of ": from + 5} {
			if len(jobs[when]) != 1 || jobs[when][0].Due != want {
				t.Errorf("%s, %s: %+v; want %d due", build, when, jobs[when], want)
			}
		}
		if len(jobs) != 5 {
			t.Errorf("the result holds %d looks for %s; want 5", len(jobs), build)
		}
	}
	if !strings.Contains(out, `"when":"before the servers","job":"delivery_changes","due":80,"rows":90`) {
		t.Errorf("the log does not say what was due before the first server:\n%s", out)
	}
}

func TestACountOfTheSearchUpkeepIsSeenInTheHourThatItRunsIn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	conn := connectedTo(t, database)
	if err := onesource.Named(t.Context(), conn); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, conn, `create extension if not exists pg_stat_statements`)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	working := make(chan struct{})
	go func() {
		defer close(working)
		upkeep.Run(ctx, upkeep.Config{Leases: storetest.RawLeases(t, database.Pool)})
	}()
	testwait.Eventually(t, "the search upkeep to begin", func() (on bool) {
		if err := conn.QueryRow(t.Context(), `select activated_at is not null from search_upkeep_state where id`).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	})
	serving, done := make(chan struct{}), make(chan struct{})
	close(serving)
	clock := clocktest.New(time.Now())
	go func() {
		defer close(done)
		embedqueue.RunUpkeepRecount(ctx, embedqueue.CountsDeps{Store: database, Serving: serving, Clock: clock})
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the counting to stop", done)
		testwait.Receive(t, "the upkeep to stop", working)
	}()
	clock.AwaitArmed(t, "the wait before the first count", 1)
	recounts := func() float64 {
		every, err := onesource.EveryStatement(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
		times, err := onesource.Recounts(t.Context(), conn, every)
		if err != nil {
			t.Fatal(err)
		}
		return times
	}
	if times := recounts(); times != 0 {
		t.Errorf("before the count the program sees %v", times)
	}
	clock.Advance(24 * time.Hour)
	testwait.Eventually(t, "the program to see one count", func() bool { return recounts() == 1 })
}
