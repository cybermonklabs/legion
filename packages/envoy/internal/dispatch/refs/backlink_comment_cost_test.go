package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The comment-block arm must not probe every block's visibility separately.
// The unrelated references keep the target selective under the planner's statistics.
func TestIssueCountReadsCommentBlockVisibilityAsASet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "comment cost", []struct{ what, statement string }{
		{"project", `insert into projects (key,name,default_assignee) values ('ICOST','ICOST','alice')`},
		{"issues", `insert into issues (key,project_key,number,title,created_by,rank) values ('ICOST-1','ICOST',1,'Target','{"kind":"user","id":"alice"}','U'), ('ICOST-2','ICOST',2,'Source','{"kind":"user","id":"alice"}','U')`},
		{"comment", `insert into comments (issue_key,author,body) values ('ICOST-2','{"kind":"user","id":"alice"}','Source')`},
		{"blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
    select c.id,'b'||n,c.id::text||'#b'||n,n,'paragraph','sha','excerpt',1,now() from comments c cross join generate_series(1,3000) n where c.issue_key='ICOST-2'`},
		{"private source nodes", `insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event)
			select 'comment_block',c.id::text||'#b'||n,'paragraph','author','live',now(),'{"kind":"user","id":"alice"}',0
			from comments c cross join generate_series(1,30) n where c.issue_key='ICOST-2'`},
		{"noise", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
    select c.id,'noise'||n,c.id::text||'#noise'||n,'issue','NOISE-'||n,'mentions' from comments c cross join generate_series(1,10000) n where c.issue_key='ICOST-2'`},
	})
	const (
		controlLinks = 300
		totalLinks   = 3000
		insertLinks  = `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'b'||n,c.id::text||'#b'||n,'issue','ICOST-1','mentions'
			from comments c cross join generate_series($1::integer,$2::integer) n where c.issue_key='ICOST-2'`
	)
	if _, err := database.Pool.Exec(ctx, insertLinks, 1, controlLinks); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	who := model.Actor{Kind: "user", ID: "alice"}
	statement, args, err := backlinkCountStatement(ctx, who, "issue", []string{"ICOST-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	oldVisibility := VisibleKind("comment_block", `r.from_node`, backlinkSeen)
	newVisibility := issueCommentBlockVisibility()
	if strings.Count(statement, newVisibility) != 1 {
		t.Fatal("the statement does not contain exactly one set visibility test")
	}
	owned := issueCommentBlockOwned()
	if strings.Count(statement, owned) != 1 {
		t.Fatal("the statement does not leave out the comments of direct posts exactly once")
	}
	// With the owner's test beside it, the planner reads the per-source visibility through a cheaper
	// plan, and the control would no longer show what that visibility costs.
	control := strings.NewReplacer(newVisibility, oldVisibility, owned, `true`).Replace(statement)
	var controlID string
	var controlCount int
	var controlBlocks float64
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, control, args...).Scan(&controlID, &controlCount); err != nil {
			return err
		}
		controlBlocks, _ = planBuffers(t, ctx, tx, tx, "custom", "comment_cost_control", control, nil, nil, args...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if controlID != "ICOST-1" || controlCount != controlLinks {
		t.Fatalf("control counted %s: %d, want ICOST-1: %d", controlID, controlCount, controlLinks)
	}
	t.Logf("old per-source visibility control: %.0f shared buffers", controlBlocks)
	if controlBlocks <= 2000 {
		t.Errorf("the old visibility control touched %.0f shared buffers, within the 2000 bound", controlBlocks)
	}

	// The per-source control exceeds the buffer bound on 300 links. Only
	// the production query and the source-key control need the full fixture.
	if _, err := database.Pool.Exec(ctx, insertLinks, controlLinks+1, totalLinks); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event)
		select 'comment_block','unrelated-'||n,'paragraph','author','live',now(),'{"kind":"user","id":"bob"}',0
		from generate_series(1,10000) n
	`); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	counts, err := BacklinkCounts(ctx, database.Pool, who, "issue", []string{"ICOST-1"}, nil)
	if err != nil || counts["ICOST-1"] != totalLinks {
		t.Fatalf("author's count = %d, error %v; want %d", counts["ICOST-1"], err, totalLinks)
	}
	other, err := BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "bob"}, "issue", []string{"ICOST-1"}, nil)
	if err != nil || other["ICOST-1"] != 2970 {
		t.Fatalf("other reader's count = %d, error %v; want 2970", other["ICOST-1"], err)
	}
	blocks, plan := planBuffers(t, ctx, conn, database.Pool, "custom", "comment_cost", statement, nil, nil, args...)
	const sourceRestriction = `and hidden.id = any(array(select from_node from links))`
	if strings.Count(statement, sourceRestriction) != 1 {
		t.Fatal("the hidden-node source restriction is missing")
	}
	unkeyed := strings.Replace(statement, sourceRestriction, "", 1)
	var unkeyedPlan []byte
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		_, unkeyedPlan = planBuffers(t, ctx, tx, tx, "custom", "comment_cost_unkeyed", unkeyed, nil, nil, args...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	hiddenRows := func(p []byte) float64 {
		var rows float64
		for _, node := range explaintest.Nodes(t, p) {
			if node.Relation == "graph_nodes" && node.Alias == "hidden" {
				rows = max(rows, node.Loops*(node.Rows+node.RowsRemovedByFilter+node.RowsRemovedByIndexRecheck))
			}
		}
		return rows
	}
	t.Logf("hidden-node rows: keyed %.0f, unkeyed control %.0f", hiddenRows(plan), hiddenRows(unkeyedPlan))
	if got := hiddenRows(unkeyedPlan); got < 10000 {
		t.Errorf("the unkeyed hidden-node control read %.0f rows, want at least 10000", got)
	}
	if got := hiddenRows(plan); got > 1000 {
		t.Errorf("the target-keyed hidden-node scan read %.0f rows, want at most 1000", got)
	}
	t.Logf("comment block count: %.0f shared buffers", blocks)
	if blocks > 2000 {
		t.Errorf("comment block count touched %.0f shared buffers, want <= 2000: %s", blocks, plan)
	}
}
