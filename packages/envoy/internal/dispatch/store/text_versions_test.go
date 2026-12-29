package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const searchTextVersionsVersion = 20261120021308

const searchTextVersionsSpecVersion = 20261202072449

const textVersionsTestLayout = "2006-01-02T15:04:05.000000Z"

func textVersionsLiteral(cut time.Time) string {
	return "'" + cut.UTC().Format(textVersionsTestLayout) + "'::timestamptz"
}

func TestTheKeywordTableHasNoForeignKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	rows, err := store.Pool.Query(ctx, `
		select conrelid::regclass::text || ' ' || conname from pg_constraint
		 where contype = 'f'
		   and conrelid in ('public.search_text_versions'::regclass, 'public.search_text_versions_fill'::regclass,
		                    'public.search_text_versions_spec'::regclass,
		                    'public.server_process_keyword_spec_vectors'::regclass)`)
	if err != nil {
		t.Fatalf("read the keyword tables' foreign keys: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan a foreign key: %v", err)
		}
		t.Errorf("the keyword table carries the foreign key %s", key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the foreign keys: %v", err)
	}
}

func TestNoMigrationWritesAKeywordVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, searchTextVersionsVersion-1)
	seedCoreWithADefaultAssignee(t, store)
	if _, err := store.Pool.Exec(ctx, `
		with issue as (insert into issues (key, project_key, number, title, created_by, rank)
		               values ('CORE-1', 'CORE', 1, 'Rotate the signing key', '{"kind":"user","id":"alice"}', 'A') returning key),
		     comment as (insert into comments (issue_key, author, body)
		                 select key, '{"kind":"user","id":"alice"}', 'The old key expires on Friday.' from issue returning id, body),
		     message as (insert into messages (issue_key, author, body)
		                 select key, '{"kind":"session","id":"s1"}', 'Rotated in staging.' from issue returning id, body),
		     ask as (insert into asks (issue_key, author, question)
		             select key, '{"kind":"session","id":"s1"}', 'Rotate production now?' from issue returning id, question)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'CORE-1', 1, 'issue.created', '{"kind":"user","id":"alice"}'::jsonb,
		       jsonb_build_object('key', 'CORE-1', 'title', 'Rotate the signing key'), false
		union all
		select 'CORE-1', 2, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', c.id, 'body', c.body), true from comment c
		union all
		select 'CORE-1', 3, 'message.created', '{"kind":"session","id":"s1"}', jsonb_build_object('id', m.id, 'body', m.body), true from message m
		union all
		select 'CORE-1', 4, 'ask.opened', '{"kind":"session","id":"s1"}', jsonb_build_object('id', k.id, 'question', k.question), true from ask k
	`); err != nil {
		t.Fatalf("seed as the release before %d wrote: %v", searchTextVersionsVersion, err)
	}

	if err := store.migrate(ctx, migrationsThrough(t, searchTextVersionsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", searchTextVersionsVersion, err)
	}
	if got := schemaVersion(t, store); got != searchTextVersionsVersion {
		t.Fatalf("schema version = %d, want %d", got, searchTextVersionsVersion)
	}
	var issues, comments, messages, asks, events, versions, cursors int
	if err := store.Pool.QueryRow(ctx, `
		select (select count(*) from issues), (select count(*) from comments), (select count(*) from messages),
		       (select count(*) from asks), (select count(*) from events),
		       (select count(*) from search_text_versions), (select count(*) from search_text_versions_fill)`,
	).Scan(&issues, &comments, &messages, &asks, &events, &versions, &cursors); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if issues != 1 || comments != 1 || messages != 1 || asks != 1 || events != 4 {
		t.Fatalf("seeded rows after the migration: %d issues, %d comments, %d messages, %d asks, %d events; want 1, 1, 1, 1 and 4",
			issues, comments, messages, asks, events)
	}
	if versions != 0 || cursors != 0 {
		t.Fatalf("after %d: search_text_versions holds %d rows and search_text_versions_fill %d, want none", searchTextVersionsVersion, versions, cursors)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'issue', 'CORE-1', 'CORE-1', 'CORE', e.id, e.seq, e.created_at, e.payload->>'title', 'event',
		       setweight(to_tsvector('english', 'CORE-1 ' || (e.payload->>'title')), 'A')
		  from events e where e.issue_key = 'CORE-1' and e.seq = 1`); err != nil {
		t.Fatalf("write the issue's keyword version as the fill writes it: %v", err)
	}
	const versionRow = `select pg_relation_filenode('search_text_versions')::text || ' ' || v.xmin::text || ' ' || v.event_seq || ' ' || v.search::text
		from search_text_versions v`
	var before string
	if err := store.Pool.QueryRow(ctx, versionRow).Scan(&before); err != nil {
		t.Fatalf("read the keyword version before %d: %v", searchTextVersionsSpecVersion, err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, searchTextVersionsSpecVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", searchTextVersionsSpecVersion, err)
	}
	var after string
	if err := store.Pool.QueryRow(ctx, versionRow).Scan(&after); err != nil {
		t.Fatalf("read the keyword version after %d: %v", searchTextVersionsSpecVersion, err)
	}
	var marks int
	if err := store.Pool.QueryRow(ctx, `select count(*) from search_text_versions_spec`).Scan(&marks); err != nil {
		t.Fatalf("count the marks after %d: %v", searchTextVersionsSpecVersion, err)
	}
	if after != before {
		t.Errorf("%d changed the keyword table: its file, the row's xmin, seq and vector were %q, and are %q", searchTextVersionsSpecVersion, before, after)
	}
	if marks != 0 {
		t.Errorf("after %d: search_text_versions_spec holds %d rows, want none", searchTextVersionsSpecVersion, marks)
	}
}

func TestTheKeywordRelationAnswersTheContractColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	rows, err := store.Pool.Query(ctx, `select * from `+TextVersions{Cut: time.Date(2026, 11, 19, 21, 0, 0, 0, time.UTC)}.SQL()+` v limit 0`)
	if err != nil {
		t.Fatalf("select from the relation: %v", err)
	}
	var names []string
	var oids []uint32
	for _, field := range rows.FieldDescriptions() {
		names = append(names, field.Name)
		oids = append(oids, field.DataTypeOID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("select from the relation: %v", err)
	}
	var types []string
	if err := store.Pool.QueryRow(ctx, `
		select coalesce(array_agg(format_type(u.oid, null) order by u.n), '{}') from unnest($1::oid[]) with ordinality as u(oid, n)`,
		oids).Scan(&types); err != nil {
		t.Fatalf("name the columns' types: %v", err)
	}
	var got []string
	for i := range names {
		got = append(got, names[i]+" "+types[i])
	}
	want := []string{
		"kind text",
		"id text",
		"issue_key text",
		"project_key text",
		"event_id bigint",
		"event_seq integer",
		"started_at timestamp with time zone",
		"body text",
		"spec_artifact_id uuid",
		"spec_version integer",
		"search tsvector",
		"deleted_at timestamp with time zone",
		"match_search tsvector",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the relation's columns:\n got %q\nwant %q", got, want)
	}
}

func TestTheKeywordRelationGivesOneVersionPerItemAtEachTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	start := func(minute int) time.Time {
		return base.Add(time.Duration(minute)*time.Minute + 123457*time.Microsecond)
	}
	type version struct {
		kind, id string
		seq      int
		minute   int
	}
	for _, row := range []version{
		{"comment", "c1", 1, 10},
		{"comment", "c1", 3, 20},
		{"comment", "c1", 7, 30},
		{"comment", "c2", 2, 25},
		{"comment", "c2", 5, 15},
		{"ask", "c1", 4, 12},
	} {
		body := fmt.Sprintf("%s %s version %d", row.kind, row.id, row.seq)
		if _, err := store.Pool.Exec(ctx, `
			insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ($1, $2, 'CORE-1', 'CORE', $3, $4, $5, $6, 'event', to_tsvector('english', $6))`,
			row.kind, row.id, int64(row.seq), int32(row.seq), start(row.minute), body); err != nil {
			t.Fatalf("insert %s: %v", body, err)
		}
	}

	held := func(cut time.Time) map[string]int {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select kind, id, event_seq from `+TextVersions{Cut: cut}.SQL()+` v`)
		if err != nil {
			t.Fatalf("read the relation at %s: %v", cut, err)
		}
		defer rows.Close()
		got := map[string]int{}
		for rows.Next() {
			var kind, id string
			var seq int
			if err := rows.Scan(&kind, &id, &seq); err != nil {
				t.Fatalf("scan a version: %v", err)
			}
			item := kind + "/" + id
			if earlier, twice := got[item]; twice {
				t.Errorf("at %s the relation gives %s two versions, seq %d and seq %d", cut.Format(time.RFC3339Nano), item, earlier, seq)
			}
			got[item] = seq
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate the relation at %s: %v", cut, err)
		}
		return got
	}

	before := func(minute int) time.Time { return start(minute).Add(-time.Microsecond) }
	for _, probe := range []struct {
		name string
		cut  time.Time
		want map[string]int
	}{
		{"before any version", before(10), map[string]int{}},
		{"at c1's first version", start(10), map[string]int{"comment/c1": 1}},
		{"just before the ask's first version", before(12), map[string]int{"comment/c1": 1}},
		{"at the ask's first version", start(12), map[string]int{"comment/c1": 1, "ask/c1": 4}},
		{"just before c2's seq 5 started", before(15), map[string]int{"comment/c1": 1, "ask/c1": 4}},
		{"at c2's seq 5, which started before its seq 2", start(15), map[string]int{"comment/c1": 1, "comment/c2": 5, "ask/c1": 4}},
		{"just before c1's second version", before(20), map[string]int{"comment/c1": 1, "comment/c2": 5, "ask/c1": 4}},
		{"at c1's second version", start(20), map[string]int{"comment/c1": 3, "comment/c2": 5, "ask/c1": 4}},
		{"just before c2's seq 2 started", before(25), map[string]int{"comment/c1": 3, "comment/c2": 5, "ask/c1": 4}},
		{"at c2's seq 2, with both of its pair started", start(25), map[string]int{"comment/c1": 3, "comment/c2": 5, "ask/c1": 4}},
		{"just before c1's third version", before(30), map[string]int{"comment/c1": 3, "comment/c2": 5, "ask/c1": 4}},
		{"at c1's third version", start(30), map[string]int{"comment/c1": 7, "comment/c2": 5, "ask/c1": 4}},
		{"a day past every version", start(30).Add(24 * time.Hour), map[string]int{"comment/c1": 7, "comment/c2": 5, "ask/c1": 4}},
	} {
		if got := held(probe.cut); !reflect.DeepEqual(got, probe.want) {
			t.Errorf("%s (%s): the relation gives %v, want %v", probe.name, probe.cut.Format(time.RFC3339Nano), got, probe.want)
		}
	}
}

func TestTheKeywordRelationAnswersEachDeletedPostsDeletedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	deletedAt := time.Date(2026, 11, 1, 10, 30, 0, 123457000, time.UTC)
	var deletedComment, standingComment, deletedMessage, standingMessage, ask string
	if err := store.Pool.QueryRow(ctx, `
		with issue as (insert into issues (key, project_key, number, title, created_by, rank)
		               values ('CORE-1', 'CORE', 1, 'Rotate the signing key', '{"kind":"user","id":"alice"}', 'A') returning key),
		     comments as (insert into comments (issue_key, author, body, deleted_at, deleted_by)
		                  select key, '{"kind":"user","id":"alice"}', b.body, b.deleted_at, b.deleted_by
		                    from issue, (values ('', $1::timestamptz, '{"kind":"user","id":"alice"}'::jsonb),
		                                        ('The old key expires on Friday.', null, null)) b (body, deleted_at, deleted_by)
		                  returning id, deleted_at),
		     messages as (insert into messages (issue_key, author, body, deleted_at, deleted_by)
		                  select key, '{"kind":"user","id":"alice"}', b.body, b.deleted_at, b.deleted_by
		                    from issue, (values ('', $1::timestamptz, '{"kind":"user","id":"alice"}'::jsonb),
		                                        ('Rotated in staging.', null, null)) b (body, deleted_at, deleted_by)
		                  returning id, deleted_at),
		     asks as (insert into asks (issue_key, author, question)
		              select key, '{"kind":"session","id":"s1"}', 'Rotate production now?' from issue returning id)
		select (select id::text from comments where deleted_at is not null), (select id::text from comments where deleted_at is null),
		       (select id::text from messages where deleted_at is not null), (select id::text from messages where deleted_at is null),
		       (select id::text from asks)
	`, deletedAt).Scan(&deletedComment, &standingComment, &deletedMessage, &standingMessage, &ask); err != nil {
		t.Fatalf("seed the posts: %v", err)
	}
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	at := func(minute int) time.Time { return base.Add(time.Duration(minute) * time.Minute) }
	type row struct {
		kind, id string
		seq      int
		minute   int
		body     string
	}
	rows := []row{
		{"issue", "CORE-1", 1, 5, "Rotate the signing key"},
		{"comment", deletedComment, 2, 10, "The old key expires on Thursday."},
		{"comment", deletedComment, 6, 30, ""},
		{"comment", standingComment, 3, 10, "The old key expires on Friday."},
		{"message", deletedMessage, 4, 10, "Rotated in staging and production."},
		{"message", deletedMessage, 7, 30, ""},
		{"message", standingMessage, 5, 10, "Rotated in staging."},
		{"ask", ask, 8, 10, "Rotate production now? "},
		{"comment", "c-no-uuid", 9, 10, "A version whose id names no post."},
	}
	for _, r := range rows {
		if _, err := store.Pool.Exec(ctx, `
			insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ($1, $2, 'CORE-1', 'CORE', $3, $4, $5, $6, 'event', to_tsvector('english', $6))`,
			r.kind, r.id, int64(r.seq), int32(r.seq), at(r.minute), r.body); err != nil {
			t.Fatalf("insert the version of %s %s at seq %d: %v", r.kind, r.id, r.seq, err)
		}
	}

	for _, cut := range []struct {
		name   string
		minute int
	}{{"before the deletes", 20}, {"after the deletes", 40}} {
		got := map[string]*time.Time{}
		read, err := store.Pool.Query(ctx, `select kind, id, deleted_at from `+TextVersions{Cut: at(cut.minute)}.SQL()+` v`)
		if err != nil {
			t.Fatalf("read the relation %s: %v", cut.name, err)
		}
		for read.Next() {
			var kind, id string
			var deleted *time.Time
			if err := read.Scan(&kind, &id, &deleted); err != nil {
				t.Fatalf("scan a version %s: %v", cut.name, err)
			}
			got[kind+"/"+id] = deleted
		}
		if err := read.Err(); err != nil {
			t.Fatalf("read the relation %s: %v", cut.name, err)
		}
		for key, want := range map[string]*time.Time{
			"issue/CORE-1":               nil,
			"comment/" + deletedComment:  &deletedAt,
			"comment/" + standingComment: nil,
			"message/" + deletedMessage:  &deletedAt,
			"message/" + standingMessage: nil,
			"ask/" + ask:                 nil,
			"comment/c-no-uuid":          nil,
		} {
			deleted, held := got[key]
			switch {
			case !held:
				t.Errorf("%s: the relation holds no version of %s", cut.name, key)
			case (deleted == nil) != (want == nil) || deleted != nil && !deleted.Equal(*want):
				t.Errorf("%s: the version of %s answers deleted_at %v, want %v", cut.name, key, deleted, want)
			}
		}
	}
}

func TestTheKeywordRelationUsesItsIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	if _, err := store.Pool.Exec(ctx, `
		with items as (
		  select k.kind, n.item,
		         case when k.kind = 'issue' then 'CORE-' || n.item else md5(k.kind || n.item)::uuid::text end as id
		    from (values ('issue', 300), ('comment', 2000), ('message', 300), ('ask', 300)) as k (kind, items),
		         generate_series(1, k.items) as n (item))
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select i.kind, i.id, 'CORE-' || (i.item % 300 + 1), 'CORE', row_number() over (), v.seq,
		       timestamptz '2026-10-20 00:00:00+00' + (i.item % 1000) * interval '30 minutes' + v.seq * interval '2 days',
		       b.body, 'event', to_tsvector('english', b.body)
		  from items i, generate_series(1, 4) as v (seq),
		       lateral (select case when i.item % 400 = 0 then 'Rotate the signing key, step ' || v.seq
		                            else 'Notes on the release train, item ' || i.item || ', step ' || v.seq end as body) b;
	`); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, store.Pool, `analyze search_text_versions`); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
	plan := explainWithoutSeqScan(t, store, `
		with q as (select websearch_to_tsquery('english', '"signing key"') as tsq)
		select v.id, c.issue_key, ts_rank_cd(v.search, q.tsq, 32) as r,
		       ts_headline('english', v.body, q.tsq, 'MaxWords=24, MinWords=12, MaxFragments=1') as snippet
		  from `+TextVersions{Cut: time.Date(2026, 11, 19, 21, 0, 0, 0, time.UTC)}.SQL()+` v
		  join public.comments c on c.id = v.id::uuid, q
		 where v.kind = 'comment' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and v.search @@ q.tsq
		 order by r desc, v.id
		 limit 100`)
	t.Logf("plan:\n%s", plan)
	if !strings.Contains(plan, "search_text_versions_search") {
		t.Errorf("the match does not read search_text_versions_search:\n%s", plan)
	}
	if !strings.Contains(plan, "search_text_versions_item_start") && !strings.Contains(plan, "search_text_versions_pkey") {
		t.Errorf("the test for a later version reads neither search_text_versions_item_start nor search_text_versions_pkey:\n%s", plan)
	}
	if !strings.Contains(plan, "(id = v.id)") {
		t.Errorf("the test for a later version does not look its item up in the index:\n%s", plan)
	}
}

func TestTextVersionsAtRefusesACutPastTheReach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	example := &TextVersionsNotReachedError{
		Cut:     time.Date(2026, 11, 19, 21, 0, 0, 0, time.UTC),
		Reach:   time.Date(2026, 11, 19, 20, 0, 0, 0, time.UTC),
		Reached: true,
	}
	if got, want := example.Error(), "the keyword table's fill has reached 2026-11-19T20:00:00.000000Z, before the cut 2026-11-19T21:00:00.000000Z"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	store := openMigratedTestStore(t, latestVersion)
	reach := databaseNow(t, store.Pool).UTC().Add(-time.Hour).Truncate(time.Microsecond)
	past := reach.Add(time.Microsecond)

	var refusal *TextVersionsNotReachedError
	if _, err := store.TextVersionsAt(ctx, reach, RoleStatementTimeout); !errors.As(err, &refusal) || refusal.Reached {
		t.Fatalf("TextVersionsAt with no cursor row = %v, want a refusal that has reached nothing", err)
	}
	if got, want := refusal.Error(), "the keyword table's fill has reached no time yet"; got != want {
		t.Errorf("Error() with no cursor row = %q, want %q", got, want)
	}
	if _, reached, err := store.TextVersionsReach(ctx); err != nil || reached {
		t.Fatalf("TextVersionsReach with no cursor row = reached %v, %v; want nothing reached", reached, err)
	}

	seedCoreWithADefaultAssignee(t, store)
	if _, err := store.Pool.Exec(ctx, `
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ('CORE', 1, 'project.created', '{"kind":"user","id":"alice"}', '{}', false, $1)`, past); err != nil {
		t.Fatalf("write an event the fill has not written: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into search_text_versions_fill (id, event_id, reach, rules) values (1, 0, $1, $2)`, reach, TextVersionsRules-1); err != nil {
		t.Fatalf("store the fill's cursor and reach: %v", err)
	}

	refusal = nil
	if _, err := store.TextVersionsAt(ctx, reach, RoleStatementTimeout); !errors.As(err, &refusal) || refusal.Reached {
		t.Fatalf("TextVersionsAt at the reach of a row of rules %d = %v, want a refusal that has reached nothing", TextVersionsRules-1, err)
	}
	if _, reached, err := store.TextVersionsReach(ctx); err != nil || reached {
		t.Fatalf("TextVersionsReach of a row of rules %d = reached %v, %v; want nothing reached", TextVersionsRules-1, reached, err)
	}
	if _, err := store.Pool.Exec(ctx, `update search_text_versions_fill set rules = $1`, TextVersionsRules); err != nil {
		t.Fatalf("record the rules the relation needs: %v", err)
	}

	_, err := store.TextVersionsAt(ctx, past, RoleStatementTimeout)
	wrapped := fmt.Errorf("search at %s: %w", past, err)
	refusal = nil
	if !errors.As(wrapped, &refusal) {
		t.Fatalf("TextVersionsAt one microsecond past the reach = %v, want *TextVersionsNotReachedError", err)
	}
	if !refusal.Reached || !refusal.Reach.Equal(reach) || !refusal.Cut.Equal(past) {
		t.Fatalf("the refusal = %+v, want the cut %s refused at the reach %s", *refusal, past, reach)
	}
	if got, want := refusal.Error(), "the keyword table's fill has reached "+reach.Format(textVersionsTestLayout)+
		", before the cut "+past.Format(textVersionsTestLayout); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}

	for _, cut := range []time.Time{reach.In(time.FixedZone("UTC-8", -8*60*60)), reach.Add(999 * time.Nanosecond)} {
		versions, err := store.TextVersionsAt(ctx, cut, RoleStatementTimeout)
		if err != nil {
			t.Fatalf("TextVersionsAt(%s) at the reach %s: %v", cut.Format(time.RFC3339Nano), reach, err)
		}
		if sql := versions.SQL(); !strings.Contains(sql, textVersionsLiteral(reach)) {
			t.Errorf("TextVersionsAt(%s).SQL() does not hold %s:\n%s", cut.Format(time.RFC3339Nano), textVersionsLiteral(reach), sql)
		}
	}

	if _, err := store.Pool.Exec(ctx, `update search_text_versions_fill set event_id = (select max(id) from events)`); err != nil {
		t.Fatalf("move the cursor past the event: %v", err)
	}
	if _, err := store.TextVersionsAt(ctx, past, RoleStatementTimeout); err != nil {
		t.Fatalf("TextVersionsAt one microsecond past the stored reach, with nothing left unwritten: %v", err)
	}
	computed, reached, err := store.TextVersionsReach(ctx)
	now := databaseNow(t, store.Pool)
	if err != nil || !reached || !computed.After(past) || !computed.Before(now) {
		t.Fatalf("TextVersionsReach with nothing left unwritten = %s, reached %v, %v; want a time after %s and before now",
			computed, reached, err, past)
	}
}

func pastTimeStore(t *testing.T) *Store {
	t.Helper()
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	return s
}

func cutAfter(t *testing.T, s *Store, start time.Time) time.Time {
	t.Helper()
	cut := start.Add(time.Millisecond)
	testwait.Eventually(t, "the database's clock to pass the cut and the margin", func() bool {
		return databaseNow(t, s.Pool).After(cut.Add(10 * s.TextVersionsReachMargin))
	})
	return cut
}

// A search is answered for a time after an index build of the server began, since the build writes no
// event: one of a search index, one of a migration outside a transaction, and one of a deferred index
// migration. Each is a real build, held at its first row by a predicate that waits for a session's
// lock, so no other transaction is open. Once it has ended, no session has its name, so none that the
// pool hands out is passed over.
//
// Negative controls: a query that passes over no build refuses each; one that leaves out a builder's
// key, or a builder that takes no name, refuses that one; a builder that gives its connection back to
// the pool leaves a session with the name.
func TestAnIndexBuildHoldsBackNoSearchAtAPastTime(t *testing.T) {
	t.Parallel()
	const index = "search_items_held"
	migration := func(version int) func(context.Context, *Store) error {
		return func(ctx context.Context, s *Store) error {
			if _, err := s.Pool.Exec(ctx, `delete from schema_migrations where version = $1`, version); err != nil {
				return err
			}
			set, err := pgmigrate.LoadBuilt(fstest.MapFS{fmt.Sprintf("migrations/%d_held.up.sql", version): {Data: []byte(
				"-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on search_items (kind) where held_kind(kind);")}}, "migrations")
			if err != nil {
				return err
			}
			ran, err := s.applyMigrationWith(ctx, s.locking, set, set[0])
			if err == nil && !ran {
				return errors.New("the migration was taken for an applied one")
			}
			return err
		}
	}
	const deferred = 20261221100612
	if !deferredIndexVersion(deferred) {
		t.Fatalf("%d is no deferred index migration", deferred)
	}
	for _, row := range []struct {
		name  string
		build func(context.Context, *Store) error
	}{
		{"a search index", func(ctx context.Context, s *Store) error {
			_, err := s.buildSearchIndexes(ctx, []SearchIndex{searchIndexOf(index, `USING btree (kind) WHERE held_kind(kind)`)})
			return err
		}},
		{"a migration outside a transaction", migration(29991231235959)},
		{"a deferred index migration", migration(deferred)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := pastTimeStore(t)
			seedSearchItemsExec(t, s, "a predicate that waits for a session's lock", `create function held_kind(k text) returns boolean language plpgsql immutable
				as $$ begin perform pg_advisory_xact_lock_shared(4242); return k = 'message'; end $$`)
			seedSearchItemsExec(t, s, "a row to index", `
				insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
				values ('message', 'held', now(), 'message', 'held', 'held', to_tsvector('english', 'held'))`)
			holder := connectForTest(t, ctx, s)
			if _, err := holder.Exec(ctx, `select pg_advisory_lock(4242)`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- row.build(ctx, s) }()
			started := testwait.UntilBeforeAnswer(t, "the build to wait at its first row", "the build", done, func() (*time.Time, bool) {
				var started *time.Time
				if err := s.Pool.QueryRow(ctx, `select min(a.xact_start) from pg_stat_activity a join pg_locks l on l.pid = a.pid
					where a.datname = current_database() and l.locktype = 'advisory' and not l.granted
					  and a.query ilike '%create index concurrently%`+index+`%'`).Scan(&started); err != nil {
					t.Fatal(err)
				}
				return started, started != nil
			})
			cut := cutAfter(t, s, *started)
			if _, err := s.TextVersionsAt(ctx, cut, time.Minute); err != nil {
				t.Errorf("a search at %s beside a build that began at %s: %v, want an answer", cut, started, err)
			}
			var oldest *time.Time
			var hidden bool
			if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, "UPDATE").Scan(&oldest, &hidden); err != nil || hidden || oldest != nil {
				t.Errorf("beside the build the oldest transaction that may update an event began at %v (hidden %v, %v), want none", oldest, hidden, err)
			}
			if _, err := holder.Exec(ctx, `select pg_advisory_unlock(4242)`); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the build", done); err != nil {
				t.Fatalf("the build: %v", err)
			}
			if _, valid, found := indexValidity(t, s, index); !found || !valid {
				t.Errorf("after the build its index stands: %v, valid: %v, want both", found, valid)
			}
			testwait.Eventually(t, "the build's session to end, so that none has its name", func() bool {
				var named int
				if err := s.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`,
					MaintenanceIndexBuildApplication).Scan(&named); err != nil {
					t.Fatal(err)
				}
				return named == 0
			})
		})
	}
}

// A transaction that has the name of an index build without one of the builds' keys, or a key without
// the name, still ends the reach at its start, since it may write an event that carries that time. So
// does one with the name and a key in shared mode or the key of another maintenance task, and so does
// a migration in a transaction, which holds the runner's key. Only the name and a key together are a
// build.
//
// Negative controls: a query that asks for the name alone, for a key alone, or for a key in any mode,
// answers a reach after the start of the transaction that has it.
func TestOnlyTheNameAndAKeyTogetherAreAnIndexBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := pastTimeStore(t)
	named := `set local application_name = ` + QuoteLiteral(MaintenanceIndexBuildApplication)
	key := func(key int64) string { return fmt.Sprintf(`select pg_advisory_xact_lock(%d)`, key) }
	requireReach := func(what string, tx pgx.Tx, passedOver bool) {
		t.Helper()
		var start time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		_, err := s.TextVersionsAt(ctx, cutAfter(t, s, start), time.Minute)
		if passedOver {
			if err != nil {
				t.Errorf("a search after the start of %s: %v, want an answer", what, err)
			}
			return
		}
		if refused := (*TextVersionsNotReachedError)(nil); !errors.As(err, &refused) || refused.Reach.After(start) {
			t.Errorf("a search after the start of %s: %v, want a refusal that names a reach no later than %s", what, err, start)
		}
	}
	for _, row := range []struct {
		what       string
		statements []string
		passedOver bool
	}{
		{what: "a transaction with the name alone", statements: []string{named}},
		{what: "a transaction with the search index build's key alone", statements: []string{key(SearchIndexLockKey)}},
		{what: "a transaction with the migration runner's key alone", statements: []string{key(migrationLockKey)}},
		{what: "a transaction with the deferred index key alone", statements: []string{key(deferredIndexKey)}},
		{what: "a transaction with the name and a key in shared mode", statements: []string{named, fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d)`, SearchIndexLockKey)}},
		{what: "a transaction with the name and the index retirement's key", statements: []string{named, key(IndexRetirementLockKey)}},
		{what: "a transaction with the name and a key", statements: []string{named, key(SearchIndexLockKey)}, passedOver: true},
	} {
		other, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range row.statements {
			if _, err := other.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %s: %v", row.what, statement, err)
			}
		}
		requireReach(row.what, other, row.passedOver)
		if err := other.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.inMigrationLockTx(ctx, func(_ context.Context, tx pgx.Tx) error {
		requireReach("a migration in a transaction", tx, false)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A search index build that finds another process's build running gives its connection back to the
// pool as it took it, without the name of a build.
//
// Negative control: a build that takes the name before the key leaves it on the connection.
func TestASearchIndexBuildThatFindsAnotherLeavesNoNameOnItsConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	s, backend := singleConnection(t, database)
	if _, err := connectForTest(t, ctx, database).Exec(ctx, `select pg_advisory_lock($1)`, SearchIndexLockKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BuildSearchIndexes(ctx); !errors.Is(err, ErrSearchIndexBuildHeld) {
		t.Fatalf("the build beside another one = %v, want %v", err, ErrSearchIndexBuildHeld)
	}
	var pid uint32
	var name string
	if err := s.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('application_name')`).Scan(&pid, &name); err != nil {
		t.Fatal(err)
	}
	if pid != backend || name == MaintenanceIndexBuildApplication {
		t.Errorf("after the refused build the pool hands out backend %d under the name %q, want the build's own, %d, without the name of a build", pid, name, backend)
	}
}

func TestAVersionRowAnswersItsWholeVector(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	if _, err := store.Pool.Exec(ctx, `
		with issues as (
		       insert into issues (key, project_key, number, title, created_by, rank)
		       select 'CORE-' || n, 'CORE', n, 'Rotate the signing key, step ' || n, '{"kind":"user","id":"alice"}', n::text
		         from generate_series(1, 4) as n
		       returning key),
		     specs as (
		       insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		       select key, 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from issues
		       returning id, issue_key)
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 1, '# Rotate the signing key' || chr(10) || chr(10) || 'The old signing key of ' || issue_key ||
		              ' expires on Friday. Rotate it in staging, then in production.', '[]'
		  from specs`); err != nil {
		t.Fatalf("seed the issues and their specs: %v", err)
	}
	const comment = "7f6ac2b4-5b0a-4c1e-9a43-2d2c6f1d1e01"
	started := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	if _, err := store.Pool.Exec(ctx, `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from,
		                                  spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.key, 'CORE', i.number, i.number, $1::timestamptz, i.title, 'event', a.id, v.number,
		       case when i.key in ('CORE-1', 'CORE-4') then ts_filter(w.whole, '{a}') || strip(v.search) else w.whole end
		  from issues i
		  join artifacts a on a.issue_key = i.key and a.is_primary
		  join artifact_versions v on v.artifact_id = a.id,
		       lateral (select issue_search_vector(i.key, i.title, v.markdown) as whole) w
		union all
		select 'comment', $2, 'CORE-1', 'CORE', 5, 5, $1, b.body, 'event', null, null, to_tsvector('english', b.body)
		  from (select 'The old signing key expires on Friday.' as body) b`, started, comment); err != nil {
		t.Fatalf("write the keyword versions: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into search_text_versions_fill (id, event_id, rules) values (1, 0, $1)`, TextVersionsRules); err != nil {
		t.Fatalf("write the fill's cursor row: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into search_text_versions_spec (id, event_seq, spec_vector, spec_vector_bytes, fill_token)
		select v.id, v.event_seq, m.mark, case when m.mark = 'version' then pg_column_size(a.search) end,
		       (select f.token from search_text_versions_fill f where f.id = 1)
		  from (values ('CORE-1', 'version'), ('CORE-2', 'row'), ('CORE-4', 'version')) as m (id, mark)
		  join search_text_versions v on v.kind = 'issue' and v.id = m.id
		  join artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version`); err != nil {
		t.Fatalf("mark the issue versions: %v", err)
	}

	type vectors struct {
		stored, whole string
		recomposes    bool
	}
	want := map[string]vectors{}
	rows, err := store.Pool.Query(ctx, `
		select v.kind || '/' || v.id, v.search::text, w.whole::text,
		       coalesce(w.whole = ts_filter(w.whole, '{a}') || setweight(a.search, 'C'), false)
		  from search_text_versions v
		  left join issues i on v.kind = 'issue' and i.key = v.id
		  left join artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version,
		       lateral (select case when v.kind = 'issue' then issue_search_vector(i.key, i.title, a.markdown) else v.search end as whole) w`)
	if err != nil {
		t.Fatalf("read the versions' vectors: %v", err)
	}
	for rows.Next() {
		var item string
		var read vectors
		if err := rows.Scan(&item, &read.stored, &read.whole, &read.recomposes); err != nil {
			t.Fatalf("scan a version's vectors: %v", err)
		}
		want[item] = read
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions' vectors: %v", err)
	}
	for _, item := range []string{"issue/CORE-1", "issue/CORE-4"} {
		if read := want[item]; !read.recomposes || read.stored == read.whole {
			t.Fatalf("the fixture's %s: its whole vector recomposes from its spec version's: %v; it stores %s, its whole vector is %s; want a narrowed row that recomposes",
				item, read.recomposes, read.stored, read.whole)
		}
	}
	for _, item := range []string{"issue/CORE-2", "issue/CORE-3", "comment/" + comment} {
		if read := want[item]; read.stored != read.whole {
			t.Fatalf("the fixture's %s stores %s and its whole vector is %s; want it whole", item, read.stored, read.whole)
		}
	}
	if tag, err := store.Pool.Exec(ctx, `
		delete from artifact_versions v using artifacts a where a.id = v.artifact_id and a.issue_key = 'CORE-4'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete CORE-4's spec version: %v (%d rows)", err, tag.RowsAffected())
	}

	got := map[string][2]string{}
	read, err := store.Pool.Query(ctx, `select v.kind || '/' || v.id, v.search::text, v.match_search::text from `+
		TextVersions{Cut: started.Add(time.Hour)}.SQL()+` v`)
	if err != nil {
		t.Fatalf("read the relation: %v", err)
	}
	for read.Next() {
		var item, search, match string
		if err := read.Scan(&item, &search, &match); err != nil {
			t.Fatalf("scan a version of the relation: %v", err)
		}
		got[item] = [2]string{search, match}
	}
	if err := read.Err(); err != nil {
		t.Fatalf("read the relation: %v", err)
	}
	for _, row := range []struct {
		item, what    string
		search, match string
	}{
		{"issue/CORE-1", "an issue version marked 'version'", want["issue/CORE-1"].whole, want["issue/CORE-1"].stored},
		{"issue/CORE-2", "an issue version marked 'row'", want["issue/CORE-2"].stored, want["issue/CORE-2"].stored},
		{"issue/CORE-3", "an unmarked issue version", want["issue/CORE-3"].stored, want["issue/CORE-3"].stored},
		{"comment/" + comment, "a comment's version", want["comment/"+comment].stored, want["comment/"+comment].stored},
		{"issue/CORE-4", "an issue version marked 'version' whose spec version's row is gone", want["issue/CORE-4"].stored, want["issue/CORE-4"].stored},
	} {
		answered, held := got[row.item]
		switch {
		case !held:
			t.Errorf("%s, %s: the relation holds no version of it", row.what, row.item)
		case answered[0] != row.search:
			t.Errorf("%s, %s: the relation's search is %s, want %s", row.what, row.item, answered[0], row.search)
		case answered[1] != row.match:
			t.Errorf("%s, %s: the relation's match_search is %s, want %s", row.what, row.item, answered[1], row.match)
		}
	}
}
