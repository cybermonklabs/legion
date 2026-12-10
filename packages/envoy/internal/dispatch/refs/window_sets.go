package refs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file is where an owner's windows meet the vector sets (dispatch://INFRA-5538, migration
// 20261130135509_embedding_sets). The embeddings table holds the set main reads, text version 1,
// and owes an owner its windows through the owner's windows_owed_at. Every other set lives in
// embedding_set_rows and owes an owner its windows through a mark in embedding_windows_owed: one
// mark per set and owner, with a generation that each new mark of the owner takes again. The
// trigger on the four state tables marks an owner for every live set of the new store whenever a
// write sets its windows_owed_at, whichever build made the write; a retitle, a rename and the
// backfill at a set's registration mark owners windows_owed_at says nothing of
// (embedding_windows_owe_issue, api's renameArtifactTo, MarkSetWindowOwners).
//
// One write of an owner's windows (windowsStatement) writes every set that is owed them: the
// embeddings store's set as main writes it, and each set of the new store holding a mark of the
// owner when the writer's read step read it (readWindowTargets), at that set's text version. It
// deletes exactly the marks it read, by generation, so a mark made after the read is left for the
// next write.

// owedSet is one set of the new store that held a mark of an owner when a window writer's read
// step read it: the set, the text version its windows embed, and the generation of the mark read,
// which the write deletes and which no later mark of the owner holds.
type owedSet struct {
	id         int64
	version    itemblocks.TextVersion
	generation int64
}

// windowTargets is the sets one write of an owner's windows writes (windowsStatement).
type windowTargets struct {
	// embeddings is the embeddings store's set, written at text version 1 exactly as main writes
	// it: its windows, the delete of those it no longer has, the stamp of the state the blocks are
	// in and the clear of windows_owed_at (blockState).
	embeddings bool
	// sets is each set of the new store that held a mark of the owner when the read step read it,
	// in the order of their ids.
	sets []owedSet
	// everySet is every set of the new store whatever marks it holds, and every mark of the owner:
	// the delete of a post (TombstoneItem), whose windows are none in every set, so it needs no
	// read of which sets are owed them. It writes no window of the new store.
	everySet bool
}

// textVersions is every text version a window is embedded at, in order of their numbers; a
// windowWrite holds the windows of the version numbered n at index n-1.
var textVersions = [...]itemblocks.TextVersion{itemblocks.TextOne, itemblocks.TextTwo}

// embeds reports whether a set the targets name embeds the owner's windows at version: the
// embeddings store's set at text version 1, a set of the new store at its own.
func (t windowTargets) embeds(version itemblocks.TextVersion) bool {
	if t.embeddings && version == itemblocks.TextOne {
		return true
	}
	for _, set := range t.sets {
		if set.version == version {
			return true
		}
	}
	return false
}

// owedSetsQuery is the read step's one read of which sets are owed one owner's windows: whether the
// owner's own windows_owed_at is set, which owedQuery reads with $3 the owner's id, and each live
// set of the new store holding a mark of the owner (kind $1, owner key $2), with the set's text
// version and the mark's generation, in the order of the sets' ids. It answers one row whatever it
// finds, and it reads through embedding_windows_owed_owner, whose key is the kind and the owner key.
func owedSetsQuery(owedQuery string) string {
	return `
		select coalesce((` + owedQuery + `), false),
		       coalesce(array_agg(m.set_id order by m.set_id), '{}'),
		       coalesce(array_agg(s.text_version order by m.set_id), '{}'),
		       coalesce(array_agg(m.generation order by m.set_id), '{}')
		from embedding_windows_owed m
		join embedding_sets s on s.id = m.set_id and s.store = 'embedding_set_rows' and s.dropped_at is null
		where m.kind = $1 and m.owner_key = $2`
}

// readWindowTargets reads which sets are owed the windows of owner ownerKey of kind kind (whose
// own id, for owedQuery, is ownerID): each live set of the new store holding a mark of it, and the
// embeddings store's set unless the owner is owed its windows for its marks alone, which is a
// mark held and no windows_owed_at. Such an owner is one the embeddings store holds the windows of
// already, marked by the backfill of a new set, a retitle, a rename, or a write whose
// windows_owed_at a build before this one cleared (DocumentsMarkedWindows, ItemsMarkedWindows):
// main would write nothing for it, and a write of the embeddings store's set now would change its
// texts, since a retitle or a rename moves the context of main's text too. Every other call writes
// the embeddings store's set as main does, the window arm's of an owner windows_owed_at lists and
// a caller's that writes an owner's windows whether or not they are owed (the seed) alike.
//
// It is a read that takes no lock and writes nothing, so it gives the transaction no id, and the
// caller holds the owner's lock, which every writer of windows_owed_at takes, so what it reads of
// that marker stands to the write. A mark can still be made after it, by a retitle, which takes
// no owner lock of the issue's items and documents: the write deletes only the generations read
// here, and such a mark stays for the next write.
func readWindowTargets(ctx context.Context, q store.Queryer, kind, ownerKey, owedQuery, ownerID string) (windowTargets, error) {
	var owed bool
	var ids, generations []int64
	var versions []int16
	if err := q.QueryRow(ctx, owedSetsQuery(owedQuery), kind, ownerKey, ownerID).Scan(&owed, &ids, &versions, &generations); err != nil {
		return windowTargets{}, fmt.Errorf("read the vector sets owed the windows of %s %s: %w", kind, ownerKey, err)
	}
	targets := windowTargets{embeddings: owed || len(ids) == 0, sets: make([]owedSet, len(ids))}
	for i, id := range ids {
		version, err := itemblocks.TextVersionOf(int(versions[i]))
		if err != nil {
			return windowTargets{}, fmt.Errorf("read the vector sets owed the windows of %s %s: set %d: %w", kind, ownerKey, id, err)
		}
		targets.sets[i] = owedSet{id: id, version: version, generation: generations[i]}
	}
	return targets, nil
}

// windowWrite is one write of an owner's windows as its read step leaves it, which write sends as
// one statement (windowsStatement): the owner, the sets it writes, the owner's windows at each text
// version one of those sets embeds, and the query that stamps the embeddings store's windows and
// clears windows_owed_at (blockState). windows holds the windows of the version numbered n at
// index n-1 and nil at a version no set embeds; every version's windows share their ids and
// covers, which the blocks alone decide (itemblocks.Windows).
type windowWrite struct {
	kind, ownerKey string
	targets        windowTargets
	windows        [len(textVersions)][]itemblocks.Window
	state          blockState
}

// ids is the id of each of the owner's windows, "<owner key>#<its id suffix>", the same at every
// text version: the ids of the first version the write holds windows of, and none, as an empty
// array and never a null, which the statement's `id <> all(...)` would read as unknown.
func (w windowWrite) ids() []string {
	for _, windows := range w.windows {
		if windows != nil {
			ids := make([]string, len(windows))
			for i, window := range windows {
				ids[i] = w.ownerKey + "#" + window.IDSuffix
			}
			return ids
		}
	}
	return []string{}
}

// write sends the write's one statement in the caller's transaction (windowsStatement). It is the
// last statement of the transaction that sends it, and everything it writes was decided before
// it, so the transaction takes its transaction id here and holds it only to the commit
// (WriteDocumentWindows, WriteItemWindows).
func (w windowWrite) write(ctx context.Context, tx pgx.Tx) error {
	statement, args, err := windowsStatement(w)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return fmt.Errorf("write the windows of %s %s: %w", w.kind, w.ownerKey, err)
	}
	return nil
}

// queue is write's one statement queued on a write phase's batch, for a writer that decides the
// windows before it writes anything and sends its writes as one batch: the delete of a post, whose
// item is left with no block and so with no window (TombstoneItem).
func (w windowWrite) queue(b *store.WriteBatch) error {
	statement, args, err := windowsStatement(w)
	if err != nil {
		return err
	}
	b.Queue(fmt.Sprintf("write the windows of %s %s", w.kind, w.ownerKey), statement, args...)
	return nil
}

// windowPayload is windows as the window statement reads them through jsonb_to_recordset: each
// window's id suffix, its text and the blocks it covers, an empty array for none.
func windowPayload(kind, ownerKey string, windows []itemblocks.Window) ([]byte, error) {
	type row struct {
		Suffix string   `json:"suffix"`
		Text   string   `json:"text"`
		Covers []string `json:"covers"`
	}
	rows := make([]row, len(windows))
	for i, window := range windows {
		rows[i] = row{Suffix: window.IDSuffix, Text: window.Text, Covers: window.Covers}
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, fmt.Errorf("encode the windows of %s %s: %w", kind, ownerKey, err)
	}
	return payload, nil
}

// DocumentsMarkedWindows lists at most limit documents in artifact id order past after (empty:
// from the start) that a live set of the new store is owed the windows of and whose
// windows_owed_at is not set, for the block-index tick's window arm, beside the documents
// DocumentsOwedWindows lists by that marker. Such a document is one the embeddings store holds
// the windows of already: marked by the backfill of a new set (MarkSetWindowOwners) or a rename
// (api's renameArtifactTo, embedding_window_owners_of_document), or marked by the trigger on a
// write whose windows_owed_at a build before this one cleared when it wrote the embeddings store
// alone. A document windows_owed_at marks is DocumentsOwedWindows', whose write writes the marked
// sets too, so this read leaves it out and no document is listed twice.
//
// The arm windows a listed document as it windows every other (docs.windowDocument), and the
// write reads that it is owed its windows for its marks alone, so it writes the marked sets and no
// window of the embeddings store (readWindowTargets).
func DocumentsMarkedWindows(ctx context.Context, q store.Queryer, after string, limit int) ([]string, error) {
	documents, err := loadSourceIDs(ctx, q, documentsMarkedWindowsQuery, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list the documents a vector set is owed the windows of: %w", err)
	}
	return documents, nil
}

// documentsMarkedWindowsQuery is the statement DocumentsMarkedWindows sends: $1 is the owner key
// its batch starts after and $2 the most documents it answers. It walks embedding_windows_owed
// through embedding_windows_owed_owner, whose key is the kind and the owner key, in the order the
// batch pages by, one owner per group of its marks; the document's own row says whether
// windows_owed_at is set, and the catalog whether a mark's set is live, so a mark of a set being
// dropped lists nothing. A mark's owner always has its row, since the mark goes with it
// (embedding_windows_forget).
const documentsMarkedWindowsQuery = `
	select m.owner_key from embedding_windows_owed m
	join document_block_versions v on v.artifact_id = m.owner_key::uuid
	where m.kind = '` + DocumentWindowKind + `' and m.owner_key > $1
	  and v.windows_owed_at is null
	  and exists (
		select 1 from embedding_sets s
		where s.id = m.set_id and s.store = 'embedding_set_rows' and s.dropped_at is null
	  )
	group by m.owner_key
	order by m.owner_key limit $2`

// ItemsMarkedWindows lists the id of at most limit comments, messages or asks of kind, in id order
// past after (empty: from the start), that a live set of the new store is owed the windows of and
// whose windows_owed_at is not set, for the block-index tick's window arm: it is to
// ItemsOwedWindows what DocumentsMarkedWindows is to DocumentsOwedWindows, for the marks of the
// backfill, of a retitle (embedding_windows_owe_issue) and of a rename, and those a build before
// this one left when it cleared windows_owed_at. The arm windows a listed item as it windows every
// other (docs.windowItem, WriteItemWindows), which writes the marked sets alone.
func ItemsMarkedWindows(ctx context.Context, q store.Queryer, kind ItemKind, after string, limit int) ([]string, error) {
	tables, err := kind.tables()
	if err != nil {
		return nil, err
	}
	items, err := loadSourceIDs(ctx, q, itemsMarkedWindowsQuery(kind, tables), kind.WindowOwnerKey(after), limit)
	if err != nil {
		return nil, fmt.Errorf("list the %ss a vector set is owed the windows of: %w", kind, err)
	}
	return items, nil
}

// itemsMarkedWindowsQuery is the statement ItemsMarkedWindows sends for kind, whose tables are
// tables, read as documentsMarkedWindowsQuery reads the documents': $1 is the owner key its batch
// starts after ("<kind>/<id>", or "<kind>/" from the start, which every owner key of the kind
// follows) and $2 the most items it answers. It answers each item's id, the owner key past its
// kind's prefix.
func itemsMarkedWindowsQuery(kind ItemKind, tables itemTables) string {
	return `
		select split_part(m.owner_key, '/', 2) from embedding_windows_owed m
		join ` + tables.state + ` s on s.` + tables.item + ` = split_part(m.owner_key, '/', 2)::uuid
		where m.kind = '` + kind.WindowKind() + `' and m.owner_key > $1
		  and s.windows_owed_at is null
		  and exists (
			select 1 from embedding_sets e
			where e.id = m.set_id and e.store = 'embedding_set_rows' and e.dropped_at is null
		  )
		group by m.owner_key
		order by m.owner_key limit $2`
}

// markedOwners is one kind of owner the backfill of a new set marks (MarkSetWindowOwners): its
// window kind and the statement that marks one page of its owners.
type markedOwners struct {
	kind, page string
}

// setOwnerPages is the backfill's page statement for each kind of owner, in the order the window
// arm serves them: the documents, then the comments, the messages and the asks.
//
// Each takes the next $3 owners past $2 in the order of their state table's key that the window
// arm would take, by the arm's own predicate (DocumentsOwedWindows, ItemsOwedWindows: a document
// indexed at a version or holding a block, an item whose state row holds a sum or that holds a
// current block), and marks each for set $1. The set is new, so it holds the windows of none of
// them, whatever the embeddings store holds. It inserts them in the mark order every statement
// takes marks in, (set_id, kind, owner_key) (migration 20261130135509's header,
// embedding_windows_owed): the set and the kind are the page's, so it orders by the owner key, as
// text, where the page itself walks the state table's uuid key. A mark already there is left as it
// stands (on conflict do nothing), so a second run rewrites nothing it marked and keeps the
// generation of a mark a write made, which a window write that read it is about to delete. It
// answers how many owners the page took, how many it marked, and the last owner's id, where the
// next page starts.
//
// The page takes each owner's state row FOR KEY SHARE, which is what keeps it from marking an
// owner that is gone. The delete of an owner takes that row FOR UPDATE and its marks with it
// (embedding_windows_forget), and a delete committed after this statement's snapshot is one the
// insert cannot see and the forget cannot have deleted: the mark would be left for an owner no
// window arm lists, since each arm joins the state row, and no write could ever clear it, so the
// set would never be recorded filled (vectorsets' recordFilled) and never moved to. With the
// lock the two are ordered: either the delete waits for this page and takes the mark it made, or
// this page waits for the delete and, under READ COMMITTED, finds the row gone and marks nothing.
// KEY SHARE is the weakest lock that a delete conflicts with, and no update of the state row
// does: a window write clears windows_owed_at on the row while a page holds it, as it does now.
func setOwnerPages() []markedOwners {
	pages := []markedOwners{{
		kind: DocumentWindowKind,
		page: `
			with page as materialized (
				select v.artifact_id as id from document_block_versions v
				left join lateral (
					select 1 from document_blocks b where b.artifact_id = v.artifact_id limit 1
				) held (block) on true
				where v.artifact_id > $2::uuid
				  and (v.version is not null or held.block is not null)
				order by v.artifact_id limit $3
				for key share of v
			),
			marked as (
				insert into embedding_windows_owed (set_id, kind, owner_key)
				select $1, '` + DocumentWindowKind + `', p.id::text as owner_key from page p
				order by owner_key
				on conflict (set_id, kind, owner_key) do nothing
				returning 1
			)
			select (select count(*) from page), (select count(*) from marked),
			       (select p.id::text from page p order by p.id desc limit 1)`,
	}}
	for _, kind := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
		// The kinds are this package's own, so tables cannot fail.
		tables, _ := kind.tables()
		pages = append(pages, markedOwners{
			kind: kind.WindowKind(),
			page: `
				with page as materialized (
					select s.` + tables.item + ` as id from ` + tables.state + ` s
					left join lateral (
						select 1 from ` + tables.blocks + ` b
						where b.` + tables.item + ` = s.` + tables.item + ` and b.position is not null
						limit 1
					) held (block) on true
					where s.` + tables.item + ` > $2::uuid
					  and (s.body_sha256 is not null or held.block is not null)
					order by s.` + tables.item + ` limit $3
					for key share of s
				),
				marked as (
					insert into embedding_windows_owed (set_id, kind, owner_key)
					select $1, '` + kind.WindowKind() + `', '` + string(kind) + `/' || p.id::text as owner_key from page p
					order by owner_key
					on conflict (set_id, kind, owner_key) do nothing
					returning 1
				)
				select (select count(*) from page), (select count(*) from marked),
				       (select p.id::text from page p order by p.id desc limit 1)`,
		})
	}
	return pages
}

// MarkSetWindowOwners marks, for set setID of the new store, every owner the window arm would
// take for it, batch owners of a kind to a statement (setOwnerPages), and answers how many it
// marked. It is the backfill a set takes at its registration (vectorsets.MarkOwners), whatever
// its text version: a set at text version 1 of another model or size is owed every window as a
// set at text version 2 is, so a set is never filled before every owner is windowed in it.
//
// Each page is a statement of its own on q, committed as it ends, so no mark it writes waits on
// the next page and a window write that meets one of its marks waits for that page alone. An
// owner written while it runs is marked by the trigger on the state tables, since the set's
// catalog row is committed before it starts; one that the block index reaches later, which the
// arm would not take now, is marked by that trigger when the index sets its windows_owed_at.
func MarkSetWindowOwners(ctx context.Context, q store.Queryer, setID int64, batch int) (int64, error) {
	var marked int64
	for _, owners := range setOwnerPages() {
		after := ""
		for {
			var taken, inserted int64
			var last *string
			if err := q.QueryRow(ctx, owners.page, setID, uuidAfter(after), batch).Scan(&taken, &inserted, &last); err != nil {
				return marked, fmt.Errorf("mark the %s owners of vector set %d owed their windows past %q: %w", owners.kind, setID, after, err)
			}
			marked += inserted
			if taken < int64(batch) || last == nil {
				break
			}
			after = *last
		}
	}
	return marked, nil
}
