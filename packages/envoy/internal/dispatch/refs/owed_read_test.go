package refs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// owedHistory is a document whose block index holds version 1 and owes every later version: the
// stored markdown of each version, the indexed row of each block of version 1, and the listings
// and sums a test records of the versions between.
type owedHistory struct {
	parentDocument
	versions map[int]string
}

// owedDecision is a decision block of id holding words, as a version's markdown holds it.
func owedDecision(id, words string) string { return ":::decision{#" + id + "}\n" + words + "\n:::\n\n" }

// newOwedHistory stores versions as versions 1 on of a new document named name and indexes
// version 1: the version the index holds and a row for each block it holds, changed in version 1.
func newOwedHistory(t *testing.T, name string, versions ...string) owedHistory {
	t.Helper()
	d := owedHistory{parentDocument: newParentDocument(t, parentDatabase(t), name, strings.ToLower(name)), versions: map[int]string{}}
	for index, markdown := range versions {
		d.write(t, index+1, markdown)
	}
	ctx := context.Background()
	d.exec(t, `insert into document_indexed_versions (artifact_id, version) values ($1, 1)`, d.artifact)
	for id, text := range versionTextsOf(versions[0]).texts {
		if _, err := d.database.Pool.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1, $2, $3, 'decision', $4, $5, 1, now())`, d.artifact, id, d.refKey+"#"+id, BlockTextSum(text), text); err != nil {
			t.Fatalf("index block %s of version 1: %v", id, err)
		}
	}
	return d
}

// write stores markdown as version number of d.
func (d owedHistory) write(t *testing.T, number int, markdown string) {
	t.Helper()
	d.writeVersion(t, number, markdown, model.Actor{Kind: "user", ID: "alice"})
	d.versions[number] = markdown
}

func (d owedHistory) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := d.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// list records listing, a JSON array of blocks, as version's listing: its write's (carried
// false) or the reconciliation's (carried true).
func (d owedHistory) list(t *testing.T, version int, carried bool, listing string) {
	t.Helper()
	d.exec(t, `insert into document_version_listings (artifact_id, version, carried, blocks) values ($1, $2, $3, $4)`, d.artifact, version, carried, listing)
}

// sumOf is the sum of block id's text in version.
func (d owedHistory) sumOf(version int, id string) string {
	return BlockTextSum(versionTextsOf(d.versions[version]).texts[id])
}

// read is the changed version the owed read of block id at owed answers through texts, as the
// references read asks it (KeepUnchangedVersion): the owed version's text and that version.
func (d owedHistory) read(t *testing.T, q store.Queryer, texts *VersionTexts, id string, owed int) int {
	t.Helper()
	node := &model.GraphNode{ID: d.refKey + "#" + id, BlockID: id, ChangedVersion: owed,
		Text: versionTextsOf(d.versions[owed]).texts[id], Parent: &model.NodeParent{Kind: "artifact", ID: d.artifact}}
	if err := KeepUnchangedVersion(context.Background(), q, texts, node); err != nil {
		t.Fatalf("read block %s through version %d: %v", id, owed, err)
	}
	return node.ChangedVersion
}

// summed is the versions of d whose block sums are recorded.
func (d owedHistory) summed(t *testing.T) []int {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select version from document_version_sums where artifact_id = $1 and block_id is null order by version`, d.artifact)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

// The owed read of a block parses each earlier build's version once for the whole deployment and
// reads only its own block's records after that. The first read in a process parses each version
// between with neither a listing nor recorded sums, and records the sums of every block of it.
// Every later read, in that process and in another, reads the block's own rows and parses
// nothing: a block a version changed, one a version holds twice beside itself and one a version
// does not hold read as changed, and one every version holds in the same bytes keeps its indexed
// version. A version whose sums are recorded and hold no row of the block does not hold it and
// is not parsed, where a version with no record of its sums is.
func TestAnEarlierBuildsVersionIsParsedOnceAndEachReadReadsItsOwnBlock(t *testing.T) {
	t.Parallel()
	same, changed, pasted, late := owedDecision("a", "Kept."), owedDecision("b", "Changed later."), owedDecision("c", "Pasted later."), owedDecision("z", "Added late.")
	d := newOwedHistory(t, "PARSED",
		same+changed+pasted+late,
		same+changed+pasted+pasted,
		same+owedDecision("b", "Changed.")+pasted+late,
		same+changed+pasted+late)
	ctx := context.Background()
	want := map[string]int{"a": 1, "b": 4, "c": 4, "z": 4}

	var first VersionTexts
	if _, held, err := first.BlockText(ctx, d.database.Pool, d.artifact, 4, "a"); err != nil || !held {
		t.Fatalf("block a of the owed version: held %t, error %v", held, err)
	}
	if got := d.read(t, d.database.Pool, &first, "a", 4); got != want["a"] {
		t.Fatalf("block a, which every version holds alike, answers version %d, want %d", got, want["a"])
	}
	if parses := first.Parses(); parses != 3 {
		t.Fatalf("the owed version's text and the first read parsed %d versions, want 3: the owed version and versions 2 and 3", parses)
	}
	if summed := d.summed(t); len(summed) != 3 {
		t.Fatalf("the first read recorded the sums of versions %v, want 2, 3 and 4", summed)
	}
	for _, id := range []string{"b", "c", "z"} {
		if got := d.read(t, d.database.Pool, &first, id, 4); got != want[id] {
			t.Fatalf("block %s answers version %d, want %d", id, got, want[id])
		}
	}
	if parses := first.Parses(); parses != 3 {
		t.Fatalf("the reads of b, c and z parsed %d versions in all, want the first read's 3", parses)
	}

	var other VersionTexts
	for id, version := range want {
		if got := d.read(t, d.database.Pool, &other, id, 4); got != version {
			t.Fatalf("another process reads block %s as version %d, want %d", id, got, version)
		}
	}
	if parses := other.Parses(); parses != 0 {
		t.Fatalf("another process reading the recorded sums parsed %d versions, want none", parses)
	}

	d.exec(t, `delete from document_version_sums where artifact_id = $1 and version = 2 and block_id is null`, d.artifact)
	var third VersionTexts
	if got := d.read(t, d.database.Pool, &third, "z", 4); got != want["z"] {
		t.Fatalf("with version 2's sums no longer recorded, block z answers version %d, want %d", got, want["z"])
	}
	if parses := third.Parses(); parses != 1 {
		t.Fatalf("with version 2's sums no longer recorded, the read of z parsed %d versions, want version 2 alone", parses)
	}
}

// The owed read of a block reads its own entry inside each listing, the first of its id: a
// write's listing holds the block where that entry's sum is the owed text's, a carried listing
// holds every block it lists, and a listing with no entry of the id does not hold the block. No
// version is parsed.
func TestAnOwedReadReadsItsBlocksEntryInsideEachListing(t *testing.T) {
	t.Parallel()
	same, changed, gone := owedDecision("a", "Kept."), owedDecision("b", "Changed later."), owedDecision("z", "Gone, then back.")
	d := newOwedHistory(t, "LISTED", same+changed+gone, same+changed, same+changed, same+changed, same+changed+gone)
	sumA, sumB, sumZ := d.sumOf(1, "a"), d.sumOf(1, "b"), d.sumOf(1, "z")
	d.list(t, 2, false, `[{"id": "b", "sum": "`+strings.Repeat("0", 64)+`"}, {"id": "a", "sum": "`+sumA+`"}, {"id": "a", "sum": "not a sum"}]`)
	d.list(t, 3, true, `[{"id": "a"}, {"id": "b"}, {"id": "z"}]`)
	d.list(t, 4, false, `[{"id": "a", "sum": "`+sumA+`"}, {"id": "b", "sum": "`+sumB+`"}]`)
	d.list(t, 5, false, `[{"id": "a", "sum": "`+sumA+`"}, {"id": "b", "sum": "`+sumB+`"}, {"id": "z", "sum": "`+sumZ+`"}]`)
	var texts VersionTexts
	for id, want := range map[string]int{"a": 1, "b": 5, "z": 5} {
		if got := d.read(t, d.database.Pool, &texts, id, 5); got != want {
			t.Fatalf("block %s answers version %d, want %d", id, got, want)
		}
	}
	if parses := texts.Parses(); parses != 0 {
		t.Fatalf("the reads of listed versions parsed %d versions, want none", parses)
	}
}

// A held answer of the owed read is asked again only once its key moves: a read asked again reads
// one row and makes no answer, a write that moves the block's owed version makes one, and so does
// a carry through a version between, which can change the answer. Each answer is the one a
// process holding none makes.
func TestAHeldOwedAnswerIsMadeAgainOnceACarryOrAWriteMovesItsKey(t *testing.T) {
	t.Parallel()
	same := owedDecision("a", "Kept.")
	d := newOwedHistory(t, "HELD", same, same, same)
	sumA := d.sumOf(1, "a")
	d.list(t, 3, false, `[{"id": "a", "sum": "`+sumA+`"}]`)
	var texts VersionTexts
	read := func(owed, want int, answered uint64) {
		t.Helper()
		if got := d.read(t, d.database.Pool, &texts, "a", owed); got != want {
			t.Fatalf("block a through version %d answers version %d, want %d", owed, got, want)
		}
		if got := texts.Answered(); got != answered {
			t.Fatalf("after the read through version %d the process made %d answers, want %d", owed, got, answered)
		}
		var fresh VersionTexts
		if got := d.read(t, d.database.Pool, &fresh, "a", owed); got != want {
			t.Fatalf("a process holding no answer reads block a through version %d as version %d, want %d", owed, got, want)
		}
	}
	read(3, 1, 1)
	read(3, 1, 1)

	d.write(t, 4, owedDecision("a", "Changed."))
	d.list(t, 4, false, `[{"id": "a", "sum": "`+d.sumOf(4, "a")+`"}]`)
	d.write(t, 5, same)
	d.list(t, 5, false, `[{"id": "a", "sum": "`+sumA+`"}]`)
	read(5, 5, 2)
	read(3, 1, 2)

	d.list(t, 2, true, `[{"id": "b"}]`)
	read(3, 3, 3)
	read(5, 5, 4)
}

// LatestHolder reads whether each write's listing holds the block, inside the listing, and holds
// its answer: the block's holder is the latest listed version that holds it and removed the first
// listed version after that, a carried listing counts for neither, and a read asked again makes
// no answer until the index's version moves.
func TestLatestHolderReadsEachListingsEntryAndHoldsItsAnswer(t *testing.T) {
	t.Parallel()
	kept := owedDecision("a", "Kept.")
	d := newOwedHistory(t, "HOLDER", kept+owedDecision("r", "Removed later."), kept, kept, kept, kept)
	d.list(t, 2, false, `[{"id": "a"}, {"id": "r"}]`)
	d.list(t, 3, true, `[{"id": "a"}]`)
	d.list(t, 4, false, `[{"id": "a"}]`)
	var texts VersionTexts
	ctx := context.Background()
	holds := func(wantHolder, wantRemoved int, answered uint64) {
		t.Helper()
		holder, removed, recorded, err := LatestHolder(ctx, d.database.Pool, &texts, d.artifact, "r", 5)
		if err != nil || !recorded || holder != wantHolder || removed != wantRemoved {
			t.Fatalf("block r is held through version %d and removed in %d, recorded %t, error %v, want %d and %d",
				holder, removed, recorded, err, wantHolder, wantRemoved)
		}
		if got := texts.Answered(); got != answered {
			t.Fatalf("the process made %d answers, want %d", got, answered)
		}
	}
	holds(2, 4, 1)
	holds(2, 4, 1)
	d.exec(t, `insert into document_indexed_versions (artifact_id, version) values ($1, 2)`, d.artifact)
	holds(2, 4, 2)
}

// stoppingQueryer is a store whose read's context stops right after its first record of a
// version's sums commits, as a client that stops waiting part way through a history stops it.
type stoppingQueryer struct {
	store.Queryer
	stop    context.CancelFunc
	records *int
}

func (s stoppingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !strings.Contains(sql, "insert into document_version_sums") {
		return s.Queryer.QueryRow(ctx, sql, args...)
	}
	row := s.Queryer.QueryRow(context.WithoutCancel(ctx), sql, args...)
	if *s.records++; *s.records == 1 {
		s.stop()
	}
	return row
}

// A read whose client stops waiting part way through an owed history keeps each version it read:
// the read answers the context's error, and the next read parses only the versions the first did
// not record, so a history longer than a client waits is still answered after enough tries.
func TestAStoppedReadKeepsTheVersionsItRead(t *testing.T) {
	t.Parallel()
	same := owedDecision("a", "Kept.")
	d := newOwedHistory(t, "STOPPED", same, same+"Two.\n", same+"Three.\n", same+"Four.\n")
	var texts VersionTexts
	stopped, stop := context.WithCancel(context.Background())
	defer stop()
	records := 0
	node := &model.GraphNode{ID: d.refKey + "#a", BlockID: "a", ChangedVersion: 4,
		Text: versionTextsOf(d.versions[4]).texts["a"], Parent: &model.NodeParent{Kind: "artifact", ID: d.artifact}}
	if err := KeepUnchangedVersion(stopped, stoppingQueryer{Queryer: d.database.Pool, stop: stop, records: &records}, &texts, node); !errors.Is(err, context.Canceled) {
		t.Fatalf("the read its client stopped answers error %v, want %v", err, context.Canceled)
	}
	if summed := d.summed(t); len(summed) != 1 || summed[0] != 2 || texts.Parses() != 1 {
		t.Fatalf("the stopped read recorded the sums of versions %v and parsed %d, want version 2 alone", summed, texts.Parses())
	}
	if got := d.read(t, d.database.Pool, &texts, "a", 4); got != 1 {
		t.Fatalf("the next read answers version %d, want 1", got)
	}
	if texts.Parses() != 3 {
		t.Fatalf("the two reads parsed %d versions in all, want each of versions 2 to 4 once", texts.Parses())
	}
}
