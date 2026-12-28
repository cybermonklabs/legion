package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/benchtime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()

	issueCount, ok := backlinkCountSQL("issue", nil, false)
	if !ok {
		t.Fatal("backlinkArms declares no arm for an issue, so the issue read's count has no statement")
	}
	issueIDs := []string{subjects.Issue}
	runner.Pair(t, "refs.BacklinkCounts over an issue",
		benchtime.Statement{SQL: refstest.ViewBacklinkCountSQL("graph_edges", "issue", false), Args: []any{"issue", issueIDs, nodeKinds}},
		benchtime.Statement{SQL: issueCount, Args: []any{issueIDs, nodeKinds, VisibilityArg(model.Actor{})}})

	askIDs := askPageSubject(t, runner)
	askCount, ok := backlinkCountSQL("ask", AskBacklinkExclusions, false)
	if !ok {
		t.Fatal("backlinkArms declares no arm for an ask, so the ask page's count has no statement")
	}
	runner.Pair(t, "refs.BacklinkCounts over an issue's asks",
		benchtime.Statement{SQL: refstest.ViewBacklinkCountSQL("graph_edges", "ask", true), Args: []any{"ask", askIDs, nodeKinds, AskBacklinkExclusions}},
		benchtime.Statement{SQL: askCount, Args: []any{askIDs, nodeKinds, VisibilityArg(model.Actor{}), AskBacklinkExclusions}})

	message := timingSubject(t, runner, "the root message with the most replies", "replies", `
		select m.id::text, count(*) from messages m join messages r on r.in_reply_to = m.id
		where m.in_reply_to is null
		group by m.id order by count(*) desc, m.id limit 1`)
	ask := itemBlocksSubject(t, runner, ItemAsk)
	comment := itemBlocksSubject(t, runner, ItemComment)
	document := timingSubject(t, runner, "subjects.AnchoredDocument, by its ref_key", "links that end at its current blocks", `
		select a.ref_key, (select count(*) from document_blocks d
		                   join graph_edges g on g.to_kind = 'block' and g.to_id = d.node_id
		                   where d.artifact_id = a.id)
		from artifacts a where a.id = $1::uuid`, subjects.AnchoredDocument)

	part := []string{"part_of"}
	seen := VisibilityArg(model.Actor{})
	messageQuery := Query{Direction: "in", Kind: "message", ID: message, ExcludeKinds: part}
	documentQuery := Query{Direction: "in", Kind: "artifact", ID: document, ExcludeKinds: part}
	strict := []timedEdgesRead{
		{"refs.Edges in, the root message with the most replies",
			messageQuery,
			mainEdgesInMessage, []any{"message", message, message, part}, []any{message, message, seen, part}},
		{"refs.Edges in, the anchored document",
			documentQuery,
			mainEdgesInDocument, []any{"artifact", document, part}, []any{document, seen, part}},
		{"refs.Edges in, the ask whose current parts most links end at",
			Query{Direction: "in", Kind: "ask", ID: ask},
			mainEdgesInAsk, []any{"ask", ask, ask}, []any{ask, ask, seen}},
		{"refs.Edges in, the same ask as its panel reads it",
			Query{Direction: "in", Kind: "ask", ID: ask, ExcludeKinds: AskBacklinkExclusions},
			mainEdgesInAskPanel, []any{"ask", ask, ask, AskBacklinkExclusions}, []any{ask, ask, seen, AskBacklinkExclusions}},
		{"refs.Edges in, the comment whose current blocks most links end at",
			Query{Direction: "in", Kind: "comment", ID: comment, ExcludeKinds: part},
			mainEdgesInComment, []any{"comment", comment, comment, part}, []any{comment, comment, seen, part}},
	}
	referencedBy := timedEdgesRead{"refs.Edges in, the anchored document as refs.ReferencedBy reads it",
		Query{Direction: "in", Kind: "artifact", ID: document, Kinds: []string{"mentions"}, WholeDocuments: true},
		mainEdgesInWholeDocument, []any{"artifact", document, []string{"mentions"}}, []any{document, seen, []string{"mentions"}}}
	strictSides := make([][2]benchtime.Statement, len(strict))
	for index, read := range strict {
		strictSides[index][0], strictSides[index][1] = read.sides(t, runner)
	}
	referencedByBefore, referencedByAfter := referencedBy.sides(t, runner)
	for index, read := range strict {
		runner.Pair(t, read.name, strictSides[index][0], strictSides[index][1])
	}
	runner.PairWithin(t, referencedBy.name, []benchtime.Statement{referencedByBefore}, []benchtime.Statement{referencedByAfter})

	mostLinked := timingSubject(t, runner, "the issue of "+subjects.Project+" with the most link rows into it and its own content",
		"link rows into it and its own content", `
		select i.key, `+linksIntoIssue("i.key")+` from issues i
		where i.project_key = $1
		order by 2 desc, i.key limit 1`, subjects.Project)
	closures := []closureRead{
		readClosure(t, runner, "subjects.Issue", subjects.Issue),
		readClosure(t, runner, "the issue with the most links into it and its own content", mostLinked),
	}
	documentRead := recordGraphRead(t, runner, "the anchored document's read", documentQuery)
	messageRead := recordGraphRead(t, runner, "the root message's read", messageQuery)
	comments := commentLoader.passedBy(t, runner, documentRead)
	lists := []loaderList{
		comments,
		askLoader.passedBy(t, runner, documentRead),
		blockLoader.passedBy(t, runner, documentRead),
		messageLoader.passedBy(t, runner, messageRead),
	}
	for _, closure := range closures {
		closure.measure(t, runner)
	}
	for _, list := range lists {
		list.measure(t, runner)
	}
	comments.pair(t, runner, "the first of "+comments.read, comments.ids[:min(1000, len(comments.ids))])

	requireTargetIndexRead(t, runner, mainsTargetIndex, "block_refs_to", subjects.Issue, false)
	requireTargetIndexRead(t, runner, headsTargetIndex, "block_refs_to_source", subjects.Issue, false)
	issueEdges := []any{"issue", subjects.Issue}
	runner.PairWithin(t, "refs.BacklinkCounts over an issue, under main's index of targets",
		[]benchtime.Statement{{SQL: issueCount, Args: []any{issueIDs, nodeKinds, seen}, Setup: mainsTargetIndex}},
		[]benchtime.Statement{{SQL: issueCount, Args: []any{issueIDs, nodeKinds, seen}, Setup: headsTargetIndex}})
	runner.PairWithin(t, "refs.Edges in, the issue, under main's index of targets",
		[]benchtime.Statement{{SQL: mainEdgesInIssue, Args: issueEdges, Setup: mainsTargetIndex}},
		[]benchtime.Statement{{SQL: mainEdgesInIssue, Args: issueEdges, Setup: headsTargetIndex}})

	fixture := writeProbeFixture(t)
	requireTargetIndexRead(t, runner, mainsTargetIndex, "block_refs_to", fixture.issue, true)
	requireTargetIndexRead(t, runner, headsTargetIndex, "block_refs_to_source", fixture.issue, true)
	probeEdges := []any{"issue", fixture.issue}
	runner.Pair(t, "refs.Edges in, an issue 1,000 documents mention, under main's index of targets",
		benchtime.Statement{SQL: mainEdgesInIssue, Args: probeEdges, Setup: mainsTargetIndex},
		benchtime.Statement{SQL: mainEdgesInIssue, Args: probeEdges, Setup: headsTargetIndex})
}

func askPageSubject(t *testing.T, runner *benchtime.Runner) []string {
	t.Helper()
	var issueKey string
	if err := runner.Conn().QueryRow(context.Background(), `
		select issue_key from asks where issue_key is not null
		group by issue_key order by count(*) desc, issue_key limit 1
	`).Scan(&issueKey); err != nil {
		t.Fatalf("read the issue carrying the most asks: %v", err)
	}
	rows, err := runner.Conn().Query(context.Background(),
		`select a.id::text from asks a where a.issue_key = $1 order by a.created_at, a.id`, issueKey)
	if err != nil {
		t.Fatalf("read %s's asks: %v", issueKey, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s's asks: %v", issueKey, err)
	}
	if len(ids) == 0 {
		t.Fatalf("%s holds no ask, so the ask page's count has no subject", issueKey)
	}
	return ids
}

func timingSubject(t *testing.T, runner *benchtime.Runner, what, counted, statement string, args ...any) string {
	t.Helper()
	var id string
	var count int64
	err := runner.Conn().QueryRow(context.Background(), statement, args...).Scan(&id, &count)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read %s: %v", what, err)
	}
	if count == 0 {
		t.Fatalf("%s: 0 %s, so a pair over it measures reads that answer nothing", what, counted)
	}
	t.Logf("timing subject, %s: %s, %d %s", what, id, count, counted)
	return id
}

func itemBlocksSubject(t *testing.T, runner *benchtime.Runner, kind ItemKind) string {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	blocks := "current blocks"
	if kind == ItemAsk {
		blocks = "current parts"
	}
	return timingSubject(t, runner, "the "+string(kind)+" whose "+blocks+" most links end at", "links", `
		select b.`+tables.item+`::text, count(*) from `+tables.blocks+` b
		join graph_edges g on g.to_kind = '`+kind.BlockKind()+`' and g.to_id = b.node_id
		where b.position is not null
		group by b.`+tables.item+` order by count(*) desc, b.`+tables.item+` limit 1`)
}

type timedEdgesRead struct {
	name     string
	query    Query
	main     string
	mainArgs []any
	headArgs []any
}

func (read timedEdgesRead) sides(t *testing.T, runner *benchtime.Runner) (benchtime.Statement, benchtime.Statement) {
	t.Helper()
	recorder := &statementRecorder{Queryer: runner.Conn()}
	if _, err := readEdgeRows(context.Background(), recorder, model.ServerReader, read.query); err != nil {
		t.Fatalf("%s: read the head's statement: %v", read.name, err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("%s: readEdgeRows sent %d statements; the pair measures its one", read.name, len(recorder.statements))
	}
	head := recorder.statements[0]
	if !reflect.DeepEqual(head.args, read.headArgs) {
		t.Fatalf("%s: the head's statement binds %#v, and not %#v, the node and the lists main's held statement is bound with (%#v)",
			read.name, head.args, read.headArgs, read.mainArgs)
	}
	return benchtime.Statement{SQL: read.main, Args: read.mainArgs}, benchtime.Statement{SQL: head.sql, Args: head.args}
}

func linksIntoIssue(issue string) string {
	targets := []string{
		`select 'issue', ` + issue,
		`select 'artifact', a.ref_key from artifacts a where a.issue_key = ` + issue,
		`select 'block', d.node_id from artifacts a join document_blocks d on d.artifact_id = a.id where a.issue_key = ` + issue,
	}
	links := []string{"refs", "block_refs"}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		targets = append(targets,
			`select '`+string(item)+`', x.id::text from `+tables.items+` x where x.issue_key = `+issue,
			`select '`+item.BlockKind()+`', b.node_id from `+tables.items+` x join `+tables.blocks+` b on b.`+tables.item+` = x.id
			where x.issue_key = `+issue+` and `+itemBlockCurrent)
		links = append(links, tables.refs)
	}
	arms := make([]string, len(links))
	for index, table := range links {
		arms[index] = `select 1 from ` + table + ` r where r.to_kind = t.kind and r.to_id = t.id`
	}
	return `(select count(*)
		from (` + strings.Join(targets, `
			union all `) + `) t (kind, id)
		cross join lateral (` + strings.Join(arms, `
			union all `) + `) l)`
}

var closureBudgetStatement = benchtime.Statement{SQL: ClosureTag + `select set_config('statement_timeout', $1, true)`, Args: []any{"2000ms"}}

type closureRead struct {
	name, issue string
	sent        []recordedStatement
}

func readClosure(t *testing.T, runner *benchtime.Runner, name, issue string) closureRead {
	t.Helper()
	ctx := context.Background()
	var linksIn int64
	if err := runner.Conn().QueryRow(ctx, `select `+linksIntoIssue("$1::text"), issue).Scan(&linksIn); err != nil {
		t.Fatalf("%s: count the link rows into %s and its own content: %v", name, issue, err)
	}
	recorder := &statementRecorder{Queryer: runner.Conn()}
	references, err := Closure(ctx, recorder, model.ServerReader, issue, text.Origins{})
	if err != nil {
		t.Fatalf("%s: read %s's references: %v", name, issue, err)
	}
	sent := recorder.statements
	if len(sent) < 2 || sent[0].sql != ClosureTag+linksOutQuery() || sent[1].sql != ClosureTag+linksInQuery() {
		t.Fatalf("%s: Closure sent %d statements for %s, and not its out statement and then its in statement first", name, len(sent), issue)
	}
	var mainRows, depthOne int64
	if err := runner.Conn().QueryRow(ctx,
		`select count(*), count(*) filter (where m.depth = 1) from (`+mainClosureQuery+`) m`, issue).Scan(&mainRows, &depthOne); err != nil {
		t.Fatalf("%s: count the rows mainClosureQuery answers for %s: %v", name, issue, err)
	}
	t.Logf("closure subject, %s: %s, %d link rows into it and its own content; refs.Closure sent %d statements and answered %d links out and %d linked from; mainClosureQuery answers %d rows, %d of them at depth 1",
		name, issue, linksIn, len(sent), len(references.Links), len(references.LinkedFrom), mainRows, depthOne)
	return closureRead{name: name, issue: issue, sent: sent}
}

func (read closureRead) measure(t *testing.T, runner *benchtime.Runner) {
	t.Helper()
	main := benchtime.Statement{SQL: mainClosureQuery, Args: []any{read.issue}}
	whole := make([]benchtime.Statement, 0, 2*len(read.sent))
	for _, statement := range read.sent {
		whole = append(whole, closureBudgetStatement, benchtime.Statement{SQL: statement.sql, Args: statement.args})
	}
	out, in := read.sent[0], read.sent[1]
	runner.PairSeries(t, "refs.Closure over "+read.name, main, whole)
	runner.PairSeries(t, "refs.Closure's out statement over "+read.name, main, []benchtime.Statement{{SQL: out.sql, Args: out.args}})
	runner.AfterSeries(t, "refs.Closure's in statement over "+read.name, []benchtime.Statement{{SQL: in.sql, Args: in.args}})
}

type recordedGraphRead struct {
	name  string
	query Query
	sent  []recordedStatement
}

func recordGraphRead(t *testing.T, runner *benchtime.Runner, name string, query Query) recordedGraphRead {
	t.Helper()
	recorder := &statementRecorder{Queryer: runner.Conn()}
	if _, err := Edges(context.Background(), recorder, model.ServerReader, query); err != nil {
		t.Fatalf("%s, refs.Edges' %s read of %s %s: %v", name, query.Direction, query.Kind, query.ID, err)
	}
	return recordedGraphRead{name: name, query: query, sent: recorder.statements}
}

type timedLoader struct {
	name, kind string
	load       nodeLoader
	main       string
	table, id  string
}

var (
	commentLoader = timedLoader{"loadCommentNodes", "comment", loadCommentNodes, mainLoadCommentNodes, "comments", "id::text"}
	askLoader     = timedLoader{"loadAskNodes", "ask", loadAskNodes, mainLoadAskNodes, "asks", "id::text"}
	messageLoader = timedLoader{"loadMessageNodes", "message", loadMessageNodes, mainLoadMessageNodes, "messages", "id::text"}
	blockLoader   = timedLoader{"loadBlockNodes", "block", loadBlockNodes, mainLoadBlockNodes, "document_blocks", "node_id"}
)

func (loader timedLoader) statement(t *testing.T, runner *benchtime.Runner, ids []string) recordedStatement {
	t.Helper()
	recorder := &statementRecorder{Queryer: runner.Conn()}
	if err := loader.load(context.Background(), recorder, model.ServerReader, loader.kind, false, allScopes, ids, map[[2]string]resolvedNode{}); err != nil {
		t.Fatalf("%s over %s: %v", loader.name, idCount(len(ids)), err)
	}
	if len(recorder.statements) != 1 {
		t.Fatalf("%s sent %d statements; its pairs measure its one", loader.name, len(recorder.statements))
	}
	head := recorder.statements[0]
	want := []any{ids, VisibilityArg(model.ServerReader)}
	if loader.kind == BlockNodeKind {
		_, want = blockNodesAddressed(ids, model.ServerReader)
	}
	if !reflect.DeepEqual(head.args, want) {
		t.Fatalf("%s binds %d arguments, and not the ids it was passed and the acting credential alone", loader.name, len(head.args))
	}
	return head
}

type loaderList struct {
	loader timedLoader
	read   string
	ids    []string
}

func (loader timedLoader) passedBy(t *testing.T, runner *benchtime.Runner, read recordedGraphRead) loaderList {
	t.Helper()
	text := loader.statement(t, runner, nil).sql
	for _, statement := range read.sent {
		if statement.sql != text {
			continue
		}
		for _, arg := range statement.args {
			if ids, _ := arg.([]string); len(ids) > 0 {
				t.Logf("loader list, %s (refs.Edges' %s read of %s %s): %s passed %s",
					read.name, read.query.Direction, read.query.Kind, read.query.ID, loader.name, idCount(len(ids)))
				return loaderList{loader: loader, read: read.name, ids: ids}
			}
		}
	}
	t.Fatalf("%s, refs.Edges' %s read of %s %s, passed %s no id, so the loader's pairs have no list a graph read passes it",
		read.name, read.query.Direction, read.query.Kind, read.query.ID, loader.name)
	return loaderList{}
}

func (list loaderList) measure(t *testing.T, runner *benchtime.Runner) {
	t.Helper()
	list.pair(t, runner, "the first of "+list.read, list.ids[:1])
	list.pair(t, runner, list.read+" first, then "+list.loader.table+" in md5 order",
		list.filled(t, runner, contracts.ReferenceTargetsMax))
	list.pair(t, runner, list.read, list.ids)
}

func (list loaderList) filled(t *testing.T, runner *benchtime.Runner, size int) []string {
	t.Helper()
	if len(list.ids) >= size {
		return list.ids[:size]
	}
	id := "x." + list.loader.id
	rows, err := runner.Conn().Query(context.Background(),
		`select `+id+` from `+list.loader.table+` x where not (`+id+` = any($1)) order by md5(`+id+`) limit $2`,
		list.ids, size-len(list.ids))
	if err != nil {
		t.Fatalf("%s: read %s to fill %s to %s: %v", list.loader.name, list.loader.table, list.read, idCount(size), err)
	}
	fill, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: read %s to fill %s to %s: %v", list.loader.name, list.loader.table, list.read, idCount(size), err)
	}
	if len(list.ids)+len(fill) < size {
		t.Fatalf("%s: %s holds %s besides the %s %s passed, too few for a list of %d",
			list.loader.name, list.loader.table, idCount(len(fill)), idCount(len(list.ids)), list.read, size)
	}
	return append(slices.Clone(list.ids), fill...)
}

func (list loaderList) pair(t *testing.T, runner *benchtime.Runner, what string, ids []string) {
	t.Helper()
	name := list.loader.name + " over " + idCount(len(ids)) + ": " + what
	if len(ids) == 0 {
		t.Fatalf("%s: the list is empty, so %s's pair would measure a read of nothing", name, list.loader.name)
	}
	head := list.loader.statement(t, runner, ids)
	runner.PairWithin(t, name,
		[]benchtime.Statement{{SQL: list.loader.main, Args: []any{ids}}},
		[]benchtime.Statement{{SQL: head.sql, Args: head.args}})
}

func idCount(n int) string {
	if n == 1 {
		return "1 id"
	}
	return fmt.Sprintf("%d ids", n)
}

var mainsTargetIndex = []string{
	`drop index block_refs_to_source`,
	`create index block_refs_to on block_refs (to_kind, to_id)`,
}

var headsTargetIndex = []string{
	`drop index block_refs_to_source`,
	`create index block_refs_to_source on block_refs (to_kind, to_id, ((artifact_id)::text))`,
}

func requireTargetIndexRead(t *testing.T, runner *benchtime.Runner, setup []string, targetIndex, issue string, probe bool) {
	t.Helper()
	ctx := context.Background()
	under := "the Setup `" + strings.Join(setup, "; ") + "`"
	tx, err := runner.Conn().Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction under %s: %v", under, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range setup {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, format json) "+mainEdgesInIssue, "issue", issue).Scan(&raw); err != nil {
		t.Fatalf("explain the in read of %s under %s: %v", issue, under, err)
	}
	var checkXmin bool
	if err := tx.QueryRow(ctx, `select indcheckxmin from pg_index where indexrelid = $1::text::regclass`, targetIndex).Scan(&checkXmin); err != nil {
		t.Fatalf("read %s's indcheckxmin under %s: %v", targetIndex, under, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back %s: %v", under, err)
	}
	scans := blockRefsScans(t, explaintest.OnePlan(t, raw))
	ran := func(scan blockRefsScan) bool { return scan.node.Loops > 0 }
	readsIt := func(scan blockRefsScan) bool { return slices.Contains(scan.indexes, targetIndex) }
	var failure, judged string
	if probe {
		judged = "heldByABlock's probe of block_refs ran, and each probe that ran reads " + targetIndex
		probes := 0
		for _, scan := range scans {
			if !ran(scan) || !slices.ContainsFunc(scan.conds, namesSourceDocument.MatchString) {
				continue
			}
			probes++
			if !readsIt(scan) {
				failure = "heldByABlock's probe, " + scan.String() + ", ran and does not read " + targetIndex
			}
		}
		if probes == 0 {
			failure = "no scan of block_refs that names artifact_id ran, so the plan ran no probe of heldByABlock"
		}
	} else {
		judged = "a scan of block_refs that ran reads " + targetIndex + " and none that ran reads block_refs sequentially"
		for _, scan := range scans {
			if ran(scan) && scan.node.Type == "Seq Scan" {
				failure = scan.String() + " ran and reads block_refs sequentially"
			}
		}
		if failure == "" && !slices.ContainsFunc(scans, func(scan blockRefsScan) bool { return ran(scan) && readsIt(scan) }) {
			failure = "no scan of block_refs that ran reads " + targetIndex
		}
	}
	described := make([]string, len(scans))
	for index, scan := range scans {
		loops := fmt.Sprintf("loops %g", scan.node.Loops)
		if !ran(scan) {
			loops += ", never ran, not judged"
		}
		described[index] = "  " + loops + ": " + scan.String()
	}
	if failure != "" {
		t.Fatalf("under %s, the in read of %s: %s; %s's indcheckxmin is %t, and a pair under that Setup would time another read in its place. The analyzed plan's scans of block_refs:\n%s",
			under, issue, failure, targetIndex, checkXmin, strings.Join(described, "\n"))
	}
	t.Logf("under %s, the in read of %s: %s (%s's indcheckxmin is %t). The analyzed plan's scans of block_refs:\n%s",
		under, issue, judged, targetIndex, checkXmin, strings.Join(described, "\n"))
}

type blockRefsScan struct {
	node    explaintest.Node
	indexes []string
	conds   []string
}

func (scan blockRefsScan) String() string {
	description := scan.node.String()
	if scan.node.Type == "Bitmap Heap Scan" {
		description += " through " + strings.Join(scan.indexes, ", ")
	}
	var conds []string
	for _, cond := range scan.conds {
		if cond != "" {
			conds = append(conds, cond)
		}
	}
	if len(conds) > 0 {
		description += ", on " + strings.Join(conds, " and ")
	}
	return description
}

func blockRefsScans(t *testing.T, plan json.RawMessage) []blockRefsScan {
	t.Helper()
	var scans []blockRefsScan
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "block_refs" || node.Type == "Bitmap Heap Scan" {
			continue
		}
		scan := blockRefsScan{node: node, conds: []string{node.IndexCond, node.Filter}}
		if node.Index != "" {
			scan.indexes = []string{node.Index}
		}
		scans = append(scans, scan)
	}
	for _, heap := range explaintest.BitmapHeapScans(t, plan, "block_refs") {
		scan := blockRefsScan{node: heap.Scan, conds: []string{heap.Scan.RecheckCond, heap.Scan.Filter}}
		for _, index := range heap.BitmapIndexScans {
			scan.indexes = append(scan.indexes, index.Index)
			scan.conds = append(scan.conds, index.IndexCond)
		}
		scans = append(scans, scan)
	}
	return scans
}

type probeFixture struct {
	issue string
}

const probeFixtureDocuments = 1000

var probeFixtureWrites = []string{
	`insert into projects (key, name, default_assignee) values ('E4855', 'E4855 project', 'alice')`,
	`insert into issues (key, project_key, number, title, created_by, rank)
	 values ('E4855-1000', 'E4855', 1000, 'held issue', '{"kind":"user","id":"alice"}', 'U1000')`,
	`insert into artifacts (project_key, slug, name, kind, created_by)
	 select 'E4855', 'x1000-doc-' || j, 'x1000-doc-' || j, 'doc', '{"kind":"user","id":"alice"}'
	 from generate_series(1, 1000) j`,
	`insert into refs (from_kind, from_id, to_kind, to_id)
	 select 'artifact', a.id::text, 'issue', 'E4855-1000'
	 from artifacts a where a.project_key = 'E4855'`,
	`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
	 select a.id, 'b' || g, a.ref_key || '#b' || g, 'issue', 'E4855-1000', 'mentions', 1
	 from artifacts a, generate_series(1, 2) g where a.project_key = 'E4855'`,
}

var probeFixtureRemovals = []string{
	`delete from block_refs where artifact_id in (select id from artifacts where project_key = 'E4855')`,
	`delete from refs where to_kind = 'issue' and to_id like 'E4855-%'`,
	`delete from artifacts where project_key = 'E4855'`,
	`delete from issues where project_key = 'E4855'`,
	`delete from search_term_queue where kind = 'issue' and issue_key like 'E4855-%'`,
	`delete from embeddings where kind = 'issue' and id like 'E4855-%'`,
	`delete from projects where key = 'E4855'`,
}

const probeFixtureAnalyze = `analyze projects, issues, artifacts, refs, block_refs`

func writeProbeFixture(t *testing.T) probeFixture {
	t.Helper()
	ctx := context.Background()
	config, err := store.ConnConfig(os.Getenv(benchtime.DatabaseURLEnv))
	if err != nil {
		t.Fatalf("read %s: %v", benchtime.DatabaseURLEnv, err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to write the probe fixture: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	removeProbeFixture(t, conn)
	t.Cleanup(func() {
		removeProbeFixture(t, conn)
		if _, err := conn.Exec(context.Background(), probeFixtureAnalyze); err != nil {
			t.Errorf("remove the probe fixture: %s: %v", probeFixtureAnalyze, err)
		}
	})
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range probeFixtureWrites {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("write the probe fixture: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the probe fixture: %v", err)
	}
	if _, err := conn.Exec(ctx, probeFixtureAnalyze); err != nil {
		t.Fatalf("%s: %v", probeFixtureAnalyze, err)
	}
	fixture := probeFixture{issue: "E4855-1000"}
	var mentions, blockLinks int
	if err := conn.QueryRow(ctx, `
		select (select count(*) from refs where to_kind = 'issue' and to_id = $1)::int,
		       (select count(*) from block_refs where to_kind = 'issue' and to_id = $1)::int`,
		fixture.issue).Scan(&mentions, &blockLinks); err != nil {
		t.Fatalf("read the probe fixture back: %v", err)
	}
	if mentions != probeFixtureDocuments || blockLinks != 2*probeFixtureDocuments {
		t.Fatalf("the probe fixture holds %d mentions of %s in refs and %d in block_refs; want %d and %d",
			mentions, fixture.issue, blockLinks, probeFixtureDocuments, 2*probeFixtureDocuments)
	}
	t.Logf("probe fixture: %s, which %d documents mention in refs and %d of their blocks in block_refs",
		fixture.issue, mentions, blockLinks)
	return fixture
}

func removeProbeFixture(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	for _, statement := range probeFixtureRemovals {
		if _, err := conn.Exec(context.Background(), statement); err != nil {
			t.Errorf("remove the probe fixture: %s: %v", statement, err)
		}
	}
}
