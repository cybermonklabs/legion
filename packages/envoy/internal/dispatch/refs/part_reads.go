package refs

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// namedPartSQL is one row with the item and the part that node, the address of a part of an item of the kind, names
// (ParseItemBlockNode). text_editions has no column for such an address. It is no row for any other text. Its offset
// computes them before a read compares them: under a row policy PostgreSQL searches an index only with a value that is
// already computed, and reads the whole table for a cast inside the comparison.
func namedPartSQL(kind ItemKind, node string) string {
	return `(select ` + store.CanonicalUUID(`split_part(substr(`+node+`, `+strconv.Itoa(len(kind)+2)+`), '#', 1)`) + ` as item,
			split_part(` + node + `, '#', 2) as part
		where starts_with(` + node + `, '` + string(kind) + `/') offset 0)`
}

// EditionTimeSQL is the time at which the edition, a row of text_editions, began. It has no time of its own where neither
// the old tables nor an event had one, and then the edition before it says when it was replaced.
func EditionTimeSQL(edition string) string {
	return `coalesce(` + edition + `.at, (select prior.replaced_at from text_editions prior
		where prior.comment_id = ` + edition + `.comment_id and prior.place < ` + edition + `.place order by prior.place desc limit 1))`
}

// partTimeSQL is the time of the edition that list, part_made or part_changed, names for the part b, a row of
// standingPartSQL, of lastPartSQL or of heldPartsSQL. It computes that number first, as namedPartSQL does the item.
func partTimeSQL(tables itemTables, list string) string {
	return `(select ` + EditionTimeSQL("dated") + ` from (select (b.edition).` + list + `[b.place] as number offset 0) step
		join text_editions dated on dated.` + tables.item + ` = b.item and dated.number = step.number)`
}

// standingPartSQL is one row for the part that node names while its item holds it: item, part, edition (the present row
// of text_editions), place (the part's place in the lists of that row, from 1), and gone and gone_at, which are null.
func standingPartSQL(tables itemTables, node string) string {
	return `(select named.item, named.part, held as edition, array_position(held.part_ids, named.part) as place,
			null::integer as gone, null::timestamptz as gone_at
		from ` + namedPartSQL(tables.kind, node) + ` named
		join text_editions held on held.` + tables.item + ` = named.item and held.words_in = 'item'
		where array_position(held.part_ids, named.part) is not null)`
}

// lastPartSQL is standingPartSQL also for a part that its item holds no more: edition is then the last that had the part,
// and gone and gone_at are the number and the time of the edition behind it.
func lastPartSQL(tables itemTables, node string) string {
	return `(select named.item, named.part, held.edition, array_position((held.edition).part_ids, named.part) as place,
			behind.number as gone, behind.at as gone_at
		from ` + namedPartSQL(tables.kind, node) + ` named
		cross join lateral (
			select one as edition from text_editions one
			where one.` + tables.item + ` = named.item and one.number is not null and array_position(one.part_ids, named.part) is not null
			order by one.number desc limit 1
		) held
		left join lateral (
			select later.number, ` + EditionTimeSQL("later") + ` as at from text_editions later
			where later.` + tables.item + ` = named.item and later.number > (held.edition).number
			order by later.number limit 1
		) behind on true)`
}

// everHolderSQL is one row with the item that holds, or held, the part that node names.
func everHolderSQL(tables itemTables, node string) string {
	return `(select named.item from ` + namedPartSQL(tables.kind, node) + ` named
		where exists (select from text_editions source_block
			where source_block.` + tables.item + ` = named.item and array_position(source_block.part_ids, named.part) is not null))`
}

// heldPartsSQL is standingPartSQL of each part that the items hold whose uuid passes itemIs, the tail of a test.
func heldPartsSQL(tables itemTables, itemIs string) string {
	return `(select held.` + tables.item + ` as item, part.id as part, held as edition, part.place::integer as place
		from text_editions held cross join unnest(held.part_ids) with ordinality part (id, place)
		where held.` + tables.item + itemIs + ` and held.words_in = 'item')`
}

// partNodeSQL is the address of the part b, a row of standingPartSQL or of heldPartsSQL.
func partNodeSQL(kind ItemKind) string {
	return `'` + string(kind) + `/' || b.item || '#' || b.part`
}

// partTies is the edge of each of parts, rows of standingPartSQL or of heldPartsSQL, to its item, as rows g of graph_ties.
// A read takes them beside the view and leaves out the view's own, which come from comment_blocks and ask_blocks: the view is
// read by the address of a node, and no index of text_editions has the address of a part.
func partTies(tables itemTables, parts string) string {
	return `(select '` + tables.kind.BlockKind() + `', ` + partNodeSQL(tables.kind) + `, 'part_of', '` + string(tables.kind) + `', b.item::text,
			coalesce(` + partTimeSQL(tables, "part_made") + `, ` + EditionTimeSQL("(b.edition)") + `, t.created_at), null::bigint, null::text
			from ` + parts + ` b join ` + tables.items + ` t on t.id = b.item
		) g (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq, dependency_kind)`
}

// partKind is the tables of the item kind whose parts have the node kind.
func partKind(nodeKind string) (itemTables, bool) {
	for _, kind := range itemKinds {
		if kind.BlockKind() == nodeKind {
			tables, _ := kind.tables()
			return tables, true
		}
	}
	return itemTables{}, false
}

// presentEditionSQL is the number of the present edition of the item, and 0 for one that no index has read.
func presentEditionSQL(tables itemTables, item string) string {
	return `coalesce((select present.number from text_editions present
		where present.` + tables.item + ` = ` + item + ` and present.words_in = 'item'), 0)`
}

// notDeletedSQL is whether the author of the item, a row of the kind, left it standing. A delete takes no words out of
// text_editions, so each read of a part's words asks it.
func notDeletedSQL(kind ItemKind, alias string) string {
	if kind == ItemAsk {
		return `true`
	}
	return alias + `.deleted_at is null`
}

// wholeBodySQL is the whole text of the item, a row of the kind, and null for a question, which has no text to cut.
func wholeBodySQL(kind ItemKind, alias string) string {
	if kind == ItemComment {
		return alias + `.body`
	}
	return `null::text`
}

// cutAnew is the part at place, from 1, of a comment whose words changed after its present edition was made. The places
// in that edition are those of other words, so the body is cut as the next index will cut it.
func cutAnew(body string, place int) string {
	if blocks := itemblocks.Split(body); place >= 1 && place <= len(blocks) {
		return blocks[place-1].Text
	}
	return ""
}

// PresentCommentsFrom joins the present edition of each comment, e, to the comment, c, while that has the words of the
// edition. text_edition_words says the same of one edition, but runs a statement of its own at each call. The comment is
// that of now, also in a statement that reads a past time.
const PresentCommentsFrom = `text_editions e join public.comments c
		on c.id = e.comment_id and e.words_in = 'item' and text_edition_sum(c.body) = e.text_sha256`

const askedParts = `(select distinct unnest($1::text[]) as node_id) asked`

// presentWordsSQL is the table present_words of a statement over askedParts: the words of each comment that they name, read
// and summed once however many of its parts are asked for. It has no row for a comment that changed after its edition.
func presentWordsSQL() string {
	return `with present_words as materialized (
			select e.comment_id as item, c.body || '' as words from ` + PresentCommentsFrom + `
			where e.comment_id in (select named.item from ` + askedParts + ` cross join lateral ` + namedPartSQL(ItemComment, "asked.node_id") + ` named)
		)`
}

const (
	presentWordsJoin = `left join present_words on present_words.item = b.item`
	presentPart      = `substr(present_words.words, (b.edition).part_from[b.place] + 1, (b.edition).part_to[b.place] - (b.edition).part_from[b.place])`
)

// partSaidSQL is the words of the part of b, a row of standingPartSQL or lastPartSQL whose item is the row alias, and null
// where nobody knows them. A comment with the words of that edition is cut here, for the cost that PresentCommentsFrom names.
// A question's row gives the words of each part that it holds now, also after a change that no index has read, as cutAnew
// does for a comment.
func partSaidSQL(kind ItemKind, alias string) string {
	const said = `text_edition_part_words(b.edition, b.place)`
	if kind != ItemComment {
		return `case when (b.edition).words_in = 'item' then (
				select now_said.words[b.place] from (select text_edition_ask_words(` + alias + `.question, ` + alias + `.options, ` + alias + `.answer) as words offset 0) now_said
				where cardinality(now_said.words) = cardinality((b.edition).part_ids))
			else ` + said + ` end`
	}
	return `case when (b.edition).words_in = 'item' and text_edition_sum(` + alias + `.body) = (b.edition).text_sha256
			then substr(` + alias + `.body, (b.edition).part_from[b.place] + 1, (b.edition).part_to[b.place] - (b.edition).part_from[b.place])
			else ` + said + ` end`
}

// partWords is the words of a part as a statement reads them: what the edition says, or else the part cut from body,
// where the statement gives one. known is false where neither says them.
func partWords(said, body *string, place int) (words string, known bool) {
	switch {
	case said != nil:
		return *said, true
	case body != nil:
		words = cutAnew(*body, place)
		return words, words != ""
	}
	return "", false
}

// shownPart is words, those of a part of a comment that author wrote, as who reads them.
func shownPart(who model.Actor, author []byte, words string) (string, error) {
	if who.Viewer == nil {
		return "", ErrNoViewer
	}
	wrote, err := writerOf(author)
	if err != nil {
		return "", err
	}
	return ShownCommentBody(*who.Viewer, wrote, words), nil
}

// readPartTexts reads the words of each part that nodes, addresses of parts of the kind, name while its item holds it.
// It leaves out a part of a deleted comment, and one whose words nobody knows.
func readPartTexts(ctx context.Context, q store.Queryer, kind ItemKind, nodes []string, where string, each func(node string, author []byte, words string) error) error {
	tables, err := kind.tables()
	if err != nil {
		return err
	}
	with, join, said, body := "", "", partSaidSQL(kind, "t"), `null::text`
	if kind == ItemComment {
		with, join, said, body = presentWordsSQL(), presentWordsJoin, presentPart, `t.body`
	}
	rows, err := q.Query(ctx, with+`
		select asked.node_id, b.place, said.words, case when said.words is null then `+body+` end, t.author
		from `+askedParts+`
		cross join lateral `+standingPartSQL(tables, "asked.node_id")+` b
		join `+tables.items+` t on t.id = b.item
		`+join+`
		cross join lateral (select `+said+` as words offset 0) said
		where `+notDeletedSQL(kind, "t")+where, nodes)
	if err != nil {
		return fmt.Errorf("read the texts of %s blocks: %w", string(kind), err)
	}
	var node string
	var place int
	var stated, whole *string
	var author []byte
	if _, err := pgx.ForEachRow(rows, []any{&node, &place, &stated, &whole, &author}, func() error {
		if words, known := partWords(stated, whole, place); known {
			return each(node, author, words)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the texts of %s blocks: %w", string(kind), err)
	}
	return nil
}
