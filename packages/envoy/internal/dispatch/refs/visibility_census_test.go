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
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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
	listed := seedReferencedByLinks(t, ctx, database)
	families := graphReads(t, WithResultNodes(ctx), database, linked, listed)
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

const (
	serverWork = "the server's own work: a pass or a write calls it, and its answer reaches no reader"
	noNode     = "it answers no node: a fact about one row the caller names, never a node's id or text"
	nodeDetail = "it reads a detail of one node its caller has already read through a read that binds that node's predicate " +
		"(Node, RemovedItemBlockNode, or the caller's own registry predicate), and answers nothing of any other node"
)

var readsWithoutAViewer = map[string]string{
	"AskBlockHeld": serverWork + " - a writer of an ask's own edges reads whether the block index of the document " +
		"the ask names still holds that block as an ask block; it is a fact of that index, it answers no reader, and the " +
		"caller then writes edges with their own predicates, which every read of the graph binds",
	"BlockChanges":         nodeDetail,
	"BlockEmbeddingStates": nodeDetail,
	"BlockIndexing.Cited":  serverWork + " - a version write reads the blocks that cite the blocks its index changes, to count what it moves",
	"BlockIndexing.KeepRespelled": serverWork + " - a version write's read phase reads the texts recorded for the blocks its index plan names as candidates, " +
		"to decide which keep their changed version across another renderer version's spelling",
	"BlockRefKinds": serverWork + " - a version write's block index reads the names of the block[] attributes the " +
		"store's type nodes declare, which only a migration writes, to bind them as a parameter of its own read of the store's tuples",
	"BlockTextAt": nodeDetail,
	"CommentsNamingNoNode": serverWork + " - the block-index tick's write of the comments the events after its cursor name " +
		"reads, under those comments' owner locks, which of their rows name no node",
	"CountedChanges":       serverWork + " - a write records what its own text cites, as the addresses that text already spells",
	"CurrentBlockText":     nodeDetail,
	"CurrentItemBlockText": nodeDetail,
	"DecisionFacts":        serverWork + " - a version write's read phase reads what the store and the asks rows hold of the version's decisions, readings and ask blocks",
	"DocumentCopiedFrom":   serverWork + " - a settlement's read phase reads which blocks of its document hold a copied_from, to retract it from each that is no longer an ask block",
	"DocumentIsCited":      noNode,
	"DocumentsOwedWindows": serverWork,
	"ExcerptsMoved":        serverWork + " - a write's read phase works out which of its document's excerpts the update it queues moves",
	"HeldTargets":          serverWork + " - a write's read phase reads the edges of the source its reconciliation replaces",
	"IssueAncestors": "every caller is a rule of a write - a reparent's cycle refusal, an issue event's ancestors, the near-copy " +
		"gate's exclusion, a block pointer's ancestor rule, the scope a result's check resolves in and the owner locks that a " +
		"write the parent status rule (R24) judges takes above the issue (lockPatchOwnersAndParent): a reopen's on every issue " +
		"above it, so the rule can move each closed issue of a listed project there to in_progress in the same write - and a " +
		"rule that skipped an issue it may not see would let " +
		"a cycle through that issue, route an event short of its root or leave a closed issue above the reopened one; a reopen " +
		"names the closed issues it moves to the caller who reopens, in its dry run and its answer, minus each issue of a " +
		"private project that caller's credential does not name, which the answer leaves out after the walk",
	"IssueDescendantRows": "its caller is a rule of a write - a status change's plan, which moves or unlinks every open " +
		"issue under the parent so that the parent status rule (R24) holds - and a plan that skipped an issue it may not " +
		"see would leave that issue open under a done parent; the plan names the issues it will move or unlink to the " +
		"caller who asked to move or unlink them, in its dry run, its answer and its 403 PROJECT_SCOPE",
	"IssueInheritingDescendantRows": "every caller is a rule of a write - the issues whose resolved priority a write of " +
		"an issue's own priority or its parent moves, each of which takes its priority from that issue in whatever project " +
		"it is in - and a set that skipped an issue its writer may not see would leave that issue's resolved priority, to " +
		"every reader that keeps one from its events, as it was before the write; it names none of them to the writer",
	"IssueRepository":      noNode,
	"IssueRepositoryAfter": noNode + " - compares the proposed close basis internally and returns no repository to the caller",
	"ItemBlockAt":          nodeDetail,
	"ItemBlockTextsAt":     nodeDetail + " - the reference list reads the source text of blocks refs.Edges already held to its caller",
	"ItemIndexRead.Index":  serverWork + " - a write's read phase reads the item's block index it plans against, as ReadItemIndex does",
	"ItemsOwedWindows":     serverWork,
	"KeepUnchangedVersion": nodeDetail + " - the last change of a block of a document whose block index is owed, which its caller " +
		"read through OwedBlockNode, read off the index's row of that block",
	"ListOwed":         serverWork,
	"ListOwedAfter":    serverWork + " - the forms drain walks its queue by a keyset cursor, a batch a pass",
	"NextExcerptRetry": serverWork,
	"OutermostContainerAt": "it reads, for one document block its caller has already read and pinned to a version - through Node, " +
		"or, for a removed pin, through blockReferenceNode's own refs.VisibleKind test of the block, since Node answers a hidden block " +
		"as a removed one - the text at that version of the block at the document's top level that held it, and the caller answers " +
		"only the pin's own text with its containers' prefix taken off, which its lines already carry, and nothing of any other node",
	"OutermostContainers": "it reads, for each document block its caller has already read through a read that binds that block's predicate " +
		"(TargetNames for GET /api/v1/reference-targets, Node for GET /api/v1/references), the text of the block at the top level of the " +
		"same document that holds it, and the caller answers only that block's own text with its containers' prefix taken off, which its " +
		"lines already carry, and nothing of any other node",
	"OwedDocuments": noNode + " - which of the documents its caller names by ref_key owe their block index; the caller reads " +
		"a block of each only through OwedBlockNode, which binds the document's and the block's predicates",
	"OwedItemBlocks": serverWork,
	"OwedQueue.Count": serverWork + " - each pass of the forms drain counts what its queue still owes, for its log line and " +
		"to end the bootstrap queue's drain, and the count names no node",
	"PendingDocument.Scope": serverWork + " - the document a source whose row is only queued belongs to, which the index-time " +
		"resolver reads for no person",
	"PinnedParent": nodeDetail + " - the lens read names the lenses on a document, a block of one, a block of a comment or a part of an ask " +
		"it read through Node by the address a lens names that node at, its own pinned to a version of its document or a revision of its item",
	"PlanBlocks":        serverWork + " - a version write's read phase plans its block index against what the store holds of the document",
	"PlanDecisionNodes": serverWork + " - a deferred version write's read phase plans its typed-node pass against what the store holds of the document",
	"PlanItemIfOwed":    serverWork + " - a write's read phase plans the index an item it writes beside is owed",
	"PlanOpenedAskTies": serverWork + " - a settlement's read phase plans the ties of the ask blocks it opened against the document's block index",
	"PlanQuestionCitations": serverWork + " - a settlement's read phase plans the links of the blocks citing the asks it opened " +
		"against the document's block index, for a version whose other blocks the block-index reconciliation indexes",
	"PlanReplace": serverWork + " - a write's read phase plans the reconciliation of a source's references against its edges",
	"PreventionRetractions": serverWork + " - the index pass, a retirement and the backfill read the prevented_by tuples at the checks " +
		"they end, under those checks' owner lock, to retract each; its writer signs the retractions and views nothing",
	"ProjectRepositories": noNode + " - the names of the repositories a project's issues and their pull requests resolve " +
		"to, which GET /api/v2/access/projects/{key}/repositories answers to the subjects DISPATCH_PROJECT_REPOSITORY_READERS lists alone",
	"QueueAskPartRows":          nodeDetail,
	"QueueBlockEmbeddingStates": nodeDetail,
	"QueueHeldTargets":          serverWork + " - HeldTargets' read, queued in a write's read phase with its other reads",
	"QueueItemIndex":            serverWork + " - ReadItemIndex's first read, queued in a write's read phase with its other reads",
	"QueueWholeItemIndex":       serverWork + " - ReadItemIndex's reads, queued in a write's read phase with its other reads",
	"ReadBlockIndex":            serverWork + " - a version write's read phase reads the document's block index it plans against",
	"ReadEventPostMarks":        noNode + " - the edit and delete marks of the posts named by events its caller already read",
	"ReadIndexedVersion":        serverWork + " - a version write's read phase reads the document's address and the version's writer",
	"ReadItemIndex":             serverWork + " - a write's read phase reads the item's block index it plans against",
	"ReadQuestionMapRevisions": noNode + " - the kept revision of each question-map key a sealed validator holds, which a read " +
		"of the map for its reader put there",
	"RecordExcerpts": serverWork,
	"RecordedBlockTextAt": nodeDetail + " - the results read and the check-states settler read the texts of one check block " +
		"recorded at exactly its version and at a result's, to answer only whether its words moved (CheckWordsMoved)",
	"RemovedBlockNode": nodeDetail,
	"ScopeSources":     serverWork,
	"ShortCardSourcesReadable": noNode + " - whether each source a saved short answer read still stands and is of a project its reader may read, " +
		"through the access clause of each source's kind",
	"SourceText": serverWork,
	"StaleLensesOn": serverWork + " - a document's removal reads the stale lenses on the removed document to take each " +
		"gone with all that stands beneath it, those its caller may not see included",
	"StillOwed": serverWork + " - a drain's read phase checks the queue row it listed is still owed under the source's owner lock",
	"Unstamped": serverWork + " - a late index pass reads, inside the transaction that then stamps, whether its stamp has rows of the " +
		"source to fill; it answers a yes or no and no node",
	"VersionTexts.BlockText": nodeDetail + " - the text, at the owed version, of a block of a document whose block index is owed, " +
		"which its caller read through OwedBlockNode, cut from that version's stored markdown",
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
		statementTests := strings.Count(statement, ".visibility") - columns - projectVisibilityTests(statement)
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

var (
	aliasStart    = regexp.MustCompile(`\b(?:from|join|update)\b|[,)]`)
	relationAlias = regexp.MustCompile(`^(?:(?:from|join|update|,)\s+(?:lateral\s+)?((?:public\.)?[a-z_][a-z_0-9]*)|(\)))\s+(?:as\s+)?([a-z_][a-z_0-9]*)\b`)
)

func projectVisibilityTests(statement string) int {
	named := map[string][]string{}
	for _, start := range aliasStart.FindAllStringIndex(statement, -1) {
		if match := relationAlias.FindStringSubmatch(statement[start[0]:]); match != nil {
			named[match[3]] = append(named[match[3]], strings.TrimPrefix(match[1]+match[2], "public."))
		}
	}
	tests := 0
	for alias, relations := range named {
		if slices.ContainsFunc(relations, func(relation string) bool { return relation != "projects" }) {
			continue
		}
		tests += len(regexp.MustCompile(`\b`+regexp.QuoteMeta(alias)+`\.visibility\b`).FindAllStringIndex(statement, -1))
	}
	return tests
}

func TestOnlyAnAliasOfProjectsAloneExcusesItsVisibilityTests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, statement string
		excused         int
	}{
		{"a role's project clause", `select 1 from jsonb_array_elements_text($1::jsonb->'sees') as sees (key)
			join projects seen on seen.key = sees.key where seen.visibility = 'private'`, 1},
		{"a project read by its schema", `select p.key from public.projects p
			where p.visibility = 'private' or p.visibility is null`, 2},
		{"a node's alias beside a project's", `select n.id from graph_nodes n
			where n.visibility = 'public' and exists (select 1 from projects p where p.visibility = 'private')`, 1},
		{"a projects alias another table takes", `select p.id from graph_nodes p
			where p.visibility = 'public' and exists (select 1 from projects p where p.visibility = 'private')`, 0},
		{"a projects alias a subquery takes", `select 1 from (select visibility from graph_nodes) as p
			where p.visibility = 'public' and exists (select from projects p where p.visibility = 'private')`, 0},
		{"a projects alias a table takes after a count", `select count(*) from graph_nodes p
			where p.visibility = 'public' and exists (select 1 from projects p where p.visibility = 'private')`, 0},
		{"a projects alias a table takes after an unaliased one", `select 1 from refs join graph_nodes p on true
			where p.visibility = 'public' and exists (select 1 from projects p where p.visibility = 'private')`, 0},
	} {
		if got := projectVisibilityTests(tc.statement); got != tc.excused {
			t.Errorf("%s: projectVisibilityTests excuses %d test of `visibility`, want %d\n%s", tc.name, got, tc.excused, tc.statement)
		}
	}
}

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

func graphReads(t *testing.T, ctx context.Context, database *store.Store, linked, listed string) []graphReadFamily {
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
	family("ReferencedBy list", func(recorder *recordingQueryer, record recordCall) {
		viewer := model.Viewer{Person: who.ID, Open: true, Sees: []string{"LIST"}}
		var document string
		for surface, rows := range map[ReferencedBySurface]int{ReferencedByHeader: 2, ReferencedByDetails: 1} {
			query := ReferencedByQuery{
				Issue: listed, Surface: surface, EdgeKinds: drawnKinds(ReferencedByEdgeKinds, blockwire.GraphEdgeKinds),
				NodeKinds: drawnKinds(ReferencedByNodeKinds, []string{"artifact", "comment"}), Viewer: viewer,
			}
			record("ReferencedByIssue", "ReferencedByIssue of "+listed+" on the "+string(surface), func() error {
				_, found, err := ReferencedByIssue(ctx, recorder, who, query)
				if err == nil && !found {
					err = fmt.Errorf("the read finds no issue %s", listed)
				}
				return err
			})
			record("ReferencedByIssueReadable", "ReferencedByIssueReadable of "+listed+" on the "+string(surface), func() error {
				readable, err := ReferencedByIssueReadable(ctx, recorder, who, query)
				if err == nil && !readable {
					err = fmt.Errorf("the read finds no issue %s", listed)
				}
				return err
			})
			record("ReferencedByRows", "ReferencedByRows of "+listed+" on the "+string(surface), func() error {
				page, err := ReferencedByRows(ctx, recorder, who, query, 0, 20)
				if err == nil && len(page.Edges) != rows {
					err = fmt.Errorf("the page lists %d rows, want the seed's %d", len(page.Edges), rows)
				}
				for _, edge := range page.Edges {
					if edge.Node.Kind == "artifact" {
						document = edge.Node.ID
					}
				}
				return err
			})
			record("ReferencedByCount", "ReferencedByCount of "+listed+" on the "+string(surface), func() error {
				_, err := ReferencedByCount(ctx, recorder, who, query)
				return err
			})
		}
		record("ReferencedByFootnoteDocuments", "ReferencedByFootnoteDocuments of "+listed, func() error {
			documents, err := ReferencedByFootnoteDocuments(ctx, recorder, who, ReferencedByQuery{Issue: listed, Viewer: viewer}, 16)
			if err == nil && len(documents) != 1 {
				err = fmt.Errorf("the read names %d footnote documents, want the seed's one", len(documents))
			}
			return err
		})
		record("StoredExcerptsOf", "StoredExcerptsOf the document citing "+listed, func() error {
			stored, err := StoredExcerptsOf(ctx, recorder, who, "issue", listed, []string{document})
			if err == nil && len(stored) != 1 {
				err = fmt.Errorf("the read answers %d stored excerpts, want the document's one", len(stored))
			}
			return err
		})
		record("SetDocumentMentionExcerpts", "SetDocumentMentionExcerpts of the document citing "+listed, func() error {
			return SetDocumentMentionExcerpts(ctx, recorder, who, Query{Direction: "in", Kind: "issue", ID: listed}, []Edge{
				{GraphEdge: model.GraphEdge{Kind: "mentions", Node: model.GraphNode{Kind: "artifact", ID: document}}},
			})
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
	blocks := []model.ArtifactBlock{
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

func seedReferencedByLinks(t *testing.T, ctx context.Context, database *store.Store) string {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the referenced by seed: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "LIST")
	createReferenceIssue(t, tx, "LIST-1", "LIST")
	insertReference(t, tx, "comment", createReferenceComment(t, tx, "LIST-1"), "issue", "LIST-1")
	document, _ := createReferenceArtifact(t, tx, "", "LIST", "listing-md")
	if _, err := tx.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', 'LIST-1', 'b1', 'A note[^1] of dispatch://LIST-1.', 1)
	`, document); err != nil {
		t.Fatalf("cite LIST-1 from the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the referenced by seed: %v", err)
	}
	return "LIST-1"
}

var writerSigned = []string{"PreventionRetractions"}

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
		if len(queued.Arguments) > 0 {
			r.statements = append(r.statements, queued.SQL)
		}
	}
	return r.inner.SendBatch(ctx, batch)
}

func (r *recordingQueryer) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		r.statements = append(r.statements, queued.SQL)
	}
	return r.inner.SendBatchInOneTrip(ctx, batch)
}
