package refs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTheTupleRuleNamesEveryNodeKindAsATarget(t *testing.T) {
	t.Parallel()
	const start = "t.to_kind in ("
	_, rule, found := strings.Cut(store.RowSecurityClasses["graph_tuples"].EveryProjectWhen, start)
	targets, _, closed := strings.Cut(rule, ")")
	if !found || !closed {
		t.Fatalf("the rule of graph_tuples holds no list %q...), so this test reads nothing", start)
	}
	missing := slices.DeleteFunc(VisibilityKinds(), func(kind string) bool { return strings.Contains(targets, "'"+kind+"'") })
	if want := []string{"attribute", "supertag"}; !slices.Equal(missing, want) {
		t.Errorf("the rule of graph_tuples lacks the target kinds %q, want %q alone: those two are the block schema's, which belongs to "+
			"no project and which migrations write with every source. Name each other kind in tupleIsLink, or a tuple to it whose source is lost is hidden from everybody", missing, want)
	}
}

func TestEveryNodeKindAnswersAVisibilityPredicate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if SeedStoreThroughItsWriters == nil {
		t.Fatal("no seed of the store's own node kinds is registered: visibility_census_seed_test.go sets SeedStoreThroughItsWriters")
	}
	SeedStoreThroughItsWriters(t, ctx, database)

	resolved := storeNodeKinds(t, ctx, database)
	declared := VisibilityKinds()
	var problems []string
	for _, kind := range resolved {
		if !slices.Contains(declared, kind) {
			problems = append(problems, fmt.Sprintf(
				"the store resolves the node kind %q and the registry answers it no predicate", kind))
		}
	}
	for _, kind := range declared {
		if !slices.Contains(resolved, kind) {
			problems = append(problems, fmt.Sprintf(
				"the registry declares a predicate for %q, a node kind the store does not resolve", kind))
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the registry and the store disagree about the node kinds:\n  %s\n  the store resolves %v\n  the registry declares %v",
			strings.Join(problems, "\n  "), resolved, declared)
	}

	linked := seedBlockLink(t, ctx, database)
	families := graphReads(t, WithResultNodes(ctx), database, linked)
	var (
		recorded = map[string]bool{}
		finished int
	)
	t.Run("reads", func(t *testing.T) {
		for _, family := range families {
			t.Run(family.name, func(t *testing.T) {
				// Not parallel: run in parallel, each family queues for a slot behind the binary's other tests, and that queue counts as this case's time.
				reads := family.record(t, database)
				for _, read := range reads {
					checkGraphRead(t, read, declared)
				}
				for _, read := range reads {
					recorded[read.function] = true
				}
				finished++
			})
		}
	})
	if finished != len(families) {
		t.Fatal("a subtest of the census stopped at the failure it names above, so which reads the census records is not known")
	}
	if len(recorded) == 0 {
		t.Fatal("no read of the graph was recorded, so no statement was checked")
	}
	requireEachAuthorKindAnswersItsAuthorAlone(t, ctx, database)
}

var SeedStoreThroughItsWriters func(t *testing.T, ctx context.Context, database *store.Store)

var viewNodeKind = regexp.MustCompile(`'([a-z_]+)'::text AS (?:from_kind|to_kind)`)

func storeNodeKinds(t *testing.T, ctx context.Context, database *store.Store) []string {
	t.Helper()
	held := map[string]struct{}{}
	rows, err := database.Pool.Query(ctx, `select kind from graph_nodes union select to_kind from graph_edges`)
	if err != nil {
		t.Fatalf("read the kinds graph_nodes and graph_edges hold: %v", err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			rows.Close()
			t.Fatalf("scan a kind graph_nodes or graph_edges holds: %v", err)
		}
		held[kind] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the kinds graph_nodes and graph_edges hold: %v", err)
	}
	var definition string
	if err := database.Pool.QueryRow(ctx,
		`select pg_get_viewdef('graph_edges'::regclass, true)`).Scan(&definition); err != nil {
		t.Fatalf("read the graph_edges definition: %v", err)
	}
	matches := viewNodeKind.FindAllStringSubmatch(definition, -1)
	if len(matches) == 0 {
		t.Fatalf("the graph_edges definition names no node kind this test can read:\n%s", definition)
	}
	for _, match := range matches {
		held[match[1]] = struct{}{}
	}
	kinds := make([]string, 0, len(held))
	for kind := range held {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	return kinds
}

func checkGraphRead(t *testing.T, read graphRead, declared []string) {
	t.Helper()
	var marks, tests int
	for index, statement := range read.statements {
		if statement == access.VisibleProjectsSQL {
			continue
		}
		statementMarks := strings.Count(statement, VisibilityMarker)
		columns := len(storedVisibilityColumn.FindAllStringIndex(statement, -1))
		if markers := strings.Count(statement, StoredNodeMarker); markers != columns {
			t.Errorf("statement %d of the %s read opens %d marker of a stored state and visibility and %d of them opens a stored_visibility column: the marker opens that column alone\n%s",
				index+1, read.call, markers, columns, statement)
		}
		statementTests := strings.Count(statement, ".visibility") - columns
		marks, tests = marks+statementMarks, tests+statementTests
		if statementMarks != statementTests {
			t.Errorf("statement %d of the %s read makes %d test of `visibility` and binds %d predicate of the registry's: a read states no visibility rule of its own\n%s",
				index+1, read.call, statementTests, statementMarks, statement)
		}
		for _, kind := range markedKinds(statement) {
			if kind == "every kind" || kind == "the row's own kind" || kind == "the kinds a scope reads" {
				continue
			}
			if !slices.Contains(declared, kind) {
				t.Errorf("statement %d of the %s read binds a predicate for %q, which the registry does not hold", index+1, read.call, kind)
			}
		}
	}
	t.Logf("the %s read binds %d predicate of the registry's and makes %d test of `visibility` over %d statements",
		read.call, marks, tests, len(read.statements))
	if marks == 0 || tests == 0 {
		t.Errorf("the %s read binds %d predicate of the registry's and makes %d test of `visibility` in all of its %d statements: a read of the graph that binds no visibility rule answers every node to everyone\n%s",
			read.call, marks, tests, len(read.statements), strings.Join(read.statements, "\n----\n"))
	}
}

func markedKinds(statement string) []string {
	var kinds []string
	for _, part := range strings.Split(statement, VisibilityMarker)[1:] {
		name, _, _ := strings.Cut(part, " */")
		kinds = append(kinds, name)
	}
	return kinds
}

var storedVisibilityColumn = regexp.MustCompile(regexp.QuoteMeta(StoredNodeMarker) + `\w+\.visibility as stored_visibility\b`)

type graphRead struct {
	function   string
	call       string
	statements []string
}

type graphReadFamily struct {
	name  string
	calls func(recorder *recordingQueryer, record recordCall)
}

type recordCall func(function, call string, run func() error)

func (family graphReadFamily) record(t *testing.T, database *store.Store) []graphRead {
	t.Helper()
	recorder := &recordingQueryer{inner: database.Pool}
	var reads []graphRead
	family.calls(recorder, func(function, call string, run func() error) {
		t.Helper()
		start := len(recorder.statements)
		if err := run(); err != nil {
			t.Fatalf("run the %s read: %v", call, err)
		}
		reads = append(reads, graphRead{function: function, call: call, statements: slices.Clone(recorder.statements[start:])})
	})
	return reads
}

func graphReads(t *testing.T, ctx context.Context, database *store.Store, linked string) []graphReadFamily {
	who := recordedReader(t, database.Pool, model.Actor{Kind: "user", ID: "alice"})
	var families []graphReadFamily
	family := func(name string, calls func(recorder *recordingQueryer, record recordCall)) {
		families = append(families, graphReadFamily{name: name, calls: calls})
	}
	sendQueued := func(recorder *recordingQueryer, batch *pgx.Batch) error {
		return recorder.SendBatchInOneTrip(ctx, batch).Close()
	}
	family("Edges", func(recorder *recordingQueryer, record recordCall) {
		for _, query := range []Query{
			{Direction: "in", Kind: "issue", ID: "CORE-1"},
			{Direction: "out", Kind: "issue", ID: "CORE-1"},
			{Direction: "in", Kind: "artifact", ID: "CORE-1/spec"},
			{Direction: "in", Kind: "artifact", ID: "CORE-1/spec", WholeDocuments: true},
			{Direction: "out", Kind: "artifact", ID: "00000000-0000-4000-8000-000000000001"},
			{Direction: "in", Kind: "comment", ID: "00000000-0000-4000-8000-000000000002"},
			{Direction: "out", Kind: "comment", ID: "00000000-0000-4000-8000-000000000002"},
			{Direction: "in", Kind: "ask", ID: "00000000-0000-4000-8000-000000000003"},
			{Direction: "out", Kind: "message", ID: "00000000-0000-4000-8000-000000000004"},
		} {
			record("Edges", fmt.Sprintf("Edges %s of %s %s (whole documents %t)", query.Direction, query.Kind, query.ID, query.WholeDocuments), func() error {
				_, err := Edges(ctx, recorder, who, query)
				return err
			})
		}
	})
	for _, kind := range nodeKinds {
		family("kind "+kind, func(recorder *recordingQueryer, record recordCall) {
			record("TargetNames", "TargetNames of kind "+kind, func() error {
				_, err := TargetNames(ctx, recorder, who, []Target{{Kind: kind, ID: "no-such-node"}}, text.Origins{})
				return err
			})
			record("TargetNodes", "TargetNodes of kind "+kind, func() error {
				_, err := TargetNodes(ctx, recorder, who, []Target{{Kind: kind, ID: "no-such-node"}}, text.Origins{})
				return err
			})
			record("Node", "Node of kind "+kind, func() error {
				_, _, err := Node(ctx, recorder, who, kind, "no-such-node", true)
				return err
			})
			record("BacklinkCounts", "BacklinkCounts of kind "+kind, func() error {
				_, err := BacklinkCounts(ctx, recorder, who, kind, []string{"no-such-node"}, nil)
				return err
			})
			record("QueueBacklinkCounts", "QueueBacklinkCounts of kind "+kind, func() error {
				batch := &pgx.Batch{}
				if err := QueueBacklinkCounts(ctx, batch, who, kind, []string{"no-such-node"}, nil, map[string]int{}); err != nil {
					return err
				}
				return recorder.SendBatch(ctx, batch).Close()
			})
		})
	}
	family("QueueAskBacklinkCounts", func(recorder *recordingQueryer, record recordCall) {
		record("QueueAskBacklinkCounts", "QueueAskBacklinkCounts of an ask", func() error {
			batch := &pgx.Batch{}
			if err := QueueAskBacklinkCounts(ctx, batch, who, []string{"00000000-0000-4000-8000-000000000003"}, map[string]int{}); err != nil {
				return err
			}
			return recorder.SendBatch(ctx, batch).Close()
		})
	})
	everyKind := make([]Target, len(nodeKinds))
	for index, kind := range nodeKinds {
		everyKind[index] = Target{Kind: kind, ID: "no-such-node"}
	}
	family("every kind at once", func(recorder *recordingQueryer, record recordCall) {
		record("Nodes", "Nodes of every kind at once", func() error {
			_, err := Nodes(ctx, recorder, who, everyKind)
			return err
		})
		record("ExcerptedNodes", "ExcerptedNodes of every kind at once", func() error {
			_, err := ExcerptedNodes(ctx, recorder, who, everyKind, text.Origins{})
			return err
		})
		record("TargetNames", "TargetNames of every kind at once", func() error {
			_, err := TargetNames(ctx, recorder, who, everyKind, text.Origins{})
			return err
		})
		record("BlockTexts", "BlockTexts of every kind at once", func() error {
			_, _, err := BlockTexts(ctx, recorder, who, everyKind)
			return err
		})
	})
	family("ReferencedBy", func(recorder *recordingQueryer, record recordCall) {
		record("ReferencedBy", "ReferencedBy of CORE-1/spec", func() error {
			_, err := ReferencedBy(ctx, recorder, who, "CORE-1/spec", text.Origins{})
			return err
		})
	})
	family("RemovedItemBlockNode", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk} {
			record("RemovedItemBlockNode", "RemovedItemBlockNode of a removed "+string(kind)+" block", func() error {
				_, _, err := RemovedItemBlockNode(ctx, recorder, who, kind, "no-such-node", 2)
				return err
			})
		}
	})
	family("OwedBlockNode", func(recorder *recordingQueryer, record recordCall) {
		record("OwedBlockNode", "OwedBlockNode of a block of CORE-1/spec", func() error {
			_, _, err := OwedBlockNode(ctx, recorder, who, "CORE-1/spec#no-such-block")
			return err
		})
	})
	family("BlockLinks", func(recorder *recordingQueryer, record recordCall) {
		record("BlockLinks", "BlockLinks within the linked document", func() error {
			links, err := BlockLinks(ctx, recorder, who, linked, linked)
			if err == nil && len(links) != 1 {
				err = fmt.Errorf("the linked document lists %d block links, want its one: with no link to list the read never reaches the loader that binds its predicate", len(links))
			}
			return err
		})
	})
	family("BlockTargets", func(recorder *recordingQueryer, record recordCall) {
		record("BlockTargets", "BlockTargets of a task need in another issue", func() error {
			writer := who
			writer.Credential = &model.Credential{Scopes: model.Scopes}
			task := &pmdoc.Node{Type: "plan_task", Attrs: pmdoc.Attrs{
				Block: pmdoc.BlockValues{"needs": []string{"dispatch://CENSUS-2/artifact/plan-md#b-build"}},
			}}
			address := DocumentAddress{RefKey: "CENSUS-1/plan-md", IssueKey: "CENSUS-1"}
			_, _, err := BlockTargets(ctx, recorder, "", address, nil, pmdoc.BlockPointers(task), writer)
			return err
		})
	})
	family("Closure", func(recorder *recordingQueryer, record recordCall) {
		record("Closure", "Closure of CORE-1", func() error {
			_, err := Closure(ctx, recorder, who, "CORE-1", text.Origins{})
			return err
		})
	})
	family("Outgoing", func(recorder *recordingQueryer, record recordCall) {
		record("Outgoing", "Outgoing of a document", func() error {
			_, err := Outgoing(ctx, recorder, who, "00000000-0000-4000-8000-000000000001")
			return err
		})
	})
	family("OutgoingRows", func(recorder *recordingQueryer, record recordCall) {
		record("OutgoingRows", "OutgoingRows of a document", func() error {
			_, err := OutgoingRows(ctx, recorder, who, "00000000-0000-4000-8000-000000000001")
			return err
		})
	})
	family("ResolvePrefix", func(recorder *recordingQueryer, record recordCall) {
		for _, asked := range []struct {
			kind  string
			scope Scope
		}{
			{"ask", Scope{}}, {"comment", Scope{IssueKey: "CORE-1"}}, {"message", Scope{}}, {"artifact", Scope{}},
			{"block", Scope{Document: "CORE-1/spec"}}, {"block", Scope{Document: "CORE-1/spec", Version: 1}},
		} {
			record("ResolvePrefix", fmt.Sprintf("ResolvePrefix of kind %s in %+v", asked.kind, asked.scope), func() error {
				_, err := ResolvePrefix(ctx, recorder, who, asked.kind, asked.scope, "00000000", Viewer{Human: true, Projects: everyProject})
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			})
		}
	})
	family("ResolvePrefixes", func(recorder *recordingQueryer, record recordCall) {
		for _, asked := range []ShortID{
			{Kind: "ask", Prefix: "00000000"}, {Kind: "comment", Scope: Scope{IssueKey: "CORE-1"}, Prefix: "00000000"},
			{Kind: "message", Scope: Scope{IssueKey: "CORE-1"}, Prefix: "00000000"}, {Kind: "artifact", Prefix: "00000000"},
			{Kind: "block", Scope: Scope{Document: "CORE-1/spec"}, Prefix: "00000000"},
			{Kind: "block", Scope: Scope{Document: "CORE-1/spec", Version: 1}, Prefix: "00000000"},
		} {
			record("ResolvePrefixes", fmt.Sprintf("ResolvePrefixes of kind %s in %+v", asked.Kind, asked.Scope), func() error {
				_, _, err := ResolvePrefixes(ctx, recorder, &who, Viewer{Projects: everyProject}, []ShortID{asked})
				return err
			})
		}
	})
	const shortComment = "See dispatch://CORE-1/comment/00000000."
	family("NewReader", func(recorder *recordingQueryer, record recordCall) {
		record("NewReader", "NewReader's resolution of a short comment id", func() error {
			NewReader(ctx, recorder, who, "comment", "00000000-0000-4000-8000-000000000002", text.NewOrigins("https://dispatch.example")).Mentions(shortComment)
			return nil
		})
	})
	family("NewReaderInScope", func(recorder *recordingQueryer, record recordCall) {
		record("NewReaderInScope", "NewReaderInScope's resolution of a short comment id", func() error {
			NewReaderInScope(ctx, recorder, who, "comment", "00000000-0000-4000-8000-000000000002", text.NewOrigins("https://dispatch.example"), nil).Mentions(shortComment)
			return nil
		})
	})
	family("ScopeOf", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []string{"ask", "comment", "message"} {
			record("ScopeOf", "ScopeOf of kind "+kind, func() error {
				_, err := ScopeOf(ctx, recorder, who, kind, "00000000-0000-4000-8000-000000000002")
				return err
			})
			record("QueueScopeOf", "QueueScopeOf of kind "+kind, func() error {
				batch := &pgx.Batch{}
				scope := ScopeMeta{Document: "unread"}
				QueueScopeOf(batch, who, kind, "00000000-0000-4000-8000-000000000002", &scope)
				if err := recorder.SendBatch(ctx, batch).Close(); err != nil {
					return err
				}
				if scope.Document == "unread" {
					return fmt.Errorf("the queued scope was not read")
				}
				return nil
			})
		}
	})
	family("QuestionMap", func(recorder *recordingQueryer, record recordCall) {
		record("QuestionMap", "QuestionMap of a document", func() error {
			_, err := QuestionMap(ctx, recorder, who, "00000000-0000-4000-8000-000000000001", NewQuestionBlocksCache())
			return err
		})
		record("QueueQuestionMap", "QueueQuestionMap of a document", func() error {
			batch := &pgx.Batch{}
			var meta QuestionMapMeta
			QueueQuestionMap(ctx, batch, who, "00000000-0000-4000-8000-000000000001", NewQuestionBlocksCache(), &meta)
			if err := recorder.SendBatch(ctx, batch).Close(); err != nil {
				return err
			}
			if meta.document != "00000000-0000-4000-8000-000000000001" {
				return fmt.Errorf("the queued question map was not read")
			}
			return nil
		})
	})
	family("QuestionMapCopies", func(recorder *recordingQueryer, record recordCall) {
		record("QuestionMapCopies", "QuestionMapCopies of a map holding one copy", func() error {
			_, err := QuestionMapCopies(ctx, recorder, who, QuestionMapMeta{
				Questions:     map[string]text.Ref{},
				document:      "00000000-0000-4000-8000-000000000001",
				pendingCopies: []pendingCopy{{ask: "00000000-0000-4000-8000-000000000003", blocks: []string{"b1"}}},
			})
			return err
		})
		record("QueueQuestionMapCopies", "QueueQuestionMapCopies of a map holding one copy", func() error {
			batch := &pgx.Batch{}
			meta := QuestionMapMeta{
				Questions:     map[string]text.Ref{},
				document:      "00000000-0000-4000-8000-000000000001",
				pendingCopies: []pendingCopy{{ask: "00000000-0000-4000-8000-000000000003", blocks: []string{"b1"}}},
			}
			QueueQuestionMapCopies(batch, who, &meta)
			if err := recorder.SendBatch(ctx, batch).Close(); err != nil {
				return err
			}
			if meta.HasPendingCopies() {
				return fmt.Errorf("the queued question-map copies were not read")
			}
			return nil
		})
	})
	family("StoredExcerpts", func(recorder *recordingQueryer, record recordCall) {
		record("StoredExcerpts", "StoredExcerpts of CORE-1", func() error {
			_, err := StoredExcerpts(ctx, recorder, who, "issue", "CORE-1")
			return err
		})
	})
	family("ReplyBlocks", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk, ItemMessage} {
			record("ReplyBlocks", "ReplyBlocks of kind "+string(kind), func() error {
				_, err := ReplyBlocks(ctx, recorder, who, kind, []string{"00000000-0000-4000-8000-000000000002"}, nil)
				return err
			})
		}
	})
	family("QueueReplyBlocks", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk, ItemMessage} {
			record("QueueReplyBlocks", "QueueReplyBlocks of kind "+string(kind), func() error {
				var batch pgx.Batch
				var blocks map[string]*model.ReplyBlock
				if err := QueueReplyBlocks(&batch, who, kind, []string{"00000000-0000-4000-8000-000000000002"}, nil, &blocks); err != nil {
					return err
				}
				return sendQueued(recorder, &batch)
			})
		}
	})
	family("CurrentItemBlock", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk, ItemMessage} {
			record("CurrentItemBlock", "CurrentItemBlock of kind "+string(kind), func() error {
				_, _, _, err := CurrentItemBlock(ctx, recorder, who, kind, "00000000-0000-4000-8000-000000000002", "b1")
				return err
			})
		}
	})
	family("IssueDescendants", func(recorder *recordingQueryer, record recordCall) {
		record("IssueDescendants", "IssueDescendants of CORE-1", func() error {
			_, err := IssueDescendants(ctx, recorder, who, "CORE-1")
			return err
		})
	})
	family("DeletedDocumentBlockNames", func(recorder *recordingQueryer, record recordCall) {
		record("DeletedDocumentBlockNames", "DeletedDocumentBlockNames of current and pinned blocks", func() error {
			_, err := DeletedDocumentBlockNames(ctx, recorder, who, []DocumentBlockAddress{
				{Document: "CORE-1/spec", Block: "no-such-block"},
				{Document: "CORE-1/spec", Block: "no-such-block", Pin: 1},
			})
			return err
		})
	})
	family("LensCatalogue", func(recorder *recordingQueryer, record recordCall) {
		record("LensCatalogue", "LensCatalogue", func() error {
			_, err := LensCatalogue(ctx, recorder, who)
			return err
		})
	})
	return families
}

func seedBlockLink(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the block link seed: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "LINK")
	artifact, _ := createReferenceArtifact(t, tx, "", "LINK", "links-md")
	const source = "See dispatch://LINK/artifact/links-md#b-target.\n"
	markdown := source + "The target.\n"
	blocks := []pmdoc.BlockOffset{
		{ID: "source", Type: "paragraph", From: 0, To: len(source)},
		{ID: "target", Type: "paragraph", From: len(source), To: len(markdown)},
	}
	located := text.ExtractAt(markdown, text.NewOrigins("https://dispatch.example"))
	_, _, write, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{})
	if err != nil {
		t.Fatalf("index the linked document: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, write, graphstore.NoEvent); err != nil {
		t.Fatalf("append what the linked document's index stated: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the block link seed: %v", err)
	}
	return artifact
}

type recordingQueryer struct {
	inner      *store.Pool
	statements []string
}

func (r *recordingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.statements = append(r.statements, sql)
	return r.inner.Query(ctx, sql, args...)
}

func (r *recordingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.statements = append(r.statements, sql)
	return r.inner.QueryRow(ctx, sql, args...)
}

func (r *recordingQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.statements = append(r.statements, queued.SQL)
	}
	return r.inner.SendBatch(ctx, batch)
}

func (r *recordingQueryer) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.statements = append(r.statements, queued.SQL)
	}
	return r.inner.SendBatchInOneTrip(ctx, batch)
}

func (r *recordingQueryer) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, r.inner, rule, func(q store.Queryer) error {
		return fn(recordingOwnerReads{Queryer: q, recorder: r})
	})
}

func (r *recordingQueryer) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := r.inner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return recordingTx{Tx: tx, recorder: r}, nil
}

type recordingTx struct {
	pgx.Tx
	recorder *recordingQueryer
}

func (r recordingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Tx.Query(ctx, sql, args...)
}

func (r recordingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Tx.QueryRow(ctx, sql, args...)
}

func (r recordingTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.recorder.statements = append(r.recorder.statements, queued.SQL)
	}
	return r.Tx.SendBatch(ctx, batch)
}

func (r recordingTx) WithOwnerReads(ctx context.Context, rule store.OwnerRule, fn func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, r.Tx, rule, func(q store.Queryer) error {
		return fn(recordingOwnerReads{Queryer: q, recorder: r.recorder})
	})
}

type recordingOwnerReads struct {
	store.Queryer
	recorder *recordingQueryer
}

func (r recordingOwnerReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Queryer.Query(ctx, sql, args...)
}

func (r recordingOwnerReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.recorder.statements = append(r.recorder.statements, sql)
	return r.Queryer.QueryRow(ctx, sql, args...)
}
