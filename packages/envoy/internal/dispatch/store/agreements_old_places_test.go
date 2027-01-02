//go:build testhooks

package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oldPlacesCutVersion       = 20270102062300
	oldPlacesKeptTuplesGone   = oldPlacesCutVersion + 2
	storedKeptTuples          = `select count(*)::text from graph_tuples where kind in ('kept_by', 'kept_text_sum')`
	everyAgreement            = `select jsonb_agg(to_jsonb(held) order by id)::text from agreements held`
	everyTupleBesideKeptOnes  = `select jsonb_agg(to_jsonb(held) order by seq)::text from graph_tuples held where kind not in ('kept_by', 'kept_text_sum') and from_kind <> 'attribute'`
	everyOldRow               = `select jsonb_agg(to_jsonb(held) order by block_id)::text from decision_keeps held`
	functionsAndTriggersOfOld = `select string_agg(name, ' ' order by name) from (
		select tgname::text as name from pg_trigger where not tgisinternal and (tgname ~ 'old_decision|decision_keeps' or tgrelid = to_regclass('public.decision_keeps'))
		union all select proname::text from pg_proc where pronamespace = 'public'::regnamespace and proname ~ 'old_decision|decision_keeps|agreement_actor') held`
)

func openAgreedDecisions(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, migrationBefore(t, oldPlacesCutVersion))
	seedAgreementQuestions(t, database)
	contentExec(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'block', ref_key || '#d' || n, 'decision', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0 from artifacts, generate_series(1, 5) n where id = $1`, agreementDocument)
	contentExec(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'block', ref_key || '#d1', 'decided_by', 'value', 'user:carol', now(), '{"kind":"user","id":"carol"}', 0, true from artifacts where id = $1`, agreementDocument)
	contentExec(t, database, `insert into agreements (login, ask_id, answer_event_id, answer_at, agreed_at) values ('alice', $1, 7, now(), now())`, agreementQuestion(1))
	for _, agreed := range []struct{ login, block, words string }{
		{"alice", "d1", "A"}, {"bob", "d1", "A"}, {"alice", "d2", "A"}, {"alice", "d2", "B"}, {"bob", "d3", "A"}, {"carol", "d4", "A"}, {"carol", "d5", "A"}, {"carol", "heading", "A"},
	} {
		contentExec(t, database, `insert into agreements (login, artifact_id, block_id, text_sha256, changed_version, agreed_at) values ($1, $2, $3, $4, 1, clock_timestamp())`,
			agreed.login, agreementDocument, agreed.block, agreed.words)
	}
	contentExec(t, database, `delete from agreements where block_id = 'd3'`)
	contentExec(t, database, `update graph_nodes set state = 'gone' where kind = 'block' and id like '%#d4'`)
	contentExec(t, database, `update graph_nodes set supertag = 'callout' where kind = 'block' and id like '%#d5'`)
	return database
}

func TestTheOldPlacesOfAnAgreementAreGone(t *testing.T) {
	t.Parallel()
	database := openAgreedDecisions(t)
	contentWant(t, database, `select string_agg(distinct right(from_id, 2) || ' ' || kind, ', ' order by right(from_id, 2) || ' ' || kind) from graph_tuples where kind in ('kept_by', 'kept_text_sum')`,
		"d1 kept_by, d1 kept_text_sum, d2 kept_by, d2 kept_text_sum, d3 kept_by, d3 kept_text_sum, d4 kept_by, d4 kept_text_sum, d5 kept_by, d5 kept_text_sum")
	contentWant(t, database, `select string_agg(block_id, ' ' order by block_id) from decision_keeps`, "d1 d2 d4 d5 heading")
	contentWant(t, database, `select string_agg(table_name, ' ' order by table_name) from key_fills where table_name ~ 'decision_keeps|answer_agreements'`, "answer_agreements decision_keeps")
	agreements, tuples := readText(t, database, everyAgreement), readText(t, database, everyTupleBesideKeptOnes)

	if err := database.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	for what, query := range map[string]string{
		"relations":               `select string_agg(relname, ' ') from pg_class where relnamespace = 'public'::regnamespace and relname ~ 'decision_keeps|answer_agreements'`,
		"functions and triggers":  functionsAndTriggersOfOld,
		"rows of the key fill":    `select string_agg(table_name, ' ') from key_fills where table_name ~ 'decision_keeps|answer_agreements'`,
		"functions that name one": `select string_agg(proname, ' ') from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ 'decision_keeps|answer_agreements|kept_text_sum|''kept_by'''`,
		"views that name one":     `select string_agg(viewname, ' ') from pg_views where schemaname = 'public' and definition ~ 'decision_keeps|answer_agreements'`,
		"policies that name one":  `select string_agg(policyname, ' ') from pg_policies where concat(qual, with_check) ~ 'decision_keeps|answer_agreements'`,
	} {
		if left := readText(t, database, query); left != "null" {
			t.Errorf("%s are left: %s", what, left)
		}
	}
	contentWant(t, database, storedKeptTuples, "0")
	if after := readText(t, database, everyAgreement); after != agreements {
		t.Errorf("the agreements are\n%s\nwant them as they were\n%s", after, agreements)
	}
	if after := readText(t, database, everyTupleBesideKeptOnes); after != tuples {
		t.Errorf("the other tuples are\n%s\nwant them as they were\n%s", after, tuples)
	}
	changeRow(t, database, `delete from artifacts where id = $1`, agreementDocument)
	contentWant(t, database, `select string_agg(login, ' ') from agreements`, "alice")
}

func TestTheOldPlacesStayWhereTheyDifferFromTheAgreements(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, apart string
		differ      int
	}{
		{"the old row names another person", `update decision_keeps set kept_by = 'mallory' where block_id = 'd1'`, 1},
		{"the old row has another time", `update decision_keeps set kept_at = kept_at + interval '1 microsecond' where block_id in ('d1', 'd2')`, 2},
		{"an agreement has no old row", `delete from decision_keeps where block_id = 'd1'`, 1},
		{"no agreement explains the old row", `insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) values ('` + agreementDocument + `', 'd3', 'A', 1, 'bob', now())`, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openAgreedDecisions(t)
			changeRow(t, database, `alter table decision_keeps disable trigger user; `+test.apart+`; alter table decision_keeps enable trigger user`)
			state := func() string {
				return strings.Join([]string{readText(t, database, everyAgreement), readText(t, database, everyOldRow), readText(t, database, storedKeptTuples), readText(t, database, functionsAndTriggersOfOld)}, "\n")
			}
			before := state()
			err := database.Migrate(testwait.Context(t))
			if want := fmt.Sprintf("differ for %d decisions", test.differ); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("the migration ends with %v, want a refusal that says %q", err, want)
			}
			if after := state(); after != before {
				t.Errorf("the refused migration leaves\n%s\nwant\n%s", after, before)
			}
		})
	}
}

func TestTheOldPlacesGoWhileTheKeyFillRuns(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"artifacts", "asks", "agreements"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openAgreedDecisions(t)
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return inReplicaRole(ctx, tx, `update artifacts set subject_project = null`, `update asks set project_key = null`, `update agreements set project_key = null`, `update decision_keeps set project_key = null`)
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select count(*)::text from agreements where project_key is null`, "8")
			fills := rowSecurityKeyFills()
			at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == step })
			migrated := false
			fills[at].around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
				if !migrated && readText(t, database, `select exists (select from key_fills where table_name = '`+step+`' and filled > 0 and done_at is null)::text`) == "true" {
					migrated = true
					if err := database.Migrate(ctx); err != nil {
						t.Errorf("the migrations between two batches of the step %s: %v", step, err)
					}
				}
				return batch()
			}
			if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, fills); err != nil {
				t.Fatal(err)
			}
			if !migrated {
				t.Fatalf("the migrations never met the step %s", step)
			}
			if left, err := keyFillsLeft(ctx, database.Pool); err != nil || len(left) != 0 {
				t.Errorf("the key fill leaves %q (%v), want nothing", left, err)
			}
			contentWant(t, database, `select coalesce(stopped_because, 'no stop') from key_fill_control`, "no stop")
			contentWant(t, database, `select count(*)::text from agreements where project_key is null`, "0")
		})
	}
}

const reviewerActs = `
insert into projects (key, name, default_assignee) values ('PP', 'PP', 'alice');
insert into issues (key, project_key, number, title, created_by, rank) select 'PP-' || n, 'PP', n, 't', '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 2) n;
insert into artifacts (id, issue_key, project_key, name, slug, kind, is_primary, created_by)
select ('00000000-0000-0000-0000-00000000000' || n)::uuid, 'PP-' || n, 'PP', 'spec', 'spec', 'doc', true, '{"kind":"user","id":"alice"}' from generate_series(1, 2) n;
insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
select 'block', a.ref_key || '#d' || b, 'decision', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from artifacts a, generate_series(1, 9) b;

create table wanted (login text, artifact_id uuid, block_id text, text_sha256 text, agent text, primary key (login, artifact_id, block_id, text_sha256));

create function actor_of(person text, agent text) returns jsonb language sql as $$
  select jsonb_build_object('kind', 'user', 'id', person) || case when agent is null then '{}'
    else jsonb_build_object('act', jsonb_build_object(case when agent like 'token%' then 'token_id' else 'session' end, agent)) end $$;

create function want_agreement(person text, document uuid, block text, words text, agent text) returns void language sql as $$
  insert into wanted values (person, document, block, words, agent)
  on conflict (login, artifact_id, block_id, text_sha256) do update set agent = case when wanted.agent is null then null else excluded.agent end $$;

create function older_agrees(issue int, block text, person text, words text, agent text, version int default 1) returns void language plpgsql as $$
declare
  document artifacts;
  address text;
  moment timestamptz;
  event bigint;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  moment := clock_timestamp();
  select * into document from artifacts where issue_key = 'PP-' || issue;
  address := document.ref_key || '#' || block;
  if block like 'd%' then
    insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
    values ('person', person, 'person', 'project', 'live', moment, actor_of(person, agent), 0) on conflict (kind, id) do nothing;
  end if;
  insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) values (document.id, block, words, version, person, moment)
  on conflict (artifact_id, block_id) do update
    set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at;
  insert into events (issue_key, seq, type, actor, payload, notify, created_at)
  select 'PP-' || issue, coalesce(max(seq), 0) + 1, 'decision.kept', actor_of(person, agent),
    jsonb_build_object('artifact_id', document.id, 'block_id', block, 'changed_version', version), false, moment
  from events where issue_key = 'PP-' || issue returning id into event;
  if block like 'd%' then
    insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
    select 'block', address, 'kept_by', 'person', link.to_id, moment, actor_of(person, agent), event, false
    from (select distinct on (to_id) to_id, asserted from graph_tuples where from_kind = 'block' and from_id = address and kind = 'kept_by' order by to_id, seq desc) link
    where link.asserted and link.to_id <> person;
    insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
      ('block', address, 'kept_by', 'person', person, moment, actor_of(person, agent), event, true),
      ('block', address, 'kept_text_sum', 'value', words, moment, actor_of(person, agent), event, true);
  end if;
  perform want_agreement(person, document.id, block, words, agent);
end $$;

create function older_restores(issue int, block text, person text, moment timestamptz) returns void language plpgsql as $$
declare
  document artifacts;
begin
  select * into document from artifacts where issue_key = 'PP-' || issue;
  insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
  values ('person', person, 'person', 'project', 'live', moment, actor_of(person, null), 0) on conflict (kind, id) do nothing;
  insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  values ('block', document.ref_key || '#' || block, 'kept_by', 'person', person, moment, actor_of(person, null), 0, true);
  insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) values (document.id, block, '', 3, person, moment)
  on conflict (artifact_id, block_id) do update
    set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version, kept_by = excluded.kept_by, kept_at = excluded.kept_at;
  perform want_agreement(person, document.id, block, '', null);
end $$;

create function newer_agrees(issue int, block text, person text, words text, agent text) returns void language plpgsql as $$
declare
  document uuid;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  select id into document from artifacts where issue_key = 'PP-' || issue;
  insert into agreements as held (login, artifact_id, block_id, text_sha256, changed_version, agreed_at, token_id, session)
  values (person, document, block, words, 1, clock_timestamp(), case when agent like 'token%' then agent end, case when agent not like 'token%' then agent end)
  on conflict (login, artifact_id, block_id, text_sha256) do update set
    token_id = case when held.token_id is null and held.session is null then null else excluded.token_id end,
    session = case when held.token_id is null and held.session is null then null else excluded.session end,
    agreed_at = case when (held.token_id is not null or held.session is not null) and excluded.token_id is null and excluded.session is null then excluded.agreed_at else held.agreed_at end;
  perform want_agreement(person, document, block, words, agent);
end $$;

create function takes_back(issue int, block text, person text, agent text) returns void language plpgsql as $$
declare
  document uuid;
begin
  perform from issues where key = 'PP-' || issue for no key update;
  select id into document from artifacts where issue_key = 'PP-' || issue for key share;
  delete from agreements g where g.login = person and g.artifact_id = document and g.block_id = block
    and (agent is null or g.token_id is not null or g.session is not null);
  delete from wanted w where w.login = person and w.artifact_id = document and w.block_id = block and (takes_back.agent is null or w.agent is not null);
end $$;
create view agreement_faults as
with places as (
  select n.id as address, a.id as artifact_id, split_part(n.id, '#', 2) as block_id
  from graph_nodes n join artifacts a on a.ref_key = split_part(n.id, '#', 1)
  where n.kind = 'block' and n.supertag = 'decision'
), links as (
  select distinct on (from_id, to_id) from_id as address, to_id as login, asserted, coalesce(writer -> 'act' ->> 'token_id', writer -> 'act' ->> 'session') as agent
  from graph_tuples, coalesce(who, public.dispatch_event_actor(source_event)) writer where from_kind = 'block' and kind = 'kept_by' order by from_id, to_id, seq desc
), words as (
  select distinct on (from_id) from_id as address, case when asserted then to_id end as text_sha256
  from graph_tuples where from_kind = 'block' and kind = 'kept_text_sum' order by from_id, seq desc
)
select 'an agreement is lost, or one stands that nobody made' as fault, coalesce(w.login, g.login) || ' ' || coalesce(w.block_id, g.block_id) || ' ' || coalesce(w.text_sha256, g.text_sha256) as at
from wanted w full join (select * from agreements where artifact_id is not null) g using (login, artifact_id, block_id, text_sha256)
where w.login is null or g.id is null
union all
select 'an agreement names another maker', w.login || ' ' || w.block_id || ' ' || w.text_sha256
from wanted w join agreements g using (login, artifact_id, block_id, text_sha256) where coalesce(g.token_id, g.session) is distinct from w.agent
union all
select 'an old row names no agreement', k.block_id || ' ' || k.kept_by || ' ' || k.text_sha256
from decision_keeps k where not exists (select from agreements g
  where (g.login, g.artifact_id, g.block_id, g.text_sha256, g.changed_version, g.agreed_at) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256, k.changed_version, k.kept_at))
union all
select 'an agreement has no old row', g.block_id || ' ' || g.login
from agreements g where g.artifact_id is not null and not exists (select from decision_keeps k where (k.artifact_id, k.block_id) = (g.artifact_id, g.block_id))
union all
select 'the links name other people than the old row', p.address
from places p left join decision_keeps k using (artifact_id, block_id)
where array(select l.login from links l where l.address = p.address and l.asserted) is distinct from array_remove(array[k.kept_by], null)
union all
select 'the link names another maker than the agreement', p.address
from places p join decision_keeps k using (artifact_id, block_id) join links l on (l.address, l.login) = (p.address, k.kept_by) and l.asserted
join agreements g on (g.login, g.artifact_id, g.block_id, g.text_sha256) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256)
where l.agent is distinct from coalesce(g.token_id, g.session)
union all
select 'the value is another text than the old row has', p.address
from places p left join decision_keeps k using (artifact_id, block_id) left join words w on w.address = p.address
where w.text_sha256 is distinct from nullif(k.text_sha256, '')
union all
select 'a link names a person without a node', l.login from links l where not exists (select from graph_nodes n where n.kind = 'person' and n.id = l.login)
union all
select 'a heading has a link', address from links where address like '%#h%';
`

const reviewerDisorder = `
create function reviewer_repeats(issue int, block text, person text, words text) returns void language sql as $$
  select from issues where key = 'PP-' || issue for no key update;
  update agreements g set token_id = token_id, session = session, agreed_at = agreed_at from artifacts a
  where a.issue_key = 'PP-' || issue and g.artifact_id = a.id and g.block_id = block and g.login = person and g.text_sha256 = words $$;
create function reviewer_node(issue int, block text, tag text, condition text) returns void language sql as $$
  select from issues where key = 'PP-' || issue for no key update;
  update graph_nodes n set supertag = tag, state = condition from artifacts a
  where a.issue_key = 'PP-' || issue and n.kind = 'block' and n.id = a.ref_key || '#' || block $$;`

func reviewerComparison(t *testing.T) string {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/20270102062300_agreements_old_places_cut.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(text), "do $$ declare apart bigint; begin")
	block, _, ends := strings.Cut(rest, "end $$;")
	if !found || !ends {
		t.Fatal("the comparison is not where this test looks for it")
	}
	return "do $$ declare apart bigint; begin" + block + "end $$;"
}

func TestReviewerAnyHistoryCrossesTheDeletion(t *testing.T) {
	t.Parallel()
	for run := range 12 {
		t.Run(fmt.Sprint(run), func(t *testing.T) {
			t.Parallel()
			const connections, rounds, actsOfARound = 6, 5, 60
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, migrationBefore(t, oldPlacesCutVersion))
			execScript(t, ctx, database, "load the acts", reviewerActs+reviewerDisorder)
			seed := uint64(time.Now().UnixNano())
			random := rand.New(rand.NewPCG(seed, uint64(run)))
			pick := func(of ...string) string { return of[random.IntN(len(of))] }
			for range rounds {
				queue := make(chan string, actsOfARound)
				for range actsOfARound {
					one := func() string {
						issue, block, person := 1+random.IntN(2), pick("d1", "d2", "d3", "d4", "h1", "h2"), pick("p1", "p2", "p3", "p4")
						words, agent := pick("A", "B", "C"), pick("null", "'session-a'", "'token-a'")
						switch random.IntN(12) {
						case 0, 1, 2:
							return fmt.Sprintf(`select older_agrees(%d, '%s', '%s', '%s', %s, %d);`, issue, block, person, words, agent, 1+random.IntN(3))
						case 3, 4, 5:
							return fmt.Sprintf(`select newer_agrees(%d, '%s', '%s', '%s', %s);`, issue, block, person, words, agent)
						case 6, 7:
							return fmt.Sprintf(`select takes_back(%d, '%s', '%s', %s);`, issue, block, person, agent)
						case 8, 9, 10:
							return fmt.Sprintf(`select reviewer_repeats(%d, '%s', '%s', '%s');`, issue, block, person, words)
						default:
							return fmt.Sprintf(`select reviewer_node(%d, '%s', '%s', '%s');`, issue, block, pick("decision", "decision", "callout", "paragraph"), pick("live", "gone"))
						}
					}
					act := one()
					if random.IntN(4) == 0 {
						act = "begin; " + act + one() + " commit;"
					}
					queue <- act
				}
				close(queue)
				var group errgroup.Group
				for range connections {
					group.Go(func() error {
						for act := range queue {
							if err := runScript(ctx, database, act); err != nil {
								if strings.Contains(err.Error(), "40P01") {
									_ = runScript(ctx, database, "rollback")
									continue
								}
								return fmt.Errorf("%s: %w", act, err)
							}
						}
						return nil
					})
				}
				if err := group.Wait(); err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
			}
			if run%3 == 0 {
				contentExec(t, database, `delete from artifacts where issue_key = 'PP-2'`)
			}
			if run%3 == 1 {
				contentExec(t, database, `update artifacts set project_key = project_key, name = name || ' moved' where issue_key = 'PP-2'`)
			}
			t.Logf("seed %d: %s", seed, readText(t, database, `select format('%s agreements, %s old rows, %s links, %s values, %s old rows with words older than the newest agreement, %s links from blocks that are no decision now, %s from a document that is gone',
				(select count(*) from agreements), (select count(*) from decision_keeps),
				(select count(*) from graph_tuples where kind = 'kept_by'), (select count(*) from graph_tuples where kind = 'kept_text_sum'),
				(select count(*) from decision_keeps k where k.kept_at < (select max(agreed_at) from agreements g where (g.artifact_id, g.block_id) = (k.artifact_id, k.block_id))),
				(select count(*) from graph_tuples t where kind = 'kept_by' and not exists (select from graph_nodes n where n.kind = 'block' and n.id = t.from_id and n.supertag = 'decision')),
				(select count(*) from graph_tuples t where kind = 'kept_by' and not exists (select from artifacts a where a.ref_key = split_part(t.from_id, '#', 1))))`))

			comparison := reviewerComparison(t)
			for _, fault := range []string{
				``,
				`update decision_keeps set text_sha256 = text_sha256 || 'x' where ctid = (select min(ctid) from decision_keeps)`,
				`update decision_keeps k set text_sha256 = g.text_sha256 from agreements g where k.ctid = (select min(k.ctid) from decision_keeps k join agreements g using (artifact_id, block_id) where k.text_sha256 <> g.text_sha256) and (g.artifact_id, g.block_id) = (k.artifact_id, k.block_id) and g.text_sha256 <> k.text_sha256`,
				`update decision_keeps set changed_version = changed_version + 1 where ctid = (select min(ctid) from decision_keeps)`,
				`update decision_keeps set kept_by = 'mallory' where ctid = (select min(ctid) from decision_keeps)`,
				`update decision_keeps set kept_at = kept_at - interval '1 microsecond' where ctid = (select min(ctid) from decision_keeps)`,
				`delete from decision_keeps where ctid = (select min(ctid) from decision_keeps)`,
				`insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at) select artifact_id, 'nowhere', text_sha256, changed_version, kept_by, kept_at from decision_keeps limit 1`,
				`delete from agreements g using decision_keeps k where k.ctid = (select min(ctid) from decision_keeps) and (g.login, g.artifact_id, g.block_id, g.text_sha256) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256)`,
				`update agreements g set agreed_at = agreed_at - interval '1 second' from decision_keeps k where k.ctid = (select min(ctid) from decision_keeps) and (g.login, g.artifact_id, g.block_id, g.text_sha256) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256)`,
			} {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if fault != "" {
					if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
						t.Fatal(err)
					}
					tag, err := tx.Exec(ctx, fault)
					if err != nil {
						t.Fatalf("%s: %v", fault, err)
					}
					if tag.RowsAffected() == 0 {
						t.Logf("seed %d: no row for the fault %s", seed, fault)
						_ = tx.Rollback(ctx)
						continue
					}
				}
				_, err = tx.Exec(ctx, comparison)
				if fault == "" && err != nil {
					t.Errorf("seed %d: the comparison stops on a healthy history: %v", seed, err)
				}
				if fault != "" && (err == nil || !strings.Contains(err.Error(), "differ for 1 decisions")) {
					t.Errorf("seed %d: with the fault %s the comparison says %v", seed, fault, err)
				}
				_ = tx.Rollback(ctx)
			}

			agreements, tuples := readText(t, database, everyAgreement), readText(t, database, everyTupleBesideKeptOnes)
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			contentWant(t, database, storedKeptTuples, "0")
			if after := readText(t, database, everyAgreement); after != agreements {
				t.Errorf("seed %d: the agreements changed", seed)
			}
			if after := readText(t, database, everyTupleBesideKeptOnes); after != tuples {
				t.Errorf("seed %d: another tuple changed", seed)
			}
		})
	}
}
