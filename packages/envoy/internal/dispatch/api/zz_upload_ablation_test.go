package api

import (
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestZZUploadAblation(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "ABL", "Uploads")
	seed := createTestIssue(t, handler, "SEED", "Events")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select $1, 1000000 + i, case when i % 3 = 0 then 'comment.created' when i % 3 = 1 then 'comment.delivery' else 'issue.updated' end,
		       case when i % 2 = 0 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"session","id":"s-1"}'::jsonb end,
		       jsonb_build_object('id', gen_random_uuid(), 'comment_id', gen_random_uuid(), 'body', repeat('word ', 40)), false, now() - make_interval(secs => i)
		from generate_series(1, 100000) i`, seed)
	exec(`vacuum analyze events`)
	exec(`create extension if not exists pg_stat_statements`)
	exec(`create table zz_stats (variant int, uploads int, queryid bigint, calls bigint, plan float8, exec float8, query text)`)
	path := "/api/v1/issues/" + issue + "/artifacts"
	actor := map[string]any{"kind": "session", "id": "s-1"}
	random := rand.New(rand.NewSource(1))
	paragraphs := make([]string, 160)
	for i := range paragraphs {
		words := make([]string, 22)
		for j := range words {
			words[j] = fmt.Sprintf("w%d", random.Intn(4000))
		}
		paragraphs[i] = fmt.Sprintf("Paragraph %d says: %s.", i, strings.Join(words, " "))
	}
	content := func() string { return "# Spec\n\n" + strings.Join(paragraphs, "\n\n") + "\n" }
	upload := func() time.Duration {
		t.Helper()
		body := map[string]any{"name": "notes.md", "content": content(), "actor": actor}
		if base := uploadBaseNamed(t, handler, path, "notes.md"); base != nil {
			body["precondition"] = base
		}
		began := time.Now()
		response := bearerRequest(t, handler, http.MethodPost, path, body)
		took := time.Since(began)
		if response.Code != http.StatusCreated && response.Code != http.StatusOK {
			t.Fatalf("upload: status=%d body=%.300s", response.Code, response.Body.String())
		}
		return took
	}
	upload()
	document := artifactIDNamed(t, handler, path, "notes.md")
	for i := range 20 {
		made := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"actor": actor, "body": fmt.Sprintf("On paragraph %d.", i*7), "anchor": map[string]any{"artifact": document, "quote": fmt.Sprintf("Paragraph %d says", i*7)},
		})
		if made.Code != http.StatusCreated {
			t.Fatalf("comment: status=%d body=%.300s", made.Code, made.Body.String())
		}
	}
	var definitions []string
	rows, err := database.Pool.Query(t.Context(), `select indexdef from pg_indexes where indexname in ('events_person_words_published', 'events_delivery_receipts') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			t.Fatal(err)
		}
		definitions = append(definitions, definition)
	}
	if len(definitions) != 2 {
		t.Fatalf("indexes: %v", definitions)
	}
	set := func(trigger, indexes bool) {
		t.Helper()
		if trigger {
			exec(`alter table artifact_versions enable always trigger artifact_versions_authors_shape`)
		} else {
			exec(`alter table artifact_versions disable trigger artifact_versions_authors_shape`)
		}
		exec(`drop index if exists events_person_words_published, events_delivery_receipts`)
		if indexes {
			for _, definition := range definitions {
				exec(definition)
			}
		}
	}
	names := []string{"as at the head", "no trigger", "no indexes", "neither"}
	times := make([][]float64, len(names))
	const perBlock, discard, rounds = 32, 8, 16
	for round := range rounds {
		order := []int{0, 1, 2, 3}
		if round%2 == 1 {
			slices.Reverse(order)
		}
		shift := round / 2 % 4
		for k := range order {
			variant := order[(k+shift)%4]
			set(variant == 0 || variant == 2, variant == 0 || variant == 1)
			for i := range perBlock {
				if i == discard {
					exec(`select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`)
				}
				paragraphs[(i*11+round)%len(paragraphs)] = fmt.Sprintf("Paragraph %d says: %s r%d.", (i*11+round)%len(paragraphs), strings.Repeat(fmt.Sprintf("w%d ", random.Intn(4000)), 22), random.Intn(100))
				took := upload()
				if i >= discard {
					times[variant] = append(times[variant], float64(took.Microseconds())/1000)
				}
			}
			exec(`insert into zz_stats select $1, $2, s.queryid, s.calls, s.total_plan_time, s.total_exec_time, left(regexp_replace(s.query, '\s+', ' ', 'g'), 130)
				from pg_stat_statements s join pg_database d on d.oid = s.dbid and d.datname = current_database()`, variant, perBlock-discard)
		}
	}
	quantile := func(v []float64, p float64) float64 { return v[min(len(v)-1, int(p*float64(len(v))))] }
	base := 0.0
	for i, name := range names {
		sorted := slices.Clone(times[i])
		slices.Sort(sorted)
		medians := make([]float64, 400)
		for b := range medians {
			sample := make([]float64, len(sorted))
			for s := range sample {
				sample[s] = sorted[random.Intn(len(sorted))]
			}
			slices.Sort(sample)
			medians[b] = quantile(sample, .5)
		}
		slices.Sort(medians)
		if i == 0 {
			base = quantile(sorted, .5)
		}
		fmt.Printf("ABLATION %-15s n %d median %.2f ms [%.2f, %.2f] p90 %.2f, against the head %+.2f ms\n", name, len(sorted), quantile(sorted, .5), medians[10], medians[389], quantile(sorted, .9), quantile(sorted, .5)-base)
	}
	report := func(title, sql string) {
		rows, err := database.Pool.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println("ABLATION", title)
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Println("ABLATION  ", values)
		}
	}
	report("database ms per upload by variant: plan, exec, statements", `select variant, round((sum(plan)/u.n)::numeric,2)::text, round((sum(exec)/u.n)::numeric,2)::text, round(sum(calls)/u.n,1)::text
		from zz_stats join (select variant v, count(distinct ctid)*0 + sum(distinct uploads)*16 n from zz_stats group by 1) u on u.v = variant group by variant, u.n order by 1`)
	report("statements with the largest change from the head to neither: ms per upload plan head->neither, exec head->neither, no trigger exec, no indexes plan and exec, calls, text", `
		with p as (select queryid, variant, sum(plan)/384 plan, sum(exec)/384 exec, sum(calls)/384.0 calls, max(query) q from zz_stats group by 1,2),
		w as (select queryid, max(q) q, max(calls) calls,
			coalesce(max(plan) filter (where variant=0),0) p0, coalesce(max(plan) filter (where variant=1),0) p1, coalesce(max(plan) filter (where variant=2),0) p2, coalesce(max(plan) filter (where variant=3),0) p3,
			coalesce(max(exec) filter (where variant=0),0) e0, coalesce(max(exec) filter (where variant=1),0) e1, coalesce(max(exec) filter (where variant=2),0) e2, coalesce(max(exec) filter (where variant=3),0) e3 from p group by 1)
		select format('plan %s->%s exec %s->%s | no trigger: plan %s exec %s | no indexes: plan %s exec %s | calls %s | %s', round(p0::numeric,3), round(p3::numeric,3), round(e0::numeric,3), round(e3::numeric,3), round(p1::numeric,3), round(e1::numeric,3), round(p2::numeric,3), round(e2::numeric,3), round(calls,1), q)
		from w order by abs(p0+e0-p3-e3) desc limit 25`)
}
