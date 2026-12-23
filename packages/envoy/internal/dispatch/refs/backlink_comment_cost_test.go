package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	if _, err := database.Pool.Exec(ctx, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}
	who := model.Actor{Kind: "user", ID: "alice"}
	statement, args, err := backlinkCountStatement(ctx, who, *model.ServerViewer, "issue", []string{"ICOST-1"}, nil)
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
	control := strings.Replace(statement, newVisibility, oldVisibility, 1)
	var controlID string
	var controlCount int
	if err := database.Pool.QueryRow(ctx, control, args...).Scan(&controlID, &controlCount); err != nil {
		t.Fatal(err)
	}
	if controlID != "ICOST-1" || controlCount != controlLinks {
		t.Fatalf("control counted %s: %d, want ICOST-1: %d", controlID, controlCount, controlLinks)
	}
	controlBlocks, _ := planBuffers(t, ctx, conn, database.Pool, "custom", "comment_cost_control", control, nil, nil, args...)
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
		from generate_series(1,10000) n;
		analyze comment_block_refs,graph_nodes
	`); err != nil {
		t.Fatal(err)
	}
	counts, err := BacklinkCounts(ctx, database.Pool, who, *model.ServerViewer, "issue", []string{"ICOST-1"}, nil)
	if err != nil || counts["ICOST-1"] != totalLinks {
		t.Fatalf("author's count = %d, error %v; want %d", counts["ICOST-1"], err, totalLinks)
	}
	other, err := BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "bob"}, *model.ServerViewer, "issue", []string{"ICOST-1"}, nil)
	if err != nil || other["ICOST-1"] != 2970 {
		t.Fatalf("other reader's count = %d, error %v; want 2970", other["ICOST-1"], err)
	}
	blocks, plan := planBuffers(t, ctx, conn, database.Pool, "custom", "comment_cost", statement, nil, nil, args...)
	const sourceRestriction = `and hidden.id = any(array(select from_node from links))`
	if strings.Count(statement, sourceRestriction) != 1 {
		t.Fatal("the hidden-node source restriction is missing")
	}
	unkeyed := strings.Replace(statement, sourceRestriction, "", 1)
	_, unkeyedPlan := planBuffers(t, ctx, conn, database.Pool, "custom", "comment_cost_unkeyed", unkeyed, nil, nil, args...)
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

func TestIssueCountReadsCommentParentVisibilityOncePerComment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "comment parent cost", []struct{ what, statement string }{
		{"projects", `insert into projects (key,name,default_assignee) values ('CPUB','CPUB','alice'), ('CPRIV','CPRIV','alice')`},
		{"issues", `insert into issues (key,project_key,number,title,created_by,rank) values
			('CPUB-1','CPUB',1,'Target','{"kind":"user","id":"alice"}','U'),
			('CPUB-2','CPUB',2,'Public source','{"kind":"user","id":"alice"}','U'),
			('CPRIV-1','CPRIV',1,'Private source','{"kind":"user","id":"alice"}','U')`},
		{"comments", `insert into comments (issue_key,author,body) values
			('CPUB-2','{"kind":"user","id":"alice"}','Visible'),
			('CPRIV-1','{"kind":"user","id":"alice"}','Private')`},
		{"comment nodes", `insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key)
			select 'comment',c.id::text,'comment','project','live',now(),c.author,0,i.project_key
			from comments c join issues i on i.key=c.issue_key
			where c.issue_key in ('CPUB-2','CPRIV-1')`},
		{"unrelated graph nodes", `insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key)
			select 'comment','unrelated-'||n,'comment','project','live',now(),'{"kind":"user","id":"alice"}',0,'CPRIV'
			from generate_series(1,10000) n`},
		{"blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'b'||n,c.id::text||'#b'||n,n,'paragraph','sha','excerpt',1,now()
			from comments c cross join lateral generate_series(1, case when c.issue_key='CPUB-2' then 3000 else 1 end) n
			where c.issue_key in ('CPUB-2','CPRIV-1')`},
		{"links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select b.comment_id,b.block_id,b.node_id,'issue','CPUB-1','mentions'
			from comment_blocks b join comments c on c.id=b.comment_id
			where c.issue_key in ('CPUB-2','CPRIV-1')`},
	})
	if _, err := database.Pool.Exec(ctx, `analyze comment_blocks,comment_block_refs,graph_nodes`); err != nil {
		t.Fatal(err)
	}

	who := model.Actor{Kind: "user", ID: "bob"}
	target := backlinkTarget{kind: "issue", one: true, hides: "$2"}
	// Measure only the production comment-block arm: the full count has other
	// graph_nodes unread scans. Check the answer through the full count below.
	statement := target.grouped([]string{issueCommentBlockArm(target, "")})
	check := func(t *testing.T, viewer model.Viewer, wantCount int, wantLoops float64) {
		t.Helper()
		counts, err := BacklinkCounts(ctx, database.Pool, who, viewer, "issue", []string{"CPUB-1"}, nil)
		if err != nil || counts["CPUB-1"] != wantCount {
			t.Fatalf("count = %d, error %v; want %d", counts["CPUB-1"], err, wantCount)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement, nil, "CPUB-1", access.VisibilityArgument(viewer), VisibilityArg(who))
		var loops, rows float64
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation == "graph_nodes" && node.Alias == "unread" {
				loops += node.Loops
				rows += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			}
		}
		t.Logf("comment parent graph_nodes unread: %.0f loops, %.1f rows read (per-loop averages)", loops, rows)
		if loops != wantLoops {
			t.Errorf("comment parent visibility ran %.0f graph_nodes unread loops, want %.0f:\n%s", loops, wantLoops, explaintest.Outline(t, plan))
		}
		// EXPLAIN rounds per-loop counts, so only the number of lookups is exact.
		if rows > wantLoops*1.5 {
			t.Errorf("comment parent visibility read %.1f graph_nodes unread rows for %.0f parent lookups", rows, wantLoops)
		}
	}
	t.Run("no_private_projects", func(t *testing.T) {
		check(t, model.Viewer{Person: "bob", Open: true, Sees: []string{"CPUB", "CPRIV"}}, 3001, 0)
	})
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'CPRIV'`); err != nil {
		t.Fatal(err)
	}
	t.Run("private_project", func(t *testing.T) {
		check(t, model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"CPUB"}}, 3000, 2)
	})
}
