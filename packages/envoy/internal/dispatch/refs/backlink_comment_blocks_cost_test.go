package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestIssueCountReadsCommentBlocksAsASet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	// The row-security trigger costs each block about half a millisecond. So it stamps block b of each comment, and the
	// other blocks are copies of that one, written with the triggers off. No count reads the comment list's marks, whose
	// two triggers fire in every session and cost each comment some milliseconds more.
	copies := func(prefix, comments string, first, last int) string {
		return fmt.Sprintf(`insert into comment_blocks select copied.*
			from comment_blocks stamped cross join generate_series(%[2]d,%[3]d) n
			cross join lateral jsonb_populate_record(stamped, jsonb_build_object(
				'block_id','%[1]s'||n,'node_id',stamped.comment_id::text||'#%[1]s'||n,'position',n+1)) copied
			where stamped.block_id='b' and stamped.comment_id in (select id from comments where issue_key='IBLOCK-2' order by id %[4]s)
			order by n, stamped.comment_id`, prefix, first, last, comments)
	}
	seedInOneTransaction(t, ctx, database.Pool, "comment block set", []struct{ what, statement string }{
		{"project", `insert into projects (key,name,default_assignee) values ('IBLOCK','IBLOCK','alice')`},
		{"issues", `insert into issues (key,project_key,number,title,created_by,rank) values ('IBLOCK-1','IBLOCK',1,'Target','{"kind":"user","id":"alice"}','U'), ('IBLOCK-2','IBLOCK',2,'Source','{"kind":"user","id":"alice"}','U')`},
		{"comment list marks off", `alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`},
		{"comments, first half", `insert into comments (issue_key,author,body) select 'IBLOCK-2','{"kind":"user","id":"alice"}','Comment '||n from generate_series(1,1500) n`},
		{"comments, second half", `insert into comments (issue_key,author,body) select 'IBLOCK-2','{"kind":"user","id":"alice"}','Comment '||n from generate_series(1501,3001) n`},
		{"blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'b',c.id::text||'#b',1,'paragraph','sha','excerpt',1,now() from comments c where c.issue_key='IBLOCK-2'`},
		{"triggers off", `set local session_replication_role = replica`},
		{"noise blocks, first half", copies("noise", "limit 1", 1, 15000)},
		{"noise blocks, second half", copies("noise", "limit 1", 15001, 30000)},
		{"unrelated blocks in a citing comment", copies("other", "offset 1 limit 1", 1, 10000)},
		{"many sparse citing comments, first quarter", copies("sparse", "offset 1 limit 100", 1, 250)},
		{"many sparse citing comments, second quarter", copies("sparse", "offset 1 limit 100", 251, 500)},
		{"many sparse citing comments, third quarter", copies("sparse", "offset 1 limit 100", 501, 750)},
		{"many sparse citing comments, last quarter", copies("sparse", "offset 1 limit 100", 751, 1000)},
		{"triggers on", `set local session_replication_role = origin`},
		{"links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'b',c.id::text||'#b','issue','IBLOCK-1','mentions' from comments c where c.issue_key='IBLOCK-2' and c.id <> (select id from comments where issue_key='IBLOCK-2' order by id limit 1)`},
		{"noise links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'noise'||n,c.id::text||'#noise'||n,'issue','NOISE-'||n,'mentions' from (select id from comments where issue_key='IBLOCK-2' order by id limit 1) c cross join generate_series(1,10000) n`},
		{"deferred checks", `set constraints all immediate`},
		{"comment list marks on", `alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`},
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
	seen, _ := VisibilityArg(reader).([]byte)
	types := []string{"text", "text[]", "jsonb"}
	literals := []string{`'IBLOCK-1'::text`, textArrayLiteral(nodeKinds), `'` + string(seen) + `'::jsonb`}
	target := backlinkTarget{kind: "issue", one: true}
	newArm := issueCommentBlockArm(target, "")
	oldArm := `select r.to_id from (
		with links as materialized (
			select r.to_id, r.comment_id, r.block_id, r.from_node from comment_block_refs r
			where r.to_kind = 'issue' and r.to_id = $1
		)
		select r.to_id from links r join comment_blocks b
			on b.comment_id = r.comment_id and b.block_id = r.block_id
		where b.position is not null and ` + issueCommentBlockVisibility() + `
	) r`
	if strings.Count(statement, newArm) != 1 {
		t.Fatal("missing set-based comment arm")
	}
	control := strings.Replace(statement, newArm, oldArm, 1)
	var controlID string
	var controlCount int
	var controlBlocks float64
	if err := storetest.WithoutStatementTimeout(ctx, conn, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, control, args...).Scan(&controlID, &controlCount); err != nil {
			return err
		}
		controlBlocks, _ = planBuffers(t, ctx, tx, tx, "generic", "comment_blocks_control", control, types, literals, args...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if controlID != "IBLOCK-1" || controlCount != 3000 {
		t.Fatalf("control counted %s: %d, want IBLOCK-1: 3000", controlID, controlCount)
	}
	t.Logf("old comment block control: %.0f shared buffers", controlBlocks)
	if controlBlocks <= 8000 {
		t.Errorf("old comment block control touched %.0f buffers, within bound", controlBlocks)
	}
	blocks, plan := planBuffers(t, ctx, conn, database.Pool, "generic", "comment_blocks_cost", statement, types, literals, args...)
	foundCurrent := false
	for _, node := range explaintest.Nodes(t, plan) {
		if node.SubplanName == "CTE current_blocks" {
			foundCurrent = true
			if node.Rows*node.Loops > 3000 {
				t.Errorf("the current-block set materialized %.0f rows for 3000 links", node.Rows*node.Loops)
			}
		}
	}
	var blocksExamined float64
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation == "comment_blocks" && scan.Node.Type != "Bitmap Index Scan" {
			blocksExamined += scan.RowsRead
		}
	}
	t.Logf("comment blocks examined: %.0f", blocksExamined)
	if blocksExamined == 0 || blocksExamined > 10000 {
		t.Errorf("examined %.0f comment blocks for 3000 links, want 1 to 10000", blocksExamined)
	}
	if !foundCurrent {
		t.Error("the plan contains no current_blocks CTE to measure")
	}
	t.Logf("comment block count: %.0f shared buffers", blocks)
	if blocks > 8000 {
		t.Errorf("comment block count touched %.0f shared buffers, want <= 8000: %s", blocks, plan)
	}
}
