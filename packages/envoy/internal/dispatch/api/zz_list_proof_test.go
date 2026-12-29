package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type zzListRoute struct {
	name, target string
	turns        int
}

// The four documents: one on an issue holds eight ask blocks, seven its own; the second document of
// that issue holds the blocks of all eight, each of them a copy but one; a project's document holds
// three asks of its own; and a second one of that project copies the three.
const zzTextDocuments = `do $$
declare
  early timestamptz := (select created_at from public.events order by id offset (select count(*) / 5 from public.events) limit 1);
  document uuid; other uuid; alone uuid; copied uuid; issue text; home text; one record; block text; body text := 'A specification with questions.'; body2 text := 'Notes with questions.';
begin
  select a.id, a.issue_key into document, issue from public.artifacts a
    where a.kind = 'doc' and a.created_at < early
      and exists (select from public.artifacts b where b.issue_key = a.issue_key and b.kind = 'doc' and b.id <> a.id and b.created_at < early)
      and (select count(*) from public.asks k where k.issue_key = a.issue_key and k.created_at < early) >= 3
    order by (select count(*) from public.asks k where k.issue_key = a.issue_key) desc, a.id limit 1;
  select b.id into other from public.artifacts b where b.issue_key = issue and b.kind = 'doc' and b.id <> document and b.created_at < early order by b.id limit 1;
  for one in select id, row_number() over (order by created_at, id) as n, question from public.asks where issue_key = issue order by created_at, id limit 8 loop
    block := 'q' || one.n;
    update public.events set payload = payload || jsonb_build_object('block_id', block, 'options', '[]'::jsonb, 'urgency', 'med', 'multiple', false, 'question', one.question,
      'block_artifact', jsonb_build_object('id', document, 'slug', 'spec', 'name', 'spec.md', 'primary', true)) where type like 'ask.%' and payload->>'id' = one.id::text;
    update public.asks set block_id = block, block_artifact_id = document, options = '[]', urgency = 'med', multiple = false where id = one.id;
    body := body || E'\n\n:::ask{#' || block || E' urgency="med" multiple="false"}\n' || one.question || E'\n:::';
  end loop;
  update public.artifact_versions set markdown = body || E'\n' where artifact_id in (document, other);
  select a.project_key into home from public.artifacts a where a.kind = 'doc' and a.issue_key is null and a.session_id is null and a.created_at < early
    group by 1 having count(*) >= 2 order by count(*) desc, 1 limit 1;
  select a.id into alone from public.artifacts a where a.kind = 'doc' and a.issue_key is null and a.session_id is null and a.project_key = home and a.created_at < early order by a.created_at, a.id limit 1;
  select a.id into copied from public.artifacts a where a.kind = 'doc' and a.issue_key is null and a.session_id is null and a.project_key = home and a.created_at < early and a.id <> alone order by a.created_at, a.id limit 1;
  for one in select id, row_number() over (order by created_at, id) as n, question from public.asks
    where created_at < early and block_id is null and state = 'answered' and kind = 'question' order by created_at, id limit 3 loop
    block := 'p' || one.n;
    update public.events set issue_key = null, artifact_id = alone, seq = 1000000 + one.n * 1000 + id % 1000, payload = (payload - 'issue_key') || jsonb_build_object('block_id', block, 'options', '[]'::jsonb, 'urgency', 'med', 'multiple', false, 'question', one.question,
      'block_artifact', jsonb_build_object('id', alone, 'slug', 'notes', 'name', 'notes.md', 'primary', false)) where type like 'ask.%' and payload->>'id' = one.id::text;
    update public.asks set issue_key = null, artifact_id = alone, block_id = block, block_artifact_id = alone, options = '[]', urgency = 'med', multiple = false where id = one.id;
    body2 := body2 || E'\n\n:::ask{#' || block || E' urgency="med" multiple="false"}\n' || one.question || E'\n:::';
  end loop;
  update public.artifact_versions set markdown = body2 || E'\n' where artifact_id in (alone, copied);
  create table corpus.texts as select * from (values ('asks of its own', document), ('copies of its issue', other), ('asks of a project text', alone), ('copies of its project', copied)) t(name, id);
end $$`

const zzPriorities = `with parents as (
		select parent_key as key from public.issues where parent_key is not null and project_key = $1 group by 1 having count(*) between 3 and 60 order by md5(parent_key) limit 80
	), alone as (
		select key from public.issues where project_key = $1 and parent_key is null order by md5(key) limit 120
	), chosen as (select key from parents union select key from alone), dated as (
		update public.events e set payload = e.payload || '{"priority": 1}' from chosen c where e.issue_key = c.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') returning 1
	), rows as (
		update public.issues i set priority = 1 from chosen c where i.key = c.key returning 1
	) select format('%s issues given the priority 1, on %s events', (select count(*) from rows), (select count(*) from dated))`

func TestZZListBuild(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(zzTextDocuments)
	fmt.Println("ZZPRIORITY", w.texts(zzPriorities, w.project)[0])
	w.exec(`select setval(pg_get_serial_sequence('public.events', 'id'), (select max(id) from public.events))`)
	w.exec(`update public.issues i set last_seq = e.seq, last_event_at = e.at, last_event_at_seq = e.seq, updated_at = greatest(i.updated_at, e.at)
		from (select issue_key, max(seq) as seq, max(created_at) as at from public.events where issue_key is not null group by 1) e where e.issue_key = i.key and i.last_seq < e.seq`)
	w.exec(`vacuum analyze public.issues`)
	w.exec(`vacuum analyze public.events`)
	project := url.QueryEscape(w.project)
	var times []zzTimes
	for _, share := range []struct {
		name string
		part float64
	}{{"a day", 0.089}, {"a month", 0.62}} {
		var at time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select updated_at + interval '1 microsecond' from public.issues where project_key = $1 order by updated_at desc
			offset (select (count(*) * $2::float8)::int from public.issues where project_key = $1) limit 1`, w.project, share.part).Scan(&at); err != nil {
			t.Fatal(err)
		}
		times = append(times, zzTimes{share.name, at})
	}
	times = append(times, zzTimes{"half", w.times[1].at})
	serve, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: storetest.Reopened(t, w.database, func(*pgxpool.Config) {}), cutStatementBound: pastTheRun})
	keys := w.texts(`select key from public.issues where project_key = $1 and closed_at is null order by md5(key) limit 400`, w.project)
	outcome := map[string]int{}
	write := func(index int) {
		t.Helper()
		key, method, target, body := keys[index%len(keys)], http.MethodPatch, "", any(nil)
		what := index % 10
		switch what {
		case 0, 1:
			body = map[string]any{"status": "done"}
		case 2:
			body = map[string]any{"title": fmt.Sprintf("Written by the list trial, number %d", index)}
		case 3:
			body = map[string]any{"assignee": "alice"}
		case 4:
			body = map[string]any{"priority": index % 4}
		case 5:
			body = map[string]any{"status": "in_progress"}
		case 6:
			body = map[string]any{"labels": []string{"legion", "person-request"}}
		default:
			method, target, body = http.MethodPost, "/comments", map[string]any{"body": "A comment of the list trial."}
		}
		response := dispatchRequest(t, serve, method, "/api/v1/issues/"+key+target, body, "alice")
		outcome[fmt.Sprintf("%d:%d", what, response.Code)]++
		if response.Code/100 != 2 && outcome[fmt.Sprintf("%d:%d", what, response.Code)] == 1 {
			fmt.Printf("ZZWRITE %s %s%s answered %d %.200s\n", method, key, target, response.Code, response.Body.String())
		}
	}
	for index := range 150 {
		write(index)
	}
	var hour time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&hour); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	for index := range 217 {
		write(150 + index)
	}
	fmt.Printf("ZZWRITES %v\n", outcome)
	times = append([]zzTimes{{"an hour", hour}}, times...)
	w.exec(`vacuum analyze public.issues`)
	for _, at := range times {
		fmt.Printf("ZZAT %s %s: %s\n", at.name, at.at.UTC().Format(time.RFC3339Nano), w.texts(`select format('%s of %s issues of the project changed after it, %s of them in a state event; %s events after it', count(*) filter (where i.updated_at > $2), count(*),
			count(*) filter (where i.updated_at > $2 and exists (select from public.events e where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at > $2)),
			(select count(*) from public.events where created_at > $2)) from public.issues i where project_key = $1`, w.project, at.at)[0])
	}
	parent := w.texts(`select parent_key from public.issues where parent_key is not null and project_key = $1 group by 1 order by count(*) desc offset 3 limit 1`, w.project)[0]
	fmt.Printf("ZZCORPUS %s\n", w.texts(`select format('%s events; %s issues, %s in the largest project %s, %s of them open; the label is on %s, %s state events', (select count(*) from public.events), (select count(*) from public.issues),
		(select count(*) from public.issues where project_key = $1), $1::text, (select count(*) from public.issues where project_key = $1 and closed_at is null),
		(select count(*) from public.issues where labels @> '{person-request}'), (select count(*) from public.events where type in ('issue.created', 'issue.updated', 'issue.closed')))`, w.project)[0])
	since := url.QueryEscape(times[1].at.UTC().Add(-24 * time.Hour).Format(time.RFC3339))
	routes := []zzListRoute{
		{"open by a label", "/api/v1/issues?label=person-request&open=true&project=" + project, 40},
		{"children of one issue", "/api/v1/issues?parent=" + parent + "&project=" + project, 10},
		{"in progress, every row", "/api/v1/issues?status=in_progress&project=" + project, 10},
		{"page of 50", "/api/v1/issues?limit=50&project=" + project, 40},
		{"page of 50 at 5,000", "/api/v1/issues?limit=50&offset=5000&project=" + project, 40},
		{"page of 250", "/api/v1/issues?limit=250&project=" + project, 10},
		{"page of 50, one status", "/api/v1/issues?limit=50&status=todo&project=" + project, 40},
		{"every project, page of 50", "/api/v1/issues?limit=50", 40},
		{"every project, by rank", "/api/v1/issues?limit=50&order=rank", 40},
		{"open, every row", "/api/v1/issues?open=true&project=" + project, 5},
		{"the project, every row", "/api/v1/issues?project=" + project, 3},
		{"open, one priority", "/api/v1/issues?priority=1&open=true&project=" + project, 5},
		{"open, one priority, page", "/api/v1/issues?priority=1&open=true&limit=50&project=" + project, 5},
		{"one priority, page", "/api/v1/issues?priority=1&limit=50&project=" + project, 5},
		{"one priority, every row", "/api/v1/issues?priority=1&project=" + project, 5},
		{"every project, one priority, page", "/api/v1/issues?priority=1&limit=50", 5},
		{"no priority, page", "/api/v1/issues?priority=none&limit=50&project=" + project, 5},
		{"open, no priority, page", "/api/v1/issues?priority=none&open=true&limit=50&project=" + project, 5},
		{"closed since a day", "/api/v1/issues?status=done&closed_since=" + since + "&project=" + project, 5},
		{"changed since a day, page", "/api/v1/issues?limit=50&updated_since=" + since + "&project=" + project, 5},
	}
	var filters []string
	for _, key := range w.texts(`select key from public.projects order by key`) {
		for _, filter := range []string{"&limit=50", "&label=legion", "&open=true&limit=20&offset=30", "&status=done&closed_since=" + since, "&updated_since=" + since, "&priority=1", "&priority=none&limit=50",
			"&advances=none&limit=30", "&order=rank&limit=50", "&open=true&order=rank", "&limit=50&offset=100000", "&updated_since=" + since + "&limit=50", "&closed_before=" + since + "&limit=50", "&status=todo&status=in_progress&limit=50", "&moved=true&limit=20", "&own=true&advances=none&limit=20"} {
			filters = append(filters, "/api/v1/issues?project="+url.QueryEscape(key)+filter)
		}
	}
	place := zzPlace{Key: w.key, Project: w.project, Session: w.session}
	for _, at := range times {
		place.Times = append(place.Times, zzPlaceTime{at.name, at.at})
	}
	for _, route := range routes {
		place.Finish = append(place.Finish, zzTarget{Name: route.name, Target: route.target})
	}
	names, ids := w.texts(`select name from corpus.texts order by name`), w.texts(`select id::text from corpus.texts order by name`)
	for index, id := range ids {
		place.Finish = append(place.Finish, zzTarget{Name: "text, " + names[index], Target: "/api/v1/artifacts/" + id + "/text?blocks=true"})
	}
	sessions := w.texts(`select session_id from public.comment_deliveries where session_id is not null group by 1 order by count(*) desc, 1 limit 12`)
	place.Finish = append(place.Finish, zzTarget{Name: "answers of the busiest agent", Target: "/api/v1/agents/" + sessions[0] + "/answers"},
		zzTarget{Name: "answers, with command outcomes", Target: "/api/v1/agents/" + sessions[0] + "/answers?command_outcomes=true"},
		zzTarget{Name: "answers of a usual agent", Target: "/api/v1/agents/" + sessions[len(sessions)-1] + "/answers"})
	for index, session := range sessions {
		place.Others = append(place.Others, zzTarget{Name: "a list of answers " + strconv.Itoa(index), Target: "/api/v1/agents/" + session + "/answers?command_outcomes=true"})
	}
	for index, target := range filters {
		if index%3 == 0 {
			place.Others = append(place.Others, zzTarget{Name: "a list " + strconv.Itoa(index), Target: target})
		}
	}
	w.exec("vacuum analyze")
	text, err := json.Marshal(place)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("ZZ_PLACE"), text, 0o644); err != nil {
		t.Fatal(err)
	}
	config := w.database.Pool.Config().ConnConfig.Copy()
	built := config.Database
	w.database.Pool.Close()
	config.Database = "postgres"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + built + "'",
		"alter database " + pgx.Identifier{built}.Sanitize() + " rename to " + pgx.Identifier{zzKept()}.Sanitize(),
		"create database " + pgx.Identifier{built}.Sanitize(),
	} {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	fmt.Println("ZZKEPT", zzKept())
}

func TestZZChangeOneIssue(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	fmt.Println("ZZCHANGED", w.texts(`update public.events set payload = payload || '{"title": "Changed between the reads"}' where type in ('issue.created', 'issue.updated', 'issue.closed') and issue_key = (
		select i.key from public.issues i where i.project_key = $1 and i.status = 'in_progress' and not exists (
			select from public.events e where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at > $2 and e.payload->>'status' <> 'in_progress')
		order by i.created_at limit 1) returning issue_key || ' ' || id`, place.Project, place.Times[1].At))
}

func TestZZListPlans(t *testing.T) {
	database, place := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now(), timing: true}
	record, capture := w.capturing()
	conn, err := pgx.ConnectConfig(t.Context(), w.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(t.Context()) }()
	out, err := os.Create(os.Getenv("ZZ_PLANS"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	for _, target := range place.Finish {
		for _, at := range place.Times {
			capture.take()
			w.ask(record, target.Target, at.At)
			for _, plan := range w.explain(conn, capture.take()) {
				line, _ := json.Marshal(map[string]any{"at": at.Name, "route": target.Name, "variant": os.Getenv("ZZ_STEP"), "planning": plan.planning, "execution": plan.execution, "buffers": plan.buffers, "plan": json.RawMessage(plan.raw), "sql": plan.text})
				fmt.Fprintln(out, string(line))
				if plan.planning+plan.execution > 20 {
					fmt.Printf("ZZPLAN %s | %s | %s | planning %.0f execution %.0f ms, %.0f blocks | %.60q\n", os.Getenv("ZZ_STEP"), at.Name, target.Name, plan.planning, plan.execution, plan.buffers, plan.text)
				}
			}
		}
	}
	w.stage("plans read")
}
