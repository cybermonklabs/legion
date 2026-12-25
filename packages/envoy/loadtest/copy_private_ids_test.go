package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIDRuleReplacesOnlyAPrivateRowsOwnWords runs the private scrub over a public project PUBX
// and a private one PRIVX. carol writes a comment on an issue of each and dave on PRIVX's alone,
// under the actor kind legion, a word of the server's code no public row holds, and dave's login
// also stands in PRIVX's user_issue_state. After the scrub carol, whom a public row names, stays in
// both comments; the kinds user and legion stay; dave, whom only private rows name, is replaced,
// and by one made-up login of his form in both of PRIVX's tables, so the rows that named him still
// name one person; PRIVX's key is replaced in its issue's key and PUBX's stays.
// PRIVX's pull request head and its group, which only private rows of the tables a project owns
// name, stand also in tables no project owns, a merge-window check of the head and the group's
// row: each is replaced there by the same made-up word, so each still joins. An author-only
// interaction of PRIVX ends at a time of nanoseconds, which stays the time it was, in its value
// tuple and in its row, as the census reads it (timestamptz).
func TestTheIDRuleReplacesOnlyAPrivateRowsOwnWords(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const (
		head   = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
		group  = "quokkacrew"
		endsAt = "2026-12-01T10:20:30.123456789Z"
	)
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('PUBX', 'Public', 'alice', 'public'), ('PRIVX', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUBX-1', 'PUBX', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'a'),
			('PRIVX-1', 'PRIVX', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}'::jsonb, 'a')`,
		`insert into comments (issue_key, author, body) values
			('PUBX-1', '{"kind":"user","id":"carol"}'::jsonb, 'public'),
			('PRIVX-1', '{"kind":"user","id":"carol"}'::jsonb, 'private by carol'),
			('PRIVX-1', '{"kind":"legion","id":"dave"}'::jsonb, 'private by dave')`,
		`insert into user_issue_state (login, issue_key) values ('dave', 'PRIVX-1')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('octo/app', 7, '` + head + `', 'open', 'PRIVX-1')`,
		`insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('octo/app', 7, '` + head + `', '{}', '{}')`,
		`insert into access_groups (name, owner) values ('` + group + `', 'alice')`,
		`insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIVX', 'group', '` + group + `', '{"kind":"user","id":"alice"}')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('interaction', '5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c', 'interaction', 'author', 'live',
				'{"words": "why", "ends_at": "` + endsAt + `", "source": "going_requests"}', now(), '{"kind":"user","id":"carol"}', 0, 'PRIVX')`,
		`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('interaction', '5a0c3e9b-1d2f-4e6a-8b7c-9d0e1f2a3b4c', 'ends_at', 'value', '` + endsAt + `', now(), '{"kind":"user","id":"carol"}', 0, true)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_, ids, err := scrubPrivateData(ctx, database, nil, 7)
	if err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	privx := ids.key("PRIVX")
	if privx == "PRIVX" || ids.key("PUBX") != "PUBX" {
		t.Errorf("the scrub names PRIVX %s and PUBX %s, want PRIVX renamed and PUBX kept", privx, ids.key("PUBX"))
	}
	authors := map[string]string{}
	rows, err := database.Pool.Query(ctx, `select issue_key, author::text from comments where issue_key in ('PUBX-1', $1) order by issue_key, author->>'id'`, privx+"-1")
	if err != nil {
		t.Fatal(err)
	}
	var people []struct{ Kind, ID string }
	for rows.Next() {
		var issue, author string
		if err := rows.Scan(&issue, &author); err != nil {
			t.Fatal(err)
		}
		var actor struct{ Kind, ID string }
		if err := json.Unmarshal([]byte(author), &actor); err != nil {
			t.Fatal(err)
		}
		people = append(people, actor)
		authors[issue+" "+actor.ID] = actor.Kind
	}
	rows.Close()
	if len(people) != 3 {
		t.Fatalf("the comments of PUBX-1 and %s-1 hold %d authors after the scrub, want 3: %v", privx, len(people), people)
	}
	kinds := map[string]int{}
	for _, p := range people {
		kinds[p.Kind]++
	}
	if kinds["user"] != 2 || kinds["legion"] != 1 {
		t.Errorf("the comments' authors have the kinds %v after the scrub, want user twice and legion once, the server's values kept", kinds)
	}
	if _, ok := authors["PUBX-1 carol"]; !ok {
		t.Errorf("PUBX-1's comment lost its author carol: %v", authors)
	}
	if _, ok := authors[privx+"-1 carol"]; !ok {
		t.Errorf("%s-1's comment lost carol, whom a public row names: %v", privx, authors)
	}
	if _, ok := authors[privx+"-1 dave"]; ok {
		t.Errorf("%s-1's comment still names dave, whom only private rows name: %v", privx, authors)
	}
	var login string
	if err := database.Pool.QueryRow(ctx, `select login from user_issue_state where issue_key = $1`, privx+"-1").Scan(&login); err != nil {
		t.Fatal(err)
	}
	if _, ok := authors[privx+"-1 "+login]; !ok || login == "dave" || len(login) != len("dave") {
		t.Errorf("user_issue_state names %q and the private comments %v: want one made-up login of dave's form in both", login, authors)
	}

	var heads, sameHead int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where h.head_sha = $1) from pull_request_heads h
		join pull_request_window_checks w on w.repo = h.repo and w.number = h.number and w.head_sha = h.head_sha`, head).Scan(&heads, &sameHead); err != nil {
		t.Fatal(err)
	}
	if heads != 1 || sameHead != 0 {
		t.Errorf("%d private pull request heads join their merge-window check after the scrub, %d of them by the source's sha: want the one head joined by a made-up sha", heads, sameHead)
	}
	var groups, sameGroup int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where g.name = $2) from project_access a
		join access_groups g on g.name = a.principal where a.project_key = $1`, privx, group).Scan(&groups, &sameGroup); err != nil {
		t.Fatal(err)
	}
	if groups != 1 || sameGroup != 0 {
		t.Errorf("%d of %s's groups join their access group after the scrub, %d of them by the source's name: want the one group joined by a made-up name", groups, privx, sameGroup)
	}
	var tuple string
	var rowSame bool
	if err := database.Pool.QueryRow(ctx, `select t.to_id, (n.attributes->>'ends_at')::timestamptz = $1::timestamptz from graph_tuples t
		join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id where t.from_kind = 'interaction' and t.kind = 'ends_at'`, endsAt).Scan(&tuple, &rowSame); err != nil {
		t.Fatalf("read the interaction's end after the scrub: %v", err)
	}
	if tuple != endsAt || !rowSame {
		t.Errorf("the private interaction ends at %q in its value tuple after the scrub (its row the same instant: %v), want %s in both", tuple, rowSame, endsAt)
	}
}

// TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition copies at multiple 2 a private project
// QZXP whose meaning vectors stand in a partition of their own, with its graphs, whose name, check,
// index names and bound the server makes from the project's key (store.EnsureMeaningVectorPartitions,
// store.BuildMeaningVectorIndexes). The copy renames the project: no spelling of QZXP, as the rows
// hold it or as the schema writes it (lower case in a name, quoted in a check or a bound), stands in
// the schema of the copy (a catalog read of its relations, types, constraints, indexes, partition
// bounds, defaults, triggers, statistics, rules, policies and comments) or in any of its rows; its
// issues and their replicas take the new key; and its meaning vectors, the replicas' among them,
// stand in the partition of the new key, whose check names the new key and to which a new row of
// the key routes.
func TestTheCopyRenamesAPrivateProjectsMeaningVectorPartition(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const private, spelled = "QZXP", "qzxp"
	writeSmallCopySource(t, database, private, 2)
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, project_key, embedded_at)
		select 'issue', i.key, 'text', 'h', 'h', 'm', array_fill(0.025::real, array[1536])::vector, i.project_key, now()
		  from issues i where i.project_key = $1
		on conflict (kind, id) do update set embedded_hash = embeddings.content_hash, model = 'm', embedding = excluded.embedding, embedded_at = now()`,
		private); err != nil {
		t.Fatalf("embed %s's issues: %v", private, err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	schemaSpelling := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select s.kind || ' ' || s.text from (
			  select 'relation', c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'type', t.typname::text from pg_type t where t.typnamespace = 'public'::regnamespace
			  union all
			  select 'constraint', c.conname || ' ' || pg_get_constraintdef(c.oid) from pg_constraint c where c.connamespace = 'public'::regnamespace
			  union all
			  select 'index', pg_get_indexdef(i.indexrelid) from pg_index i join pg_class c on c.oid = i.indexrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'bound', c.relname || ' ' || pg_get_expr(c.relpartbound, c.oid) from pg_class c where c.relispartition and c.relnamespace = 'public'::regnamespace
			  union all
			  select 'default', c.relname || '.' || a.attname || ' ' || pg_get_expr(d.adbin, d.adrelid) from pg_attrdef d
			    join pg_class c on c.oid = d.adrelid join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum
			   where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'trigger', t.tgname::text from pg_trigger t join pg_class c on c.oid = t.tgrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'statistics', s.stxname::text from pg_statistic_ext s where s.stxnamespace = 'public'::regnamespace
			  union all
			  select 'rule', r.rulename::text from pg_rewrite r join pg_class c on c.oid = r.ev_class where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'policy', p.polname::text from pg_policy p join pg_class c on c.oid = p.polrelid where c.relnamespace = 'public'::regnamespace
			  union all
			  select 'comment', d.description from pg_description d join pg_class c on c.oid = d.objoid and d.classoid = 'pg_class'::regclass
			   where c.relnamespace = 'public'::regnamespace
			) s (kind, text)
			where strpos(lower(s.text), $1) > 0
			order by 1`, spelled)
		if err != nil {
			t.Fatalf("read the schema's names, definitions and bounds: %v", err)
		}
		named, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the schema's names, definitions and bounds: %v", err)
		}
		return named
	}
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.meaning_vectors_p_qzxp`).Scan(&copies); err != nil || copies != 2 {
		t.Fatalf("the source's partition of %s holds %d copies (%v), want its 2 issues'", private, copies, err)
	}
	if named := schemaSpelling(); len(named) < 4 {
		t.Fatalf("the source's schema spells %s in %d places, want its partition's name, check, indexes and bound: %v", private, len(named), named)
	}

	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{private}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	key := rec.PrivateProjects[0]
	if key == private {
		t.Errorf("the copy keeps the private key %s", private)
	}
	if named := schemaSpelling(); len(named) > 0 {
		t.Errorf("the copy's schema spells the private key %s in %d places:\n%s", private, len(named), strings.Join(named, "\n"))
	}
	var held []string
	cur := ""
	for _, line := range strings.Split(dumpDataAsCopy(t, ctx, database), "\n") {
		if strings.HasPrefix(line, "COPY ") {
			cur = line
		} else if strings.Contains(strings.ToLower(line), spelled) {
			held = append(held, cur+" => "+line)
		}
	}
	if len(held) > 0 {
		t.Errorf("the copy's rows spell the private key %s in %d lines:\n%s", private, len(held), strings.Join(held[:min(len(held), 20)], "\n"))
	}
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = $1 and key like $1 || '-%'`, key).Scan(&issues); err != nil || issues != 4 {
		t.Errorf("the copy holds %d issues of %s keyed by it (%v), want the 2 renamed and their 2 replicas", issues, key, err)
	}
	var partition, check string
	var tables []string
	if err := database.Pool.QueryRow(ctx, `select public.meaning_vectors_partition_name($1),
		coalesce((select pg_get_constraintdef(c.oid) from pg_constraint c join pg_class r on r.oid = c.conrelid
		  where r.relnamespace = 'public'::regnamespace and r.relname = public.meaning_vectors_partition_name($1)
		    and c.conname = r.relname || '_project_check'), ''),
		coalesce((select array_agg(distinct m.tableoid::regclass::text) from meaning_vectors m where m.project_key = $1), '{}'),
		(select count(*) from meaning_vectors m where m.project_key = $1)`, key).Scan(&partition, &check, &tables, &copies); err != nil {
		t.Fatal(err)
	}
	if want := "CHECK ((project_key = '" + key + "'::text))"; check != want {
		t.Errorf("the copy's partition %s checks %q, want %q", partition, check, want)
	}
	if len(tables) != 1 || tables[0] != partition || copies != 4 {
		t.Errorf("the copy holds %d copies of %s in %v, want the 2 renamed and their 2 replicas' in %s", copies, key, tables, partition)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var routed string
	if err := tx.QueryRow(ctx, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ($1, 'issue', $1 || '-99', $1 || '-99', 'user', 'm', array_fill(0.025::real, array[1536])::vector::halfvec)
		returning tableoid::regclass::text`, key).Scan(&routed); err != nil || routed != partition {
		t.Errorf("a new copy of %s goes to %q (%v), want %s", key, routed, err, partition)
	}
}
