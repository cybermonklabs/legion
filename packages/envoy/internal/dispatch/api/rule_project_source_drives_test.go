package api

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var copiedProjectSources = []string{"issues", "artifacts", "asks", "comments", "messages", "check_results", "events", "going_requests", "document_blocks", "pull_request_heads", "workflow_nodes", "workflow_tuples"}

func init() {
	for _, table := range copiedProjectSources {
		for _, event := range []string{"insert", "update", "delete", "truncate"} {
			trigger := "rule_project_source_" + event
			writingOffDrives[table+"."+trigger] = func(t *testing.T, database *store.Store, writing bool) {
				driveCopiedProjectSource(t, database, table, event, writing)
			}
		}
		writingOffDrives[table+".z_rule_project_lock"] = func(t *testing.T, database *store.Store, writing bool) {
			driveCopiedSourceLock(t, database, table, writing)
		}
		for _, event := range []string{"update", "delete", "truncate"} {
			if (table == "workflow_nodes" || table == "workflow_tuples") && event != "truncate" {
				continue
			}
			trigger := "a0_rule_project_refuse_" + event
			writingOffDrives[table+"."+trigger] = func(t *testing.T, database *store.Store, writing bool) {
				driveCopiedProjectRefusal(t, database, table, event, writing)
			}
		}
	}
	writingOffDrives["document_blocks.a0_rule_project_refuse_insert"] = func(t *testing.T, database *store.Store, writing bool) {
		driveCopiedProjectRefusal(t, database, "document_blocks", "insert", writing)
	}
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		writingOffDrives[table+".a0_rule_project_workflow"] = func(t *testing.T, database *store.Store, writing bool) {
			driveCopiedProjectRefusal(t, database, table, "update", writing)
		}
	}
	writingOffDrives["graph_nodes.graph_nodes_refuse_project_move"] = func(t *testing.T, database *store.Store, writing bool) {
		driveCopiedGraphRefusal(t, database, false, writing)
	}
	writingOffDrives["graph_nodes.graph_nodes_refuse_truncate"] = func(t *testing.T, database *store.Store, writing bool) {
		driveCopiedGraphRefusal(t, database, true, writing)
	}
	writingOffDrives["pull_request_texts.pull_request_texts_rule_project_keep"] = driveCopiedTextKeep
}

func copiedSourceUpdate(table string) string {
	switch table {
	case "issues":
		return `update issues set project_key='BETA' where key='ACME-1'`
	case "artifacts":
		return `update artifacts set issue_key='BETA-1' where id='` + copiedFixtureArtifact + `'`
	case "asks":
		return `update asks set issue_key='BETA-1' where id='` + copiedFixtureAsk + `'`
	case "comments":
		return `update comments set issue_key='BETA-1' where id='` + copiedFixtureComment + `'`
	case "messages":
		return `update messages set issue_key='BETA-1' where id='` + copiedFixtureMessage + `'`
	case "check_results":
		return `update check_results set issue_key='BETA-1' where id='` + copiedFixtureResult + `'`
	case "events":
		return `update events set issue_key='BETA-1' where type='fixture'`
	case "going_requests":
		return `update going_requests set project='BETA' where id='` + copiedFixtureRequest + `'`
	case "document_blocks":
		return `update document_blocks set node_id='ACME-1/fixture#renamed' where block_id='block'`
	case "pull_request_heads":
		return `update pull_request_heads set issue_key='BETA-1' where repo='acme/fixture'`
	case "workflow_nodes":
		return `update workflow_nodes set attributes='{"issue":"BETA-1"}' where id='fixture-step'`
	case "workflow_tuples":
		return `update workflow_tuples set to_id='BETA-1' where kind='part_of'`
	default:
		panic("no copied-project source operation for " + table)
	}
}

func prepareCopiedSource(t *testing.T, database *store.Store, table string) {
	t.Helper()
	seedCopiedTriggerSources(t, database)
	if table == "document_blocks" {
		copiedTriggerFixture(t, database, table)
	}
	if table == "workflow_tuples" {
		copiedProjectExec(t, database.Pool, `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('step','fixture-step','part_of','issue','ACME-1',now(),'{}',0)`)
		copiedProjectExec(t, database.Pool, `update workflow_nodes set attributes='{}' where id='fixture-step'`)
	}
}

func copiedSourcePredicate(table string) string {
	switch table {
	case "issues":
		return `key='ACME-1'`
	case "artifacts":
		return `id='` + copiedFixtureArtifact + `'`
	case "asks":
		return `id='` + copiedFixtureAsk + `'`
	case "comments":
		return `id='` + copiedFixtureComment + `'`
	case "messages":
		return `id='` + copiedFixtureMessage + `'`
	case "check_results":
		return `id='` + copiedFixtureResult + `'`
	case "events":
		return `type='fixture'`
	case "going_requests":
		return `id='` + copiedFixtureRequest + `'`
	case "document_blocks":
		return `block_id='block'`
	case "pull_request_heads":
		return `repo='acme/fixture'`
	case "workflow_nodes":
		return `id='fixture-step'`
	case "workflow_tuples":
		return `kind='part_of'`
	default:
		panic(table)
	}
}

func copiedSourceDependent(t *testing.T, database *store.Store, table, event string) (string, string) {
	t.Helper()
	switch table {
	case "check_results":
		copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event) values ('result',$1,'result','project','live',now(),'{}',0)`, copiedFixtureResult)
		return "graph_nodes", `kind='result'`
	case "events":
		copiedProjectExec(t, database.Pool, `insert into event_write_ids(write_id,event_id,issue_key) select gen_random_uuid(),id,'ACME-1' from events where type='fixture'`)
		return "event_write_ids", "true"
	case "going_requests":
		copiedProjectExec(t, database.Pool, `insert into going_events(request_id,sequence,name,data) values ($1::uuid,1,'fixture','{}')`, copiedFixtureRequest)
		return "going_events", "true"
	case "pull_request_heads":
		copiedProjectExec(t, database.Pool, `insert into pull_request_reads_owed(repo,number,reason) values ('acme/fixture',1,'failure') on conflict do nothing`)
		return "pull_request_reads_owed", `repo='acme/fixture'`
	case "workflow_nodes":
		copiedProjectExec(t, database.Pool, `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('step','fixture-step','state','value','live',now(),'{}',0)`)
		return "workflow_tuples", `kind='state'`
	case "workflow_tuples":
		return "workflow_nodes", `id='fixture-step'`
	}
	kind, id := "issue", "ACME-1"
	switch table {
	case "artifacts":
		kind, id = "artifact", "ACME-1/fixture"
	case "comments":
		kind, id = "comment", copiedFixtureComment
	case "asks":
		kind, id = "ask", copiedFixtureAsk
	case "messages":
		kind, id = "message", copiedFixtureMessage
	case "document_blocks":
		kind, id = "block", "ACME-1/fixture#block"
	}
	if table == "issues" && event == "delete" {
		id = "BETA-1"
	}
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','held-dependent',$1,$2)`, kind, id)
	return "refs", `from_id='held-dependent'`
}

func driveCopiedProjectSource(t *testing.T, database *store.Store, table, event string, writing bool) {
	t.Helper()
	if event == "insert" {
		driveCopiedSourceInsert(t, database, table, writing)
		return
	}
	prepareCopiedSource(t, database, table)
	dependent, predicate := copiedSourceDependent(t, database, table, event)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, "select from public."+pgx.Identifier{dependent}.Sanitize()+" where "+predicate+" for update")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	statement := copiedSourceUpdate(table)
	if event == "delete" {
		condition := copiedSourcePredicate(table)
		if table == "issues" {
			condition = `key='BETA-1'`
		}
		statement = "delete from public." + pgx.Identifier{table}.Sanitize() + " where " + condition
	}
	if event == "truncate" {
		statement = "truncate public." + pgx.Identifier{table}.Sanitize() + " cascade"
	}
	_, err = tx.Exec(t.Context(), statement)
	baseFK := (table == "events" || table == "going_requests") && event != "update"
	if writing || baseFK {
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("%s %s writing=%t: want 55P03, got %v", table, event, writing, err)
		}
	} else {
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if baseFK && !writing {
		base := openRuleProjectBase(t)
		prepareCopiedSource(t, base, table)
		dep, where := copiedSourceDependent(t, base, table, event)
		blocked, err := base.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer blocked.Rollback(t.Context())
		copiedProjectExec(t, blocked, "select from public."+pgx.Identifier{dep}.Sanitize()+" where "+where+" for update")
		probe, err := base.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Rollback(t.Context())
		copiedProjectExec(t, probe, `set local lock_timeout='1s'`)
		_, err = probe.Exec(t.Context(), statement)
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("base FK control: %v", err)
		}
	}
}

func driveCopiedSourceLock(t *testing.T, database *store.Store, table string, writing bool) {
	t.Helper()
	prepareCopiedSource(t, database, table)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, "select from public."+pgx.Identifier{table}.Sanitize()+" where "+copiedSourcePredicate(table)+" for key share")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	_, err = tx.Exec(t.Context(), copiedSourceUpdate(table))
	baseKey := table == "issues" || table == "artifacts"
	if writing || baseKey {
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("%s source lock: %v", table, err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if baseKey && !writing {
		base := openRuleProjectBase(t)
		prepareCopiedSource(t, base, table)
		hold, err := base.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Rollback(t.Context())
		copiedProjectExec(t, hold, "select from public."+table+" where "+copiedSourcePredicate(table)+" for key share")
		probe, err := base.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Rollback(t.Context())
		copiedProjectExec(t, probe, `set local lock_timeout='1s'`)
		_, err = probe.Exec(t.Context(), copiedSourceUpdate(table))
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("base key control: %v", err)
		}
	}
}

func driveCopiedProjectRefusal(t *testing.T, database *store.Store, table, event string, writing bool) {
	t.Helper()
	prepareCopiedSource(t, database, table)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, `select from rule_project_earlier_mark for update`)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	statement := copiedSourceUpdate(table)
	if event == "delete" {
		condition := copiedSourcePredicate(table)
		if table == "issues" {
			condition = `key='BETA-1'`
		}
		statement = "delete from public." + table + " where " + condition
	}
	if event == "truncate" {
		statement = "truncate public." + table + " cascade"
	}
	if event == "insert" {
		statement = `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,position,changed_version,changed_at) values ('` + copiedFixtureArtifact + `','new','ACME-1/fixture#new','paragraph','digest','new',1,1,now())`
	}
	_, err = tx.Exec(t.Context(), statement)
	if writing {
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("%s %s did not take its acting mark lock: %v", table, event, err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
}

func driveCopiedGraphRefusal(t *testing.T, database *store.Store, truncate, writing bool) {
	t.Helper()
	seedCopiedTriggerSources(t, database)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, `select from rule_project_earlier_mark for update`)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	statement := `delete from graph_nodes where kind='issue' and id='ACME-1'`
	if truncate {
		statement = `truncate graph_nodes cascade`
	}
	_, err = tx.Exec(t.Context(), statement)
	if writing {
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
}

func driveCopiedTextKeep(t *testing.T, database *store.Store, writing bool) {
	t.Helper()
	seedCopiedTriggerSources(t, database)
	location := copiedTriggerFixture(t, database, "pull_request_texts")
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, `select from rule_project_earlier_mark for update`)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	_, err = tx.Exec(t.Context(), `update pull_request_texts set rule_project='BETA' where ctid=$1::tid`, location)
	if writing {
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
}

func copiedSourceInsertSQL(table string, second bool) string {
	id := "00000000-0000-4000-8000-000000000041"
	suffix := "first"
	number := "2"
	if second {
		id = "00000000-0000-4000-8000-000000000042"
		suffix = "second"
		number = "3"
	}
	switch table {
	case "issues":
		return `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-` + number + `','ACME',` + number + `,'late','{}','late` + number + `')`
	case "artifacts":
		return `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values ('` + id + `','ACME-1','ACME','` + suffix + `','Late','doc','{}')`
	case "asks":
		return `insert into asks(id,issue_key,author,question) values ('` + id + `','ACME-1','{}','late?')`
	case "comments":
		return `insert into comments(id,issue_key,author,body) values ('` + id + `','ACME-1','{}','late')`
	case "messages":
		return `insert into messages(id,issue_key,author,body) values ('` + id + `','ACME-1','{}','late')`
	case "check_results":
		return `insert into check_results(id,issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,check_sha256,role,commit_sha,verdict,actor) values ('` + id + `','ACME-1','ACME-1','` + copiedFixtureArtifact + `','check',1,'digest','tester',repeat('0',40),'pass','{}')`
	case "events":
		return `insert into events(issue_key,seq,type,actor,payload,notify) values ('ACME-1',` + number + `,'late','{}','{}',false)`
	case "going_requests":
		return `insert into going_requests(id,author,project,words,ends_at) values ('` + id + `','{}','ACME','late',now()+interval '1 hour')`
	case "document_blocks":
		return `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,position,changed_version,changed_at) values ('` + copiedFixtureArtifact + `','` + suffix + `','ACME-1/fixture#` + suffix + `','paragraph','digest','late',1,1,now())`
	case "pull_request_heads":
		return `insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/` + suffix + `',1,repeat('0',40),'open','ACME-1')`
	case "workflow_nodes":
		return `insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event) values ('step','` + suffix + `','step','project','live','{"issue":"ACME-1"}',now(),'{}',0)`
	case "workflow_tuples":
		return `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('step','fixture-step','part_of','issue','BETA-1',now(),'{}',0)`
	default:
		panic(table)
	}
}

func driveCopiedSourceInsert(t *testing.T, database *store.Store, table string, writing bool) {
	t.Helper()
	prepareCopiedSource(t, database, table)
	if table == "workflow_tuples" {
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(t.Context())
		copiedProjectExec(t, holder, `select from workflow_nodes where id='fixture-step' for update`)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
		_, err = tx.Exec(t.Context(), copiedSourceInsertSQL(table, false))
		if writing {
			if copiedProjectSQLState(err) != "55P03" {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		return
	}
	if table == "events" || table == "going_requests" {
		if table == "events" {
			copiedProjectExec(t, database.Pool, `alter table events disable trigger a_rule_project_copy`)
		}
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, copiedSourceInsertSQL(table, false))
		probe, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Rollback(t.Context())
		_, err = probe.Exec(t.Context(), `select from rule_project_earlier_mark for update nowait`)
		if writing {
			if copiedProjectSQLState(err) != "55P03" {
				t.Fatalf("source insert skipped acting upkeep: %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		t.Log("a dependent cannot legally predate this parent: the base's nondeferrable foreign key requires the parent at its insert")
		return
	}
	dependent, column, predicate := "refs", "to_rule_project", `from_id='first'`
	for _, second := range []bool{false, true} {
		id := "00000000-0000-4000-8000-000000000041"
		suffix := "first"
		number := "2"
		if second {
			id = "00000000-0000-4000-8000-000000000042"
			suffix = "second"
			number = "3"
		}
		switch table {
		case "check_results":
			dependent, column, predicate = "graph_nodes", "rule_project", `kind='result' and id='00000000-0000-4000-8000-000000000041'`
			copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event) values ('result',$1,'result','project','live',now(),'{}',0)`, id)
		case "pull_request_heads":
			dependent, column, predicate = "pull_request_reads_owed", "rule_project", `repo='acme/first'`
			copiedProjectExec(t, database.Pool, `insert into pull_request_reads_owed(repo,number,reason) values ($1,1,'failure')`, "acme/"+suffix)
		case "workflow_nodes":
			dependent, column, predicate = "workflow_tuples", "from_rule_project", `from_id='first'`
			copiedProjectExec(t, database.Pool, `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('step',$1,'state','value','live',now(),'{}',0)`, suffix)
		default:
			kind, target := "issue", "ACME-"+number
			switch table {
			case "artifacts":
				kind, target = "artifact", "ACME-1/"+suffix
			case "asks":
				kind, target = "ask", id
			case "comments":
				kind, target = "comment", id
			case "messages":
				kind, target = "message", id
			case "document_blocks":
				kind, target = "block", "ACME-1/fixture#"+suffix
			}
			copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other',$1,$2,$3)`, suffix, kind, target)
		}
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, "select from public."+dependent+" where "+predicate+" for update")
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
	copiedProjectExec(t, tx, copiedSourceInsertSQL(table, false))
	copiedProjectExec(t, tx, copiedSourceInsertSQL(table, true))
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	free := strings.ReplaceAll(predicate, "first", "second")
	free = strings.ReplaceAll(free, "000000000041", "000000000042")
	want := ""
	if writing {
		want = "ACME"
	}
	if got := copiedProjectValue(t, database.Pool, "select "+column+" from public."+dependent+" where "+free); got != want {
		t.Fatalf("%s free dependent=%q, want %q", table, got, want)
	}
	if got := copiedProjectValue(t, holder, "select "+column+" from public."+dependent+" where "+predicate); got != "" {
		t.Fatalf("%s locked dependent=%q", table, got)
	}
}

func TestCopiedSourcesRefuseHigherIsolationBeforeTheirRowsChange(t *testing.T) {
	t.Parallel()
	for _, table := range copiedProjectSources {
		t.Run(table, func(t *testing.T) {
			database := storetest.Open(t)
			prepareCopiedSource(t, database, table)
			for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
				t.Run(string(level), func(t *testing.T) {
					tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(t.Context())
					_, err = tx.Exec(t.Context(), copiedSourceUpdate(table))
					if copiedProjectSQLState(err) != "40001" {
						t.Fatalf("%s %s: %v", table, level, err)
					}
				})
			}
		})
	}
}
