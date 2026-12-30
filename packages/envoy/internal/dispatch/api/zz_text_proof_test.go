package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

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

func TestZZTextBuild(t *testing.T) {
	zzNow = true
	w := newZZWorld(t)
	w.exec(zzTextDocuments)
	var newest, middle, early time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `select max(created_at), (select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1),
		(select created_at from public.events order by id offset (select count(*) / 4 from public.events) limit 1) from public.events`).Scan(&newest, &middle, &early); err != nil {
		t.Fatal(err)
	}
	place := zzPlace{Key: w.key, Project: w.project, Session: w.session,
		Times: []zzPlaceTime{{"8 min", newest.Add(-8 * time.Minute)}, {"hour", newest.Add(-time.Hour)}, {"middle", middle}, {"early", early}}}
	names, ids := w.texts(`select name from corpus.texts order by name`), w.texts(`select id::text from corpus.texts order by name`)
	for index, id := range ids {
		for _, suffix := range []string{"/text", "/text?blocks=true"} {
			place.Finish = append(place.Finish, zzTarget{Name: names[index] + map[string]string{"/text": "", "/text?blocks=true": ", blocks"}[suffix], Target: "/api/v1/artifacts/" + id + suffix})
		}
	}
	plain := w.texts(`select id::text from public.artifacts where kind = 'doc' and created_at < $1 and id not in (select id from corpus.texts) order by md5(id::text) limit 40`, early)
	for _, suffix := range []string{"/text", "/text?blocks=true"} {
		for index, one := range zzEach("/api/v1/artifacts/", plain, suffix) {
			place.Others = append(place.Others, zzTarget{Name: "a text without asks " + plain[index], Target: one})
		}
	}
	fmt.Printf("ZZCORPUS texts: %s\n", w.texts(`select format('%s events, %s asks, %s of the issue of the first text; %s documents of the project of the last two', (select count(*) from public.events), (select count(*) from public.asks),
		(select count(*) from public.asks where issue_key = (select a.issue_key from public.artifacts a join corpus.texts t on t.id = a.id where t.name = 'asks of its own')),
		(select count(*) from public.artifacts where issue_key is null and session_id is null and project_key = (select a.project_key from public.artifacts a join corpus.texts t on t.id = a.id where t.name = 'copies of its project')))`)[0])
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

func TestZZChangeOneText(t *testing.T) {
	database, _ := zzOpenKept(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	fmt.Println("ZZCHANGED", w.texts(`update public.artifact_versions set markdown = markdown || 'Changed between the reads.' where artifact_id = (select id from corpus.texts where name = 'copies of its project') returning artifact_id::text`))
}
