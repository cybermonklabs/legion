//go:build testhooks

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oldPlacesCutVersion       = 20270102062300
	storedKeptTuples          = `select count(*)::text from graph_tuples where kind in ('kept_by', 'kept_text_sum')`
	everyAgreement            = `select jsonb_agg(to_jsonb(held) order by id)::text from agreements held`
	everyTupleBesideKeptOnes  = `select jsonb_agg(to_jsonb(held) order by seq)::text from graph_tuples held where kind not in ('kept_by', 'kept_text_sum') and from_kind <> 'attribute'`
	endedStepsOfOld           = `select string_agg(table_name, ' ' order by table_name) from key_fills where table_name in ('answer_agreements', 'decision_keeps') and done_at is not null`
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
	contentExec(t, database, `update agreements set agreed_at = agreed_at where login = 'alice' and block_id = 'd2' and text_sha256 = 'A'`)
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
	contentWant(t, database, `select text_sha256 from decision_keeps where block_id = 'd2'`, "A")
	contentWant(t, database, endedStepsOfOld, "answer_agreements decision_keeps")
	agreements, tuples := readText(t, database, everyAgreement), readText(t, database, everyTupleBesideKeptOnes)

	if err := database.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}

	for what, query := range map[string]string{
		"relations":               `select string_agg(relname, ' ') from pg_class where relnamespace = 'public'::regnamespace and relname ~ 'decision_keeps|answer_agreements'`,
		"functions and triggers":  functionsAndTriggersOfOld,
		"functions that name one": `select string_agg(proname, ' ') from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ 'decision_keeps|answer_agreements|kept_text_sum|''kept_by'''`,
		"views that name one":     `select string_agg(viewname, ' ') from pg_views where schemaname = 'public' and definition ~ 'decision_keeps|answer_agreements'`,
		"policies that name one":  `select string_agg(policyname, ' ') from pg_policies where concat(qual, with_check) ~ 'decision_keeps|answer_agreements'`,
	} {
		if left := readText(t, database, query); left != "null" {
			t.Errorf("%s are left: %s", what, left)
		}
	}
	contentWant(t, database, storedKeptTuples, "0")
	contentWant(t, database, endedStepsOfOld, "answer_agreements decision_keeps")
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
		{"the old row has other words", `update decision_keeps set text_sha256 = 'Z' where block_id = 'd1'`, 1},
		{"the old row has another version", `update decision_keeps set changed_version = changed_version + 1 where block_id = 'd1'`, 1},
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

			changeRow(t, database, `alter table decision_keeps disable trigger user; delete from decision_keeps;
				insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
				select distinct on (artifact_id, block_id) artifact_id, block_id, text_sha256, changed_version, login, agreed_at
				from agreements where artifact_id is not null order by artifact_id, block_id, agreed_at desc, id desc;
				alter table decision_keeps enable trigger user`)
			if err := database.Migrate(testwait.Context(t)); err != nil {
				t.Fatalf("the migration once both say the same: %v", err)
			}
			contentWant(t, database, storedKeptTuples, "0")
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
