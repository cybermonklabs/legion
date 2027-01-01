package refs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestIssueCountReadsNoCommentBlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "comment block links", []struct{ what, statement string }{
		{"stop the key stamps of the blocks", `alter table comment_blocks disable trigger zz_row_security_stamp;
			alter table comment_block_refs disable trigger zz_row_security_stamp`},
		{"project", `insert into projects (key,name,default_assignee) values ('IBLOCK','IBLOCK','alice')`},
		{"issues", `insert into issues (key,project_key,number,title,created_by,rank) values ('IBLOCK-1','IBLOCK',1,'Target','{"kind":"user","id":"alice"}','U'), ('IBLOCK-2','IBLOCK',2,'Source','{"kind":"user","id":"alice"}','U')`},
		{"comments", `insert into comments (issue_key,author,body) select 'IBLOCK-2','{"kind":"user","id":"alice"}','Comment '||n from generate_series(1,3000) n`},
		{"blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'b',c.id::text||'#b',1,'paragraph','sha','excerpt',1,now() from comments c where c.issue_key='IBLOCK-2'`},
		{"links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'b',c.id::text||'#b','issue','IBLOCK-1','mentions' from comments c where c.issue_key='IBLOCK-2'`},
	})
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	reader := model.Actor{Kind: "user", ID: "alice"}
	counts, err := BacklinkCounts(ctx, database.Pool, reader, "issue", []string{"IBLOCK-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if counts["IBLOCK-1"] != 3000 {
		t.Fatalf("got %d backlinks, want 3000", counts["IBLOCK-1"])
	}
	statement, args, err := backlinkCountStatement(ctx, reader, "issue", []string{"IBLOCK-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	seen, _ := VisibilityArg(reader).(json.RawMessage)
	buffers, plan := planBuffers(t, ctx, conn, database.Pool, "generic", "comment_blocks_cost", statement, []string{"text", "text[]", "jsonb"},
		[]string{`'IBLOCK-1'::text`, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}, args...)
	t.Logf("the count of 3000 comment block links: %.0f shared buffers", buffers)
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation == "comment_blocks" {
			t.Errorf("the count reads comment_blocks (%s), and a link stands only while its block does: %s", scan.Node.Type, plan)
		}
	}
}
