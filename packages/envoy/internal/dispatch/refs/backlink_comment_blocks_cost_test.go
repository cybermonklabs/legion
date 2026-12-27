package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestIssueCountReadsCommentBlocksAsASet(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "comment block set", []struct{ what, statement string }{
		{"project", `insert into projects (key,name,default_assignee) values ('IBLOCK','IBLOCK','alice')`},
		{"issues", `insert into issues (key,project_key,number,title,created_by,rank) values ('IBLOCK-1','IBLOCK',1,'Target','{"kind":"user","id":"alice"}','U'), ('IBLOCK-2','IBLOCK',2,'Source','{"kind":"user","id":"alice"}','U')`},
		{"comments", `insert into comments (issue_key,author,body) select 'IBLOCK-2','{"kind":"user","id":"alice"}','Comment '||n from generate_series(1,3001) n`},
		{"blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'b',c.id::text||'#b',1,'paragraph','sha','excerpt',1,now() from comments c where c.issue_key='IBLOCK-2'`},
		{"noise blocks", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'noise'||n,c.id::text||'#noise'||n,n+1,'paragraph','sha','excerpt',1,now() from (select id from comments where issue_key='IBLOCK-2' order by id limit 1) c cross join generate_series(1,30000) n`},
		{"unrelated blocks in a citing comment", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'other'||n,c.id::text||'#other'||n,n+1,'paragraph','sha','excerpt',1,now() from (select id from comments where issue_key='IBLOCK-2' order by id offset 1 limit 1) c cross join generate_series(1,10000) n`},
		{"many sparse citing comments", `insert into comment_blocks (comment_id,block_id,node_id,position,type,text_sha256,excerpt,changed_revision,changed_at)
			select c.id,'sparse'||n,c.id::text||'#sparse'||n,n+1,'paragraph','sha','excerpt',1,now()
			from (select id from comments where issue_key='IBLOCK-2' order by id offset 1 limit 100) c cross join generate_series(1,1000) n`},
		{"links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'b',c.id::text||'#b','issue','IBLOCK-1','mentions' from comments c where c.issue_key='IBLOCK-2' and c.id <> (select id from comments where issue_key='IBLOCK-2' order by id limit 1)`},
		{"noise links", `insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
			select c.id,'noise'||n,c.id::text||'#noise'||n,'issue','NOISE-'||n,'mentions' from (select id from comments where issue_key='IBLOCK-2' order by id limit 1) c cross join generate_series(1,10000) n`},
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
	newArm := issueItemBlocksArm(ItemComment, target, "")
	oldArm := `select r.to_id from (
		with links as materialized (
			select r.to_id, r.comment_id, r.block_id, r.from_node from comment_block_refs r
			where r.to_kind = 'issue' and r.to_id = $1
		)
		select r.to_id from links r join comment_blocks b
			on b.comment_id = r.comment_id and b.block_id = r.block_id
		where b.position is not null and ` + issueItemBlocksVisibility(ItemComment) + `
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

// itemBlocksArms are the count's arm over the blocks of one kind of item, as it is and with VisibleKind asked for each block.
func itemBlocksArms(t *testing.T, kind ItemKind) (set, eachBlock string) {
	t.Helper()
	arm := issueItemBlocksArm(kind, backlinkTarget{kind: "issue"}, "")
	each := strings.Replace(arm, issueItemBlocksVisibility(kind), `r.from_node in (select source.from_node from links source
		where `+VisibleKind(kind.BlockKind(), "source.from_node", backlinkSeen)+`)`, 1)
	if each == arm {
		t.Fatalf("the arm over the blocks of a %s holds no test that a control can replace", kind)
	}
	counted := func(arm string) string {
		return `select cited.to_id from (` + arm + `) cited where $2::text[] is not null order by 1`
	}
	return counted(arm), counted(each)
}

func TestTheIssueCountTestsAnItemsBlocksTogetherAsOneByOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const seen, hidden, node, reserved = "BSEEN", "BHIDDEN", graphstore.VisibilityProject, graphstore.VisibilityAuthor
	items := []struct{ name, project, kept string }{
		{name: "seen", project: seen}, {name: "hidden", project: hidden}, {name: "kept", project: seen, kept: "bob"},
	}
	blocks := []struct {
		name, item, block, node, nodeKept, visibility, author, state string
		removed, counted                                             bool
	}{
		{name: "a node that the reader sees", item: "seen", block: seen, node: seen, visibility: node, author: "bob", state: "live", counted: true},
		{name: "a second node that the reader sees", item: "seen", block: seen, node: seen, visibility: node, author: "bob", state: "live", counted: true},
		{name: "no node", item: "seen", block: seen, counted: true},
		{name: "a node that is gone", item: "seen", block: seen, node: seen, visibility: node, author: "bob", state: "gone", counted: true},
		{name: "a node reserved for the reader", item: "seen", block: seen, node: seen, visibility: reserved, author: "alice", state: "live", counted: true},
		{name: "a node reserved for another", item: "seen", block: seen, node: seen, visibility: reserved, author: "bob", state: "live"},
		{name: "a node of a hidden project", item: "seen", block: seen, node: hidden, visibility: node, author: "bob", state: "live"},
		{name: "a node kept for another", item: "seen", block: seen, node: seen, nodeKept: "bob", visibility: node, author: "bob", state: "live"},
		{name: "a block of a hidden project", item: "seen", block: hidden, node: seen, visibility: node, author: "bob", state: "live"},
		{name: "a block that its item removed", item: "seen", block: seen, node: seen, visibility: node, author: "bob", state: "live", removed: true},
		{name: "an item of a hidden project", item: "hidden", block: seen, node: seen, visibility: node, author: "bob", state: "live"},
		{name: "an item of a hidden project and no node", item: "hidden", block: seen},
		{name: "an item kept for another", item: "kept", block: seen, node: seen, visibility: node, author: "bob", state: "live"},
	}
	var names, want []string
	for _, block := range blocks {
		names = append(names, block.name)
		if block.counted {
			want = append(want, block.name)
		}
	}
	slices.Sort(want)
	seed := func(tx pgx.Tx, kind ItemKind) error {
		tables, err := kind.tables()
		if err != nil {
			return err
		}
		words, revision, revisionValue := "body", ", changed_revision", ", 1"
		targets, targetValue := `, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties`,
			`, array[$2::text], false, '{}', '{}', false, '{}'`
		switch kind {
		case ItemMessage:
			revision, revisionValue = "", ""
		case ItemAsk:
			words, targets, targetValue = "question", "", ""
		}
		ids := map[string]string{}
		for _, item := range items {
			var id string
			if err := tx.QueryRow(ctx, `insert into `+tables.items+` (issue_key, author, `+words+`, project_key, reader_person, parties, copied_reader_people`+targets+`)
				values ('BSEEN-1', '{"kind":"user","id":"bob"}', $1::text, $2::text, nullif($3::text, ''), '{}', '{}'`+targetValue+`) returning id::text`,
				item.name, item.project, item.kept).Scan(&id); err != nil {
				return fmt.Errorf("seed the %s %s: %w", item.name, kind, err)
			}
			ids[item.name] = id
		}
		for index, block := range blocks {
			id, blockID := ids[block.item], fmt.Sprintf("b%d", index+1)
			address := string(kind) + "/" + id + "#" + blockID
			if _, err := tx.Exec(ctx, `insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, removed_at, type, text_sha256, excerpt,
					made_at, changed_at`+revision+`, project_key, parties, copied_reader_people`+targets+`)
				values ($1::uuid, $3::text, $4::text, case when not $5::boolean then 1 end, case when $5::boolean then now() end, 'paragraph', 'sha', 'excerpt',
					now(), now()`+revisionValue+`, $2::text, '{}', '{}'`+targetValue+`)`, id, block.block, blockID, address, block.removed); err != nil {
				return fmt.Errorf("seed the block of %s with %s: %w", kind, block.name, err)
			}
			if _, err := tx.Exec(ctx, `insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, project_key, parties, target_project_key,
					target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties, copied_reader_people)
				values ($1::uuid, $2::text, $3::text, 'issue', $4::text, 'mentions', 'BSEEN', '{}', 'BSEEN', false, '{}', '{}', false, '{}', '{}')`,
				id, blockID, address, block.name); err != nil {
				return fmt.Errorf("seed the link of %s with %s: %w", kind, block.name, err)
			}
			if block.node == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, subject_project,
					reader_person, parties, subject_parties, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required,
					copied_parties, copied_reader_people)
				values ($1::text, $2::text, 'paragraph', $3::text, $4::text, '{}', now(), jsonb_build_object('kind', 'user', 'id', $5::text), 0, $6::text, $6::text,
					nullif($7::text, ''), '{}', '{}', array[$6::text], false, '{}', '{}', false, '{}', '{}')`,
				kind.BlockKind(), address, block.visibility, block.state, block.author, block.node, block.nodeKept); err != nil {
				return fmt.Errorf("seed the node of %s with %s: %w", kind, block.name, err)
			}
		}
		return nil
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica;
			insert into projects (key, name, default_assignee) values ('BSEEN', 'Seen', 'alice'), ('BHIDDEN', 'Hidden', 'alice')`); err != nil {
			return err
		}
		for _, kind := range itemKinds {
			if err := seed(tx, kind); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	request := storetest.Request(t, database).Pool
	for _, kind := range itemKinds {
		if test := notStaleOfLiteralKind(kind.BlockKind(), "address"); test != "true" {
			t.Errorf("a block of a %s can be stale (%s), which the test of its blocks together does not ask", kind, test)
		}
		set, eachBlock := itemBlocksArms(t, kind)
		for index, viewer := range []store.Viewer{
			{Person: "alice", Sees: []string{seen}, Open: true},
			{Person: "alice", Sees: []string{seen, hidden}, Open: true},
			{Person: "carol", Sees: []string{seen}},
		} {
			count := func(statement string) []string {
				t.Helper()
				rows, err := request.Query(store.WithViewer(ctx, viewer), statement, names, nodeKinds, VisibilityArg(model.BrowserActor(viewer.Person)))
				if err != nil {
					t.Fatalf("count the blocks of each %s as %+v: %v", kind, viewer, err)
				}
				cited, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("count the blocks of each %s as %+v: %v", kind, viewer, err)
				}
				slices.Sort(cited)
				return cited
			}
			together, oneByOne := count(set), count(eachBlock)
			if !slices.Equal(together, oneByOne) {
				t.Errorf("as %+v the blocks of a %s tested together count %q, and one by one %q", viewer, kind, together, oneByOne)
			}
			if index == 0 && !slices.Equal(together, want) {
				t.Errorf("as %+v the count of a %s's blocks holds %q, want %q", viewer, kind, together, want)
			}
		}
	}
}

func TestARequestCountsTheBlocksOfALongItemWithoutAProbeForEach(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	seedInOneTransaction(t, ctx, database.Pool, "long comment and message", []struct{ what, statement string }{
		{"project", `insert into projects (key, name, default_assignee) values ('LONG', 'Long', 'alice')`},
		{"issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('LONG-1', 'LONG', 1, 'Target', '{"kind":"user","id":"alice"}', 'U')`},
		{"comment", `insert into comments (issue_key, author, body) values ('LONG-1', '{"kind":"user","id":"alice"}', 'Long')`},
		{"message", `insert into messages (issue_key, author, body) values ('LONG-1', '{"kind":"user","id":"alice"}', 'Long')`},
		{"comment blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select c.id, 'b' || n, 'comment/' || c.id::text || '#b' || n, n, 'paragraph', 'sha', 'excerpt', 1, now() from comments c, generate_series(1, 3000) n`},
		{"message blocks", `insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			select m.id, 'b' || n, 'message/' || m.id::text || '#b' || n, n, 'paragraph', 'sha', 'excerpt', now(), now() from messages m, generate_series(1, 3000) n`},
		{"comment links", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			select b.comment_id, b.block_id, b.node_id, 'issue', 'LONG-1', 'mentions' from comment_blocks b`},
		{"message links", `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			select b.message_id, b.block_id, b.node_id, 'issue', 'LONG-1', 'mentions' from message_blocks b`},
	})
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze comments, comment_blocks, comment_block_refs, messages, message_blocks, message_block_refs, graph_nodes`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database).Pool
	read := store.WithViewer(ctx, store.Viewer{Person: "alice", Sees: []string{"LONG"}, Open: true})
	buffers := func(statement string) float64 {
		t.Helper()
		var plan []byte
		if err := request.QueryRow(read, `explain (analyze, buffers, format json) `+statement,
			[]string{"LONG-1"}, nodeKinds, VisibilityArg(model.BrowserActor("alice"))).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		root := explaintest.Nodes(t, explaintest.OnePlan(t, plan))[0]
		if root.Rows != 3000 {
			t.Fatalf("the arm counted %.0f blocks, want 3000", root.Rows)
		}
		return root.SharedHitBlocks + root.SharedReadBlocks
	}
	const most = 1500
	for _, kind := range []ItemKind{ItemComment, ItemMessage} {
		set, eachBlock := itemBlocksArms(t, kind)
		together, oneByOne := buffers(set), buffers(eachBlock)
		t.Logf("shared buffers for the 3000 blocks of one %s: %.0f together, %.0f one by one", kind, together, oneByOne)
		if together > most {
			t.Errorf("the count touched %.0f shared buffers for the 3000 blocks of one %s, want at most %d", together, kind, most)
		}
		if oneByOne <= most {
			t.Errorf("the control touched %.0f shared buffers for the 3000 blocks of one %s, within the bound of %d", oneByOne, kind, most)
		}
	}
}

func TestOnlyARequestMayAskWhichNodesAreRecorded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var callers []string
	if err := database.Pool.QueryRow(t.Context(), `
		select array_agg(case when granted.grantee = 0 then 'public' else granted.grantee::regrole::text end)
		from pg_proc p cross join lateral aclexplode(p.proacl) granted
		where p.oid = 'public.dispatch_graph_nodes_recorded(text, text[])'::regprocedure and granted.grantee <> p.proowner`).Scan(&callers); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(callers, []string{store.RequestRole}) {
		t.Errorf("dispatch_graph_nodes_recorded may be called by %q besides its owner, want %s alone", callers, store.RequestRole)
	}
}
