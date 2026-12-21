package refs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestEveryNodeKindAnswersAVisibilityPredicate is the census of the visibility registry. It
// holds the registry to the node kinds the store itself resolves, in both directions at once,
// and holds every read of the graph to predicates the registry rendered.
//
// The kinds it compares against are read from the store and from no list in Go: in one query,
// every kind `graph_nodes` holds a row of together with every `to_kind` a row of the
// `graph_edges` view answers over the seeded store - a recorded result, which a lens's part_of
// tuple names at its far end and no `graph_nodes` row holds, among them - and then the node kinds
// the view states as literals, read out of the view's own definition in the catalogue. A node
// kind a later migration adds to any of them is a kind this test asks the registry for the day
// that migration lands, and one the registry holds that none names is a predicate nothing can
// bind.
//
// The reads it holds to the registry are every exported function of this package that reads
// the graph for a viewer, each called through the record calls of graphReads. Each read is judged
// as a whole: it fails, named, when no statement it issues binds a predicate of the registry's.
// That the record calls name every such read the package's source declares is the storereads
// analyzer's rule (internal/lint/storereads), which go vet runs: a read added later and left out
// of the census fails there, named.
//
// A read that takes no acting person is out of that reach by construction, since the predicate
// binds the acting credential and such a read has none to bind. So the code-rule analyzer storereads also
// holds every exported read of the store that takes none to readsWithoutAViewer, which names it
// with the reason it answers no reader. A read in neither place fails there, named, and so does
// an entry of that table that names no such read.
//
// Last, it holds the kinds a writer may reserve for its author to what each read of a node answers
// (requireEachAuthorKindAnswersItsAuthorAlone): a node of each at `project` is read by a second
// person and an author-only one is not, a lens kind takes no author-only node, and the registry's
// author flag is on for exactly those kinds.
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
	// Both directions in one failure, so an implementer sees every gap at once rather than one
	// per run.
	if len(problems) > 0 {
		t.Fatalf("the registry and the store disagree about the node kinds:\n  %s\n  the store resolves %v\n  the registry declares %v",
			strings.Join(problems, "\n  "), resolved, declared)
	}

	// The document BlockLinks reads and the issue the Referenced by reads list are written before
	// any read runs: the reads share the seeded database, and none of them writes to it. Every
	// read runs opted in to result nodes (WithResultNodes), so the result loader sends the
	// statement the census holds to the registry; a read that has not opted in sends none for a
	// result.
	linked := seedBlockLink(t, ctx, database)
	listed := seedReferencedByLinks(t, ctx, database)
	families := graphReads(WithResultNodes(ctx), database, linked, listed)
	// Each family of reads runs in a subtest of its own, on a recorder of its own, beside the
	// other families. The group returns once every one of them has, and each hands what it read
	// to the checks after it.
	var (
		mu       sync.Mutex
		recorded = map[string]bool{}
		finished int
	)
	t.Run("reads", func(t *testing.T) {
		for _, family := range families {
			t.Run(family.name, func(t *testing.T) {
				t.Parallel()
				reads := family.record(t, database)
				for _, read := range reads {
					checkGraphRead(t, read, declared)
				}
				mu.Lock()
				defer mu.Unlock()
				for _, read := range reads {
					recorded[read.function] = true
				}
				finished++
			})
		}
	})
	// A subtest that stops at a failed call names it and hands nothing over, so the reads it did
	// not reach were never checked.
	if finished != len(families) {
		t.Fatal("a subtest of the census stopped at the failure it names above, so which reads the census records is not known")
	}
	if len(recorded) == 0 {
		t.Fatal("no read of the graph was recorded, so no statement was checked")
	}
	requireEachAuthorKindAnswersItsAuthorAlone(t, ctx, database)
}

// Why each exported read of the store that takes no acting person binds no visibility
// predicate. Each reason is one of the few that hold: the read is the server's own work and
// answers no reader, or it answers no node at all, or it reads one node its caller has already
// read through a read that binds that node's predicate and answers nothing of any other node.
// Such a read may read the texts of other nodes, but only to answer a detail of the node its
// caller has already read, and it answers nothing of those nodes: OutermostContainers and
// OutermostContainerAt read the text of the container that holds a block only to take that
// container's prefix off the block's own text, whose lines already carry it. A read whose answer
// reaches a reader and names a node is none of these: it takes the acting person instead, and the
// census above holds it to the registry. The one other reason is a rule of a write that must hold
// over every node, seen or not (IssueAncestors, IssueDescendantRows): such a read binds no
// predicate, because a rule that skipped a node would let the write break it, and its entry says
// which nodes the write names to the caller who asked for it.
const (
	serverWork = "the server's own work: a pass or a write calls it, and its answer reaches no reader"
	noNode     = "it answers no node: a fact about one row the caller names, never a node's id or text"
	nodeDetail = "it reads a detail of one node its caller has already read through a read that binds that node's predicate " +
		"(Node, RemovedItemBlockNode, or the caller's own registry predicate), and answers nothing of any other node"
)

// readsWithoutAViewer names each exported read of the store that takes no acting person, with
// the reason it binds no predicate (the code-rule analyzer storereads holds it to the package's source).
var readsWithoutAViewer = map[string]string{
	"BlockChanges":         nodeDetail,
	"BlockEmbeddingStates": nodeDetail,
	"BlockIndexing.Cited":  serverWork + " - a version write reads the blocks that cite the blocks its index changes, to count what it moves",
	"BlockIndexing.KeepRespelled": serverWork + " - a version write's read phase reads the texts recorded for the blocks its index plan names as candidates, " +
		"to decide which keep their changed version across another renderer version's spelling",
	"BlockRefKinds": serverWork + " - a version write's block index reads the names of the block[] attributes the " +
		"store's type nodes declare, which only a migration writes, to bind them as a parameter of its own read of the store's tuples",
	"BlockTargets": serverWork + " - the write of a document checks the block pointers it holds against the blocks they name",
	"BlockTextAt":  nodeDetail,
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
		"gate's exclusion, a block pointer's ancestor rule, the scope a result's check resolves in and a status change's " +
		"include_parent plan, which moves each ancestor that is not in work into work so that the parent status rule (R24) " +
		"holds - and a rule that skipped an issue it may not see would let a cycle through that issue, route an event short " +
		"of its root or leave an ancestor out of work above an issue in work; the status change's plan names the ancestors " +
		"it will move to the caller who asked to move them, in its dry run, its answer and its 403 PROJECT_SCOPE",
	"IssueDescendantRows": "its caller is a rule of a write - a status change's plan, which moves or unlinks every open " +
		"issue under the parent so that the parent status rule (R24) holds - and a plan that skipped an issue it may not " +
		"see would leave that issue open under a done parent; the plan names the issues it will move or unlink to the " +
		"caller who asked to move or unlink them, in its dry run, its answer and its 403 PROJECT_SCOPE",
	"IssueInheritingDescendantRows": "every caller is a rule of a write - the issues whose resolved priority a write of " +
		"an issue's own priority or its parent moves, each of which takes its priority from that issue in whatever project " +
		"it is in - and a set that skipped an issue its writer may not see would leave that issue's resolved priority, to " +
		"every reader that keeps one from its events, as it was before the write; it names none of them to the writer",
	"IssueRepository":     noNode,
	"ItemBlockAt":         nodeDetail,
	"ItemIndexRead.Index": serverWork + " - a write's read phase reads the item's block index it plans against, as ReadItemIndex does",
	"ItemsOwedWindows":    serverWork,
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
	"PlanReplace":       serverWork + " - a write's read phase plans the reconciliation of a source's references against its edges",
	"PreventionRetractions": serverWork + " - the index pass, a retirement and the backfill read the prevented_by tuples at the checks " +
		"they end, under those checks' owner lock, to retract each; its writer signs the retractions and views nothing",
	"ProjectRepositories": noNode + " - the names of the repositories a project's issues and their pull requests resolve " +
		"to, which GET /api/v2/access/projects/{key}/repositories answers to the subjects DISPATCH_PROJECT_REPOSITORY_READERS lists alone",
	"QueueAskPartIDs":           nodeDetail,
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
	"RecordExcerpts":   serverWork,
	"RemovedBlockNode": nodeDetail,
	"ScopeSources":     serverWork,
	"SourceText":       serverWork,
	"StaleLensesOn": serverWork + " - a document's removal reads the stale lenses on the removed document to take each " +
		"gone with all that stands beneath it, those its caller may not see included",
	"StillOwed": serverWork + " - a drain's read phase checks the queue row it listed is still owed under the source's owner lock",
	"Unstamped": serverWork + " - a late index pass reads, inside the transaction that then stamps, whether its stamp has rows of the " +
		"source to fill; it answers a yes or no and no node",
	"VersionTexts.BlockText": nodeDetail + " - the text, at the owed version, of a block of a document whose block index is owed, " +
		"which its caller read through OwedBlockNode, cut from that version's stored markdown",
}

// SeedStoreThroughItsWriters writes the people and agents a running deployment's store holds, as
// the writers of that store make them. A database nobody has written to holds none of them, so
// the census would otherwise read a store that resolves four kinds fewer than a running
// deployment's. It names no kind: it writes the rows that address people and agents and runs the
// writer that states the store from those rows, and the census reads which kinds that made from
// `graph_nodes` (R10).
//
// It is set by the external test package (visibility_census_seed_test.go) rather than written
// here, because that writer, graphcensus's backfill, imports this package, which a test of this
// package cannot import back.
var SeedStoreThroughItsWriters func(t *testing.T, ctx context.Context, database *store.Store)

// viewNodeKind matches a node kind the graph_edges view states as a literal, as the catalogue
// prints the view back: each arm names its from_kind and its to_kind, and an arm whose kind is a
// column of its table names neither.
var viewNodeKind = regexp.MustCompile(`'([a-z_]+)'::text AS (?:from_kind|to_kind)`)

// storeNodeKinds is the node kinds the store resolves, read from the store: every kind
// `graph_nodes` holds a row of and every `to_kind` a row of the `graph_edges` view answers, in one
// `union` - a kind a tuple names only at its far end, such as a recorded result, among them - and
// every kind the view's definition names as a literal from or to end of one of its arms.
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

// checkGraphRead holds one recorded read to the registry: no statement of it tests
// `visibility` but through a predicate the registry rendered, every predicate it binds is of a
// kind the registry declares, and the read as a whole binds at least one.
func checkGraphRead(t *testing.T, read graphRead, declared []string) {
	t.Helper()
	var marks, tests int
	for index, statement := range read.statements {
		statementMarks := strings.Count(statement, VisibilityMarker)
		// The column every loader selects to answer a node's stored visibility, beside its
		// stored state (StoredRowOf), reads `visibility` once and tests nothing, and the
		// registry opens it with a marker of its own; every other `visibility` a statement
		// reads is a test, and every one but a projects row's own (projectVisibilityTests) is a
		// test of a node's. A marker is subtracted only where it opens that column, named
		// stored_visibility, so a marker set beside a test excuses nothing.
		columns := len(storedVisibilityColumn.FindAllStringIndex(statement, -1))
		if markers := strings.Count(statement, StoredNodeMarker); markers != columns {
			t.Errorf("statement %d of the %s read opens %d marker of a stored state and visibility and %d of them opens a stored_visibility column: the marker opens that column alone\n%s",
				index+1, read.call, markers, columns, statement)
		}
		statementTests := strings.Count(statement, ".visibility") - columns - projectVisibilityTests(statement)
		marks, tests = marks+statementMarks, tests+statementTests
		// A statement may bind no predicate where another statement of its read filters
		// its rows, but a test of `visibility` that no marker opens is a rule the
		// statement wrote for itself rather than took from the registry.
		if statementMarks != statementTests {
			t.Errorf("statement %d of the %s read makes %d test of `visibility` and binds %d predicate of the registry's: a read states no visibility rule of its own\n%s",
				index+1, read.call, statementTests, statementMarks, statement)
		}
		for _, kind := range markedKinds(statement) {
			if kind == "every kind" || kind == "the row's own kind" {
				continue
			}
			if !slices.Contains(declared, kind) {
				t.Errorf("statement %d of the %s read binds a predicate for %q, which the registry does not hold", index+1, read.call, kind)
			}
		}
	}
	t.Logf("the %s read binds %d predicate of the registry's and makes %d test of `visibility` over %d statements",
		read.call, marks, tests, len(read.statements))
	// Equal counts alone prove nothing: a read that binds no visibility rule at all makes
	// zero of each, and zero equals zero. Every read of the graph answers only what the
	// acting person may see, so every read binds at least one predicate. The rule is the
	// read's and not each statement's, because a read may filter one statement's rows by
	// another's: BlockLinks lists its links out of block_refs with no predicate and keeps
	// only those whose two blocks the block loader, which binds the block predicate,
	// resolves for the viewer.
	if marks == 0 || tests == 0 {
		t.Errorf("the %s read binds %d predicate of the registry's and makes %d test of `visibility` in all of its %d statements: a read of the graph that binds no visibility rule answers every node to everyone\n%s",
			read.call, marks, tests, len(read.statements), strings.Join(read.statements, "\n----\n"))
	}
}

// markedKinds is the kind each predicate in a statement names, read off the marker the registry
// opens every one of them with.
func markedKinds(statement string) []string {
	var kinds []string
	for _, part := range strings.Split(statement, VisibilityMarker)[1:] {
		name, _, _ := strings.Cut(part, " */")
		kinds = append(kinds, name)
	}
	return kinds
}

// storedVisibilityColumn is the one read of `visibility` StoredNodeMarker opens: the column a
// loader selects to answer a node's stored visibility, named stored_visibility beside the column
// stored_state (StoredRowOf).
var storedVisibilityColumn = regexp.MustCompile(regexp.QuoteMeta(StoredNodeMarker) + `\w+\.visibility as stored_visibility\b`)

// aliasStart finds each place a statement can give an alias to what it reads, and relationAlias,
// matched at such a place, reads the alias and what it names: a table or a view after from, join,
// update or a comma (`join projects seen`, `from public.projects p`), or, as ")", a subquery's or
// a function's answer (`) as sees`). Each place is matched on its own, so the word one alias is
// followed by (`count(*) from`, `from refs join`) is still read as the start of the next.
var (
	aliasStart    = regexp.MustCompile(`\b(?:from|join|update)\b|[,)]`)
	relationAlias = regexp.MustCompile(`^(?:(?:from|join|update|,)\s+(?:lateral\s+)?((?:public\.)?[a-z_][a-z_0-9]*)|(\)))\s+(?:as\s+)?([a-z_][a-z_0-9]*)\b`)
)

// projectVisibilityTests counts the tests of a project's own visibility in statement: a column of
// the projects table that says whether the project is private, which access's rule of who reads a
// project tests (accessrule.PersonSeesProjectSQL, access.RoleProjectClause), and which is not the
// graph's visibility of a node that the registry's predicates hold. It counts them through each
// alias that names the projects table and nothing else in statement: where an alias of projects
// also names another table or a subquery, which of its tests are a project's no text can tell, so
// none of them is excused.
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

// A test of `<alias>.visibility` is excused as a project's own only where the alias names the
// projects table and nothing else in the statement: where the statement also gives that alias to
// another table or to a subquery, the census counts every test through it as a node's.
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

// graphRead is one call of a read of the graph: the exported function that made it, the call
// as a failure names it, and every statement the call issued, in order.
type graphRead struct {
	function   string
	call       string
	statements []string
}

// graphReadFamily is one family of the reads of the graph that take a viewer, which the census
// runs in a subtest of its own named for it: calls makes each call of the family on recorder,
// through record.
type graphReadFamily struct {
	name  string
	calls func(recorder *recordingQueryer, record recordCall)
}

// recordCall runs one call of the read function, which a failure names as call, and records
// every statement the call issued.
type recordCall func(function, call string, run func() error)

// record makes the family's calls on a recorder of its own and answers each call with the
// statements it issued; a call that fails fails t, named.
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

// graphReads is every read of the graph that takes a viewer, by family, each call of which is
// recorded with the SQL it issues: a family's reads are run against the database through a
// queryer that records their statements (graphReadFamily.record), so the test reads what
// Postgres was asked rather than a copy of it. A read whose answer depends on the kind it is
// asked for is called once for each kind it answers, and each call is held to the registry on
// its own, so none of them can bind no predicate. linked is the document seedBlockLink wrote, and
// listed the issue seedReferencedByLinks wrote. No read writes, so the families share the
// database.
func graphReads(ctx context.Context, database *store.Store, linked, listed string) []graphReadFamily {
	who := model.Actor{Kind: "user", ID: "alice"}
	var families []graphReadFamily
	family := func(name string, calls func(recorder *recordingQueryer, record recordCall)) {
		families = append(families, graphReadFamily{name: name, calls: calls})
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
	// TargetNames, TargetNodes, Node and both halves of BacklinkCounts are each called once for each
	// kind, and a kind's five calls are a family of their own.
	for _, kind := range nodeKinds {
		family("kind "+kind, func(recorder *recordingQueryer, record recordCall) {
			record("TargetNames", "TargetNames of kind "+kind, func() error {
				_, err := TargetNames(ctx, recorder, who, []Target{{Kind: kind, ID: "no-such-node"}}, text.Origins{})
				return err
			})
			// TargetNodes names an artifact by its uuid, where TargetNames reads its ref_key, so the
			// artifact loader's statement differs between the two and each is recorded.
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
			// The batched half queues its statement rather than issuing it on a queryer: the
			// statement recorded is the one queued, and the batch is sent so Postgres runs it.
			record("QueueBacklinkCounts", "QueueBacklinkCounts of kind "+kind, func() error {
				batch := &pgx.Batch{}
				if err := QueueBacklinkCounts(ctx, batch, who, kind, []string{"no-such-node"}, nil, map[string]int{}); err != nil {
					return err
				}
				for _, queued := range batch.QueuedQueries {
					recorder.statements = append(recorder.statements, queued.SQL)
				}
				return database.Pool.SendBatch(ctx, batch).Close()
			})
		})
	}
	// The ask's count read (QueueAskBacklinkCounts) answers a stored count where one is exact and
	// counts the rest with the live statement in the same statement, and counts only asks.
	family("QueueAskBacklinkCounts", func(recorder *recordingQueryer, record recordCall) {
		record("QueueAskBacklinkCounts", "QueueAskBacklinkCounts of an ask", func() error {
			batch := &pgx.Batch{}
			if err := QueueAskBacklinkCounts(ctx, batch, who, []string{"00000000-0000-4000-8000-000000000003"}, map[string]int{}); err != nil {
				return err
			}
			for _, queued := range batch.QueuedQueries {
				recorder.statements = append(recorder.statements, queued.SQL)
			}
			return database.Pool.SendBatch(ctx, batch).Close()
		})
	})
	// Nodes is Node over a batch, ExcerptedNodes is Nodes with each node's excerpt, and
	// TargetNames is Nodes with each node's name: one target of every kind, so each kind's loader
	// issues its statement in the one call. BlockTexts reads each kind of block among them in a
	// statement of its own and passes every other kind over. A finding's statement binds the
	// predicate of its kind over the row it reads; a document's block and an item's bind none,
	// since a caller reads those only once TargetNames has answered them to the reader. So that
	// read is held to the registry as a whole. The four calls are a family of their own.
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
	// A message's blocks record no revisions, so no block of one is ever removed and
	// RemovedItemBlockNode refuses that kind; the two kinds it reads are read here.
	family("RemovedItemBlockNode", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []ItemKind{ItemComment, ItemAsk} {
			record("RemovedItemBlockNode", "RemovedItemBlockNode of a removed "+string(kind)+" block", func() error {
				_, _, err := RemovedItemBlockNode(ctx, recorder, who, kind, "no-such-node", 2)
				return err
			})
		}
	})
	// A document whose block index is owed reads its block's node with the document's predicate and
	// the block's (OwedBlockNode); a block of a document that owes nothing reads no row, and the
	// statement is the one Postgres was asked either way.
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
	// Each kind ResolvePrefix answers is its own statement, a pinned block's included; a prefix
	// nothing carries is its one no-match signal and no failure of the read.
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
	// ResolvePrefixes reads one statement per kind of item it is asked, a pinned block's
	// included, each asked on its own. A message id is resolved within an issue alone, so its
	// scope names one.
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
	// The index-time resolver resolves the short ids a text writes for that text's writer
	// (Reader.Items, through ResolvePrefix), so each constructor's reader is asked one: the
	// statement that resolves it is the read of the graph the census holds it to.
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
	// A document's own scope is its id, answered with no statement; the three kinds whose scope
	// is read are read here.
	family("ScopeOf", func(recorder *recordingQueryer, record recordCall) {
		for _, kind := range []string{"ask", "comment", "message"} {
			record("ScopeOf", "ScopeOf of kind "+kind, func() error {
				_, err := ScopeOf(ctx, recorder, who, kind, "00000000-0000-4000-8000-000000000002")
				return err
			})
		}
	})
	// QuestionMap reads a document's own map; the copies it leaves pending are read by
	// QuestionMapCopies, here over one copy of an ask, the statement it sends for one.
	family("QuestionMap", func(recorder *recordingQueryer, record recordCall) {
		record("QuestionMap", "QuestionMap of a document", func() error {
			_, err := QuestionMap(ctx, recorder, who, "00000000-0000-4000-8000-000000000001", NewQuestionBlocksCache())
			return err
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
	})
	// The paged Referenced by list reads an issue's candidate links with no predicate and checks
	// each through Edges' own statement restricted to it, which binds them, and reads the stored
	// excerpts of the documents its rows name: with no link into the issue it checks none, so the
	// issue the census lists is one its own comment and a document's own mention cite, the
	// document's stored excerpt calling a footnote, which the footnote read checks. The new page's
	// list leaves the issue's own comment out.
	family("ReferencedBy list", func(recorder *recordingQueryer, record recordCall) {
		viewer := model.Viewer{Person: who.ID, Open: true, Sees: []string{"LIST"}}
		var document string
		for surface, rows := range map[ReferencedBySurface]int{ReferencedByHeader: 2, ReferencedByDetails: 1} {
			query := ReferencedByQuery{Issue: listed, Surface: surface, EdgeKinds: model.GraphEdgeKinds, NodeKinds: []string{"artifact", "comment"}, Viewer: viewer}
			record("ReferencedByIssue", "ReferencedByIssue of "+listed+" on the "+string(surface), func() error {
				_, found, err := ReferencedByIssue(ctx, recorder, who, query)
				if err == nil && !found {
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
				_, err := ReplyBlocks(ctx, recorder, who, kind, []string{"00000000-0000-4000-8000-000000000002"})
				return err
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

// seedBlockLink indexes one document whose first block links to its second, and answers the
// document's id. BlockLinks reads its links out of block_refs, a statement that binds no
// predicate, and resolves the two blocks of each through the block loader, which binds the
// block predicate: with no link to list it never reaches the loader, and the census would read
// only the statement that binds none.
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
	_, _, write, err := IndexBlocks(ctx, tx, artifact, 1, time.Now(), markdown, blocks, located, nil, text.Origins{}, TypedFacts{})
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

// seedReferencedByLinks writes an issue that its own comment and a document's own mention cite,
// the mention's stored excerpt naming a block and calling a footnote, and answers the issue's key.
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

// writerSigned names each exported read of the store whose model.Actor is the writer that signs
// the facts it answers for a write to append, not a viewer: PreventionRetractions answers the
// retractions a writer appends, each signed by that writer, and answers them to no reader. The
// code-rule analyzer storereads counts such a read among the reads that take no acting person, so
// readsWithoutAViewer must name it with its reason.
var writerSigned = []string{"PreventionRetractions"}

// recordingQueryer lets this test inspect the statements a read issues.
type recordingQueryer struct {
	inner      store.Queryer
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

// SendBatch records each statement of batch that takes arguments, as statementRecorder's does.
func (r *recordingQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if len(queued.Arguments) > 0 {
			r.statements = append(r.statements, queued.SQL)
		}
	}
	return r.inner.(BatchSender).SendBatch(ctx, batch)
}
