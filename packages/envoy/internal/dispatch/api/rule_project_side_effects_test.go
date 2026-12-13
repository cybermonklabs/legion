package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testRuleProjectCopyOnlyEffects(t *testing.T) {
	base := readRuleProjectBaseline(t)
	corpus := newRuleProjectCorpus(t)
	t.Run("each_catalog_qualified_table_keeps_every_base_row", func(t *testing.T) {
		world := corpus.open(t)
		ruleProjectSeedGuardRows(t, world)
		copies := base.copies(t, world.raw)
		catalog := readRuleProjectCatalog(t, world.raw)
		guarded := map[string][]catalogTrigger{}
		for _, trigger := range catalog.triggers {
			if _, exists := base.triggers[trigger.key()]; !exists || !trigger.update() {
				continue
			}
			if len(copies[trigger.table]) == 0 {
				continue
			}
			fires := len(trigger.columns) == 0
			for _, column := range trigger.columns {
				fires = fires || slices.Contains(copies[trigger.table], column)
			}
			if fires {
				guarded[trigger.table] = append(guarded[trigger.table], trigger)
			}
		}
		if len(guarded) == 0 {
			t.Fatal("no base trigger qualifies for a copy-only update")
		}
		for table, triggers := range guarded {
			var count int
			if err := world.raw.Pool.QueryRow(t.Context(), "select count(*) from public."+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == 0 {
				t.Errorf("%s has no row to fire %v", table, triggers)
			}
		}
		base.empty(t, world.raw)
		before := base.rows(t, world.raw.Pool)
		listener, barrier := ruleProjectListenForBaseEffects(t, world.raw, base)
		ruleProjectInstallXactAudit(t, world.raw, slices.Sorted(maps.Keys(copies)))
		if err := storetest.MakeCopiesActing(t.Context(), world.raw, nil); err != nil {
			t.Fatal(err)
		}
		ruleProjectAwaitNotificationBarrier(t, world.raw, listener, barrier)
		after := base.rows(t, world.raw.Pool)
		ruleProjectSameBaseRows(t, "the real fill", before, after)
		ruleProjectAuditOnlyCopies(t, world.raw, copies)
		for table := range guarded {
			var observed int
			if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from test_rule_project_xact_audit where written_table=$1 and updates>0`, table).Scan(&observed); err != nil {
				t.Fatal(err)
			}
			if observed == 0 {
				t.Errorf("the fill exercised no guarded update of %s", table)
			}
		}
	})
	t.Run("the_attribution_reading_is_the_bases", func(t *testing.T) { ruleProjectAttributionEffects(t, base, corpus) })
	t.Run("base_trigger_updates_keep_their_effects", func(t *testing.T) {
		for _, operation := range []struct{ name, sql string }{
			{"artifact_reviews_event_seq", `insert into events(issue_key,seq,type,actor,payload,notify)
				select a.issue_key,(select coalesce(max(e.seq),0)+1 from events e where e.issue_key=a.issue_key),'artifact.approved','{}',
					jsonb_build_object('artifact_id',r.artifact_id,'version',r.version),false
				from artifact_reviews r join artifacts a on a.id=r.artifact_id where a.issue_key is not null order by r.id limit 1;
				insert into artifact_reviews(artifact_id,version,state,actor)
				select artifact_id,version,'approved','{}' from artifact_reviews order by id limit 1`},
			{"artifact_versions_document_search", `update artifact_versions set markdown=markdown where artifact_id=(select artifact_id from artifact_versions limit 1)`},
			{"document_block_versions_owe", `insert into artifact_versions(artifact_id,number,content,markdown,mime,sha256,size,authors)
				select artifact_id,number+1000,content,markdown,mime,sha256,size,authors from artifact_versions where artifact_id=(select artifact_id from artifact_versions limit 1) order by number desc limit 1`},
			{"item_blocks_owe", `update comments set body=body where id=(select id from comments order by id limit 1)`},
			{"pull_request_heads_older_read", `update pull_request_heads set event_at=event_at-interval '1 day',github_read_at=clock_timestamp() where number=791`},
			{"pull_request_heads_unread_write", `update pull_request_heads set title=title || ' edited' where number=791`},
			{"comment_watermark_bump", `update comments set body=body where id=(select id from comments order by id limit 1)`},
			{"search_coverage_issue_refresh", `update issues set title=title || ' edited' where key='DRV-1'`},
		} {
			t.Run(operation.name, func(t *testing.T) { ruleProjectCompareSourceEffect(t, base, corpus, operation.sql, true) })
		}
	})
	t.Run("an_ordinary_write_keeps_the_copy_and_each_effect", func(t *testing.T) {
		world := corpus.open(t)
		catalog := readRuleProjectCatalog(t, world.raw)
		copies := base.copies(t, world.raw)
		seen := map[string]bool{}
		for _, trigger := range catalog.triggers {
			if _, exists := base.triggers[trigger.key()]; !exists || !trigger.update() || len(trigger.columns) > 0 || len(copies[trigger.table]) == 0 || seen[trigger.table] {
				continue
			}
			seen[trigger.table] = true
			t.Run(trigger.table, func(t *testing.T) {
				column := base.columns[trigger.table][0]
				statement := "update public." + pgx.Identifier{trigger.table}.Sanitize() + " set " + pgx.Identifier{column}.Sanitize() + "=" + pgx.Identifier{column}.Sanitize() + " where ctid=(select ctid from public." + pgx.Identifier{trigger.table}.Sanitize() + " limit 1)"
				ruleProjectCompareSourceEffect(t, base, corpus, statement, true)
				probe := corpus.open(t)
				base.empty(t, probe.raw)
				ruleProjectComparisonExec(t, probe.raw.Pool, statement)
				for _, copyColumn := range copies[trigger.table] {
					var filled int
					if err := probe.raw.Pool.QueryRow(t.Context(), "select count(*) from public."+pgx.Identifier{trigger.table}.Sanitize()+" where "+pgx.Identifier{copyColumn}.Sanitize()+" is not null").Scan(&filled); err != nil {
						t.Fatal(err)
					}
					if filled != 0 {
						t.Errorf("%s.%s was filled by an ordinary base-column update on an unfilled row", trigger.table, copyColumn)
					}
				}
			})
		}
	})
	t.Run("a_comment_list_keeps_its_etag_across_a_batch", func(t *testing.T) {
		world := corpus.open(t)
		base.empty(t, world.raw)
		server := &rlsServer{handler: world.rig.handler, served: world.rig.served, deps: world.rig.deps, database: world.raw}
		path := "/api/v1/issues/" + world.values["issue"] + "/comments"
		before := server.readHolding(t, rlsOwner, path, "")
		if before.Code != 200 || before.Header().Get("ETag") == "" {
			t.Fatal("the comment list supplied no validator")
		}
		if err := storetest.MakeCopiesActing(t.Context(), world.raw, nil); err != nil {
			t.Fatal(err)
		}
		after := server.readHolding(t, rlsOwner, path, before.Header().Get("ETag"))
		if after.Code != 304 {
			t.Fatalf("the fill batch changed the comment validator: %d %s", after.Code, after.Body.String())
		}
	})
	t.Run("a_null_over_null_write_changes_the_etag_as_the_base", func(t *testing.T) {
		const stmt = `update comment_deliveries set claimed_at=null where id=(select id from comment_deliveries where claimed_at is null order by id limit 1)`
		ruleProjectCompareSourceEffect(t, base, corpus, stmt, true)
		world := corpus.open(t)
		base.empty(t, world.raw)
		server := &rlsServer{handler: world.rig.handler, served: world.rig.served, deps: world.rig.deps, database: world.raw}
		path := "/api/v1/issues/" + world.values["issue"] + "/comments"
		before := server.readHolding(t, rlsOwner, path, "")
		if before.Code != 200 || before.Header().Get("ETag") == "" {
			t.Fatal("the comment list supplied no validator")
		}
		ruleProjectComparisonExec(t, world.raw.Pool, stmt)
		var nonempty int
		if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from comment_deliveries where rule_project is not null`).Scan(&nonempty); err != nil {
			t.Fatal(err)
		}
		if nonempty != 0 {
			t.Fatalf("null-over-null write filled %d delivery copies", nonempty)
		}
		after := server.readHolding(t, rlsOwner, path, before.Header().Get("ETag"))
		if after.Code != 200 || after.Header().Get("ETag") == before.Header().Get("ETag") {
			t.Fatalf("null-over-null write did not bump the ETag: %d %q vs %q", after.Code, after.Header().Get("ETag"), before.Header().Get("ETag"))
		}
	})
	t.Run("a_cascade_enqueues_no_document", func(t *testing.T) {
		ruleProjectCompareSourceEffect(t, base, corpus, `update issues set project_key='RELB' where key='DRV-1'`, false)
		world := corpus.open(t)
		ruleProjectComparisonExec(t, world.raw.Pool, `delete from priority_member_projects_owed`)
		ruleProjectComparisonExec(t, world.raw.Pool, `update issues set project_key='RELB' where key='DRV-1'`)
		rows, err := world.raw.Pool.Query(t.Context(), `select distinct coalesce(issue_key,'') from priority_member_projects_owed order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(owed, []string{"DRV-1"}) {
			t.Fatalf("project cascade owed priority keys %v, want [DRV-1]", owed)
		}
		ruleProjectCompareSourceEffect(t, base, corpus, fmt.Sprintf(`update artifacts set project_key='RELB' where id='%s'::uuid`, world.values["guide"]), false)
	})
	t.Run("a_cascade_keeps_the_etag_after_commit", func(t *testing.T) {
		world := corpus.open(t)
		server := &rlsServer{handler: world.rig.handler, served: world.rig.served, deps: world.rig.deps, database: world.raw}
		path := "/api/v1/issues/" + world.values["issue"] + "/comments"
		before := server.readHolding(t, rlsOwner, path, "")
		if before.Code != 200 || before.Header().Get("ETag") == "" {
			t.Fatal("the comment list supplied no validator")
		}
		ruleProjectComparisonExec(t, world.raw.Pool, `update issues set project_key=$1 where key=$2`, driveRelatedProject, world.values["issue"])
		after := server.readHolding(t, rlsOwner, path, before.Header().Get("ETag"))
		if after.Code != 304 {
			t.Fatalf("copy cascade changed the comment validator: %d %s", after.Code, after.Body.String())
		}
	})
	t.Run("no_delivery_change_is_recorded", func(t *testing.T) {
		ruleProjectCompareSourceEffect(t, base, corpus, `update pull_request_heads set issue_key='RELB-1' where number=791`, false)
	})
	t.Run("graph_tuple_upkeep_is_not_an_ordinary_owner_noop", func(t *testing.T) { ruleProjectTupleNoopEffects(t, base, corpus) })
	t.Run("the_own_updates_table_is_the_owners_and_is_swept", func(t *testing.T) {
		world := corpus.open(t)
		ruleProjectComparisonExec(t, world.raw.Pool, `insert into rule_project_own_updates(xact,table_name,row_key) values(pg_current_xact_id(),'comments','finished')`)
		request := storetest.Request(t, world.raw)
		for _, viewer := range []model.Viewer{{Open: true, AnyPrivate: false}, {Open: true, AnyPrivate: true, Sees: []string{driveProject}}, {Open: false, AnyPrivate: true}} {
			ctx := store.WithViewer(t.Context(), viewer)
			tx, err := request.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = func() error {
				var rows int
				if err := tx.QueryRow(ctx, `select count(*) from rule_project_own_updates`).Scan(&rows); err != nil {
					return err
				}
				if rows != 0 {
					return fmt.Errorf("request role read %d markers", rows)
				}
				for _, sql := range []string{`update rule_project_own_updates set row_key='forged'`, `delete from rule_project_own_updates`} {
					tag, err := tx.Exec(ctx, sql)
					if err != nil {
						return err
					}
					if tag.RowsAffected() != 0 {
						return fmt.Errorf("request role changed markers")
					}
				}
				return nil
			}()
			_ = tx.Rollback(context.WithoutCancel(ctx))
			if err != nil {
				t.Fatal(err)
			}
			_, insertErr := request.Pool.Exec(ctx, `insert into rule_project_own_updates(xact,table_name,row_key) values(pg_current_xact_id(),'comments','forged')`)
			var refusal *pgconn.PgError
			if !errors.As(insertErr, &refusal) || refusal.Code != "42501" {
				t.Fatalf("request-role marker insert answered %v, want 42501", insertErr)
			}
		}
		var ended int
		if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from rule_project_own_updates where pg_xact_status(xact) is distinct from 'in progress'`).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		fill := newRuleProjectFillWorld(t, world.raw)
		fill.run(fill.fill(7))
		if !strings.Contains(fill.logs.String(), fmt.Sprintf(" own_updates_deleted=%d ", ended)) {
			t.Fatalf("the start pass did not log its %d swept markers: %s", ended, fill.logs.String())
		}
		var rows int
		if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from rule_project_own_updates where row_key='finished'`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			t.Fatal("the start pass kept a finished transaction's marker")
		}
	})
	t.Run("an_unprotected_guard_changes_the_comparison", func(t *testing.T) { ruleProjectGuardControls(t, base, corpus) })
}

func ruleProjectSeedGuardRows(t *testing.T, world *driveWorld) {
	t.Helper()
	for _, sql := range []string{
		`insert into issues(key,project_key,number,title,created_by,rank) values('RELB-1','RELB',1,'A second project','{}','U') on conflict do nothing`,
		`insert into pull_request_heads(repo,number,head_sha,head_ref,base_ref,state,issue_key,title,event_at,github_read_at)
		 values('acme/widgets',791,'head','feature/DRV-1','main','open','DRV-1','DRV-1 original',clock_timestamp(),clock_timestamp()) on conflict do nothing`,
		`insert into pull_request_texts(repo,number,head_sha,head_ref,head_repo,base_ref,title,body)
		 values('acme/widgets',791,'head','feature/DRV-1','acme/widgets','main','DRV-1 original','Dispatch: DRV-1') on conflict do nothing`,
		`insert into delivery_pull_requests(repo,number,title,url,author,created_at,merged_at,issue_key)
		 values('acme/widgets',791,'A pull request','https://github.com/acme/widgets/pull/791','a-user',clock_timestamp(),clock_timestamp(),'DRV-1') on conflict do nothing`,
	} {
		ruleProjectComparisonExec(t, world.raw.Pool, sql)
	}
}

func ruleProjectSameBaseRows(t *testing.T, path string, before, after map[string][]json.RawMessage) {
	t.Helper()
	for _, table := range slices.Sorted(maps.Keys(before)) {
		if difference := ruleProjectRowDifference(before[table], after[table]); difference != "" {
			t.Errorf("%s changed base rows of %s: %s", path, table, difference)
		}
	}
}

func ruleProjectRowDifference(before, after []json.RawMessage) string {
	// Decoding JSON can hide absent/null and rounded-number differences.
	if reflect.DeepEqual(before, after) {
		return ""
	}
	row := 0
	for row < min(len(before), len(after)) && slices.Equal(before[row], after[row]) {
		row++
	}
	var beforeRow, afterRow json.RawMessage
	if row < len(before) {
		beforeRow = before[row]
	}
	if row < len(after) {
		afterRow = after[row]
	}
	offset := 0
	for offset < min(len(beforeRow), len(afterRow)) && beforeRow[offset] == afterRow[offset] {
		offset++
	}
	start := max(0, offset-32)
	return fmt.Sprintf("before_rows=%d after_rows=%d row=%d: %.768s; before_bytes=%d before_sha256=%x after_bytes=%d after_sha256=%x; byte=%d before=%q after=%q",
		len(before), len(after), row, firstJSONDifference(afterRow, beforeRow),
		len(beforeRow), sha256.Sum256(beforeRow), len(afterRow), sha256.Sum256(afterRow), offset,
		beforeRow[start:min(len(beforeRow), offset+64)], afterRow[start:min(len(afterRow), offset+64)])
}

func TestRuleProjectRowDiagnostics(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		before, after []json.RawMessage
		equal         bool
	}{
		{"equal", []json.RawMessage{json.RawMessage(`{"kept":1}`)}, []json.RawMessage{json.RawMessage(`{"kept":1}`)}, true},
		{"first_changed_row", []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"kept":1}`)}, []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"kept":2}`)}, false},
		{"removed_row", []json.RawMessage{json.RawMessage(`{}`)}, nil, false},
		{"added_row", nil, []json.RawMessage{json.RawMessage(`{}`)}, false},
		{"missing_is_not_null", []json.RawMessage{json.RawMessage(`{"kept":null}`)}, []json.RawMessage{json.RawMessage(`{}`)}, false},
		{"rounded_numbers_are_not_equal", []json.RawMessage{json.RawMessage(`{"kept":9007199254740992}`)}, []json.RawMessage{json.RawMessage(`{"kept":9007199254740993}`)}, false},
		{"json_member_order_is_not_byte_equality", []json.RawMessage{json.RawMessage(`{"a":1,"b":2}`)}, []json.RawMessage{json.RawMessage(`{"b":2,"a":1}`)}, false},
		{"large_row", []json.RawMessage{json.RawMessage(`{"kept":"` + strings.Repeat("a", 16384) + `"}`)}, []json.RawMessage{json.RawMessage(`{"kept":"` + strings.Repeat("a", 16383) + `b"}`)}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			difference := ruleProjectRowDifference(test.before, test.after)
			if (difference == "") != test.equal {
				t.Fatalf("byte equality = %t, want %t; diagnostic=%q", difference == "", test.equal, difference)
			}
			if len(difference) > 2048 {
				t.Fatalf("row diagnostic holds %d bytes, want at most 2048", len(difference))
			}
		})
	}
}

func ruleProjectCompareSourceEffect(t *testing.T, base *ruleProjectBaseline, corpus *ruleProjectCorpus, sql string, empty bool) {
	t.Helper()
	var want map[string][]json.RawMessage
	for _, phase := range []string{"base", "filled"} {
		world := corpus.open(t)
		ruleProjectSeedGuardRows(t, world)
		if phase == "base" {
			base.restore(t, world.raw)
		} else if empty {
			base.empty(t, world.raw)
		}
		before := base.rows(t, world.raw.Pool)
		tx, err := world.raw.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		tag, err := tx.Exec(t.Context(), sql)
		if err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatalf("%s, %s: %v", phase, sql, err)
		}
		if tag.RowsAffected() == 0 {
			_ = tx.Rollback(t.Context())
			t.Fatalf("%s exercised no base row: %s", phase, sql)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		rows := base.normalizeRows(before, base.rows(t, world.raw.Pool))
		if phase == "base" {
			want = rows
			continue
		}
		ruleProjectSameBaseRows(t, sql, want, rows)
	}
}

var ruleProjectNotifyChannel = regexp.MustCompile(`(?i)pg_notify\s*\(\s*'([^']+)'`)

func ruleProjectListenForBaseEffects(t *testing.T, database *store.Store, base *ruleProjectBaseline) (*pgx.Conn, string) {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	listener := connection.Hijack()
	testcleanup.Add(t, func() { _ = listener.Close(context.Background()) })
	channels := map[string]bool{}
	for _, definition := range base.functions {
		for _, match := range ruleProjectNotifyChannel.FindAllStringSubmatch(definition, -1) {
			channels[match[1]] = true
		}
	}
	const barrier = "test_rule_project_barrier"
	channels[barrier] = true
	for channel := range channels {
		ruleProjectComparisonExec(t, listener, "listen "+pgx.Identifier{channel}.Sanitize())
	}
	return listener, barrier
}

func ruleProjectAwaitNotificationBarrier(t *testing.T, database *store.Store, listener *pgx.Conn, barrier string) {
	t.Helper()
	ruleProjectComparisonExec(t, database.Pool, `select pg_notify($1,'end')`, barrier)
	for {
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		if notification.Channel == barrier {
			return
		}
		t.Errorf("copy-only work notified %s: %s", notification.Channel, notification.Payload)
	}
}

func ruleProjectInstallXactAudit(t *testing.T, database *store.Store, tables []string) {
	t.Helper()
	ruleProjectComparisonExec(t, database.Pool, `create table test_rule_project_xact_audit(xact xid8,written_table text,table_name text,inserts bigint,updates bigint,deletes bigint);
	 create function test_rule_project_audit() returns trigger language plpgsql as $$ begin
	 insert into test_rule_project_xact_audit select pg_current_xact_id(),tg_table_name,relname,n_tup_ins,n_tup_upd,n_tup_del
	 from pg_stat_xact_user_tables where relname<>'test_rule_project_xact_audit' and (n_tup_ins+n_tup_upd+n_tup_del)>0;
	 return null;end $$`)
	for _, table := range tables {
		ruleProjectComparisonExec(t, database.Pool, "create constraint trigger z_test_rule_project_audit after update on public."+pgx.Identifier{table}.Sanitize()+" deferrable initially deferred for each row execute function test_rule_project_audit()")
	}
}

func ruleProjectAuditOnlyCopies(t *testing.T, database *store.Store, copies map[string][]string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct table_name,inserts,updates,deletes from test_rule_project_xact_audit order by table_name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := false
	for rows.Next() {
		var table string
		var inserts, updates, deletes int64
		if err := rows.Scan(&table, &inserts, &updates, &deletes); err != nil {
			t.Fatal(err)
		}
		seen = true
		if table == "rule_project_fill" || table == "rule_project_own_updates" {
			continue
		}
		if inserts != 0 || deletes != 0 || len(copies[table]) == 0 {
			t.Errorf("copy fill wrote %s: insert=%d update=%d delete=%d", table, inserts, updates, deletes)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("no fill transaction was observed")
	}
}

func ruleProjectAttributionEffects(t *testing.T, base *ruleProjectBaseline, corpus *ruleProjectCorpus) {
	t.Helper()
	var reading string
	for _, phase := range []string{"base", "filled"} {
		world := corpus.open(t)
		ruleProjectSeedGuardRows(t, world)
		if phase == "base" {
			base.restore(t, world.raw)
		}
		var got string
		if err := world.raw.Pool.QueryRow(t.Context(), `select attribution_reading()`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if phase == "base" {
			reading = got
		} else if got != reading {
			t.Errorf("the change altered attribution_reading(): %s, base %s", got, reading)
		}
		ruleProjectComparisonExec(t, world.raw.Pool, `alter table pull_request_texts disable trigger user;
	 update pull_request_texts set reading='older-reading',title_keys='{}',cited_issues='{}',branch_keys='{}',commit_keys='{}',body_trailer_keys='{}',commit_trailer_keys='{}',rule_project=null;
	 alter table pull_request_texts enable trigger user`)
		before := ruleProjectAttributionRow(t, world.raw)
		if phase != "base" {
			if _, err := world.raw.FillRuleProjects(t.Context()); err != nil {
				t.Fatal(err)
			}
			if after := ruleProjectAttributionRow(t, world.raw); after != before {
				t.Errorf("the start fill refreshed a stale reading: %s -> %s", before, after)
			}
			ruleProjectComparisonExec(t, world.raw.Pool, `update pull_request_heads set issue_key='RELB-1' where number=791`)
			if after := ruleProjectAttributionRow(t, world.raw); after != before {
				t.Errorf("a cascade refreshed a stale reading: %s -> %s", before, after)
			}
		}
		ruleProjectComparisonExec(t, world.raw.Pool, `update pull_request_texts set title=title where number=791`)
		if after := ruleProjectAttributionRow(t, world.raw); after == before || !strings.Contains(after, reading) {
			t.Errorf("ordinary update failed to refresh keys and reading: %s", after)
		}
	}
}

func ruleProjectAttributionRow(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(t.Context(), `select jsonb_build_array(title_keys,cited_issues,branch_keys,commit_keys,body_trailer_keys,commit_trailer_keys,reading)::text from pull_request_texts where number=791`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func ruleProjectCopyTupleFixture(t *testing.T, world *driveWorld) (ask, artifact, tuple string) {
	t.Helper()
	ask, artifact, tuple = world.values["copyAsk"], world.values["copyArtifact"], world.values["copyTuple"]
	if ask == "" || artifact == "" || tuple == "" {
		t.Fatalf("real producer corpus lacks copied_from->ask fixture: copyAsk=%q copyArtifact=%q copyTuple=%q", ask, artifact, tuple)
	}
	var matched int
	if err := world.raw.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples g
		join document_blocks b on b.node_kind=g.from_kind and b.node_address=g.from_id
		where g.seq=$1::bigint and g.kind='copied_from' and g.to_kind='ask' and g.to_id=$2 and b.artifact_id=$3::uuid`, tuple, ask, artifact).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	if matched != 1 {
		t.Fatalf("copied_from->ask fixture seq=%s matched %d document blocks on %s, want 1", tuple, matched, artifact)
	}
	return ask, artifact, tuple
}

func ruleProjectDocRevisions(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, artifact string) int {
	t.Helper()
	var count int
	if err := q.QueryRow(t.Context(), `select count(*) from question_document_revisions where artifact_id=$1::uuid`, artifact).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func ruleProjectTupleNoopEffects(t *testing.T, base *ruleProjectBaseline, corpus *ruleProjectCorpus) {
	t.Helper()
	compareWithBase := func(t *testing.T, name string, run func(t *testing.T, world *driveWorld, phase, ask, artifact, tuple string)) {
		t.Helper()
		var want map[string][]json.RawMessage
		for _, phase := range []string{"base", "filled"} {
			world := corpus.open(t)
			ask, artifact, tuple := ruleProjectCopyTupleFixture(t, world)
			seeded := base.rows(t, world.raw.Pool)
			if phase == "base" {
				base.restore(t, world.raw)
			}
			before := base.rows(t, world.raw.Pool)
			run(t, world, phase, ask, artifact, tuple)
			after := base.rows(t, world.raw.Pool)
			normalized := base.normalizeRows(seeded, after)
			delta := map[string][]json.RawMessage{}
			for table, rows := range after {
				if !reflect.DeepEqual(rows, before[table]) {
					delta[table] = normalized[table]
				}
			}
			if phase == "base" {
				want = delta
			} else {
				ruleProjectSameBaseRows(t, name, want, delta)
				for table := range delta {
					if _, exists := want[table]; !exists {
						t.Errorf("%s added a base write to %s", name, table)
					}
				}
			}
		}
	}
	t.Run("ordinary_owner_noop", func(t *testing.T) {
		compareWithBase(t, "ordinary_owner_noop", func(t *testing.T, world *driveWorld, phase, _, artifact, tuple string) {
			beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
			var returned string
			if err := world.raw.Pool.QueryRow(t.Context(), `update graph_tuples set asserted=asserted where seq=$1::bigint returning seq::text`, tuple).Scan(&returned); err != nil {
				t.Fatalf("%s: %v", phase, err)
			}
			if returned != tuple {
				t.Fatalf("%s returned %q, want %q", phase, returned, tuple)
			}
			if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs+1 {
				t.Fatalf("%s ordinary no-op bumped %d revisions, want 1", phase, afterRevs-beforeRevs)
			}
		})
	})
	t.Run("owner_copy_canonicalized_to_old", func(t *testing.T) {
		world := corpus.open(t)
		_, artifact, tuple := ruleProjectCopyTupleFixture(t, world)
		before := base.rows(t, world.raw.Pool)
		beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
		rows, err := world.raw.Pool.Query(t.Context(), `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint returning seq::text`, tuple)
		if err != nil {
			t.Fatal(err)
		}
		returned, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if len(returned) != 0 {
			t.Fatalf("canonicalized internal copy no-op returned %v, want zero physical rows", returned)
		}
		if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs {
			t.Fatalf("canonicalized internal copy no-op bumped revisions: %d -> %d", beforeRevs, afterRevs)
		}
		ruleProjectSameBaseRows(t, "owner_copy_canonicalized_to_old", before, base.rows(t, world.raw.Pool))
	})
	t.Run("owner_copy_on_an_unfilled_row", func(t *testing.T) {
		world := corpus.open(t)
		_, artifact, tuple := ruleProjectCopyTupleFixture(t, world)
		base.empty(t, world.raw)
		before := base.rows(t, world.raw.Pool)
		beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
		var returned, project string
		if err := world.raw.Pool.QueryRow(t.Context(), `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint returning seq::text,coalesce(to_rule_project,'')`, tuple).Scan(&returned, &project); err != nil {
			t.Fatal(err)
		}
		if returned != tuple || project != "ACME" {
			t.Fatalf("real copy repair returned (%q,%q), want (%q,%q)", returned, project, tuple, "ACME")
		}
		if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs {
			t.Fatalf("real copy-only repair bumped revisions: %d -> %d", beforeRevs, afterRevs)
		}
		ruleProjectSameBaseRows(t, "owner_copy_on_an_unfilled_row", before, base.rows(t, world.raw.Pool))
	})
	for _, reverse := range []bool{false, true} {
		name := "internal_canonical_noop_then_ordinary_noop_same_tx"
		if reverse {
			name = "ordinary_noop_then_internal_canonical_noop_same_tx"
		}
		t.Run(name, func(t *testing.T) {
			compareWithBase(t, name, func(t *testing.T, world *driveWorld, phase, _, artifact, tuple string) {
				beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
				tx, err := world.raw.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.WithoutCancel(t.Context()))
				ordinary := func() {
					tag, err := tx.Exec(t.Context(), `update graph_tuples set asserted=asserted where seq=$1::bigint`, tuple)
					if err != nil {
						t.Fatal(err)
					}
					if tag.RowsAffected() != 1 {
						t.Fatalf("%s ordinary no-op affected %d rows, want 1", phase, tag.RowsAffected())
					}
				}
				internal := func() {
					if phase == "base" {
						return
					}
					tag, err := tx.Exec(t.Context(), `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint`, tuple)
					if err != nil {
						t.Fatal(err)
					}
					if tag.RowsAffected() != 0 {
						t.Fatalf("canonicalized internal copy no-op affected %d rows, want 0", tag.RowsAffected())
					}
				}
				if reverse {
					ordinary()
					internal()
				} else {
					internal()
					ordinary()
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs+1 {
					t.Fatalf("%s %s bumped %d revisions, want 1", phase, name, afterRevs-beforeRevs)
				}
			})
		})
	}
	t.Run("nested_write_canonical_noop", func(t *testing.T) {
		world := corpus.open(t)
		_, artifact, tuple := ruleProjectCopyTupleFixture(t, world)
		before := base.rows(t, world.raw.Pool)
		beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
		ruleProjectComparisonExec(t, world.raw.Pool, `create table test_rule_project_nested_probe(seq bigint,affected int);
			create function test_rule_project_nested_noop() returns trigger language plpgsql security invoker set search_path=pg_catalog,public as $$
			declare n int;
			begin
				update public.graph_tuples set to_rule_project='OTHER' where seq=new.seq;
				get diagnostics n=row_count;
				new.affected:=n;
				return new;
			end $$;
			create trigger test_rule_project_nested_noop before insert on test_rule_project_nested_probe
				for each row execute function test_rule_project_nested_noop();
			grant insert,select on test_rule_project_nested_probe to dispatch_app`)
		request := storetest.Request(t, world.raw)
		ctx := store.WithViewer(t.Context(), model.Viewer{Open: true, AnyPrivate: false, Person: ruleProjectProducerPerson})
		var affected int
		if err := request.Pool.QueryRow(ctx, `insert into test_rule_project_nested_probe(seq) values($1::bigint) returning affected`, tuple).Scan(&affected); err != nil {
			t.Fatal(err)
		}
		if affected != 0 {
			t.Fatalf("nested canonicalized copy no-op affected %d rows, want 0", affected)
		}
		if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs {
			t.Fatalf("nested canonicalized copy no-op bumped revisions: %d -> %d", beforeRevs, afterRevs)
		}
		ruleProjectSameBaseRows(t, "nested_write_canonical_noop", before, base.rows(t, world.raw.Pool))
	})
	t.Run("request_role_copy_attempt", func(t *testing.T) {
		compareWithBase(t, "request_role_copy_attempt", func(t *testing.T, world *driveWorld, phase, _, artifact, tuple string) {
			beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
			request := storetest.Request(t, world.raw)
			ctx := store.WithViewer(t.Context(), model.Viewer{Open: true, AnyPrivate: false, Person: ruleProjectProducerPerson})
			sql := `update graph_tuples set asserted=asserted where seq=$1::bigint returning seq::text`
			if phase != "base" {
				sql = `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint returning seq::text`
			}
			var returned string
			if err := request.Pool.QueryRow(ctx, sql, tuple).Scan(&returned); err != nil {
				t.Fatalf("%s: %v", phase, err)
			}
			if returned != tuple {
				t.Fatalf("%s returned %q, want %q", phase, returned, tuple)
			}
			if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs+1 {
				t.Fatalf("%s request-role update bumped %d revisions, want 1", phase, afterRevs-beforeRevs)
			}
			if phase != "base" {
				var kept string
				if err := world.raw.Pool.QueryRow(t.Context(), `select coalesce(to_rule_project,'') from graph_tuples where seq=$1::bigint`, tuple).Scan(&kept); err != nil {
					t.Fatal(err)
				}
				if kept != "ACME" {
					t.Fatalf("request-role copy attempt changed stored copy to %q", kept)
				}
			}
		})
	})
	t.Run("writing_off_copy_attempt", func(t *testing.T) {
		compareWithBase(t, "writing_off_copy_attempt", func(t *testing.T, world *driveWorld, phase, _, artifact, tuple string) {
			if phase != "base" {
				ruleProjectComparisonArrival(t, world.raw)
			}
			beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
			sql := `update graph_tuples set asserted=asserted where seq=$1::bigint returning seq::text`
			if phase != "base" {
				sql = `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint returning seq::text`
			}
			var returned string
			if err := world.raw.Pool.QueryRow(t.Context(), sql, tuple).Scan(&returned); err != nil {
				t.Fatalf("%s: %v", phase, err)
			}
			if returned != tuple {
				t.Fatalf("%s returned %q, want %q", phase, returned, tuple)
			}
			if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs+1 {
				t.Fatalf("%s writing-off update bumped %d revisions, want 1", phase, afterRevs-beforeRevs)
			}
		})
	})
	t.Run("base_column_change_with_copy_attempt", func(t *testing.T) {
		compareWithBase(t, "base_column_change_with_copy_attempt", func(t *testing.T, world *driveWorld, phase, _, artifact, tuple string) {
			beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
			sql := `update graph_tuples set asserted=not asserted where seq=$1::bigint returning seq::text`
			if phase != "base" {
				sql = `update graph_tuples set asserted=not asserted,to_rule_project='OTHER' where seq=$1::bigint returning seq::text`
			}
			var returned string
			if err := world.raw.Pool.QueryRow(t.Context(), sql, tuple).Scan(&returned); err != nil {
				t.Fatalf("%s: %v", phase, err)
			}
			if returned != tuple {
				t.Fatalf("%s returned %q, want %q", phase, returned, tuple)
			}
			if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs != beforeRevs+1 {
				t.Fatalf("%s base-column change bumped %d revisions, want 1", phase, afterRevs-beforeRevs)
			}
		})
	})
	for _, path := range []string{"fill_scopes", "write_arms", "write_arms_uncaused"} {
		t.Run(path, func(t *testing.T) {
			const freshAsk = "00000000-0000-4000-8000-000000000794"
			var want map[string][]json.RawMessage
			for _, phase := range []string{"base", "filled"} {
				world := corpus.open(t)
				_, artifact, existingTuple := ruleProjectCopyTupleFixture(t, world)
				seeded := base.rows(t, world.raw.Pool)
				madeAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				if path == "fill_scopes" {
					if err := pgx.BeginFunc(t.Context(), world.raw.Pool, func(tx pgx.Tx) error {
						return graphstore.Write(t.Context(), tx, []graphstore.Node{graphstore.AskNode(freshAsk, "", nil, model.Actor{Kind: "user", ID: ruleProjectProducerPerson}, madeAt)}, nil)
					}); err != nil {
						t.Fatal(err)
					}
				}
				var freshTuple string
				if err := world.raw.Pool.QueryRow(t.Context(), `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
					select g.from_kind,g.from_id,'copied_from','ask',$1,$2,'{}',0,true
					from graph_tuples g where g.seq=$3::bigint returning seq::text`, freshAsk, madeAt, existingTuple).Scan(&freshTuple); err != nil {
					t.Fatal(err)
				}
				if phase == "base" {
					base.restore(t, world.raw)
				}
				before := base.rows(t, world.raw.Pool)
				runGraphWrite := func() {
					if err := pgx.BeginFunc(t.Context(), world.raw.Pool, func(tx pgx.Tx) error {
						switch path {
						case "fill_scopes":
							_, err := graphstore.FillScopes(t.Context(), tx, []graphstore.Scope{{Kind: "ask", ID: freshAsk, Project: "ACME"}})
							return err
						case "write_arms":
							node := graphstore.AskNode(freshAsk, "ACME", nil, model.Actor{Kind: "user", ID: ruleProjectProducerPerson}, madeAt)
							arms, args, err := graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
							if err != nil {
								return err
							}
							_, err = tx.Exec(t.Context(), `with `+arms+` select 1`, args...)
							return err
						default:
							node := graphstore.AskNode(freshAsk, "ACME", nil, model.Actor{Kind: "user", ID: ruleProjectProducerPerson}, madeAt)
							arms, args, _, err := graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
							if err != nil {
								return err
							}
							_, err = tx.Exec(t.Context(), `with `+arms+` select 1`, args...)
							return err
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				runGraphWrite()
				if phase != "base" {
					var copied string
					if err := world.raw.Pool.QueryRow(t.Context(), `select coalesce(to_rule_project,'') from graph_tuples where seq=$1::bigint`, freshTuple).Scan(&copied); err != nil {
						t.Fatal(err)
					}
					if copied != "ACME" {
						t.Fatalf("%s left tuple %s copy %q, want ACME", path, freshTuple, copied)
					}
				}
				midRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
				runGraphWrite()
				if afterRepeat := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRepeat != midRevs {
					t.Fatalf("%s repeat %s bumped document revisions: %d -> %d", phase, path, midRevs, afterRepeat)
				}
				after := base.rows(t, world.raw.Pool)
				normalized := base.normalizeRows(seeded, after)
				delta := map[string][]json.RawMessage{}
				for table, rows := range after {
					if !reflect.DeepEqual(rows, before[table]) {
						delta[table] = normalized[table]
					}
				}
				if phase == "base" {
					want = delta
				} else {
					ruleProjectSameBaseRows(t, path, want, delta)
					for table := range delta {
						if _, exists := want[table]; !exists {
							t.Errorf("%s added a base write to %s", path, table)
						}
					}
				}
			}
		})
	}
	t.Run("p4_skip_removed_control", func(t *testing.T) {
		world := corpus.open(t)
		_, artifact, tuple := ruleProjectCopyTupleFixture(t, world)
		var definition string
		if err := world.raw.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.graph_tuples_rule_project_copy()'::regprocedure)`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		broken := strings.Replace(definition, "then return null;", "then return new;", 1)
		if broken == definition {
			t.Fatal("graph_tuples_rule_project_copy has no P4 return-null skip to remove in control")
		}
		ruleProjectComparisonExec(t, world.raw.Pool, broken)
		beforeRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact)
		ruleProjectComparisonExec(t, world.raw.Pool, `update graph_tuples set to_rule_project='OTHER' where seq=$1::bigint`, tuple)
		if afterRevs := ruleProjectDocRevisions(t, world.raw.Pool, artifact); afterRevs <= beforeRevs {
			t.Fatal("removing the P4 return-null skip did not expose the unwanted internal document revision")
		}
	})
}

func ruleProjectGuardControls(t *testing.T, base *ruleProjectBaseline, corpus *ruleProjectCorpus) {
	t.Helper()
	t.Run("the_comment_watermark_guard_is_removed", func(t *testing.T) {
		world := corpus.open(t)
		base.empty(t, world.raw)
		restored := false
		for identity, definition := range base.functions {
			if strings.HasPrefix(identity, "comments_watermark(") || strings.HasPrefix(identity, "public.comments_watermark(") {
				ruleProjectComparisonExec(t, world.raw.Pool, definition)
				restored = true
			}
		}
		if !restored {
			t.Fatal("the base has no comment watermark function")
		}
		before := base.rows(t, world.raw.Pool)
		if _, err := world.raw.FillRuleProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
		if reflect.DeepEqual(before["comment_watermarks"], base.rows(t, world.raw.Pool)["comment_watermarks"]) {
			t.Fatal("the comparison accepted copy fill with the real watermark guard removed")
		}
	})
	t.Run("the_seven_field_keep_trigger_is_removed", func(t *testing.T) {
		world := corpus.open(t)
		ruleProjectComparisonExec(t, world.raw.Pool, `alter table pull_request_texts disable trigger user;
			update pull_request_texts set reading='older-reading',title_keys='{}',cited_issues='{}',branch_keys='{}',commit_keys='{}',body_trailer_keys='{}',commit_trailer_keys='{}',rule_project=null;
			alter table pull_request_texts enable trigger user;
			alter table pull_request_texts disable trigger pull_request_texts_rule_project_keep`)
		before := ruleProjectAttributionRow(t, world.raw)
		if _, err := world.raw.FillRuleProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := ruleProjectAttributionRow(t, world.raw); after == before {
			t.Fatal("the comparison accepted a fill whose keep trigger no longer preserves the seven base fields")
		}
	})
}
