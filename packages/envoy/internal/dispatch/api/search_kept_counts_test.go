package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheKeptWordCountsAreALiveCountOfTheRowsEachReaderMayRead holds the word counts the database
// keeps (search_word_counts, search_word_projects) to what a pick must read: for each of two
// projects, the number of its rows that hold a word and each word's count of them, as a count
// made live over the five source tables would give them for the pick's reader, with the excluded
// owner's rows off each word and not off the item count.
//
// From a fixed seed it walks random steps over both projects, each kind of step at least once: a
// create of each searchable kind, an edit of each that adds and drops words, a soft delete of a
// comment and of a message (the kinds that have one), a hard delete of each kind, a document made
// an image, an ask moved onto a block artifact, a node reserved for its author and made readable
// again, bob's access to KEPTB taken away, two queue rows naming one item, the related-item check
// of a create whose own queue row the worker has not taken, a project listed again and recounted
// by the walk while another listed project's walk is partway through the table, one batch written
// as the release before's worker writes it (plain statements that copy each table's search
// column), two soft deletes that a worker batch takes between a pick's read of the queued items'
// keys and its set statement (betweenKeptCountReads), a document given a new version and renamed
// across a worker batch's edge (versionThenRename), and a document's value written back across a
// worker batch's edge (writeBack). The texts hold slash-joined, dotted and colon runs, and the
// documents names and slugs made of them.
//
// After each step, with the worker's last batch taken or not (the server's work after the commit
// stopped: workStoppedOptions), it reads the counts the pick reads (readRelatedTermCounts) for the
// reader nobody, for the creator alice and for bob, each with nothing excluded and with an issue
// or a document excluded, and compares them, in the same snapshot, with a count of the same rows
// that the read's filter admits over the five source tables (wordCountLiveSQL): each row's words
// as search_items holds them for an item no committed queue row names, and for a queued item from
// the worker's own source and word function (store.SearchItemLiveRows). Each pick runs three ways
// (wordCountWorld.pickWays): with the process's cache of the queued items' live rows warm from the
// earlier steps' picks, cold, and limited below the number of queued items so that it evicts.
// Between steps it runs zero to two batches of the head's worker, and after each batch that took a
// queue row every pick's counts are the ones it read just before it. Then the walk fills both
// projects from the rows the database holds, with worker batches between its batches that change
// rows on both sides of its cursor, and the counts compare as above; and before a project is
// filled its pick reads this head's statement over search_items (relatedTermCountsSQL), choosing
// the terms and idf the kept counts choose once the walk has filled it. Each project is off the
// not-filled list from its creation, and its first pick reads the kept counts with its queued
// first issue. Last, writes from other connections run while picks run beside them
// (pickBesideWrites), and the limited cache must have logged its evictions, whose count the test
// logs (requireEvictionsLogged).
//
// Negative controls, one head mutation each: the queued items' new words left out of a pick
// (j), the counts kept only by the head's worker rather than by triggers (k), the insert trigger
// counting a listed project's rows past its cursor (l), the excluded owner's queued rows counted
// (m), a project with no row read as listed (n), the counts and the queue read in two READ
// COMMITTED statements (o), the walk resuming after the furthest listed cursor (p), a part of
// the insert path's words left out of the pick's live words (q), the cache keying a live row by
// its queue rows alone (r: versionThenRename's second warm pick counts the document without its
// new version's words), and a pick leaving out the items its cache evicted rather than counting
// the rows it rebuilt (s: the limited run's counts differ).
func TestTheKeptWordCountsAreALiveCountOfTheRowsEachReaderMayRead(t *testing.T) {
	t.Parallel()
	w := newWordCountWorld(t)
	w.seed(t)
	steps := w.plan()
	for index, step := range steps {
		project := wordCountProjects[w.rng.IntN(len(wordCountProjects))]
		label := fmt.Sprintf("step %d of %d (%s, in %s)", index+1, len(steps), step.name, project)
		extra := step.run(w, t, project)
		w.requireUnlisted(t, label)
		w.compare(t, label, w.reads(project, extra))
		if w.rng.IntN(3) > 0 {
			for range 1 + w.rng.IntN(2) {
				w.batch(t, label)
			}
		}
	}
	w.drain(t, "the end of the steps")
	w.fillWithBatchesBetween(t)
	w.fillThenPick(t)
	w.pickBesideWrites(t)
	w.requireEvictionsLogged(t)
}

// The seed of the walk, so every run makes the same steps on the same texts and ids.
const wordCountSeedHigh, wordCountSeedLow = 0x6b657074, 0x636f756e7473

const (
	// wordCountExtraSteps is how many steps the walk draws beside the one of each kind.
	wordCountExtraSteps = 12
	// wordCountWalkActs is how many of the filling walk's pauses get writes and a worker batch.
	wordCountWalkActs = 6
	// wordCountNoWord is a word no row holds, compared beside the words the rows hold.
	wordCountNoWord = "kwnorowholdsthis"
)

var wordCountProjects = [2]string{"KEPTA", "KEPTB"}

// wordCountVocabulary is wide enough that a word of a random text sits in fewer than a tenth of a
// project's rows, so the picks choose terms rather than drop them as common.
var wordCountVocabulary = []string{
	"quillon", "tamarack", "brazier", "lodestar", "pennant", "corvette", "marlin", "sextant",
	"galleon", "bollard", "capstan", "halyard", "jetsam", "keelson", "lanyard", "mizzen",
	"oarlock", "plimsoll", "rigging", "scupper", "taffrail", "windlass", "yardarm", "bilge",
	"cleat", "davit", "fathom", "gunwale", "hawser", "binnacle", "coaming", "dunnage",
	"fairlead", "grommet", "hatchway", "inboard", "jackstay", "kedge", "leeward", "mooring",
	"nautilus", "outrigger", "pintle", "quayside", "ratline", "sheave", "thwart", "undertow",
	"vang", "wherry", "yawl", "zenith", "anchorage", "barnacle", "cutwater", "dinghy",
	"estuary", "foredeck", "gangway", "harbour", "isobar", "jibstay", "knotwork", "lighter",
}

// wordCountKinds are the kinds as search_items' key orders them, the order the walk reads.
var wordCountKinds = []string{"ask", "comment", "document", "issue", "message"}

// wordCountReader is a reader a pick counts for: who, under the projects login may read now, or
// under every project where login is empty.
type wordCountReader struct {
	name  string
	who   model.Actor
	login string
}

var wordCountReaders = []wordCountReader{
	{name: "nobody", who: model.Actor{}},
	{name: "the creator alice", who: searchItemsAuthor, login: "alice"},
	{name: "bob, whose access to KEPTB a step takes", who: searchItemsReader, login: "bob"},
}

// wordCountItem is a searchable item the walk wrote, as the walk last left it.
type wordCountItem struct {
	kind, id, project string
	// issue is the issue it sits on: an issue's own key, its spec's issue, a post's issue.
	issue string
	// document is the project document a comment or an ask sits on; block the one an ask on an
	// issue was moved onto.
	document, block string
	primary         bool
	spec            *wordCountItem
	// text is an issue's title, a document's latest markdown, a post's body or question.
	text                               string
	slug                               string
	versions                           int
	reserved                           *wordCountNode
	gone, softDeleted, image, answered bool
}

type wordCountNode struct{ kind, id string }

func (item *wordCountItem) key() searchItemKey { return searchItemKey{item.kind, item.id} }

// node is the graph node its row of search_items names: a document's is its artifact's ref_key.
func (item *wordCountItem) node() wordCountNode {
	if item.kind != "document" {
		return wordCountNode{item.kind, item.id}
	}
	owner := item.project
	if item.issue != "" {
		owner = item.issue
	}
	return wordCountNode{"artifact", owner + "/" + item.slug}
}

func (item *wordCountItem) editable() bool { return !item.gone && !item.softDeleted && !item.image }

func (item *wordCountItem) projectDocument() bool {
	return item.kind == "document" && !item.primary && !item.gone && !item.image
}

// wordCountTally is what a pick reads: the item count and each word's count.
type wordCountTally struct {
	items int
	df    map[string]int
}

// wordCountRead is one pick's read: the project, the reader and the excluded owner.
type wordCountRead struct {
	project string
	reader  wordCountReader
	exclude relatedExclusion
}

func (read wordCountRead) String() string {
	excluded := "nothing"
	switch {
	case read.exclude.issueKey != "":
		excluded = "the issue " + read.exclude.issueKey
	case read.exclude.artifactID != "":
		excluded = "the document " + read.exclude.artifactID
	}
	return fmt.Sprintf("%s's pick for %s excluding %s", read.project, read.reader.name, excluded)
}

type wordCountWorld struct {
	database *store.Store
	deps     Deps
	served   *server
	// limited is a server whose cache of the queued items' live rows holds about
	// wordCountLimitedEntries entries, fewer than the queue names at most steps, and whose lines,
	// the cache's evictions among them, go to evictions.
	limited   *server
	evictions *logtest.Recorder
	rng       *rand.Rand
	items     []*wordCountItem
	numbers   map[string]int
	unique    int
}

// wordCountLimitedEntries is about how many entries the limited server's cache holds, each
// costing queuedLiveRowEntryOverhead and the few hundred bytes of the walk's short texts.
const wordCountLimitedEntries = 2

func newWordCountWorld(t *testing.T) *wordCountWorld {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, workStoppedOptions(t))
	w := &wordCountWorld{
		database: database, deps: deps, served: served,
		evictions: &logtest.Recorder{},
		rng:       rand.New(rand.NewPCG(wordCountSeedHigh, wordCountSeedLow)),
		numbers:   map[string]int{},
	}
	limitedDeps := deps
	limitedDeps.Logger = slog.New(w.evictions)
	w.limited = directServer(limitedDeps)
	w.limited.queuedLiveRows = newQueuedLiveRowCache(wordCountLimitedEntries * (queuedLiveRowEntryOverhead + 256))
	var filled bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((select done from search_items_fill), false)`).Scan(&filled); err != nil {
		t.Fatalf("read whether the search_items fill is done: %v", err)
	}
	if !filled {
		t.Fatal("the search_items fill is not done on the test database, so every pick counts live and no kept count is read")
	}
	seedMember(t, database, deps, "bob", "full", "")
	for _, project := range wordCountProjects {
		createSuggestionProject(t, handler, project)
		w.requireKeptFromCreation(t, project)
	}
	return w
}

// requireKeptFromCreation holds a project created after the counts' migration off the not-filled
// list from its creation: its pick, with its first issue queued and not taken, reads that issue's
// words from the kept counts with the queued change, where this head's statement over
// search_items, which a listed project's pick reads, counts no row yet.
func (w *wordCountWorld) requireKeptFromCreation(t *testing.T, project string) {
	t.Helper()
	ctx := t.Context()
	var listed bool
	if err := w.database.Pool.QueryRow(ctx, `select `+store.SearchWordCountsListedSQL, project).Scan(&listed); err != nil {
		t.Fatalf("read whether %s is on the not-filled list: %v", project, err)
	}
	if listed {
		t.Errorf("%s is on the not-filled list from its creation, want it off: a project created after the counts' migration is kept from its first row", project)
	}
	issue, statements := w.newIssue(project, false)
	searchItemsCommit(t, w.database, "create "+project+"'s first issue", statements)
	live, err := store.SearchItemLiveRows(ctx, w.database.Pool, []store.SearchItemKey{{Kind: issue.kind, ID: issue.id}})
	if err != nil || len(live) != 1 || len(live[0].Words) == 0 {
		t.Fatalf("read the live row of %s: %v, %v", issue.id, live, err)
	}
	words := live[0].Words
	items, df, err := w.served.readRelatedTermCounts(ctx, w.database.Pool, project, words, relatedExclusion{}, model.Actor{}, everyProjectViewer)
	if err != nil {
		t.Fatalf("read %s's counts: %v", project, err)
	}
	if items != 1 || slices.ContainsFunc(words, func(word string) bool { return df[word] != 1 }) {
		t.Errorf("%s's pick with its first issue queued read %d items and %v, want 1 item and each of %v once: a new project's pick reads the kept counts with the queued change",
			project, items, df, words)
	}
	rows, err := w.database.Pool.Query(ctx, relatedTermCountsSQL, words, project, "", relatedExclusion{}.artifact(),
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(everyProjectViewer))
	if err != nil {
		t.Fatalf("count %s live over search_items: %v", project, err)
	}
	counted := wordCountTally{df: map[string]int{}}
	if err := addRelatedTermCounts(rows, &counted.items, counted.df); err != nil {
		t.Fatalf("count %s live over search_items: %v", project, err)
	}
	if counted.items != 0 {
		t.Fatalf("this head's statement over search_items counts %d of %s's rows before the worker takes its first issue, want none: the check above cannot tell the kept counts from it",
			counted.items, project)
	}
}

// seed writes each kind in both projects and lets the worker take them.
func (w *wordCountWorld) seed(t *testing.T) {
	t.Helper()
	for _, project := range wordCountProjects {
		var statements []searchItemsStatement
		for range 3 {
			_, issue := w.newIssue(project, true)
			statements = append(statements, issue...)
		}
		for range 2 {
			_, document := w.newDocument(project, w.uuid(""))
			statements = append(statements, document...)
		}
		for _, kind := range []string{"comment", "comment", "comment", "ask", "ask", "message", "message"} {
			_, post := w.newPost(kind, project, w.uuid(""))
			statements = append(statements, post...)
		}
		searchItemsCommit(t, w.database, "seed "+project, statements)
	}
	w.drain(t, "the seed")
	w.requireUnlisted(t, "the seed")
	w.compare(t, "the seed", w.reads("", nil))
}

// wordCountStep is one kind of step: run makes it in project and answers the excluded owners
// its comparison adds for that project.
type wordCountStep struct {
	name string
	run  func(w *wordCountWorld, t *testing.T, project string) []relatedExclusion
}

const (
	wordCountReserveStep   = "reserve a node for its author"
	wordCountUnreserveStep = "make a reserved node readable again"
)

var wordCountRequiredSteps = []wordCountStep{
	{"create an issue", (*wordCountWorld).createIssue},
	{"create a project document", (*wordCountWorld).createDocument},
	{"create a comment", (*wordCountWorld).createComment},
	{"create an ask", (*wordCountWorld).createAsk},
	{"create a message", (*wordCountWorld).createMessage},
	{"retitle an issue", (*wordCountWorld).retitleIssue},
	{"rewrite an issue's spec", (*wordCountWorld).rewriteSpec},
	{"rewrite a document", (*wordCountWorld).rewriteDocument},
	{"rename a document", (*wordCountWorld).renameDocument},
	{"edit a comment", (*wordCountWorld).editComment},
	{"edit an ask's question", (*wordCountWorld).editAsk},
	{"answer an ask", (*wordCountWorld).answerAsk},
	{"edit a message", (*wordCountWorld).editMessage},
	{"soft-delete a comment", (*wordCountWorld).softDeleteComment},
	{"soft-delete a message", (*wordCountWorld).softDeleteMessage},
	{"hard-delete an issue", (*wordCountWorld).deleteIssue},
	{"remove a document", (*wordCountWorld).removeDocument},
	{"hard-delete a comment", (*wordCountWorld).deleteComment},
	{"hard-delete an ask", (*wordCountWorld).deleteAsk},
	{"hard-delete a message", (*wordCountWorld).deleteMessage},
	{"make a document an image", (*wordCountWorld).makeImage},
	{"move an ask onto a block artifact", (*wordCountWorld).moveAskOntoBlock},
	{wordCountReserveStep, (*wordCountWorld).reserveNode},
	{wordCountUnreserveStep, (*wordCountWorld).unreserveNode},
	{"take bob's access to KEPTB away", (*wordCountWorld).takeAccess},
	{"queue one item twice", (*wordCountWorld).queueTwice},
	{"check a create whose queue rows the worker has not taken", (*wordCountWorld).checkACreate},
	{"recount a project while another's walk is partway", (*wordCountWorld).recountMidWalk},
	{"write a batch as the release before's worker", (*wordCountWorld).releaseBeforeBatch},
	{"soft-delete posts a batch takes between a pick's reads", (*wordCountWorld).softDeleteBetweenReads},
	{"give a document a new version and rename it across a batch's edge", (*wordCountWorld).versionThenRename},
	{"write a document's value back across a batch's edge", (*wordCountWorld).writeBack},
}

var wordCountExtraStepKinds = []wordCountStep{
	{"create an issue", (*wordCountWorld).createIssue},
	{"create a project document", (*wordCountWorld).createDocument},
	{"create a comment", (*wordCountWorld).createComment},
	{"create an ask", (*wordCountWorld).createAsk},
	{"create a message", (*wordCountWorld).createMessage},
	{"edit an item", (*wordCountWorld).editItem},
	{"edit an item", (*wordCountWorld).editItem},
	{"soft-delete a comment", (*wordCountWorld).softDeleteComment},
	{"hard-delete a comment", (*wordCountWorld).deleteComment},
	{"hard-delete an ask", (*wordCountWorld).deleteAsk},
	{"hard-delete a message", (*wordCountWorld).deleteMessage},
	{wordCountReserveStep, (*wordCountWorld).reserveNode},
	{wordCountUnreserveStep, (*wordCountWorld).unreserveNode},
}

// plan is every required step and wordCountExtraSteps drawn ones, shuffled, with the first
// reservation before the first step that makes a reserved node readable again.
func (w *wordCountWorld) plan() []wordCountStep {
	steps := slices.Clone(wordCountRequiredSteps)
	for range wordCountExtraSteps {
		steps = append(steps, wordCountExtraStepKinds[w.rng.IntN(len(wordCountExtraStepKinds))])
	}
	w.rng.Shuffle(len(steps), func(i, j int) { steps[i], steps[j] = steps[j], steps[i] })
	named := func(name string) func(wordCountStep) bool {
		return func(step wordCountStep) bool { return step.name == name }
	}
	if reserve, unreserve := slices.IndexFunc(steps, named(wordCountReserveStep)), slices.IndexFunc(steps, named(wordCountUnreserveStep)); unreserve < reserve {
		steps[reserve], steps[unreserve] = steps[unreserve], steps[reserve]
	}
	return steps
}

// Texts.

func (w *wordCountWorld) word() string {
	return wordCountVocabulary[w.rng.IntN(len(wordCountVocabulary))]
}

// uniqueWord is a word no text before it holds, of letters alone so no rule drops it as a number.
func (w *wordCountWorld) uniqueWord() string {
	w.unique++
	var word strings.Builder
	word.WriteString("kw")
	for n := w.unique; n > 0; n /= 26 {
		word.WriteByte(byte('a' + n%26))
	}
	return word.String()
}

// phrase is least to most vocabulary words, with a slash-joined, dotted or colon run, a version
// or nothing beside them, and at times a word of its own.
func (w *wordCountWorld) phrase(least, most int) string {
	words := make([]string, 0, most+2)
	for range least + w.rng.IntN(most-least+1) {
		words = append(words, w.word())
	}
	switch w.rng.IntN(5) {
	case 0:
		words = append(words, w.word()+"/"+w.word()+"/"+w.word())
	case 1:
		words = append(words, w.word()+"."+w.word()+"."+w.word())
	case 2:
		words = append(words, w.word()+":"+w.word()+":"+w.word())
	case 3:
		words = append(words, fmt.Sprintf("v%d.%d.%d", w.rng.IntN(9), w.rng.IntN(20), w.rng.IntN(20)))
	}
	if w.rng.IntN(3) == 0 {
		words = append(words, w.uniqueWord())
	}
	return strings.Join(words, " ")
}

func (w *wordCountWorld) markdown() string {
	return "# " + w.phrase(2, 4) + "\n\n" + w.phrase(4, 10) + "\n\nSee `" + w.word() + "/" + w.word() + ".go` and " + w.phrase(1, 3) + "."
}

// reworded is text with up to two of its words dropped and new ones added, among them a word of
// its own, so the edit changes a count.
func (w *wordCountWorld) reworded(text string) string {
	words := strings.Fields(text)
	for drop := w.rng.IntN(3); drop > 0 && len(words) > 1; drop-- {
		at := w.rng.IntN(len(words))
		words = slices.Delete(words, at, at+1)
	}
	words = append(words, strings.Fields(w.phrase(1, 3))...)
	return strings.Join(append(words, w.uniqueWord()), " ")
}

func (w *wordCountWorld) documentName() (name, slug string) {
	first, second, third, own := w.word(), w.word(), w.word(), w.uniqueWord()
	return fmt.Sprintf("%s_%s-%s.%s.md", strings.ToUpper(first[:1])+first[1:], second, third, own),
		fmt.Sprintf("%s-%s-%s-%s-md", first, second, third, own)
}

// uuid is a uuid drawn from the seed; a nonempty prefix replaces its first characters, to place it
// before or after a cursor.
func (w *wordCountWorld) uuid(prefix string) string {
	id := fmt.Sprintf("%016x%016x", w.rng.Uint64(), w.rng.Uint64())
	id = prefix + id[len(prefix):]
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

// Writes. Each answers the statements of one write and records the items as they will stand.

func (w *wordCountWorld) newIssue(project string, withSpec bool) (*wordCountItem, []searchItemsStatement) {
	w.numbers[project]++
	number := w.numbers[project]
	issue := &wordCountItem{kind: "issue", id: fmt.Sprintf("%s-%d", project, number), project: project, text: w.phrase(2, 6)}
	issue.issue = issue.id
	w.items = append(w.items, issue)
	statements := []searchItemsStatement{searchItemsSQL(`
		insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, $4, $5, $6)`,
		issue.id, project, number, issue.text, searchItemsAuthorJSON, fmt.Sprintf("%08d", number))}
	if withSpec {
		spec := &wordCountItem{kind: "document", id: w.uuid(""), project: project, issue: issue.id, primary: true,
			slug: "spec", versions: 1, text: w.markdown()}
		issue.spec = spec
		w.items = append(w.items, spec)
		statements = append(statements,
			searchItemsSQL(`
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4)`, spec.id, issue.id, project, searchItemsAuthorJSON),
			insertSearchVersion(spec.id, 1, spec.text))
	}
	return issue, statements
}

func (w *wordCountWorld) newDocument(project, id string) (*wordCountItem, []searchItemsStatement) {
	name, slug := w.documentName()
	document := &wordCountItem{kind: "document", id: id, project: project, slug: slug, versions: 1, text: w.markdown()}
	w.items = append(w.items, document)
	return document, []searchItemsStatement{
		searchItemsSQL(`
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, null, $2, $3, $4, 'doc', false, $5)`, id, project, slug, name, searchItemsAuthorJSON),
		insertSearchVersion(id, 1, document.text),
	}
}

// newPost writes a post of kind on a live issue of project or, for a comment or an ask, at times
// on a project document, writing an issue first where project has none.
func (w *wordCountWorld) newPost(kind, project, id string) (*wordCountItem, []searchItemsStatement) {
	var statements []searchItemsStatement
	if kind != "message" && w.rng.IntN(3) == 0 {
		if document := w.choose(project, (*wordCountItem).projectDocument); document != nil {
			post, write := w.newPostOn(kind, id, project, "", document.id)
			return post, append(statements, write)
		}
	}
	issue := w.choose(project, func(item *wordCountItem) bool { return item.kind == "issue" && !item.gone })
	if issue == nil {
		var write []searchItemsStatement
		issue, write = w.newIssue(project, false)
		statements = append(statements, write...)
	}
	post, write := w.newPostOn(kind, id, project, issue.id, "")
	return post, append(statements, write)
}

func (w *wordCountWorld) newPostOn(kind, id, project, issue, document string) (*wordCountItem, searchItemsStatement) {
	post := &wordCountItem{kind: kind, id: id, project: project, issue: issue, document: document, text: w.phrase(3, 9)}
	w.items = append(w.items, post)
	column, owner := "issue_key", issue
	if document != "" {
		column, owner = "artifact_id", document
	}
	switch kind {
	case "comment":
		return post, searchItemsSQL(`insert into comments (id, `+column+`, author, body) values ($1, $2, $3, $4)`,
			id, owner, searchItemsAuthorJSON, post.text)
	case "ask":
		return post, searchItemsSQL(`insert into asks (id, `+column+`, author, question) values ($1, $2, $3, $4)`,
			id, owner, searchItemsAuthorJSON, post.text)
	}
	return post, searchItemsSQL(`insert into messages (id, issue_key, author, body) values ($1, $2, $3, $4)`,
		id, issue, searchItemsAuthorJSON, post.text)
}

// newItem writes an item of kind in project: an issue, with its spec, under the project's next
// key, any other kind under id.
func (w *wordCountWorld) newItem(kind, project, id string) (*wordCountItem, []searchItemsStatement) {
	switch kind {
	case "issue":
		return w.newIssue(project, true)
	case "document":
		return w.newDocument(project, id)
	}
	return w.newPost(kind, project, id)
}

// edit rewords item through the write its kind's route makes.
func (w *wordCountWorld) edit(item *wordCountItem) []searchItemsStatement {
	switch item.kind {
	case "issue":
		if item.spec != nil && !item.spec.gone && w.rng.IntN(2) == 0 {
			return w.revise(item.spec)
		}
		return w.retitle(item)
	case "document":
		if !item.primary && item.reserved == nil && w.rng.IntN(3) == 0 {
			return w.rename(item)
		}
		return w.revise(item)
	case "ask":
		if !item.answered && w.rng.IntN(3) == 0 {
			return w.answer(item)
		}
	}
	return w.reword(item)
}

// reword rewrites a post's body, or an ask's question.
func (w *wordCountWorld) reword(post *wordCountItem) []searchItemsStatement {
	post.text = w.reworded(post.text)
	table, column := "comments", "body"
	switch post.kind {
	case "ask":
		table, column = "asks", "question"
	case "message":
		table = "messages"
	}
	return []searchItemsStatement{searchItemsSQL(`update `+table+` set `+column+` = $2, edited_at = now() where id = $1`, post.id, post.text)}
}

func (w *wordCountWorld) retitle(issue *wordCountItem) []searchItemsStatement {
	issue.text = w.reworded(issue.text)
	return []searchItemsStatement{searchItemsSQL(`update issues set title = $2 where key = $1`, issue.id, issue.text)}
}

func (w *wordCountWorld) revise(document *wordCountItem) []searchItemsStatement {
	document.versions++
	document.text = w.reworded(document.text)
	return []searchItemsStatement{insertSearchVersion(document.id, document.versions, document.text)}
}

func (w *wordCountWorld) rename(document *wordCountItem) []searchItemsStatement {
	name, slug := w.documentName()
	document.slug = slug
	return []searchItemsStatement{searchItemsSQL(`update artifacts set name = $2, slug = $3 where id = $1`, document.id, name, slug)}
}

func (w *wordCountWorld) answer(ask *wordCountItem) []searchItemsStatement {
	ask.answered = true
	return []searchItemsStatement{settleSearchAsk(ask.id, w.phrase(2, 5))}
}

// softDelete clears a comment's or a message's body as the delete route does (clearDeletedPostBody).
func (w *wordCountWorld) softDelete(post *wordCountItem) []searchItemsStatement {
	post.softDeleted = true
	if post.kind == "comment" {
		return []searchItemsStatement{searchItemsSQL(`
			update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = $2::jsonb where id = $1`,
			post.id, searchItemsAuthorJSON)}
	}
	return []searchItemsStatement{searchItemsSQL(`
		update messages set body = '', deleted_at = now(), deleted_by = $2::jsonb where id = $1`, post.id, searchItemsAuthorJSON)}
}

// removal deletes a project document as the removal route does, with what sits on it.
func (w *wordCountWorld) removal(document *wordCountItem) []searchItemsStatement {
	document.gone = true
	for _, item := range w.items {
		switch {
		case item.document == document.id:
			item.gone = true
		case item.block == document.id:
			item.block = ""
		}
	}
	return []searchItemsStatement{
		searchItemsSQL(`update asks set block_artifact_id = null where block_artifact_id = $1`, document.id),
		searchItemsSQL(`delete from comments where artifact_id = $1`, document.id),
		searchItemsSQL(`delete from asks where artifact_id = $1`, document.id),
		searchItemsSQL(`delete from artifact_versions where artifact_id = $1`, document.id),
		searchItemsSQL(`delete from document_search where artifact_id = $1`, document.id),
		searchItemsSQL(`delete from artifacts where id = $1`, document.id),
	}
}

// choose is a random item of project that keep admits, nil for none.
func (w *wordCountWorld) choose(project string, keep func(*wordCountItem) bool) *wordCountItem {
	var found []*wordCountItem
	for _, item := range w.items {
		if item.project == project && keep(item) {
			found = append(found, item)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return found[w.rng.IntN(len(found))]
}

// target is a random item of kind in project that keep admits, written first where none is.
func (w *wordCountWorld) target(t *testing.T, project, kind string, keep func(*wordCountItem) bool) *wordCountItem {
	t.Helper()
	admits := func(item *wordCountItem) bool { return item.kind == kind && keep(item) }
	if item := w.choose(project, admits); item != nil {
		return item
	}
	item, statements := w.newItem(kind, project, w.uuid(""))
	searchItemsCommit(t, w.database, "write a "+kind+" of "+project+" for the step", statements)
	if !admits(item) {
		t.Fatalf("the %s written for the step is not one the step takes: %+v", kind, item)
	}
	return item
}

func (w *wordCountWorld) commit(t *testing.T, what string, item *wordCountItem, statements []searchItemsStatement) {
	t.Helper()
	searchItemsCommit(t, w.database, fmt.Sprintf("%s %s %s", what, item.kind, item.id), statements)
}

// The steps.

func (w *wordCountWorld) createIssue(t *testing.T, project string) []relatedExclusion {
	issue, statements := w.newIssue(project, true)
	w.commit(t, "create", issue, statements)
	return nil
}

func (w *wordCountWorld) createDocument(t *testing.T, project string) []relatedExclusion {
	document, statements := w.newDocument(project, w.uuid(""))
	w.commit(t, "create", document, statements)
	return nil
}

func (w *wordCountWorld) createPost(t *testing.T, kind, project string) {
	post, statements := w.newPost(kind, project, w.uuid(""))
	w.commit(t, "create", post, statements)
}

func (w *wordCountWorld) createComment(t *testing.T, project string) []relatedExclusion {
	w.createPost(t, "comment", project)
	return nil
}

func (w *wordCountWorld) createAsk(t *testing.T, project string) []relatedExclusion {
	w.createPost(t, "ask", project)
	return nil
}

func (w *wordCountWorld) createMessage(t *testing.T, project string) []relatedExclusion {
	w.createPost(t, "message", project)
	return nil
}

func (w *wordCountWorld) retitleIssue(t *testing.T, project string) []relatedExclusion {
	issue := w.target(t, project, "issue", (*wordCountItem).editable)
	w.commit(t, "retitle", issue, w.retitle(issue))
	return nil
}

func (w *wordCountWorld) rewriteSpec(t *testing.T, project string) []relatedExclusion {
	issue := w.target(t, project, "issue", func(item *wordCountItem) bool {
		return item.editable() && item.spec != nil && !item.spec.gone
	})
	w.commit(t, "rewrite the spec of", issue, w.revise(issue.spec))
	return nil
}

func (w *wordCountWorld) rewriteDocument(t *testing.T, project string) []relatedExclusion {
	document := w.target(t, project, "document", (*wordCountItem).projectDocument)
	w.commit(t, "rewrite", document, w.revise(document))
	return nil
}

func (w *wordCountWorld) renameDocument(t *testing.T, project string) []relatedExclusion {
	document := w.target(t, project, "document", func(item *wordCountItem) bool {
		return item.projectDocument() && item.reserved == nil
	})
	w.commit(t, "rename", document, w.rename(document))
	return nil
}

func (w *wordCountWorld) editPost(t *testing.T, kind, project string) []relatedExclusion {
	post := w.target(t, project, kind, (*wordCountItem).editable)
	w.commit(t, "edit", post, w.reword(post))
	return nil
}

func (w *wordCountWorld) editComment(t *testing.T, project string) []relatedExclusion {
	return w.editPost(t, "comment", project)
}

func (w *wordCountWorld) editAsk(t *testing.T, project string) []relatedExclusion {
	return w.editPost(t, "ask", project)
}

func (w *wordCountWorld) editMessage(t *testing.T, project string) []relatedExclusion {
	return w.editPost(t, "message", project)
}

func (w *wordCountWorld) answerAsk(t *testing.T, project string) []relatedExclusion {
	ask := w.target(t, project, "ask", func(item *wordCountItem) bool { return item.editable() && !item.answered })
	w.commit(t, "answer", ask, w.answer(ask))
	return nil
}

func (w *wordCountWorld) editItem(t *testing.T, project string) []relatedExclusion {
	item := w.choose(project, (*wordCountItem).editable)
	if item == nil {
		return w.createIssue(t, project)
	}
	w.commit(t, "edit", item, w.edit(item))
	return nil
}

func (w *wordCountWorld) softDeleteComment(t *testing.T, project string) []relatedExclusion {
	comment := w.target(t, project, "comment", (*wordCountItem).editable)
	w.commit(t, "soft-delete", comment, w.softDelete(comment))
	return nil
}

func (w *wordCountWorld) softDeleteMessage(t *testing.T, project string) []relatedExclusion {
	message := w.target(t, project, "message", (*wordCountItem).editable)
	w.commit(t, "soft-delete", message, w.softDelete(message))
	return nil
}

// deleteIssue deletes an issue as a hard delete must, its posts and documents before it.
func (w *wordCountWorld) deleteIssue(t *testing.T, project string) []relatedExclusion {
	issue := w.target(t, project, "issue", func(item *wordCountItem) bool { return !item.gone })
	for _, item := range w.items {
		if item.issue == issue.id {
			item.gone = true
		}
	}
	w.commit(t, "hard-delete", issue, []searchItemsStatement{
		searchItemsSQL(`delete from messages where issue_key = $1`, issue.id),
		searchItemsSQL(`delete from asks where issue_key = $1`, issue.id),
		searchItemsSQL(`delete from comments where issue_key = $1`, issue.id),
		searchItemsSQL(`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`, issue.id),
		searchItemsSQL(`delete from document_search where artifact_id in (select id from artifacts where issue_key = $1)`, issue.id),
		searchItemsSQL(`delete from artifacts where issue_key = $1`, issue.id),
		searchItemsSQL(`delete from issues where key = $1`, issue.id),
	})
	return nil
}

func (w *wordCountWorld) removeDocument(t *testing.T, project string) []relatedExclusion {
	document := w.target(t, project, "document", (*wordCountItem).projectDocument)
	w.commit(t, "remove", document, w.removal(document))
	return nil
}

func (w *wordCountWorld) deletePost(t *testing.T, kind, project string) []relatedExclusion {
	post := w.target(t, project, kind, func(item *wordCountItem) bool { return !item.gone })
	post.gone = true
	table := map[string]string{"comment": "comments", "ask": "asks", "message": "messages"}[kind]
	w.commit(t, "hard-delete", post, []searchItemsStatement{searchItemsSQL(`delete from `+table+` where id = $1`, post.id)})
	return nil
}

func (w *wordCountWorld) deleteComment(t *testing.T, project string) []relatedExclusion {
	return w.deletePost(t, "comment", project)
}

func (w *wordCountWorld) deleteAsk(t *testing.T, project string) []relatedExclusion {
	return w.deletePost(t, "ask", project)
}

func (w *wordCountWorld) deleteMessage(t *testing.T, project string) []relatedExclusion {
	return w.deletePost(t, "message", project)
}

func (w *wordCountWorld) makeImage(t *testing.T, project string) []relatedExclusion {
	document := w.target(t, project, "document", (*wordCountItem).projectDocument)
	document.image = true
	w.commit(t, "make an image of", document, []searchItemsStatement{
		searchItemsSQL(`update artifacts set kind = 'image' where id = $1`, document.id)})
	return nil
}

// moveAskOntoBlock moves an ask on an issue onto a block of a project document, which makes the
// document's exclusion take the ask.
func (w *wordCountWorld) moveAskOntoBlock(t *testing.T, project string) []relatedExclusion {
	document := w.target(t, project, "document", (*wordCountItem).projectDocument)
	ask := w.choose(project, func(item *wordCountItem) bool {
		return item.kind == "ask" && item.editable() && item.document == "" && item.block == ""
	})
	if ask == nil {
		issue := w.target(t, project, "issue", func(item *wordCountItem) bool { return !item.gone })
		var write searchItemsStatement
		ask, write = w.newPostOn("ask", w.uuid(""), project, issue.id, "")
		w.commit(t, "write", ask, []searchItemsStatement{write})
	}
	ask.block = document.id
	w.commit(t, "move onto "+document.id+" the", ask, []searchItemsStatement{
		searchItemsSQL(`update asks set block_artifact_id = $2::uuid where id = $1`, ask.id, document.id)})
	return []relatedExclusion{{artifactID: document.id}}
}

func (w *wordCountWorld) reserveNode(t *testing.T, project string) []relatedExclusion {
	item := w.choose(project, func(item *wordCountItem) bool { return !item.gone && item.reserved == nil })
	if item == nil {
		return w.createIssue(t, project)
	}
	node := item.node()
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		return reserveSearchItemNode(t.Context(), tx, node.kind, node.id)
	}); err != nil {
		t.Fatalf("reserve %s %s for %s: %v", node.kind, node.id, searchItemsAuthor.ID, err)
	}
	item.reserved = &node
	return nil
}

// unreserveNode makes a reserved node readable again, the seed's own write as the reservation is
// (graphseedtest.SeedAuthorOnly), since the store's writers take no node of these kinds reserved.
func (w *wordCountWorld) unreserveNode(t *testing.T, project string) []relatedExclusion {
	item := w.choose(project, func(item *wordCountItem) bool { return item.reserved != nil })
	if item == nil {
		return w.reserveNode(t, project)
	}
	seedExec(t, w.database, "make "+item.reserved.kind+" "+item.reserved.id+" readable again",
		`update graph_nodes set visibility = $3 where kind = $1 and id = $2`, item.reserved.kind, item.reserved.id, graphstore.VisibilityProject)
	item.reserved = nil
	return nil
}

// takeAccess makes KEPTB alice's private project, which bob, a full member on no access list of
// it, may then not read.
func (w *wordCountWorld) takeAccess(t *testing.T, _ string) []relatedExclusion {
	ctx := t.Context()
	accessWrite(t, w.database, "make KEPTB alice's private project", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, w.deps.Events, "KEPTB", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, w.deps.Events, "KEPTB", model.ProjectPrivate, by)
		return err
	})
	return nil
}

func (w *wordCountWorld) queueTwice(t *testing.T, project string) []relatedExclusion {
	item := w.choose(project, (*wordCountItem).editable)
	if item == nil {
		return w.createIssue(t, project)
	}
	w.commit(t, "edit and queue again", item, append(w.edit(item),
		searchItemsSQL(`insert into search_items_queue (kind, item_id) values ($1, $2)`, item.kind, item.id)))
	return nil
}

// checkACreate writes an issue with its spec and a comment, which the worker does not take
// before the comparison, and compares the related-item check of that create: the created issue
// excluded.
func (w *wordCountWorld) checkACreate(t *testing.T, project string) []relatedExclusion {
	issue, statements := w.newIssue(project, true)
	_, comment := w.newPostOn("comment", w.uuid(""), project, issue.id, "")
	w.commit(t, "create", issue, append(statements, comment))
	return []relatedExclusion{{issueKey: issue.id}}
}

// recountMidWalk lists project again and walks, and once the walk's cursor is past every comment
// and ask lists the other project again too, so the walk must go back for that project's rows
// behind its cursor.
func (w *wordCountWorld) recountMidWalk(t *testing.T, project string) []relatedExclusion {
	other := wordCountProjects[0]
	if other == project {
		other = wordCountProjects[1]
	}
	if err := w.database.RecountSearchWordCounts(t.Context(), project); err != nil {
		t.Fatalf("list %s again: %v", project, err)
	}
	recounted := false
	w.walk(t, func(cursors []wordCountCursor) []func(context.Context) error {
		cursor, ok := firstWordCountCursor(cursors)
		if recounted || !ok || slices.Index(wordCountKinds, cursor.kind) < slices.Index(wordCountKinds, "document") {
			return nil
		}
		recounted = true
		return []func(context.Context) error{func(ctx context.Context) error {
			return w.database.RecountSearchWordCounts(ctx, other)
		}}
	})
	if !recounted {
		t.Fatalf("the walk of %s ended before its cursor passed the comments and asks, so %s was never listed partway", project, other)
	}
	return nil
}

// wordCountReleaseBeforeWrites write the rows of the taken items of each kind ($1) as the release
// before's worker writes them: plain statements that copy each table's search column, with no
// code of the head's worker, the update of a row that holds them already included.
var wordCountReleaseBeforeWrites = map[string]string{
	"issue": `
		select 'issue', i.key, i.project_key, i.key, i.created_by, i.created_at, 'issue', i.key, i.title, i.title,
		       coalesce(i.search, ''::tsvector)
		  from issues i
		 where i.key = any($1::text[])`,
	"document": `
		select 'document', a.id::text, a.project_key, a.issue_key, a.created_by, d.created_at, 'artifact', a.ref_key, a.name,
		       a.name, d.search
		  from artifacts a
		  join projects p on p.key = a.project_key
		  join document_search d on d.artifact_id = a.id
		 where a.kind = 'doc' and a.id::text = any($1::text[])`,
	"comment": `
		select 'comment', c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author,
		       coalesce(c.edited_at, c.created_at), 'comment', c.id::text, '', c.body, coalesce(c.search, ''::tsvector)
		  from comments c
		  left join issues i on i.key = c.issue_key
		  left join artifacts a on a.id = c.artifact_id
		 where c.id::text = any($1::text[])`,
	"ask": `
		select 'ask', k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author,
		       coalesce(k.edited_at, k.created_at), 'ask', k.id::text, '', k.question, coalesce(k.search, ''::tsvector)
		  from asks k
		  left join issues i on i.key = k.issue_key
		  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
		 where k.id::text = any($1::text[])`,
	"message": `
		select 'message', m.id::text, i.project_key, m.issue_key, m.author, coalesce(m.edited_at, m.created_at),
		       'message', m.id::text, '', m.body, coalesce(m.search, ''::tsvector)
		  from messages m
		  join issues i on i.key = m.issue_key
		 where m.id::text = any($1::text[])`,
}

// releaseBeforeBatch queues an edit that changes a count and then takes the whole queue as the
// release before's worker does, under the lock every writer of search_items takes.
func (w *wordCountWorld) releaseBeforeBatch(t *testing.T, project string) []relatedExclusion {
	ctx := t.Context()
	edited := w.choose(project, func(item *wordCountItem) bool { return item.editable() && item.kind != "document" })
	if edited == nil {
		w.createIssue(t, project)
		edited = w.choose(project, func(item *wordCountItem) bool { return item.editable() && item.kind == "issue" })
	}
	if edited.kind == "issue" {
		w.commit(t, "retitle", edited, w.retitle(edited))
	} else {
		w.commit(t, "edit", edited, w.reword(edited))
	}
	takenEdit := false
	if err := pgx.BeginFunc(ctx, w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `delete from search_items_queue returning kind, item_id`)
		if err != nil {
			return err
		}
		taken, err := pgx.CollectRows(rows, scanSearchItemKey)
		if err != nil {
			return err
		}
		ids := map[string][]string{}
		gone := map[searchItemKey]bool{}
		for _, key := range taken {
			if !gone[key] {
				ids[key.kind] = append(ids[key.kind], key.id)
			}
			gone[key] = true
			takenEdit = takenEdit || key == edited.key()
		}
		for kind, read := range wordCountReleaseBeforeWrites {
			if len(ids[kind]) == 0 {
				continue
			}
			rows, err := tx.Query(ctx, `
				insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
				`+read+`
				on conflict (kind, id) do update
				   set project_key = excluded.project_key, issue_key = excluded.issue_key, author = excluded.author,
				       written_at = excluded.written_at, node_kind = excluded.node_kind, node_id = excluded.node_id,
				       name = excluded.name, text = excluded.text, search = excluded.search
				returning kind, id`, ids[kind])
			if err != nil {
				return fmt.Errorf("write the taken %s items: %w", kind, err)
			}
			written, err := pgx.CollectRows(rows, scanSearchItemKey)
			if err != nil {
				return fmt.Errorf("write the taken %s items: %w", kind, err)
			}
			for _, key := range written {
				delete(gone, key)
			}
		}
		kinds, goneIDs := []string{}, []string{}
		for key := range gone {
			kinds, goneIDs = append(kinds, key.kind), append(goneIDs, key.id)
		}
		_, err = tx.Exec(ctx, `
			delete from search_items s using unnest($1::text[], $2::text[]) as g (kind, id)
			 where s.kind = g.kind and s.id = g.id`, kinds, goneIDs)
		return err
	}); err != nil {
		t.Fatalf("write a batch as the release before's worker: %v", err)
	}
	if !takenEdit {
		t.Fatalf("the release before's batch did not take the queued edit of %s %s, so it changed no count", edited.kind, edited.id)
	}
	return nil
}

// scanSearchItemKey reads a row of kind and id.
func scanSearchItemKey(row pgx.CollectableRow) (searchItemKey, error) {
	var key searchItemKey
	err := row.Scan(&key.kind, &key.id)
	return key, err
}

// softDeleteBetweenReads soft-deletes a comment and then a message the worker has written, and
// has a worker batch that takes each delete commit between the pick's read of the queued items'
// keys and its set statement: for the related-item check's pick, which reads in a transaction of
// its own, and for the near-copy gate's, which reads in the gate's.
func (w *wordCountWorld) softDeleteBetweenReads(t *testing.T, project string) []relatedExclusion {
	w.drain(t, "the soft deletes between a pick's reads")
	alice := w.viewer(t, nil, wordCountReaders[1])
	for _, pick := range []struct {
		kind, name string
		who        model.Actor
		drop       bool
	}{
		{"comment", "the related-item check's pick", model.Actor{}, dropUnheldTerms},
		{"message", "the near-copy gate's pick", searchItemsAuthor, priceUnheldTerms},
	} {
		post := w.choose(project, func(item *wordCountItem) bool { return item.kind == pick.kind && item.editable() })
		if post == nil {
			w.createPost(t, pick.kind, project)
			w.drain(t, "the post a soft delete between a pick's reads takes")
			post = w.choose(project, func(item *wordCountItem) bool { return item.kind == pick.kind && item.editable() })
		}
		text := post.text
		w.commit(t, "soft-delete", post, w.softDelete(post))
		ran, taken := false, 0
		w.served.betweenKeptCountReads = func(ctx context.Context) error {
			if ran {
				return nil
			}
			ran = true
			var err error
			taken, err = w.database.DrainSearchItemsQueue(ctx, versions.HeadForm)
			return err
		}
		read := wordCountRead{project: project, reader: wordCountReader{name: pick.name, who: pick.who, login: "alice"}}
		var got, want relatedTerms
		if pick.drop == dropUnheldTerms {
			got = w.pickOn(t, w.database.Pool, read, alice, text, pick.drop)
			want = w.inSnapshot(t, func(tx pgx.Tx) relatedTerms { return w.expectedPick(t, tx, read, alice, text, pick.drop) })
		} else {
			want = w.inSnapshot(t, func(tx pgx.Tx) relatedTerms {
				got = w.pickOn(t, tx, read, alice, text, pick.drop)
				return w.expectedPick(t, tx, read, alice, text, pick.drop)
			})
		}
		w.served.betweenKeptCountReads = nil
		if !ran || taken == 0 {
			t.Fatalf("%s: the worker batch between its reads ran %t and took %d queue rows, want it to take the soft delete of %s %s, or the comparison proves nothing",
				pick.name, ran, taken, post.kind, post.id)
		}
		if wordCountPicksDiffer(got, want) {
			t.Errorf("%s of the soft-deleted %s's words, with a worker batch committing the delete between its reads, chose %+v over %d items, want %+v over %d as a live count of the same rows gives",
				pick.name, post.kind, got.Terms, got.Items, want.Terms, want.Items)
		}
	}
	return nil
}

// queueFillers queues n rows that name comments no table holds, ahead of every row written after
// them, so that the next worker batch's edge, store.SearchItemsQueueBatch rows on, falls where a
// step needs it; the batch that takes them writes nothing of them.
func (w *wordCountWorld) queueFillers(t *testing.T, n int) {
	t.Helper()
	seedExec(t, w.database, "queue comments that are gone, ahead of a step's rows",
		`insert into search_items_queue (kind, item_id) select 'comment', gen_random_uuid()::text from generate_series(1, $1)`, n)
}

// queueRowsOf is the ids of the rows of search_items_queue that name item, ascending, read on q.
func queueRowsOf(t *testing.T, q store.Queryer, item searchItemKey) []int64 {
	t.Helper()
	var rows []int64
	if err := q.QueryRow(t.Context(), `
		select coalesce(array_agg(q.id order by q.id), '{}') from search_items_queue q where q.kind = $1 and q.item_id = $2`,
		item.kind, item.id).Scan(&rows); err != nil {
		t.Fatalf("read the queue rows of %s %s: %v", item.kind, item.id, err)
	}
	return rows
}

// takeBatchToItsEdge runs one batch of the head's worker, which the step's filler rows fill to its
// edge, and holds it to taking a whole batch.
func (w *wordCountWorld) takeBatchToItsEdge(t *testing.T, label string) {
	t.Helper()
	taken, err := w.database.DrainSearchItemsQueue(t.Context(), versions.HeadForm)
	if err != nil {
		t.Fatalf("%s: run a batch of the worker: %v", label, err)
	}
	if taken != store.SearchItemsQueueBatch {
		t.Fatalf("%s: a batch of the worker took %d queue rows, want %d, the filler rows and the step's first", label, taken, store.SearchItemsQueueBatch)
	}
}

// projectReads is reads of project alone (wordCountWorld.reads).
func (w *wordCountWorld) projectReads(project string) []wordCountRead {
	return slices.DeleteFunc(w.reads(project, nil), func(read wordCountRead) bool { return read.project != project })
}

// compareWarmWithUncached holds, in one snapshot, for each of reads, the warm pick, on the walk's
// server, whose cache the picks before it keep, to the uncached pick, on a server with no cache,
// and both to a live count of the same rows, over every word the read's project holds; and answers
// the queue rows that name item in that snapshot. The warm picks keep in the cache what they
// rebuilt.
func (w *wordCountWorld) compareWarmWithUncached(t *testing.T, label string, reads []wordCountRead, item searchItemKey) []int64 {
	t.Helper()
	ctx := t.Context()
	viewers := map[string]model.Viewer{}
	words := map[string][]string{}
	for _, read := range reads {
		if words[read.project] == nil {
			words[read.project] = w.words(t, read.project)
		}
		w.viewer(t, viewers, read.reader)
	}
	uncached := directServer(w.deps)
	var queued []int64
	w.withSnapshot(t, func(tx pgx.Tx) {
		queued = queueRowsOf(t, tx, item)
		for _, read := range reads {
			viewer := w.viewer(t, viewers, read.reader)
			live := w.liveCount(t, tx, read, viewer, words[read.project])
			for _, pick := range []struct {
				name   string
				server *server
			}{{"the warm pick", w.served}, {"the uncached pick", uncached}} {
				items, df, err := pick.server.readRelatedTermCounts(ctx, tx, read.project, words[read.project], read.exclude, read.reader.who, viewer)
				if err != nil {
					t.Fatalf("%s: %s, read %s: %v", label, pick.name, read, err)
				}
				if diffs := wordCountDiffs(wordCountTally{items: items, df: df}, live, words[read.project]); len(diffs) > 0 {
					t.Errorf("%s: %s, %s, reads %s apart from a live count of the same rows in its snapshot",
						label, pick.name, read, strings.Join(diffs, "; "))
				}
			}
		}
	})
	return queued
}

// versionThenRename gives a project document a new version and renames it, in this order: the new
// version's transaction writes its queue row and stays open, a rename of the document's name alone
// commits its queue row, a warm pick caches the document's live row, the new version commits, and
// a worker batch, whose edge filler queue rows put between the two, takes the new version's queue
// row and not the rename's. The next warm pick finds the same queue rows of the document as the
// first, so only the versions of the document's source rows tell the cached row from the one its
// snapshot holds, and it must equal the uncached pick in the same snapshot. The rename goes by the
// name alone because a slug's change takes a lock on the artifact that the new version's foreign
// key waits for.
func (w *wordCountWorld) versionThenRename(t *testing.T, project string) []relatedExclusion {
	ctx := t.Context()
	const label = "a document given a new version and renamed across a batch's edge"
	document := w.target(t, project, "document", func(item *wordCountItem) bool { return item.projectDocument() && item.reserved == nil })
	w.drain(t, label)
	w.queueFillers(t, store.SearchItemsQueueBatch-1)
	version, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the new version: %v", label, err)
	}
	defer func() { _ = version.Rollback(context.WithoutCancel(ctx)) }()
	if err := searchItemsRun(ctx, version, w.revise(document)); err != nil {
		t.Fatalf("%s: write the new version: %v", label, err)
	}
	versionRows := queueRowsOf(t, version, document.key())
	searchItemsCommit(t, w.database, label+": rename the document by its name alone", []searchItemsStatement{
		// The rename takes no lock the open version holds; this bound fails the step rather than
		// hangs it if one does.
		searchItemsSQL(`set local lock_timeout = '10s'`),
		searchItemsSQL(`update artifacts set name = $2 where id = $1`, document.id, w.uniqueWord()+".md"),
	})
	reads := w.projectReads(project)
	first := w.compareWarmWithUncached(t, label+", with the new version open", reads, document.key())
	if len(versionRows) != 1 || len(first) != 1 || first[0] <= versionRows[0] {
		t.Fatalf("%s: the queue names the document by %v in the new version's transaction and by %v once the rename committed, want one row each, the rename's after the new version's",
			label, versionRows, first)
	}
	if err := version.Commit(ctx); err != nil {
		t.Fatalf("%s: commit the new version: %v", label, err)
	}
	w.takeBatchToItsEdge(t, label)
	second := w.compareWarmWithUncached(t, label+", after a batch took the new version's queue row and not the rename's", reads, document.key())
	if !slices.Equal(second, first) {
		t.Fatalf("%s: the queue names the document by %v after the batch, want %v as the first warm pick read it", label, second, first)
	}
	return nil
}

// writeBack changes a project document in transaction B, a new version, and commits it while
// transaction A, which queued the document earlier through its artifact by a write that changes
// none of its values and is still open, then writes the document's search row back to what it was
// before B and commits; a warm pick caches the document between B's commit and A's. A worker
// batch, whose edge filler queue rows put after A's first queue row, takes that row and not B's,
// and finds the document's row of search_items unchanged, since the document is again what that
// row holds; the next warm pick must equal the uncached pick in the same snapshot.
func (w *wordCountWorld) writeBack(t *testing.T, project string) []relatedExclusion {
	ctx := t.Context()
	const label = "a document's value written back across a batch's edge"
	document := w.target(t, project, "document", func(item *wordCountItem) bool { return item.projectDocument() && item.reserved == nil })
	w.drain(t, label)
	stored := w.searchItemsVersion(t, label, document.key())
	w.queueFillers(t, store.SearchItemsQueueBatch-1)
	a, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin A: %v", label, err)
	}
	defer func() { _ = a.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := a.Exec(ctx, `update artifacts set name = name where id = $1`, document.id); err != nil {
		t.Fatalf("%s: queue the document in A: %v", label, err)
	}
	aRows := queueRowsOf(t, a, document.key())
	var number int
	var createdAt time.Time
	var search string
	if err := a.QueryRow(ctx, `select number, created_at, search::text from document_search where artifact_id = $1`, document.id).
		Scan(&number, &createdAt, &search); err != nil {
		t.Fatalf("%s: read the document's search row before B: %v", label, err)
	}
	text := document.text
	w.commit(t, label+": B gives a new version to", document, append([]searchItemsStatement{
		// B takes no lock A holds; this bound fails the step rather than hangs it if it does.
		searchItemsSQL(`set local lock_timeout = '10s'`),
	}, w.revise(document)...))
	reads := w.projectReads(project)
	w.compareWarmWithUncached(t, label+", between B's commit and A's", reads, document.key())
	if _, err := a.Exec(ctx, `update document_search set number = $2, created_at = $3, search = $4::tsvector where artifact_id = $1`,
		document.id, number, createdAt, search); err != nil {
		t.Fatalf("%s: write the document's search row back in A: %v", label, err)
	}
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("%s: commit A: %v", label, err)
	}
	document.text = text
	w.takeBatchToItsEdge(t, label)
	if left := queueRowsOf(t, w.database.Pool, document.key()); len(aRows) != 1 || len(left) != 2 || slices.Contains(left, aRows[0]) {
		t.Fatalf("%s: the queue names the document by %v after the batch, want B's row and A's second, and not A's first %v", label, left, aRows)
	}
	if after := w.searchItemsVersion(t, label, document.key()); after != stored {
		t.Fatalf("%s: the batch wrote the document's row of search_items (version %s, then %s), want it unchanged: A did not write back every value the row holds, so the step tests nothing",
			label, stored, after)
	}
	w.compareWarmWithUncached(t, label+", after a batch took A's first queue row and wrote nothing", reads, document.key())
	return nil
}

// searchItemsVersion is the version (xmin) of item's row of search_items.
func (w *wordCountWorld) searchItemsVersion(t *testing.T, label string, item searchItemKey) string {
	t.Helper()
	var version string
	if err := w.database.Pool.QueryRow(t.Context(), `select xmin::text from search_items where kind = $1 and id = $2`,
		item.kind, item.id).Scan(&version); err != nil {
		t.Fatalf("%s: read the version of %s %s's row of search_items: %v", label, item.kind, item.id, err)
	}
	return version
}

// The filling walk.

// wordCountCursor is a listed project's cursor as a batch of the walk leaves it.
type wordCountCursor struct {
	project, kind, id string
	set               bool
}

func firstWordCountCursor(cursors []wordCountCursor) (wordCountCursor, bool) {
	for _, cursor := range cursors {
		if cursor.set {
			return cursor, true
		}
	}
	return wordCountCursor{}, false
}

// walk runs the counts' walk (FillSearchWordCounts) to its end. After each of its batches has
// done its work and before that batch commits, holding the lock every writer of search_items
// takes, it hands pause the listed projects' cursors; pause may commit writes that need no lock,
// and answers work that takes the lock, which starts at once, queues behind the batch, and runs
// before the walk's next batch, since a lock's waiters take it in turn.
func (w *wordCountWorld) walk(t *testing.T, pause func([]wordCountCursor) []func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	paused := make(chan []wordCountCursor)
	resume := make(chan struct{})
	step := func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select project_key, coalesce(cursor_kind, ''), coalesce(cursor_id, ''), cursor_kind is not null
		                              from search_word_projects where listed order by project_key`)
		if err != nil {
			return err
		}
		cursors, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (wordCountCursor, error) {
			var cursor wordCountCursor
			err := row.Scan(&cursor.project, &cursor.kind, &cursor.id, &cursor.set)
			return cursor, err
		})
		if err != nil {
			return err
		}
		select {
		case paused <- cursors:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.database.FillSearchWordCounts(store.WithBeforeCommit(ctx, step))
		done <- err
	}()
	returned := false
	defer func() {
		cancel()
		if !returned {
			if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("walk search_items for the listed projects after the test stopped it: %v", err)
			}
		}
	}()
	for {
		select {
		case err := <-done:
			returned = true
			if err != nil {
				t.Fatalf("walk search_items for the listed projects: %v", err)
			}
			return
		case cursors := <-paused:
			work := pause(cursors)
			results := make(chan error, len(work))
			for _, run := range work {
				go func() { results <- run(t.Context()) }()
			}
			if len(work) > 0 {
				w.awaitLockWaiters(t, len(work))
			}
			resume <- struct{}{}
			for range work {
				if err := <-results; err != nil {
					t.Fatalf("the work between the walk's batches: %v", err)
				}
			}
		}
	}
}

// wordCountLockWaitersSQL counts the transactions of this database waiting for the lock every
// writer of search_items takes (pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)).
const wordCountLockWaitersSQL = `
	select count(*)::int
	  from pg_locks l
	 where l.locktype = 'advisory' and not l.granted and l.objsubid = 2 and l.objid = 0
	   and l.classid::bigint = (hashtext('dispatch-search-items')::bigint & 4294967295)
	   and l.database = (select oid from pg_database where datname = current_database())`

func (w *wordCountWorld) awaitLockWaiters(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d writers to queue behind the walk's batch on the search items lock", n), func() (int, bool) {
		var waiting int
		if err := w.database.Pool.QueryRow(t.Context(), wordCountLockWaitersSQL).Scan(&waiting); err != nil {
			t.Fatalf("count the writers waiting on the search items lock: %v", err)
		}
		return waiting, waiting >= n
	})
}

func (w *wordCountWorld) workerBatch(ctx context.Context) error {
	_, err := w.database.DrainSearchItemsQueue(ctx, versions.HeadForm)
	return err
}

// behindCursor answers whether key lies at or behind cursor in search_items' key order, as
// Postgres orders it.
func (w *wordCountWorld) behindCursor(t *testing.T, key searchItemKey, cursor wordCountCursor) bool {
	t.Helper()
	var behind bool
	if err := w.database.Pool.QueryRow(t.Context(), `select ($1::text, $2::text) <= ($3::text, $4::text)`,
		key.kind, key.id, cursor.kind, cursor.id).Scan(&behind); err != nil {
		t.Fatalf("place %s %s against the walk's cursor: %v", key.kind, key.id, err)
	}
	return behind
}

// wordCountKindBeside is the kind of a new item that lies behind (or ahead of) a cursor in kind,
// with the prefix its id needs where no other kind lies on that side.
func wordCountKindBeside(kind string, behind bool) (string, string) {
	at := slices.Index(wordCountKinds, kind)
	switch {
	case behind && at > 0:
		return wordCountKinds[at-1], ""
	case behind:
		return kind, "00000000"
	case at < len(wordCountKinds)-1:
		return wordCountKinds[at+1], ""
	}
	return kind, "ffffffff"
}

// writeAround edits an item of project on each side of cursor and creates one on each side,
// answering how many writes lay behind it and how many creates ahead of it.
func (w *wordCountWorld) writeAround(t *testing.T, project string, cursor wordCountCursor) (behindWrites, aheadCreates int) {
	t.Helper()
	for _, behind := range []bool{true, false} {
		candidates := slices.Clone(w.items)
		w.rng.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
		for _, item := range candidates {
			if item.project != project || !item.editable() || w.behindCursor(t, item.key(), cursor) != behind {
				continue
			}
			w.commit(t, "edit, beside the walk's cursor,", item, w.edit(item))
			if behind {
				behindWrites++
			}
			break
		}
		kind, prefix := wordCountKindBeside(cursor.kind, behind)
		id := w.uuid(prefix)
		if kind == "issue" {
			id = fmt.Sprintf("%s-%d", project, w.numbers[project]+1)
		}
		if w.behindCursor(t, searchItemKey{kind, id}, cursor) != behind {
			t.Logf("a new %s %s does not lie on the side of the walk's cursor (%s, %s) it was made for; it is not written", kind, id, cursor.kind, cursor.id)
			continue
		}
		item, statements := w.newItem(kind, project, id)
		w.commit(t, "create, beside the walk's cursor,", item, statements)
		if behind {
			behindWrites++
		} else {
			aheadCreates++
		}
	}
	return behindWrites, aheadCreates
}

// fillWithBatchesBetween lists both projects again, as the counts' migration lists every project
// of a database that holds rows, and walks them with a worker batch between some of the walk's
// batches, each after writes on both sides of the walk's cursor.
func (w *wordCountWorld) fillWithBatchesBetween(t *testing.T) {
	t.Helper()
	const label = "the walk that fills both projects with worker batches between its batches"
	for _, project := range wordCountProjects {
		if err := w.database.RecountSearchWordCounts(t.Context(), project); err != nil {
			t.Fatalf("list %s again: %v", project, err)
		}
	}
	pauses, acts, behindWrites, aheadCreates := 0, 0, 0, 0
	w.walk(t, func(cursors []wordCountCursor) []func(context.Context) error {
		pauses++
		cursor, ok := firstWordCountCursor(cursors)
		if !ok || acts == wordCountWalkActs || pauses%2 == 0 {
			return nil
		}
		project := wordCountProjects[acts%len(wordCountProjects)]
		acts++
		behind, ahead := w.writeAround(t, project, cursor)
		behindWrites += behind
		aheadCreates += ahead
		return []func(context.Context) error{w.workerBatch}
	})
	if behindWrites == 0 || aheadCreates == 0 {
		t.Fatalf("%s: over %d pauses the worker wrote %d rows behind the cursor and created %d ahead of it, want both", label, pauses, behindWrites, aheadCreates)
	}
	w.requireUnlisted(t, label)
	w.compare(t, label, w.reads("", nil))
	w.drain(t, label)
}

// wordCountPick is one pick: a read, a text and whether it drops or prices unheld words.
type wordCountPick struct {
	read wordCountRead
	text string
	drop bool
}

// fillThenPick lists both projects again, lets the worker take every write, and picks for each
// reader and excluded owner: the related-item check's pick on the pool and the gate's in a read
// of its own. Listed, each pick reads this head's statement over search_items; once the walk has
// filled both, each chooses the same terms with the same idf over the same N.
func (w *wordCountWorld) fillThenPick(t *testing.T) {
	t.Helper()
	const label = "the picks before the walk fills both projects and once it has"
	ctx := t.Context()
	for _, project := range wordCountProjects {
		if err := w.database.RecountSearchWordCounts(ctx, project); err != nil {
			t.Fatalf("list %s again: %v", project, err)
		}
		var listed bool
		if err := w.database.Pool.QueryRow(ctx, `select `+store.SearchWordCountsListedSQL, project).Scan(&listed); err != nil || !listed {
			t.Fatalf("%s listed %t after its recount (%v), want it on the not-filled list", project, listed, err)
		}
	}
	for {
		taken, err := w.database.DrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken == 0 {
			break
		}
	}
	var reads []wordCountRead
	for _, project := range wordCountProjects {
		owners := []relatedExclusion{{}}
		if issue := w.choose(project, func(item *wordCountItem) bool { return item.kind == "issue" && !item.gone }); issue != nil {
			owners = append(owners, relatedExclusion{issueKey: issue.id})
		}
		if document := w.choose(project, (*wordCountItem).projectDocument); document != nil {
			owners = append(owners, relatedExclusion{artifactID: document.id})
		}
		for _, reader := range wordCountReaders {
			for _, owner := range owners {
				reads = append(reads, wordCountRead{project: project, reader: reader, exclude: owner})
			}
		}
	}
	viewers := map[string]model.Viewer{}
	words := map[string][]string{}
	for _, read := range reads {
		if words[read.project] == nil {
			words[read.project] = w.words(t, read.project)
		}
		w.requireFallback(t, label, read, w.viewer(t, viewers, read.reader), words[read.project])
	}
	texts := []string{w.phrase(5, 9) + " " + w.uniqueWord(), w.markdown()}
	var picks []wordCountPick
	for _, read := range reads {
		for _, text := range texts {
			for _, drop := range []bool{dropUnheldTerms, priceUnheldTerms} {
				picks = append(picks, wordCountPick{read: read, text: text, drop: drop})
			}
		}
	}
	before := make([]relatedTerms, len(picks))
	for index, pick := range picks {
		before[index] = w.pick(t, viewers, pick)
	}
	if _, err := w.database.FillSearchWordCounts(ctx); err != nil {
		t.Fatalf("walk search_items for both projects: %v", err)
	}
	w.requireUnlisted(t, label)
	for index, pick := range picks {
		if after := w.pick(t, viewers, pick); wordCountPicksDiffer(after, before[index]) {
			t.Errorf("%s: %s of %q (drop %t) from the kept counts chose %+v over %d items, want %+v over %d as this head's statement chose before the walk",
				label, pick.read, pick.text, pick.drop, after.Terms, after.Items, before[index].Terms, before[index].Items)
		}
	}
}

// pick is the related-item check's pick on the pool where pick drops unheld words, and the
// near-copy gate's, in a read-only repeatable-read transaction as the gate's read opens, where it
// prices them.
func (w *wordCountWorld) pick(t *testing.T, viewers map[string]model.Viewer, pick wordCountPick) relatedTerms {
	t.Helper()
	viewer := w.viewer(t, viewers, pick.read.reader)
	if pick.drop == dropUnheldTerms {
		return w.pickOn(t, w.database.Pool, pick.read, viewer, pick.text, pick.drop)
	}
	return w.inSnapshot(t, func(tx pgx.Tx) relatedTerms { return w.pickOn(t, tx, pick.read, viewer, pick.text, pick.drop) })
}

// pickOn picks text, its whole text its title, for read on q: a pool, on which the pick opens a
// read of its own, or the transaction of a gate's read.
func (w *wordCountWorld) pickOn(t *testing.T, q queryer, read wordCountRead, viewer model.Viewer, text string, drop bool) relatedTerms {
	t.Helper()
	picked, err := w.served.pickRelatedTerms(t.Context(), q, read.project, text, text, read.exclude, read.reader.who, viewer, drop)
	if err != nil {
		t.Fatalf("%s of %q (drop %t): %v", read, text, drop, err)
	}
	return picked
}

// requireFallback holds a listed project's pick to this head's statement over search_items as it
// stands (relatedTermCountsSQL), read in the same snapshot.
func (w *wordCountWorld) requireFallback(t *testing.T, label string, read wordCountRead, viewer model.Viewer, words []string) {
	t.Helper()
	ctx := t.Context()
	got, statement := w.inSnapshotTallies(t, func(tx pgx.Tx) (wordCountTally, wordCountTally) {
		items, df, err := w.served.readRelatedTermCounts(ctx, tx, read.project, words, read.exclude, read.reader.who, viewer)
		if err != nil {
			t.Fatalf("%s: read %s: %v", label, read, err)
		}
		rows, err := tx.Query(ctx, relatedTermCountsSQL, words, read.project, read.exclude.issueKey, read.exclude.artifact(),
			refs.VisibilityArg(read.reader.who), access.VisibilityArgument(viewer))
		if err != nil {
			t.Fatalf("%s: run this head's statement for %s: %v", label, read, err)
		}
		live := wordCountTally{df: map[string]int{}}
		if err := addRelatedTermCounts(rows, &live.items, live.df); err != nil {
			t.Fatalf("%s: run this head's statement for %s: %v", label, read, err)
		}
		return wordCountTally{items: items, df: df}, live
	})
	if diffs := wordCountDiffs(got, statement, words); len(diffs) > 0 {
		t.Errorf("%s: %s, on the not-filled list, reads %s apart from this head's statement over search_items", label, read, strings.Join(diffs, "; "))
	}
}

// The comparisons.

// reads is, for each project and each reader, the read with nothing excluded and with an issue or
// a project document of it excluded, and for project with each of extra excluded too.
func (w *wordCountWorld) reads(project string, extra []relatedExclusion) []wordCountRead {
	var reads []wordCountRead
	for _, each := range wordCountProjects {
		owners := []relatedExclusion{{}}
		if w.rng.IntN(2) == 0 {
			if issue := w.choose(each, func(item *wordCountItem) bool { return item.kind == "issue" && !item.gone }); issue != nil {
				owners = append(owners, relatedExclusion{issueKey: issue.id})
			}
		} else if document := w.choose(each, (*wordCountItem).projectDocument); document != nil {
			owners = append(owners, relatedExclusion{artifactID: document.id})
		}
		if each == project {
			owners = append(owners, extra...)
		}
		for _, reader := range wordCountReaders {
			for _, owner := range owners {
				reads = append(reads, wordCountRead{project: each, reader: reader, exclude: owner})
			}
		}
	}
	return reads
}

// viewer is the projects reader may read now, kept in viewers where it is not nil.
func (w *wordCountWorld) viewer(t *testing.T, viewers map[string]model.Viewer, reader wordCountReader) model.Viewer {
	t.Helper()
	if reader.login == "" {
		return everyProjectViewer
	}
	if viewer, ok := viewers[reader.login]; ok {
		return viewer
	}
	viewer, err := access.Resolve(t.Context(), w.database.Pool, model.BrowserActor(reader.login))
	if err != nil {
		t.Fatalf("resolve %s's projects: %v", reader.login, err)
	}
	if viewers != nil {
		viewers[reader.login] = viewer
	}
	return viewer
}

// words is every word a pick of project could count: each word its kept counts hold, each word
// its rows of search_items hold, each word of a queued item's live row, and a word no row holds.
func (w *wordCountWorld) words(t *testing.T, project string) []string {
	t.Helper()
	ctx := t.Context()
	rows, err := w.database.Pool.Query(ctx, `
		select c.word from search_word_counts c where c.project_key = $1
		union
		select u.word from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as u (word) where s.project_key = $1`,
		project)
	if err != nil {
		t.Fatalf("read the words %s's rows hold: %v", project, err)
	}
	words, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the words %s's rows hold: %v", project, err)
	}
	live, err := store.SearchItemLiveRows(ctx, w.database.Pool, w.queued(t, w.database.Pool))
	if err != nil {
		t.Fatalf("read the queued items' live rows: %v", err)
	}
	for _, row := range live {
		words = append(words, row.Words...)
	}
	words = append(words, wordCountNoWord)
	slices.Sort(words)
	return slices.Compact(words)
}

// queued is each item a committed row of search_items_queue names, once, read on q.
func (w *wordCountWorld) queued(t *testing.T, q store.Queryer) []store.SearchItemKey {
	t.Helper()
	rows, err := q.Query(t.Context(), `select distinct kind, item_id from search_items_queue`)
	if err != nil {
		t.Fatalf("read the search items queue: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[store.SearchItemKey])
	if err != nil {
		t.Fatalf("read the search items queue: %v", err)
	}
	return keys
}

// wordCountSourceItemsSQL is every item of the five source tables with its project, its issue
// and the node its row names, read live; the read's filter decides which of them a pick may count.
const wordCountSourceItemsSQL = `
	select 'issue' as kind, i.key as id, i.project_key as project_key, i.key as issue_key, 'issue' as node_kind, i.key as node_id
	  from issues i
	union all
	select 'document', a.id::text, a.project_key, a.issue_key, 'artifact', a.ref_key
	  from artifacts a
	union all
	select 'comment', c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, 'comment', c.id::text
	  from comments c
	  left join issues i on i.key = c.issue_key
	  left join artifacts a on a.id = c.artifact_id
	union all
	select 'ask', k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, 'ask', k.id::text
	  from asks k
	  left join issues i on i.key = k.issue_key
	  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	union all
	select 'message', m.id::text, i.project_key, m.issue_key, 'message', m.id::text
	  from messages m
	  join issues i on i.key = m.issue_key`

// wordCountLiveSQL counts, without a cap, the rows of the project $2 that hold a word and that the
// read's filter admits for the reader (relatedTermRowReadable: $5 the credential, $6 the
// projects), over the five source tables read live: on the row whose word is null the item count,
// and on each other row a word of $1 with the count of those rows that hold it, less the excluded
// owner's ($3 the issue, $4 the document: relatedTermRowOwn). A row's words are search_items' for
// an item no committed queue row names, and for a queued item its live row's words ($7 to $10: the
// kind and id of each live row, and each of its words beside its place from 1), which the worker's
// own source and word function make (store.SearchItemLiveRows).
var wordCountLiveSQL = `
with queued as materialized (
  select distinct q.kind, q.item_id as id from search_items_queue q
),
live (kind, id, words) as materialized (
  select l.kind, l.id, array(select h.word from unnest($9::bigint[], $10::text[]) as h (at, word) where h.at = l.at)
    from unnest($7::text[], $8::text[]) with ordinality as l (kind, id, at)
),
items as materialized (
  select e.kind, e.id, e.issue_key, e.node_kind, e.node_id,
         case when exists (select from queued q where q.kind = e.kind and q.id = e.id)
              then coalesce((select l.words from live l where l.kind = e.kind and l.id = e.id), '{}')
              else coalesce((select tsvector_to_array(r.search) from search_items r where r.kind = e.kind and r.id = e.id), '{}')
         end as words
    from (` + wordCountSourceItemsSQL + `) as e
   where e.project_key = $2
),
admitted as materialized (
  select s.words, ` + relatedTermRowOwn + ` as own
    from items s
   where cardinality(s.words) > 0
     and ` + relatedTermRowReadable + `
)
select null::text, count(*)::int from admitted
union all
select u.word, count(*)::int
  from admitted a cross join lateral unnest(a.words) as u (word)
 where not a.own and u.word = any($1::text[])
 group by u.word`

// liveCount runs wordCountLiveSQL for read on tx, in its snapshot.
func (w *wordCountWorld) liveCount(t *testing.T, tx pgx.Tx, read wordCountRead, viewer model.Viewer, words []string) wordCountTally {
	t.Helper()
	ctx := t.Context()
	live, err := store.SearchItemLiveRows(ctx, tx, w.queued(t, tx))
	if err != nil {
		t.Fatalf("read the queued items' live rows: %v", err)
	}
	kinds, ids, at, held := []string{}, []string{}, []int64{}, []string{}
	for index, row := range live {
		kinds, ids = append(kinds, row.Kind), append(ids, row.ID)
		for _, word := range row.Words {
			at, held = append(at, int64(index+1)), append(held, word)
		}
	}
	rows, err := tx.Query(ctx, wordCountLiveSQL, words, read.project, read.exclude.issueKey, read.exclude.artifact(),
		refs.VisibilityArg(read.reader.who), access.VisibilityArgument(viewer), kinds, ids, at, held)
	if err != nil {
		t.Fatalf("count %s live: %v", read, err)
	}
	tally := wordCountTally{df: map[string]int{}}
	if err := addRelatedTermCounts(rows, &tally.items, tally.df); err != nil {
		t.Fatalf("count %s live: %v", read, err)
	}
	return tally
}

// inSnapshot runs read in a read-only repeatable-read transaction, as a pick reads its counts
// (relatedTermReadOptions), so everything read in it is of one moment.
func (w *wordCountWorld) inSnapshot(t *testing.T, read func(pgx.Tx) relatedTerms) relatedTerms {
	t.Helper()
	var answer relatedTerms
	w.withSnapshot(t, func(tx pgx.Tx) { answer = read(tx) })
	return answer
}

func (w *wordCountWorld) inSnapshotTallies(t *testing.T, read func(pgx.Tx) (wordCountTally, wordCountTally)) (wordCountTally, wordCountTally) {
	t.Helper()
	var first, second wordCountTally
	w.withSnapshot(t, func(tx pgx.Tx) { first, second = read(tx) })
	return first, second
}

func (w *wordCountWorld) withSnapshot(t *testing.T, read func(pgx.Tx)) {
	t.Helper()
	ctx := t.Context()
	tx, err := w.database.Pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		t.Fatalf("begin a read of one snapshot: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read(tx)
}

// wordCountWay is one way a pick runs: on a server whose cache of the queued items' live rows is in
// the state the way names.
type wordCountWay struct {
	name   string
	server *server
}

// pickWays are the three ways compare runs each pick: on the walk's server, whose cache the picks
// of every step before it keep warm; on a server whose cache holds nothing yet; and on the limited
// server, whose cache evicts past about wordCountLimitedEntries entries.
func (w *wordCountWorld) pickWays() []wordCountWay {
	cold := directServer(w.deps)
	cold.queuedLiveRows = newQueuedLiveRowCache(queuedLiveRowCacheBytes)
	return []wordCountWay{
		{"with its cache warm", w.served},
		{"with its cache cold", cold},
		{"with its cache limited", w.limited},
	}
}

// compare holds the counts each of reads reads, each of the three ways (pickWays), to a live
// count of the same rows in the same snapshot, and a reader who may not read the project to
// reading none.
func (w *wordCountWorld) compare(t *testing.T, label string, reads []wordCountRead) {
	t.Helper()
	ctx := t.Context()
	viewers := map[string]model.Viewer{}
	words := map[string][]string{}
	for _, read := range reads {
		if words[read.project] == nil {
			words[read.project] = w.words(t, read.project)
		}
		viewer := w.viewer(t, viewers, read.reader)
		ways := w.pickWays()
		got := make([]wordCountTally, len(ways))
		var want wordCountTally
		w.withSnapshot(t, func(tx pgx.Tx) {
			want = w.liveCount(t, tx, read, viewer, words[read.project])
			for index, way := range ways {
				items, df, err := way.server.readRelatedTermCounts(ctx, tx, read.project, words[read.project], read.exclude, read.reader.who, viewer)
				if err != nil {
					t.Fatalf("%s: read %s %s: %v", label, read, way.name, err)
				}
				got[index] = wordCountTally{items: items, df: df}
			}
		})
		for index, way := range ways {
			if diffs := wordCountDiffs(got[index], want, words[read.project]); len(diffs) > 0 {
				t.Errorf("%s: %s %s reads %s apart from a live count of the same rows", label, read, way.name, strings.Join(diffs, "; "))
			}
			if !viewerReads(viewer, read.project) &&
				(got[index].items != 0 || slices.ContainsFunc(words[read.project], func(word string) bool { return got[index].df[word] != 0 })) {
				t.Errorf("%s: %s %s reads %d items and %v, want none: the reader may not read the project",
					label, read, way.name, got[index].items, got[index].df)
			}
		}
	}
}

// batch runs one batch of the head's worker and, where it took a queue row, holds every pick's
// counts to the ones it read just before the batch.
func (w *wordCountWorld) batch(t *testing.T, label string) {
	t.Helper()
	ctx := t.Context()
	if len(w.queued(t, w.database.Pool)) == 0 {
		return
	}
	reads := w.reads("", nil)
	viewers := map[string]model.Viewer{}
	words := map[string][]string{}
	for _, read := range reads {
		if words[read.project] == nil {
			words[read.project] = w.words(t, read.project)
		}
		w.viewer(t, viewers, read.reader)
	}
	tallies := func() []wordCountTally {
		read := make([]wordCountTally, len(reads))
		for index, each := range reads {
			items, df, err := w.served.readRelatedTermCounts(ctx, w.database.Pool, each.project, words[each.project], each.exclude,
				each.reader.who, w.viewer(t, viewers, each.reader))
			if err != nil {
				t.Fatalf("%s: read %s: %v", label, each, err)
			}
			read[index] = wordCountTally{items: items, df: df}
		}
		return read
	}
	before := tallies()
	taken, err := w.database.DrainSearchItemsQueue(ctx, versions.HeadForm)
	if err != nil {
		t.Fatalf("%s: run a batch of the worker: %v", label, err)
	}
	if taken == 0 {
		return
	}
	after := tallies()
	for index, read := range reads {
		if diffs := wordCountDiffs(after[index], before[index], words[read.project]); len(diffs) > 0 {
			t.Errorf("%s: a batch of the worker that took %d queue rows moved %s: %s", label, taken, read, strings.Join(diffs, "; "))
		}
	}
}

// drain runs batches of the head's worker, each held as batch holds it, until the queue is empty.
func (w *wordCountWorld) drain(t *testing.T, label string) {
	t.Helper()
	for len(w.queued(t, w.database.Pool)) > 0 {
		w.batch(t, label)
	}
}

// requireUnlisted holds both projects off the not-filled list and never listed again by a
// statement that would have taken a count below zero, after which a pick counts live.
func (w *wordCountWorld) requireUnlisted(t *testing.T, label string) {
	t.Helper()
	rows, err := w.database.Pool.Query(t.Context(), `
		select project_key, listed, relists, coalesce(relisted_word, '')
		  from search_word_projects where project_key = any($1::text[]) order by project_key`, wordCountProjects[:])
	if err != nil {
		t.Fatalf("%s: read the projects' places on the not-filled list: %v", label, err)
	}
	type place struct {
		project, relistedWord string
		listed                bool
		relists               int
	}
	places, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (place, error) {
		var each place
		err := row.Scan(&each.project, &each.listed, &each.relists, &each.relistedWord)
		return each, err
	})
	if err != nil {
		t.Fatalf("%s: read the projects' places on the not-filled list: %v", label, err)
	}
	for _, place := range places {
		if place.listed || place.relists != 0 {
			t.Errorf("%s: %s is listed %t after %d relists (the last at %q), want it off the not-filled list and never relisted",
				label, place.project, place.listed, place.relists, place.relistedWord)
		}
	}
}

// wordCountDiffs names each way got differs from want over words: the item count and each word's.
func wordCountDiffs(got, want wordCountTally, words []string) []string {
	var diffs []string
	if got.items != want.items {
		diffs = append(diffs, fmt.Sprintf("%d items, want %d", got.items, want.items))
	}
	for _, word := range words {
		if got.df[word] != want.df[word] {
			diffs = append(diffs, fmt.Sprintf("%q in %d, want %d", word, got.df[word], want.df[word]))
		}
	}
	return diffs
}

// expectedPick is what pickRelatedTerms chooses from text, its whole text its title, with the
// counts a live count of the same rows gives (liveCount), on tx.
func (w *wordCountWorld) expectedPick(t *testing.T, tx pgx.Tx, read wordCountRead, viewer model.Viewer, text string, drop bool) relatedTerms {
	t.Helper()
	rows, err := tx.Query(t.Context(), relatedTermsSQL, text, text)
	if err != nil {
		t.Fatalf("read the lexemes of %q: %v", text, err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relatedCandidate, error) {
		var candidate relatedCandidate
		err := row.Scan(&candidate.Lexeme, &candidate.tf, &candidate.quoted, &candidate.Surface)
		return candidate, err
	})
	if err != nil {
		t.Fatalf("read the lexemes of %q: %v", text, err)
	}
	if len(candidates) == 0 {
		return relatedTerms{NoLexemes: true}
	}
	candidates = slices.DeleteFunc(candidates, func(candidate relatedCandidate) bool { return relatedNoise(candidate.Lexeme) })
	if len(candidates) == 0 {
		return chooseRelatedTerms(candidates, 0, drop)
	}
	lexemes := make([]string, len(candidates))
	for index, candidate := range candidates {
		lexemes[index] = candidate.Lexeme
	}
	tally := w.liveCount(t, tx, read, viewer, lexemes)
	for index := range candidates {
		candidates[index].DF = tally.df[candidates[index].Lexeme]
	}
	return chooseRelatedTerms(candidates, tally.items, drop)
}

func wordCountPicksDiffer(got, want relatedTerms) bool {
	return got.Items != want.Items || got.NoLexemes != want.NoLexemes || got.TextLexemes != want.TextLexemes ||
		got.TSQuery != want.TSQuery || !slices.Equal(got.Terms, want.Terms)
}

// The picks beside writes.

// wordCountBesideWrites is how many writes pickBesideWrites makes, and wordCountPickers how many
// picks it runs at once.
const (
	wordCountBesideWrites = 30
	wordCountPickers      = 3
)

// wordCountBesideWriteSteps are the writes pickBesideWrites makes while its picks run: the walk's
// drawn steps, a rename and a rewrite of a document, and, as often as all the others, an edit of
// an item the queue already names, which the picks since that item's last write have read and the
// worker has not taken.
var wordCountBesideWriteSteps = func() []wordCountStep {
	steps := append(slices.Clone(wordCountExtraStepKinds),
		wordCountStep{"rename a document", (*wordCountWorld).renameDocument},
		wordCountStep{"rewrite a document", (*wordCountWorld).rewriteDocument},
	)
	for range len(steps) {
		steps = append(steps, wordCountStep{"edit a queued item again", (*wordCountWorld).editQueuedItem})
	}
	return steps
}()

// editQueuedItem edits an item of project that a committed queue row names, or any item of project
// where none is.
func (w *wordCountWorld) editQueuedItem(t *testing.T, project string) []relatedExclusion {
	queued := w.queued(t, w.database.Pool)
	item := w.choose(project, func(item *wordCountItem) bool {
		return item.editable() && slices.Contains(queued, store.SearchItemKey{Kind: item.kind, ID: item.id})
	})
	if item == nil {
		return w.editItem(t, project)
	}
	w.commit(t, "edit again", item, w.edit(item))
	return nil
}

// pickBesideWrites holds the cache to several picks at once while writes and worker batches run
// beside them, from other connections. wordCountPickers pickers each pick, over and over, a random
// read of either project over every word its project holds at the start, on the walk's server,
// whose one cache they share, and, in the same snapshot, on a server with no cache. Meanwhile it
// makes wordCountBesideWrites random writes to both projects, each followed by a batch of the
// worker at times, and waits after each for every picker to have picked twice more. Every cached
// pick must count as the uncached pick in its snapshot, and the cache must have answered some keys
// from its entries and rebuilt others meanwhile.
func (w *wordCountWorld) pickBesideWrites(t *testing.T) {
	t.Helper()
	reads := w.reads("", nil)
	viewers := map[string]model.Viewer{}
	lexemes := map[string][]string{}
	for _, read := range reads {
		w.viewer(t, viewers, read.reader)
		if lexemes[read.project] == nil {
			lexemes[read.project] = w.words(t, read.project)
		}
	}
	uncached := directServer(w.deps)
	before := w.served.queuedLiveRows.size()
	ctx, stop := context.WithCancel(t.Context())
	picks := make([]atomic.Int64, wordCountPickers)
	var pickers sync.WaitGroup
	defer func() {
		stop()
		pickers.Wait()
	}()
	for picker := range wordCountPickers {
		pickers.Add(1)
		go func() {
			defer pickers.Done()
			rng := rand.New(rand.NewPCG(uint64(picker), wordCountSeedLow))
			for ctx.Err() == nil {
				read := reads[rng.IntN(len(reads))]
				viewer := everyProjectViewer
				if read.reader.login != "" {
					viewer = viewers[read.reader.login]
				}
				diffs, err := w.pickBesideUncached(ctx, uncached, read, viewer, lexemes[read.project])
				switch {
				case ctx.Err() != nil:
					return
				case err != nil:
					t.Errorf("picker %d: %s: %v", picker, read, err)
					return
				case len(diffs) > 0:
					t.Errorf("picker %d: %s reads %s apart from the uncached pick in its snapshot", picker, read, strings.Join(diffs, "; "))
				}
				picks[picker].Add(1)
			}
		}()
	}
	for write := range wordCountBesideWrites {
		step := wordCountBesideWriteSteps[w.rng.IntN(len(wordCountBesideWriteSteps))]
		project := wordCountProjects[w.rng.IntN(len(wordCountProjects))]
		step.run(w, t, project)
		if w.rng.IntN(2) == 0 {
			if _, err := w.database.DrainSearchItemsQueue(t.Context(), versions.HeadForm); err != nil {
				t.Fatalf("write %d (%s, in %s): run a batch of the worker: %v", write+1, step.name, project, err)
			}
		}
		// A pick that began before the write can end after it, so each picker picks twice.
		for picker := range picks {
			after := picks[picker].Load() + 2
			testwait.Until(t, fmt.Sprintf("picker %d to pick again after write %d (%s, in %s)", picker, write+1, step.name, project),
				func() (int64, bool) { return picks[picker].Load(), picks[picker].Load() >= after || t.Failed() })
		}
	}
	stop()
	pickers.Wait()
	if size := w.served.queuedLiveRows.size(); size.hits == before.hits || size.misses == before.misses {
		t.Errorf("the picks beside the writes read %d keys from the cache's entries and rebuilt %d, want some of each: the picks read no warm cache, or no write between them",
			size.hits-before.hits, size.misses-before.misses)
	}
}

// pickBesideUncached picks lexemes for read on the walk's server, and on uncached, a server with no
// cache, in one snapshot of its own, and answers how the cached pick's counts differ from the
// uncached pick's.
func (w *wordCountWorld) pickBesideUncached(
	ctx context.Context, uncached *server, read wordCountRead, viewer model.Viewer, lexemes []string,
) ([]string, error) {
	tx, err := w.database.Pool.BeginTx(ctx, relatedTermReadOptions)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	items, df, err := w.served.readRelatedTermCounts(ctx, tx, read.project, lexemes, read.exclude, read.reader.who, viewer)
	if err != nil {
		return nil, fmt.Errorf("the cached pick: %w", err)
	}
	uncachedItems, uncachedDF, err := uncached.readRelatedTermCounts(ctx, tx, read.project, lexemes, read.exclude, read.reader.who, viewer)
	if err != nil {
		return nil, fmt.Errorf("the uncached pick: %w", err)
	}
	return pickSetTallyDiffs(wordCountTally{items: items, df: df}, wordCountTally{items: uncachedItems, df: uncachedDF}), nil
}

// requireEvictionsLogged holds the limited server's cache to having evicted entries past its limit
// and logged them, and logs how many it evicted and how many of those its lines name.
func (w *wordCountWorld) requireEvictionsLogged(t *testing.T) {
	t.Helper()
	size := w.limited.queuedLiveRows.size()
	lines, logged := 0, int64(0)
	for _, record := range w.evictions.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "evicted" {
				lines++
				logged += attr.Value.Int64()
			}
			return true
		})
	}
	t.Logf("the limited runs' cache of %d bytes evicted %d entries, read %d keys from its entries and rebuilt %d; its %d eviction lines name %d of the evictions, since it logs at most once a %v",
		w.limited.queuedLiveRows.limit, size.evictions, size.hits, size.misses, lines, logged, queuedLiveRowCacheLogEvery)
	if size.evictions == 0 || lines == 0 {
		t.Errorf("the limited runs' cache evicted %d entries and logged %d lines of them, want at least one eviction logged", size.evictions, lines)
	}
}
