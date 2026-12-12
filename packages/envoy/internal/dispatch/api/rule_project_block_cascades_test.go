package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	ruleProjectSourceInventories["a_second_block_rechecks_a_link_the_fill_holds"] = func(t *testing.T, _ *ruleProjectInventory) { testCopiedSecondBlock(t) }
}

func testCopiedSecondBlock(t *testing.T) {
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	const first = "00000000-0000-4000-8000-000000000051"
	const second = "00000000-0000-4000-8000-000000000052"
	copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by)
		values ($1::uuid,'ACME-1','ACME','address','First','doc','{}')`, first)
	copiedProjectExec(t, database.Pool, `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,position,changed_version,changed_at)
		values ($1::uuid,'block','ACME-1/address#block','paragraph','digest','first',1,1,now())`, first)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','held-link','block','ACME-1/address#block')`)
	copiedProjectExec(t, database.Pool, `update artifacts set issue_key='BETA-1' where id=$1::uuid`, first)
	if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='held-link'`); got != "BETA" {
		t.Fatal(got)
	}
	copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by)
		values ($1::uuid,'ACME-1','ACME','address','Second','doc','{}')`, second)
	copiedProjectExec(t, database.Pool, `alter table refs disable trigger a_rule_project_copy`)
	copiedProjectExec(t, database.Pool, `update refs set to_rule_project=null where from_id='held-link'`)
	copiedProjectExec(t, database.Pool, `alter table refs enable trigger a_rule_project_copy`)
	fill, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer fill.Rollback(t.Context())
	copiedProjectExec(t, fill, `select from refs where from_id='held-link' for update`)
	copiedProjectExec(t, fill, `update refs set to_rule_project='BETA' where from_id='held-link'`)
	writer, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	finished := make(chan error, 1)
	go func() {
		_, err := writer.Exec(t.Context(), `insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,position,changed_version,changed_at)
			values ($1::uuid,'block','ACME-1/address#block','paragraph','digest','second',1,1,now())`, second)
		if err == nil {
			err = writer.Commit(t.Context())
		}
		finished <- err
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, fill, writer.Conn().PgConn().PID(), finished); early {
		t.Fatalf("second block did not wait for the fill-held newest link: %v", answer)
	}
	if err := fill.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second block after the link's fill commits", finished); err != nil {
		t.Fatal(err)
	}
	if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='held-link'`); got != "" {
		t.Fatalf("second block kept a stale copy: %q", got)
	}
	locked, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(t.Context())
	copiedProjectExec(t, locked, `select from document_blocks where artifact_id=$1::uuid for update`, first)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','skipped-match','block','ACME-1/address#block')`)
	if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='skipped-match'`); got != "" {
		t.Fatalf("skipped match selected the other document's project: %q", got)
	}
	if err := locked.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	copiedProjectExec(t, database.Pool, `delete from document_blocks where artifact_id=$1::uuid`, first)
	for _, source := range []string{"held-link", "skipped-match"} {
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id=$1`, source); got != "ACME" {
			t.Fatalf("%s after first block deletion: %q", source, got)
		}
	}
	copiedProjectExec(t, database.Pool, `delete from document_blocks where artifact_id=$1::uuid`, second)
	for _, source := range []string{"held-link", "skipped-match"} {
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id=$1`, source); got != "" {
			t.Fatalf("%s outlived its last block: %q", source, got)
		}
	}
	newRuleProjectFillWorld(t, database).run(store.RuleProjectFill{Batch: 1})
	if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='held-link'`); got != "" {
		t.Fatal(got)
	}
}
