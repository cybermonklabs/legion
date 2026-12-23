package refs_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// blockTextsLoseHistory is TestEachBlockTextReadAnswersAsBeforeTheRule's negative control: after
// the contract migrations it deletes from the subject the spans row of one past version of one
// block whose text is its own, holds no other row and is not the block's next text, and leaves
// the oracle as it is, so the subject's pinned read answers another text there and the test must
// fail, naming the block and the version.
var blockTextsLoseHistory = flag.Bool("block-texts-lose-history", false,
	"delete from the subject, after the contract migrations, the spans row of one past version of one block, which TestEachBlockTextReadAnswersAsBeforeTheRule must then fail naming")

// historyReader is who the reads of the inventory that answer for a person read for: the author
// of every version the fixture writes.
var historyReader = model.Actor{Kind: "user", ID: "alice"}

// historyOrigins are the origins the inventory reads first lines under, the test servers'.
var historyOrigins = text.NewOrigins("https://dispatch.example")

// historyViewer is what the prefix reads read for historyReader: a person who reads every project,
// since which project a block's document is in is no part of what this test compares.
var historyViewer = refs.Viewer{Human: true, Projects: model.Viewer{All: true}, Origins: historyOrigins}

// historyCopyTicks is the most ticks the subject's copy runs before the test fails.
const historyCopyTicks = 100

// The block-text history's readers in refs answer after the block-text rule as main's statements
// answer the same history before it. Two databases are built by the
// same steps, each its own storetest.Open database, neither cloned from the other: the block-text
// fixture (blocktexttest.History) and two hand-made documents, the prefixed one, whose block ids
// are short ids, and the respelled one, whose first version another renderer spelled; the history
// in main's shape (refstest.AsMainLeavesThem); a later version this build writes; and the part_of
// of every block in the store, where the block index places it (placeBlocks). The oracle stops
// there and is read only through main's statements, frozen at e4cb76f8
// (refstest.MainE4cb76f8*), and at 410f5341 for RecordedBlockTextAt, which main added later
// (refstest.Main410f5341RecordedBlockTextAt), over document_block_texts. The subject runs the copy to its end, the
// copy arm alone (docs.Service.CopyBlockTextsToTheEndForTest), and takes the contract migrations,
// C1 and C2 (refstest.ApplyContract), so the spans alone serve its reads, through this build's
// readers. Every row reads every block of every document at every version, and the version past
// the last, and compares each whole answer, every field, with the oracle's:
//
//   - BlockTextAt: Exists, Indexed, Earliest, Text and RemovedVersion;
//   - CurrentBlockText;
//   - RecordedBlockTextAt, the text recorded at exactly each version;
//   - Node, for a block a current version holds, and RemovedBlockNode, for one none holds: the
//     maker its first version gives (blockFirstVersion), and RemovedBlockNode's every field;
//   - RecordedBlockTexts, the read by which KeepRespelled keeps a candidate, for every key the
//     history holds, byte for byte, and KeepRespelled itself over a version of the respelled
//     document, planned and rolled back: which candidates it keeps at their stored version;
//   - ResolvePrefix and ResolvePrefixes pinned at each version of the prefixed document, whose
//     second version deletes a block that its fourth restores;
//   - BlockTexts, OutermostContainers, and OutermostContainerAt at each version.
//
// The phases are: after the contract migrations on the subject; a restore of the subject
// (storetest.Restore, pg_dump into pg_restore); and a later edit of a fixture document written to
// both, which the subject writes to the spans alone, after C2.
//
// KeepRespelled's kept candidates are compared with this build's KeepRespelled on the oracle,
// since main's is Go and not a statement: the statement it reads the block history by is
// RecordedBlockTexts' row, held to main's.
//
// Negative control: -block-texts-lose-history deletes one past text from the subject after C2,
// and the BlockTextAt row fails in the first phase, naming the block and the version.
func TestEachBlockTextReadAnswersAsBeforeTheRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	oracle, subject := storetest.Open(t), storetest.Open(t)
	oracleFixture, subjectFixture := buildHistory(t, oracle), buildHistory(t, subject)

	service := docs.New(docs.Deps{Store: subject, Origins: historyOrigins})
	defer func() {
		if err := service.Shutdown(ctx); err != nil {
			t.Errorf("shut the subject's document service down: %v", err)
		}
	}()
	if err := service.CopyBlockTextsToTheEndForTest(ctx, historyCopyTicks); err != nil {
		t.Fatalf("copy the subject's block texts: %v", err)
	}
	refstest.ApplyContract(t, subject.Pool)
	if *blockTextsLoseHistory {
		loseAPastText(t, subject)
	}

	rows := blockHistoryRows()
	for _, phase := range []struct {
		name     string
		database func() *store.Store
	}{
		{"after the contract migrations", func() *store.Store { return subject }},
		{"from a restore of the subject", func() *store.Store { return storetest.Restore(t, subject) }},
		{"after a later edit, written to the spans alone", func() *store.Store {
			writeLaterEdit(t, oracle, oracleFixture)
			writeLaterEdit(t, subject, subjectFixture)
			return subject
		}},
	} {
		database := phase.database()
		cases := rowCases()
		differ := map[string]int{}
		// Each document is read and compared on its own, and its answers dropped before the next,
		// so what the test holds does not grow with the fixture.
		for _, d := range readDocuments(t, oracle) {
			for _, row := range rows {
				want, err := row.oracle(ctx, oracle, []readDocument{d})
				if err != nil {
					t.Fatalf("%s: %s of %s through main's statement on the oracle: %v", phase.name, row.name, d.slug, err)
				}
				cases.see(row.name, want)
				got, err := row.subject(ctx, database, []readDocument{d})
				if err != nil {
					t.Fatalf("%s: %s of %s on the subject: %v", phase.name, row.name, d.slug, err)
				}
				differ[row.name] += requireSameAnswers(t, phase.name, row.name, got, want, differ[row.name])
			}
		}
		for _, row := range rows {
			if differ[row.name] > shownDifferences {
				t.Errorf("%s: %s answers otherwise than main at %d keys in all", phase.name, row.name, differ[row.name])
			}
		}
		cases.require(t, phase.name)
	}
}

// historyRow is one row of the inventory: a reader, read on the subject through this build's
// reader, and on the oracle through main's statement of it, each answering, by a key naming the
// document, the block and the version where it reads one, the whole answer written out.
type historyRow struct {
	name            string
	subject, oracle func(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error)
}

// rowCase is a case a row is there for, which main's answers on the oracle must read at least
// once, since two equal answers that never reach it would hold nothing of it.
type rowCase struct {
	row, what string
	reads     func(key, answer string) bool
	read      bool
}

// rowCaseList is every row's cases, as the answers read so far have met them.
type rowCaseList []*rowCase

// rowCases are the cases of the inventory's rows.
func rowCases() rowCaseList {
	holds := func(part string) func(string, string) bool {
		return func(_, answer string) bool { return strings.Contains(answer, part) }
	}
	at := func(key, prefix string) func(string, string) bool {
		return func(read, answer string) bool { return read == key && strings.HasPrefix(answer, prefix) }
	}
	respelled := func(block string) string { return respelledSlug + " " + block + "@v3" }
	pinned := func(prefix string, version int) string {
		return prefixedSlug + " " + prefix + "@v" + strconv.Itoa(version)
	}
	return rowCaseList{
		{row: "BlockTextAt", what: "a version no block-aware build indexed", reads: holds("exists=true indexed=false")},
		{row: "BlockTextAt", what: "a version the document does not have", reads: holds("exists=false")},
		{row: "BlockTextAt", what: "a block a version recorded deleted", reads: func(_, answer string) bool { return !strings.HasSuffix(answer, " removed=0") }},
		{row: "CurrentBlockText", what: "a block whose latest row records it deleted", reads: func(_, answer string) bool { return answer == `""` }},
		{row: "RecordedBlockTextAt", what: "a version that recorded no text of the block", reads: func(_, answer string) bool { return answer == `""` }},
		{row: "RecordedBlockTextAt", what: "a version that recorded a text of the block", reads: func(_, answer string) bool { return answer != `""` }},
		{row: "Node and RemovedBlockNode", what: "a removed block", reads: holds("removed {")},
		{row: "Node and RemovedBlockNode", what: "a block made at a known version", reads: holds(`made by [{"kind":"user"`)},
		{row: "Node and RemovedBlockNode", what: "a block first seen after an unindexed version", reads: holds("made by [] at no time")},
		{row: "RecordedBlockTexts", what: "a key that records a deletion", reads: holds("no text recorded")},
		{row: "KeepRespelled", what: "r1 kept at its stored version", reads: at(respelled("r1"), `changed at version 1, recorded "(none recorded)"`)},
		{row: "KeepRespelled", what: "r2 recorded at the version", reads: at(respelled("r2"), `changed at version 3, recorded "Second paragraph three."`)},
		{row: "ResolvePrefix", what: "a prefix two blocks share", reads: at(pinned("cafe0001", 1), "ambiguous: ")},
		{row: "ResolvePrefix", what: "that prefix once one of them is deleted", reads: at(pinned("cafe0001", 2), "names ")},
		{row: "ResolvePrefix", what: "a block whose latest row at the pin is a deletion", reads: at(pinned(prefixedB, 2), "no match")},
		{row: "ResolvePrefix", what: "that block once restored", reads: at(pinned(prefixedB, 4), "names ")},
		{row: "ResolvePrefix", what: "a whole id that is another's prefix", reads: at(pinned(prefixedC, 1), `names {"kind":"block","id":"cafe0002",`)},
		{row: "ResolvePrefixes", what: "a prefix two blocks share", reads: at(pinned("cafe0001", 1), "ambiguous")},
		{row: "ResolvePrefixes", what: "a block whose latest row at the pin is a deletion", reads: at(pinned(prefixedB, 2), "no match")},
		{row: "ResolvePrefixes", what: "that block once restored", reads: at(pinned(prefixedB, 4), "names ")},
		{row: "BlockTexts", what: "a block with a current text", reads: holds(", block ")},
		{row: "OutermostContainers", what: "a block another holds", reads: holds("in a container reading")},
		{row: "OutermostContainerAt", what: "a block another held at the version", reads: holds("stated=true in a container reading")},
	}
}

// see marks each case of row that one of answers, main's on the oracle, reads.
func (cases rowCaseList) see(row string, answers map[string]string) {
	for _, c := range cases {
		if c.row != row || c.read {
			continue
		}
		for key, answer := range answers {
			if c.reads(key, answer) {
				c.read = true
				break
			}
		}
	}
}

// require fails t for each case main's answers on the oracle never read in phase.
func (cases rowCaseList) require(t *testing.T, phase string) {
	t.Helper()
	for _, c := range cases {
		if !c.read {
			t.Errorf("%s: main's %s on the oracle reads no %s, so the row holds nothing of it", phase, c.row, c.what)
		}
	}
}

// shownDifferences is how many keys of one row a phase's failure names, before it counts the rest.
const shownDifferences = 10

// requireSameAnswers fails t for each key got and want answer otherwise, naming phase, the row
// and the key, while shown, the keys of the row the phase has named so far, is under
// shownDifferences, and answers how many keys differ.
func requireSameAnswers(t *testing.T, phase, row string, got, want map[string]string, shown int) int {
	t.Helper()
	keys := slices.Sorted(maps.Keys(want))
	for key := range got {
		if _, wanted := want[key]; !wanted {
			keys = append(keys, key)
		}
	}
	differ := 0
	for _, key := range keys {
		answer, answered := got[key]
		expected, expectedHeld := want[key]
		if answered && expectedHeld && answer == expected {
			continue
		}
		if differ++; shown+differ > shownDifferences {
			continue
		}
		if !answered {
			answer = "nothing"
		}
		if !expectedHeld {
			expected = "nothing"
		}
		t.Errorf("%s: %s of %s: this build answers %s on the subject, where main's statement answers %s on the oracle", phase, row, key, answer, expected)
	}
	return differ
}

// shownTextBytes is the longest text an answer writes out whole: a longer one is written as its
// head, its length and its digest, so an answer stays small however long the text it reads.
const shownTextBytes = 160

// shownText writes out text, quoted, or "no text" for none; a text longer than shownTextBytes as
// its first characters, its bytes and the head of its sha256.
func shownText(text *string) string {
	if text == nil {
		return "no text"
	}
	if len(*text) <= shownTextBytes {
		return strconv.Quote(*text)
	}
	sum := sha256.Sum256([]byte(*text))
	return fmt.Sprintf("%s… (%d bytes, sha256 %s)", strconv.Quote((*text)[:shownTextBytes/2]), len(*text), hex.EncodeToString(sum[:8]))
}

// readDocument is one document of the inventory as the oracle holds it: its id, slug and ref_key,
// its highest version, every block its history records, the blocks its current version holds,
// each block its history records deleted at the latest version that did, and every key of its
// history.
type readDocument struct {
	id, slug, refKey string
	versions         int
	blocks, current  []string
	removedAt        map[string]int
	recorded         []refs.RecordedBlock
}

// node is the node id of block of d, the address the store keys it by.
func (d readDocument) node(block string) string { return d.refKey + "#" + block }

// key names block of d at version in a row's answer.
func (d readDocument) key(block string, version int) string {
	return d.slug + " " + block + "@v" + strconv.Itoa(version)
}

// graphNode is d as the node of the artifact a block's node names its parent.
func (d readDocument) graphNode() model.GraphNode {
	issue := blocktexttest.Issue
	return model.GraphNode{
		Kind: "artifact", ID: d.id, IssueKey: &issue, Project: blocktexttest.Project,
		Ref: refs.ArtifactRef(&issue, blocktexttest.Project, nil, d.slug, "doc", false),
	}
}

// readDocuments is every document of the fixture's issue as the oracle holds it, read from its
// tables; which keys a row reads is no read under test.
func readDocuments(t *testing.T, oracle *store.Store) []readDocument {
	t.Helper()
	ctx := context.Background()
	rows, err := oracle.Pool.Query(ctx, `
		select a.id::text, a.slug, a.ref_key,
		       (select max(v.number) from artifact_versions v where v.artifact_id = a.id),
		       array(select distinct t.block_id from document_block_texts t where t.artifact_id = a.id order by 1),
		       array(select d.block_id from document_blocks d where d.artifact_id = a.id order by 1)
		from artifacts a where a.issue_key = $1 order by a.slug
	`, blocktexttest.Issue)
	if err != nil {
		t.Fatalf("read the oracle's documents: %v", err)
	}
	documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (readDocument, error) {
		var d readDocument
		err := row.Scan(&d.id, &d.slug, &d.refKey, &d.versions, &d.blocks, &d.current)
		return d, err
	})
	if err != nil {
		t.Fatalf("read the oracle's documents: %v", err)
	}
	for index := range documents {
		d := &documents[index]
		d.removedAt = map[string]int{}
		keys, err := oracle.Pool.Query(ctx, `
			select block_id, version, text is null from document_block_texts where artifact_id = $1 order by block_id, version
		`, d.id)
		if err != nil {
			t.Fatalf("read the keys of %s: %v", d.slug, err)
		}
		for keys.Next() {
			var key refs.RecordedBlock
			var deleted bool
			if err := keys.Scan(&key.ID, &key.Version, &deleted); err != nil {
				t.Fatalf("read the keys of %s: %v", d.slug, err)
			}
			d.recorded = append(d.recorded, key)
			if deleted && !slices.Contains(d.current, key.ID) {
				d.removedAt[key.ID] = key.Version
			}
		}
		if err := keys.Err(); err != nil {
			t.Fatalf("read the keys of %s: %v", d.slug, err)
		}
	}
	if len(documents) < 4 {
		t.Fatalf("the oracle holds %d documents of %s, want the fixture's and the hand-made ones", len(documents), blocktexttest.Issue)
	}
	return documents
}

// blockHistoryRows are the rows of the inventory, one for each of the history's readers in refs.
func blockHistoryRows() []historyRow {
	return []historyRow{
		{"BlockTextAt", subjectBlockTextAt, oracleBlockTextAt},
		{"CurrentBlockText", subjectCurrentBlockText, oracleCurrentBlockText},
		{"RecordedBlockTextAt", subjectRecordedBlockTextAt, oracleRecordedBlockTextAt},
		{"Node and RemovedBlockNode", subjectBlockNodes, oracleBlockNodes},
		{"RecordedBlockTexts", subjectRecordedBlockTexts, oracleRecordedBlockTexts},
		{"KeepRespelled", keptRespelled, keptRespelled},
		{"ResolvePrefix", subjectResolvePrefix, oracleResolvePrefix},
		{"ResolvePrefixes", subjectResolvePrefixes, oracleResolvePrefixes},
		{"BlockTexts", subjectBlockTexts, oracleBlockTexts},
		{"OutermostContainers", subjectOutermostContainers, oracleOutermostContainers},
		{"OutermostContainerAt", subjectOutermostContainerAt, oracleOutermostContainerAt},
	}
}

// pinnedRead is one block of one document at one version.
type pinnedRead struct {
	document readDocument
	block    string
	version  int
}

// pinnedReads is every block of every document at every version, and at the version past the
// last, which the document does not have.
func pinnedReads(documents []readDocument) []pinnedRead {
	var reads []pinnedRead
	for _, d := range documents {
		for _, block := range d.blocks {
			for version := 1; version <= d.versions+1; version++ {
				reads = append(reads, pinnedRead{d, block, version})
			}
		}
	}
	return reads
}

// blockRead is one block of one document.
type blockRead struct {
	document readDocument
	block    string
}

// everyBlock is every block of every document.
func everyBlock(documents []readDocument) []blockRead {
	var reads []blockRead
	for _, d := range documents {
		for _, block := range d.blocks {
			reads = append(reads, blockRead{d, block})
		}
	}
	return reads
}

// readersAtOnce is how many reads of a row run at once on the subject: each is a statement through
// the pool, and reading them one after another would spend the row on round trips.
const readersAtOnce = 4

// readEach runs read for each of items, readersAtOnce at a time, and answers each answer under the
// key it names, or the first error.
func readEach[T any](items []T, read func(item T) (key, answer string, err error)) (map[string]string, error) {
	answers := make(map[string]string, len(items))
	var mutex sync.Mutex
	var first error
	next := make(chan T)
	var readers sync.WaitGroup
	for range readersAtOnce {
		readers.Go(func() {
			for item := range next {
				key, answer, err := read(item)
				mutex.Lock()
				if err != nil && first == nil {
					first = err
				}
				answers[key] = answer
				mutex.Unlock()
			}
		})
	}
	for _, item := range items {
		next <- item
	}
	close(next)
	readers.Wait()
	return answers, first
}

// batchRows is how many statements one batch of the oracle's reads sends.
const batchRows = 2000

// batchEach sends, in batches of batchRows, one statement for each of items that queue queues on
// the oracle, whose callback sets the item's answer under its key, and answers them.
func batchEach[T any](ctx context.Context, database *store.Store, items []T, queue func(batch *pgx.Batch, item T, answer func(key, text string))) (map[string]string, error) {
	answers := make(map[string]string, len(items))
	set := func(key, text string) { answers[key] = text }
	for start := 0; start < len(items); start += batchRows {
		batch := &pgx.Batch{}
		for _, item := range items[start:min(start+batchRows, len(items))] {
			queue(batch, item, set)
		}
		if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// valueOf is a nullable integer, 0 for none.
func valueOf(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// writtenBlockVersion writes out what BlockTextAt answers.
func writtenBlockVersion(read refs.BlockVersion) string {
	return fmt.Sprintf("exists=%t indexed=%t earliest=%d text=%s removed=%d",
		read.Exists, read.Indexed, read.Earliest, shownText(read.Text), read.RemovedVersion)
}

func subjectBlockTextAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(pinnedReads(documents), func(r pinnedRead) (string, string, error) {
		read, err := refs.BlockTextAt(ctx, database.Pool, r.document.id, r.block, r.version)
		return r.document.key(r.block, r.version), writtenBlockVersion(read), err
	})
}

// oracleBlockTextAt is main's BlockTextAt: its statement, and its Go, which answers no text where
// the version is not indexed and 0 for no earliest version and no deletion.
func oracleBlockTextAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return batchEach(ctx, database, pinnedReads(documents), func(batch *pgx.Batch, r pinnedRead, answer func(string, string)) {
		batch.Queue(refstest.MainE4cb76f8BlockTextAt, r.document.id, r.block, r.version).QueryRow(func(row pgx.Row) error {
			var read refs.BlockVersion
			var earliest, removed *int
			if err := row.Scan(&read.Exists, &read.Indexed, &earliest, &read.Text, &removed); err != nil {
				return err
			}
			if !read.Indexed {
				read.Text = nil
			}
			read.Earliest, read.RemovedVersion = valueOf(earliest), valueOf(removed)
			answer(r.document.key(r.block, r.version), writtenBlockVersion(read))
			return nil
		})
	})
}

func subjectCurrentBlockText(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(everyBlock(documents), func(r blockRead) (string, string, error) {
		current, err := refs.CurrentBlockText(ctx, database.Pool, r.document.id, r.block)
		return r.document.key(r.block, 0), shownText(&current), err
	})
}

func oracleCurrentBlockText(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return batchEach(ctx, database, everyBlock(documents), func(batch *pgx.Batch, r blockRead, answer func(string, string)) {
		batch.Queue(refstest.MainE4cb76f8CurrentBlockText, r.document.id, r.block).QueryRow(func(row pgx.Row) error {
			var current *string
			if err := row.Scan(&current); err != nil {
				return err
			}
			body := deref(current)
			answer(r.document.key(r.block, 0), shownText(&body))
			return nil
		})
	})
}

func subjectRecordedBlockTextAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(pinnedReads(documents), func(r pinnedRead) (string, string, error) {
		recorded, err := refs.RecordedBlockTextAt(ctx, database.Pool, r.document.id, r.block, r.version)
		return r.document.key(r.block, r.version), shownText(&recorded), err
	})
}

// oracleRecordedBlockTextAt is main's RecordedBlockTextAt at 410f5341: its statement, which
// answers "" for a version the document does not have or that recorded no text of the block.
func oracleRecordedBlockTextAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return batchEach(ctx, database, pinnedReads(documents), func(batch *pgx.Batch, r pinnedRead, answer func(string, string)) {
		batch.Queue(refstest.Main410f5341RecordedBlockTextAt, r.document.id, r.block, r.version).QueryRow(func(row pgx.Row) error {
			var recorded string
			if err := row.Scan(&recorded); err != nil {
				return err
			}
			answer(r.document.key(r.block, r.version), shownText(&recorded))
			return nil
		})
	})
}

// deref is text, or "" for none.
func deref(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// writtenMaker writes out who made a block and when, as a node answers them.
func writtenMaker(madeBy []model.Actor, madeAt *time.Time) string {
	by, _ := json.Marshal(madeBy)
	at := "no time"
	if madeAt != nil {
		at = madeAt.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("made by %s at %s", by, at)
}

// writtenNode writes out a node whole, its times in UTC.
func writtenNode(node model.GraphNode) (string, error) {
	node.MadeAt, node.ChangedAt = utc(node.MadeAt), utc(node.ChangedAt)
	written, err := json.Marshal(node)
	return string(written), err
}

func subjectBlockNodes(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(everyBlock(documents), func(r blockRead) (string, string, error) {
		key := r.document.key(r.block, 0)
		if removed, gone := r.document.removedAt[r.block]; gone {
			node, err := refs.RemovedBlockNode(ctx, database.Pool, r.document.graphNode(), r.document.node(r.block), r.block, removed)
			if err != nil {
				return key, "", err
			}
			written, err := writtenNode(node)
			return key, "removed " + written, err
		}
		if !slices.Contains(r.document.current, r.block) {
			return key, "neither current nor removed", nil
		}
		node, found, err := refs.Node(ctx, database.Pool, historyReader, refs.BlockNodeKind, r.document.node(r.block), true)
		if err != nil || !found {
			return key, "no node", err
		}
		return key, writtenMaker(node.MadeBy, node.MadeAt), nil
	})
}

// mainBlockFirstVersion reads main's blockFirstVersion alone for the block $2 of document $1.
var mainBlockFirstVersion = `select first.version, first.known, first.authors, first.created_at
	from (select $1::uuid as artifact_id, $2::text as block_id) b
	` + refstest.MainE4cb76f8BlockFirstVersion("first", "b.artifact_id", "b.block_id")

// mainMaker is main's blockFirst.maker: the authors and time of the block's first version where
// Dispatch knows the block was made there, else nobody at no time.
func mainMaker(known *bool, authors []byte, createdAt *time.Time) ([]model.Actor, *time.Time, error) {
	if known == nil || !*known {
		return []model.Actor{}, nil, nil
	}
	actors, err := mainActors(authors)
	return actors, utc(createdAt), err
}

// mainActors is main's storedActors: a version's authors, nobody for none.
func mainActors(raw []byte) ([]model.Actor, error) {
	var actors []model.Actor
	if raw != nil {
		if err := json.Unmarshal(raw, &actors); err != nil {
			return nil, fmt.Errorf("decode actors: %w", err)
		}
	}
	if actors == nil {
		return []model.Actor{}, nil
	}
	return actors, nil
}

// utc is at in UTC, so two reads of one instant write out alike.
func utc(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	in := at.UTC()
	return &in
}

// mainStoredBlockNode reads the state and the visibility `graph_nodes` holds for the block node
// $1, as main's RemovedBlockNode reads them beside its statement (its storedNode join). It reads no
// block text, so the oracle reads it with main's current code.
var mainStoredBlockNode = func() string {
	join, columns := refs.StoredNodeJoin(`'`+refs.StoredKindOf(refs.BlockNodeKind)+`'`, "$1")
	return `select ` + columns + ` from (select 1) one ` + join
}()

// oracleBlockNodes is main's blockFirstVersion under a current block's node, and main's
// RemovedBlockNode, its statement and the node its Go builds from it, for a removed one, with the
// node's stored state and visibility (mainStoredBlockNode).
func oracleBlockNodes(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return batchEach(ctx, database, everyBlock(documents), func(batch *pgx.Batch, r blockRead, answer func(string, string)) {
		key := r.document.key(r.block, 0)
		if removed, gone := r.document.removedAt[r.block]; gone {
			var stored refs.StoredNode
			batch.Queue(mainStoredBlockNode, r.document.node(r.block)).QueryRow(func(row pgx.Row) error {
				return row.Scan(&stored.State, &stored.Visibility)
			})
			batch.Queue(refstest.MainE4cb76f8RemovedBlockNode, r.document.id, r.block, removed).QueryRow(func(row pgx.Row) error {
				var firstVersion, held *int
				var known *bool
				var authors, removedBy []byte
				var createdAt, removedAt *time.Time
				if err := row.Scan(&firstVersion, &known, &authors, &createdAt, &removedBy, &removedAt, &held); err != nil {
					return err
				}
				madeBy, madeAt, err := mainMaker(known, authors, createdAt)
				if err != nil {
					return err
				}
				changedBy, err := mainActors(removedBy)
				if err != nil {
					return err
				}
				document := r.document.graphNode()
				node := model.GraphNode{
					Kind: "block", ID: r.document.node(r.block), BlockID: r.block, IssueKey: document.IssueKey,
					Project: document.Project, Ref: refs.BlockRef(document.Ref, r.block), Document: document.Ref,
					MadeBy: madeBy, MadeAt: madeAt, ChangedBy: changedBy, ChangedAt: removedAt,
					Parent:        &model.NodeParent{Kind: "artifact", ID: r.document.id, Ref: document.Ref},
					ParentVersion: held,
				}
				node.State, node.Visibility = refs.StoredStateAndVisibility(stored)
				written, err := writtenNode(node)
				answer(key, "removed "+written)
				return err
			})
			return
		}
		if !slices.Contains(r.document.current, r.block) {
			answer(key, "neither current nor removed")
			return
		}
		batch.Queue(mainBlockFirstVersion, r.document.id, r.block).QueryRow(func(row pgx.Row) error {
			var firstVersion *int
			var known *bool
			var authors []byte
			var createdAt *time.Time
			if err := row.Scan(&firstVersion, &known, &authors, &createdAt); err != nil {
				return err
			}
			madeBy, madeAt, err := mainMaker(known, authors, createdAt)
			answer(key, writtenMaker(madeBy, madeAt))
			return err
		})
	})
}

// writtenRecorded writes out the text a recorded read gave a key, or that it gave none.
func writtenRecorded(body string, recorded bool) string {
	if !recorded {
		return "no text recorded"
	}
	return shownText(&body)
}

func subjectRecordedBlockTexts(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		ids, versions := make([]string, len(d.recorded)), make([]int, len(d.recorded))
		for index, key := range d.recorded {
			ids[index], versions[index] = key.ID, key.Version
		}
		recorded, err := refs.RecordedBlockTexts(ctx, database.Pool, d.id, ids, versions)
		if err != nil {
			return nil, err
		}
		for _, key := range d.recorded {
			body, held := recorded[key]
			answers[d.key(key.ID, key.Version)] = writtenRecorded(body, held)
		}
		for key := range recorded {
			if !slices.Contains(d.recorded, key) {
				answers[d.key(key.ID, key.Version)] = "a text of a key the history does not hold"
			}
		}
	}
	return answers, nil
}

// oracleRecordedBlockTexts is main's statement of respelledBlocks' read, sent once for each
// version of each document with that version's keys, since it names no version in its answer.
func oracleRecordedBlockTexts(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		byVersion := map[int][]string{}
		for _, key := range d.recorded {
			byVersion[key.Version] = append(byVersion[key.Version], key.ID)
			answers[d.key(key.ID, key.Version)] = writtenRecorded("", false)
		}
		batch := &pgx.Batch{}
		for version, ids := range byVersion {
			versions := make([]int, len(ids))
			for index := range versions {
				versions[index] = version
			}
			batch.Queue(refstest.MainE4cb76f8RecordedBlockTexts, d.id, ids, versions).Query(func(rows pgx.Rows) error {
				for rows.Next() {
					var block, body string
					if err := rows.Scan(&block, &body); err != nil {
						return err
					}
					answers[d.key(block, version)] = writtenRecorded(body, true)
				}
				return rows.Err()
			})
		}
		if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// prefixedProbes are the prefixes the prefix rows resolve at each version of the prefixed
// document: the prefix two blocks share, each whole id, one of them written in capitals, and one
// no block carries.
var prefixedProbes = []string{"cafe0001", prefixedA, prefixedB, prefixedC, prefixedD, strings.ToUpper(prefixedA), "cafe0003"}

// prefixedPin is one probe at one pinned version of the prefixed document.
type prefixedPin struct {
	document readDocument
	version  int
	prefix   string
}

// prefixedPins is every probe at every version of the prefixed document, and at the version past
// its last.
func prefixedPins(documents []readDocument) []prefixedPin {
	var pins []prefixedPin
	for _, d := range documents {
		if d.slug != prefixedSlug {
			continue
		}
		for version := 1; version <= d.versions+1; version++ {
			for _, prefix := range prefixedProbes {
				pins = append(pins, prefixedPin{d, version, prefix})
			}
		}
	}
	return pins
}

// key names the pin in a row's answer.
func (p prefixedPin) key() string { return p.document.key(p.prefix, p.version) }

// writtenCandidate writes out a candidate whole.
func writtenCandidate(candidate refs.Candidate) string {
	written, err := json.Marshal(candidate)
	if err != nil {
		return fmt.Sprintf("%+v", candidate)
	}
	return string(written)
}

// writtenCandidates writes out candidates whole, in order.
func writtenCandidates(candidates []refs.Candidate) string {
	written := make([]string, len(candidates))
	for index, candidate := range candidates {
		written[index] = writtenCandidate(candidate)
	}
	return strings.Join(written, ", ")
}

func subjectResolvePrefix(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(prefixedPins(documents), func(p prefixedPin) (string, string, error) {
		candidate, err := refs.ResolvePrefix(ctx, database.Pool, historyReader, refs.BlockNodeKind,
			refs.Scope{Document: p.document.refKey, Version: p.version}, p.prefix, historyViewer)
		var ambiguous *refs.ErrPrefixAmbiguous
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return p.key(), "no match", nil
		case errors.As(err, &ambiguous):
			return p.key(), "ambiguous: " + writtenCandidates(ambiguous.Candidates), nil
		case err != nil:
			return p.key(), "", err
		}
		return p.key(), "names " + writtenCandidate(candidate), nil
	})
}

// mainBlockCandidate is main's blockCandidate over a row of its prefix statements: a block of the
// document the row's columns name, body its text. Its first line is main's firstLineOfPiece of
// body, written out here: a block's text is a piece, so a U+FEFF it starts with is its first
// character, and its line is cut to 160 runes, the bound of refs' firstLineRunes.
func mainBlockCandidate(blockID, body string, id, issueKey *string, project string, session, slug, kind *string, primary *bool) refs.Candidate {
	line := mentions.HeadRefsOfPiece(contracts.FirstNonEmptyLine(body), 160, "…", historyOrigins)
	candidate := refs.Candidate{Kind: "block", ID: blockID, FirstLine: line, FirstLinePiece: true}
	if id != nil {
		ref := refs.ArtifactRef(issueKey, project, session, *slug, *kind, *primary)
		candidate.Ref = refs.BlockRef(ref, blockID)
		if issueKey != nil {
			candidate.IssueKey = *issueKey
		} else if project != "" {
			candidate.Document = ref
		}
	}
	return candidate
}

// scanMainBlockCandidate scans a row of main's prefix statements, after the columns before, as a
// candidate.
func scanMainBlockCandidate(row pgx.Row, before ...any) (refs.Candidate, error) {
	var blockID, body string
	var id, issueKey, session, slug, kind *string
	var project string
	var primary *bool
	if err := row.Scan(append(before, &blockID, &body, &id, &issueKey, &project, &session, &slug, &kind, &primary)...); err != nil {
		return refs.Candidate{}, err
	}
	return mainBlockCandidate(blockID, body, id, issueKey, project, session, slug, kind, primary), nil
}

// mainChoice is main's choosePrefixCandidate for a block's prefix over found, written out: the id
// written exactly as the prefix wins, then the one candidate, else no match or every candidate.
func mainChoice(prefix string, found []refs.Candidate) string {
	for _, candidate := range found {
		if candidate.ID == prefix {
			return "names " + writtenCandidate(candidate)
		}
	}
	switch len(found) {
	case 0:
		return "no match"
	case 1:
		return "names " + writtenCandidate(found[0])
	}
	return "ambiguous: " + writtenCandidates(found)
}

// mainVisibleBlock is the visibility predicate main's prefix statements write for a reader, bound
// at $4.
var mainVisibleBlock = ` and ` + refs.VisibleKind(refs.BlockNodeKind, refstest.MainE4cb76f8PinnedBlockAddress, "$4")

func oracleResolvePrefix(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	statement := refstest.MainE4cb76f8BlockPrefixCandidates(mainVisibleBlock)
	return batchEach(ctx, database, prefixedPins(documents), func(batch *pgx.Batch, p prefixedPin, answer func(string, string)) {
		batch.Queue(statement, p.document.refKey, strings.ToLower(p.prefix), p.version, refs.VisibilityArg(historyReader)).Query(func(rows pgx.Rows) error {
			var found []refs.Candidate
			for rows.Next() {
				candidate, err := scanMainBlockCandidate(rows)
				if err != nil {
					return err
				}
				found = append(found, candidate)
			}
			answer(p.key(), mainChoice(p.prefix, found))
			return rows.Err()
		})
	})
}

func subjectResolvePrefixes(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	pins := prefixedPins(documents)
	ids := make([]refs.ShortID, len(pins))
	for index, p := range pins {
		ids[index] = refs.ShortID{Kind: refs.BlockNodeKind, Scope: refs.Scope{Document: p.document.refKey, Version: p.version}, Prefix: p.prefix}
	}
	whole, ambiguous, err := refs.ResolvePrefixes(ctx, database.Pool, &historyReader, historyViewer, ids)
	if err != nil {
		return nil, err
	}
	answers := make(map[string]string, len(pins))
	for index, p := range pins {
		candidate, named := whole[ids[index]]
		switch {
		case named:
			answers[p.key()] = "names " + writtenCandidate(candidate)
		case ambiguous[ids[index]]:
			answers[p.key()] = "ambiguous"
		default:
			answers[p.key()] = "no match"
		}
	}
	return answers, nil
}

// oracleResolvePrefixes is main's statement of blockShortIDCandidates for every pin at once, each
// pin's candidates chosen among as main chooses, an ambiguous pin answering no candidate, as
// ResolvePrefixes answers none.
func oracleResolvePrefixes(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	pins := prefixedPins(documents)
	if len(pins) == 0 {
		return map[string]string{}, nil
	}
	refKeys, prefixes, versions := make([]string, len(pins)), make([]string, len(pins)), make([]int64, len(pins))
	for index, p := range pins {
		refKeys[index], prefixes[index], versions[index] = p.document.refKey, strings.ToLower(p.prefix), int64(p.version)
	}
	rows, err := database.Pool.Query(ctx, refstest.MainE4cb76f8BlockShortIDCandidates(mainVisibleBlock),
		refKeys, prefixes, versions, refs.VisibilityArg(historyReader))
	if err != nil {
		return nil, err
	}
	found := make([][]refs.Candidate, len(pins))
	for rows.Next() {
		var ordinal int64
		candidate, err := scanMainBlockCandidate(rows, &ordinal)
		if err != nil {
			return nil, err
		}
		found[ordinal-1] = append(found[ordinal-1], candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	answers := make(map[string]string, len(pins))
	for index, p := range pins {
		choice := mainChoice(p.prefix, found[index])
		if strings.HasPrefix(choice, "ambiguous") {
			choice = "ambiguous"
		}
		answers[p.key()] = choice
	}
	return answers, nil
}

// blockTarget is block of d as BlockTexts addresses it.
func blockTarget(d readDocument, block string) refs.Target {
	return refs.Target{Kind: refs.BlockNodeKind, ID: d.node(block)}
}

// writtenBlockText writes out what BlockTexts answers of one target.
func writtenBlockText(body string, held bool, document refs.DocumentBlock) string {
	if !held {
		return "no text"
	}
	return fmt.Sprintf("%s, block %s of %s", shownText(&body), document.BlockID, document.ArtifactID)
}

func subjectBlockTexts(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		targets := make([]refs.Target, len(d.blocks))
		for index, block := range d.blocks {
			targets[index] = blockTarget(d, block)
		}
		texts, owners, err := refs.BlockTexts(ctx, database.Pool, historyReader, targets)
		if err != nil {
			return nil, err
		}
		for _, block := range d.blocks {
			body, held := texts[blockTarget(d, block)]
			answers[d.key(block, 0)] = writtenBlockText(body, held, owners[blockTarget(d, block)])
		}
	}
	return answers, nil
}

func oracleBlockTexts(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		nodes := make([]string, len(d.blocks))
		for index, block := range d.blocks {
			nodes[index] = d.node(block)
			answers[d.key(block, 0)] = writtenBlockText("", false, refs.DocumentBlock{})
		}
		rows, err := database.Pool.Query(ctx, refstest.MainE4cb76f8BlockTexts, nodes)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var node, body string
			var owner refs.DocumentBlock
			if err := rows.Scan(&node, &owner.ArtifactID, &owner.BlockID, &body); err != nil {
				rows.Close()
				return nil, err
			}
			answers[d.key(strings.TrimPrefix(node, d.refKey+"#"), 0)] = writtenBlockText(body, true, owner)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// writtenContainer writes out a block's outermost container as OutermostContainers answers it.
func writtenContainer(body string, held bool) string {
	if !held {
		return "no container"
	}
	return "in a container reading " + shownText(&body)
}

func subjectOutermostContainers(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		blocks := make([]refs.DocumentBlock, len(d.current))
		for index, block := range d.current {
			blocks[index] = refs.DocumentBlock{ArtifactID: d.id, BlockID: block}
		}
		outermost, err := refs.OutermostContainers(ctx, database.Pool, blocks)
		if err != nil {
			return nil, err
		}
		for _, block := range blocks {
			holder, held := outermost.Holders[block]
			answers[d.key(block.BlockID, 0)] = writtenContainer(outermost.Texts[holder], held) + " (" + holder.BlockID + ")"
		}
	}
	return answers, nil
}

// oracleOutermostContainers is main's OutermostContainers: its statement, and its Go, which
// leaves out a container whose latest row recorded it deleted.
func oracleOutermostContainers(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	answers := map[string]string{}
	for _, d := range documents {
		artifacts := make([]string, len(d.current))
		for index, block := range d.current {
			artifacts[index] = d.id
			answers[d.key(block, 0)] = writtenContainer("", false) + " ()"
		}
		rows, err := database.Pool.Query(ctx, refstest.MainE4cb76f8OutermostContainers, artifacts, d.current)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ordinalities []int64
			var holder refs.DocumentBlock
			var body *string
			if err := rows.Scan(&ordinalities, &holder.ArtifactID, &holder.BlockID, &body); err != nil {
				rows.Close()
				return nil, err
			}
			if body == nil {
				continue
			}
			for _, ordinality := range ordinalities {
				answers[d.key(d.current[ordinality-1], 0)] = writtenContainer(*body, true) + " (" + holder.BlockID + ")"
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

// writtenContainerAt writes out what OutermostContainerAt answers.
func writtenContainerAt(body string, held, stated bool) string {
	return fmt.Sprintf("stated=%t %s", stated, writtenContainer(body, held))
}

func subjectOutermostContainerAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return readEach(pinnedReads(documents), func(r pinnedRead) (string, string, error) {
		body, held, stated, err := refs.OutermostContainerAt(ctx, database.Pool, refs.DocumentBlock{ArtifactID: r.document.id, BlockID: r.block}, r.version)
		return r.document.key(r.block, r.version), writtenContainerAt(body, held, stated), err
	})
}

// oracleOutermostContainerAt is main's OutermostContainerAt: its statement, with main's kinds
// bound, and its Go, which answers no container where the store states none or the walk reads no
// text.
func oracleOutermostContainerAt(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	return batchEach(ctx, database, pinnedReads(documents), func(batch *pgx.Batch, r pinnedRead, answer func(string, string)) {
		batch.Queue(refstest.MainE4cb76f8OutermostContainerAt, r.document.id, r.block, r.version,
			refs.BlockNodeKind, graphstore.TuplePartOf, "artifact").QueryRow(func(row pgx.Row) error {
			var stated bool
			var outermost *string
			if err := row.Scan(&stated, &outermost); err != nil {
				return err
			}
			answer(r.document.key(r.block, r.version), writtenContainerAt(deref(outermost), stated && outermost != nil, stated))
			return nil
		})
	})
}

// The prefixed document: four paragraphs whose block ids are short ids as text.IsIDPrefix reads
// them, two of them sharing the prefix cafe0001, and cafe0002 both a whole id and a prefix of
// cafe0002-aa, and a fifth, prefixedE, whose id is no short id. Its second version edits A and
// deletes B, its third is one no block-aware build indexed, and its fourth restores B, deletes D
// and adds prefixedE, whose text no version before it held: the pass over the third and fourth
// versions records that text at the fourth (textSince), after a version no block-aware build
// indexed, so the block is first seen there and no version says who made it.
const (
	prefixedSlug = "prefixed"
	prefixedA    = "cafe0001-aa"
	prefixedB    = "cafe0001-bb"
	prefixedC    = "cafe0002"
	prefixedD    = "cafe0002-aa"
	prefixedE    = "epsilon"
)

// The respelled document: r1, whose first version another renderer spelled with an escaped stop,
// which its second writes in this build's spelling, so KeepRespelled keeps it; and r2, which each
// version rewords, one block with two texts at two versions.
const (
	respelledSlug = "respelled"
	respelledOne  = "Respelled one\\."
)

// handCreated is when the hand-made documents were made; each version is dated an hour after the
// one before it.
var handCreated = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

// handParagraph is one paragraph of a hand-made version: its block id and its text.
type handParagraph struct{ id, text string }

// handParagraphs is a version of paragraphs, a blank line between each two, and its blocks.
func handParagraphs(paragraphs ...handParagraph) (string, []spanBlock) {
	var markdown strings.Builder
	blocks := make([]spanBlock, len(paragraphs))
	for index, paragraph := range paragraphs {
		if index > 0 {
			markdown.WriteString("\n\n")
		}
		blocks[index] = spanBlock{paragraph.id, markdown.Len(), markdown.Len() + len(paragraph.text)}
		markdown.WriteString(paragraph.text)
	}
	markdown.WriteString("\n")
	return markdown.String(), blocks
}

// respelledProbe is the version of the respelled document KeepRespelled is read over: r1 in the
// spelling its first version stored, which its candidate keeps, and r2 reworded again, which it
// does not.
var respelledProbe = []handParagraph{{"r1", respelledOne}, {"r2", "Second paragraph three."}}

// writeHandDocuments writes the prefixed and the respelled documents into database through this
// build's writer, each version a hand-made one (writeHandVersion).
func writeHandDocuments(t *testing.T, database *store.Store) {
	t.Helper()
	prefixed := blocktexttest.NewDocument(t, database, prefixedSlug, handCreated)
	a1, a2 := handParagraph{prefixedA, "Alpha's first text."}, handParagraph{prefixedA, "Alpha's second text."}
	b1, b4 := handParagraph{prefixedB, "Beta's first text."}, handParagraph{prefixedB, "Beta, restored."}
	c := handParagraph{prefixedC, "Gamma, whose id starts delta's."}
	d1, d3 := handParagraph{prefixedD, "Delta's first text."}, handParagraph{prefixedD, "Delta's text, which no block-aware build indexed."}
	e4 := handParagraph{prefixedE, "Epsilon, which no version before the fourth held."}
	for number, version := range [][]handParagraph{{a1, b1, c, d1}, {a2, c, d1}, {a2, c, d3}, {a2, b4, c, e4}} {
		markdown, blocks := handParagraphs(version...)
		writeHandVersion(t, database, prefixed, number+1, markdown, blocks, number+1 != 3)
	}
	respelled := blocktexttest.NewDocument(t, database, respelledSlug, handCreated.Add(24*time.Hour))
	for number, version := range [][]handParagraph{
		{{"r1", respelledOne}, {"r2", "Second paragraph one."}},
		{{"r1", "Respelled one."}, {"r2", "Second paragraph two."}},
	} {
		markdown, blocks := handParagraphs(version...)
		writeHandVersion(t, database, respelled, number+1, markdown, blocks, true)
	}
}

// handVersionAt is when version number of the hand-made document d was written.
func handVersionAt(d *blocktexttest.Document, number int) time.Time {
	created := handCreated
	if d.Slug == respelledSlug {
		created = created.Add(24 * time.Hour)
	}
	return created.Add(time.Duration(number) * time.Hour)
}

// writeHandVersion records version number of d, markdown with blocks, with no renderer stamp, as
// another renderer version left it, and, where indexed, indexes it through refs.IndexBlocks and
// appends what the index stated, all in one transaction and every id and time the same in every
// run.
func writeHandVersion(t *testing.T, database *store.Store, d *blocktexttest.Document, number int, markdown string, blocks []spanBlock, indexed bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin version %d of %s: %v", number, d.Slug, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := queueHandVersion(ctx, tx, d, number, markdown, blocks, indexed); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit version %d of %s: %v", number, d.Slug, err)
	}
}

// queueHandVersion is writeHandVersion's writes in tx, answering their error.
func queueHandVersion(ctx context.Context, tx pgx.Tx, d *blocktexttest.Document, number int, markdown string, blocks []spanBlock, indexed bool) error {
	at := handVersionAt(d, number)
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("https://dispatch.example/block-history-reads/%s/%d", d.Slug, number)))
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (id, artifact_id, number, markdown, authors, created_at)
		values ($1, $2, $3, $4, '[{"kind":"user","id":"alice"}]', $5)
	`, id, d.ID, number, markdown, at); err != nil {
		return fmt.Errorf("write version %d of %s: %w", number, d.Slug, err)
	}
	if !indexed {
		return nil
	}
	rendered := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		rendered[index] = model.ArtifactBlock{ID: block.id, Type: "paragraph", From: block.from, To: block.to}
	}
	_, won, stated, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, d.ID, number, at, markdown, rendered, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		return fmt.Errorf("index version %d of %s: %w", number, d.Slug, err)
	}
	if !won {
		return fmt.Errorf("the index of version %d of %s lost the revision fence", number, d.Slug)
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		return fmt.Errorf("append what version %d of %s stated: %w", number, d.Slug, err)
	}
	return nil
}

// keptRespelled is KeepRespelled over the respelled document's next version (respelledProbe),
// planned and written through refs.IndexBlocks, which runs it, in a transaction it rolls back: the
// texts the version records, which leave out each candidate KeepRespelled keeps, and the changed
// version each block keeps, a kept one its stored version. It runs this build's writer on either
// database: main's KeepRespelled is Go, and its read of the block history is RecordedBlockTexts'
// row, held to main's statement.
func keptRespelled(ctx context.Context, database *store.Store, documents []readDocument) (map[string]string, error) {
	var respelled readDocument
	for _, d := range documents {
		if d.slug == respelledSlug {
			respelled = d
		}
	}
	if respelled.id == "" {
		return map[string]string{}, nil
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	number := respelled.versions + 1
	markdown, blocks := handParagraphs(respelledProbe...)
	document := &blocktexttest.Document{ID: respelled.id, Slug: respelled.slug, RefKey: respelled.refKey}
	if err := queueHandVersion(ctx, tx, document, number, markdown, blocks, true); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select d.block_id, d.changed_version, coalesce((select h.text from document_block_history h
		       where h.artifact_id = d.artifact_id and h.block_id = d.block_id and h.version = $2), '(none recorded)')
		from document_blocks d where d.artifact_id = $1 order by d.block_id
	`, respelled.id, number)
	if err != nil {
		return nil, err
	}
	answers := map[string]string{}
	for rows.Next() {
		var block, recorded string
		var changed int
		if err := rows.Scan(&block, &changed, &recorded); err != nil {
			rows.Close()
			return nil, err
		}
		answers[respelled.key(block, number)] = fmt.Sprintf("changed at version %d, recorded %q", changed, recorded)
	}
	return answers, rows.Err()
}

// buildHistory writes, into database, the history both databases of the inventory hold, by the
// same steps: the fixture, the hand-made documents, the history in main's shape, a later version
// this build writes, and the part_of of every fixture block in the store.
func buildHistory(t *testing.T, database *store.Store) *blocktexttest.Fixture {
	t.Helper()
	fixture := blocktexttest.History(t, database)
	writeHandDocuments(t, database)
	refstest.AsMainLeavesThem(t, database.Pool)
	design := fixture.Documents[0]
	design.Write(t, design.Versions[len(design.Versions)-1].Markdown+"\nOne more paragraph, written by this build after the history took main's shape.\n")
	for _, d := range fixture.Documents {
		placeBlocks(t, database, d, 1)
	}
	return fixture
}

// placeBlocks states in the store, from version from of d on, the part_of of every block each
// indexed version of d places, where the block index places it (refs.PlaceBlocks): an assertion
// dated at the version where a block is first placed or placed elsewhere, after the retraction of
// where it stood. The fixture appends nothing the index states, and OutermostContainerAt walks
// these tuples.
func placeBlocks(t *testing.T, database *store.Store, d *blocktexttest.Document, from int) {
	t.Helper()
	type farEnd struct{ kind, id string }
	stands := map[string]farEnd{}
	var tuples []graphstore.Tuple
	partOf := func(address string, far farEnd, at time.Time, asserted bool) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, Kind: graphstore.TuplePartOf, ToKind: far.kind, ToID: far.id,
			At: at, Who: historyReader, SourceEvent: graphstore.NoEvent, Asserted: asserted,
		}
	}
	for _, version := range d.Versions {
		if !version.Indexed {
			continue
		}
		nodes, placed, parents := refs.PlaceBlocks(d.RefKey, version.Blocks)
		for index, position := range placed {
			address := d.RefKey + "#" + nodes[position].ID
			far := farEnd{"artifact", d.RefKey}
			if parents[index] >= 0 {
				far = farEnd{refs.BlockNodeKind, d.RefKey + "#" + nodes[parents[index]].ID}
			}
			before, stood := stands[address]
			if stood && before == far {
				continue
			}
			stands[address] = far
			if version.Number < from {
				continue
			}
			if stood {
				tuples = append(tuples, partOf(address, before, version.At, false))
			}
			tuples = append(tuples, partOf(address, far, version.At, true))
		}
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the blocks of %s: %v", d.Slug, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		t.Fatalf("place the blocks of %s: %v", d.Slug, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the blocks of %s: %v", d.Slug, err)
	}
}

// writeLaterEdit writes the later edit of the typed-blocks document of fixture, through this
// build's writer, and places its blocks: the callout's last item reworded and the code block
// deleted. After the contract migrations the write names neither dropped table, so it commits.
func writeLaterEdit(t *testing.T, database *store.Store, fixture *blocktexttest.Fixture) {
	t.Helper()
	typed := fixture.Documents[2]
	markdown := typed.Versions[len(typed.Versions)-1].Markdown
	const item, code = "Serve port auto-assigned similarly (base 13381).", "```bash"
	at := strings.Index(markdown, code)
	if !strings.Contains(markdown, item) || at < 0 {
		t.Fatalf("the typed-blocks document's last version holds no %q or no %q: the fixture moved, so the later edit must be written again", item, code)
	}
	edited := strings.Replace(markdown[:at], item, "Serve port auto-assigned similarly, from base 13381.", 1)
	typed.Write(t, strings.TrimRight(edited, "\n")+"\n")
	placeBlocks(t, database, typed, len(typed.Versions))
}

// loseAPastText deletes, from subject's spans, the row of one past version of one block whose
// text is its own, which no row of its version is held in and which the block's next row does
// not repeat, as a copy that lost it would leave it (-block-texts-lose-history).
func loseAPastText(t *testing.T, subject *store.Store) {
	t.Helper()
	var artifact, block string
	var version int
	if err := subject.Pool.QueryRow(context.Background(), `
		with lost as (
			select s.artifact_id, s.block_id, s.version from document_block_spans s
			where s.text is not null and s.held_in is null
			  and not exists (select 1 from document_block_spans h
			                  where h.artifact_id = s.artifact_id and h.version = s.version and h.held_in = s.block_id)
			  and (select n.text from document_block_history n
			       where n.artifact_id = s.artifact_id and n.block_id = s.block_id and n.version > s.version
			       order by n.version limit 1) is distinct from s.text
			  and exists (select 1 from document_block_spans n
			              where n.artifact_id = s.artifact_id and n.block_id = s.block_id and n.version > s.version)
			order by s.artifact_id, s.block_id, s.version limit 1
		)
		delete from document_block_spans s using lost
		where s.artifact_id = lost.artifact_id and s.block_id = lost.block_id and s.version = lost.version
		returning s.artifact_id::text, s.block_id, s.version
	`).Scan(&artifact, &block, &version); err != nil {
		t.Fatalf("delete a past text from the subject: %v", err)
	}
	t.Logf("-block-texts-lose-history: deleted the subject's text of block %s at version %d of %s", block, version, artifact)
}
