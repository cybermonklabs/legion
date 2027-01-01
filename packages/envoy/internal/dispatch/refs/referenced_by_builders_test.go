package refs

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	after := s.lastTupleSeq()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []pmdoc.BlockOffset
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, pmdoc.BlockOffset{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, versions.HeadForm, document, version, at, markdown, blocks, located, nil, referencedByOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, graphstore.NoEvent); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", version, document, err)
	}
	s.written[document] = append(s.written[document], referencedByTuples{after: after, through: s.lastTupleSeq()})
}

func (s *referencedBySeed) lastTupleSeq() int64 {
	s.t.Helper()
	var seq int64
	if err := s.tx.QueryRow(s.ctx, `select coalesce(max(seq), 0) from graph_tuples`).Scan(&seq); err != nil {
		s.t.Fatalf("read the last tuple's seq: %v", err)
	}
	return seq
}

type referencedByItem struct {
	name    string
	hidden  func(reader referencedByReader) bool
	removal []referencedByRemoval
}

type referencedByRemoval struct {
	sql  string
	args []any
}

type referencedByTuples struct{ after, through int64 }

func reservedForAlice(reader referencedByReader) bool { return reader.who != privateAuthor }

func readsPRIVNot(reader referencedByReader) bool {
	return !reader.viewer.All && !slices.Contains(reader.viewer.Sees, "PRIV")
}

func referencedByHiddenDocument(name string, hidden func(referencedByReader) bool, document string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByWrittenTuples(tuples))
	}
	item.removal = append(item.removal,
		referencedByRemoval{`delete from refs where from_kind = 'artifact' and from_id = $1`, []any{document}},
		referencedByRemoval{`delete from graph_nodes where kind = 'artifact' and id = (select ref_key from artifacts where id = $1::uuid)`, []any{document}},
		referencedByRemoval{`delete from artifact_versions where artifact_id = $1::uuid`, []any{document}},
		referencedByRemoval{`delete from artifacts where id = $1::uuid`, []any{document}},
	)
	return item
}

func referencedByWrittenTuples(tuples referencedByTuples) referencedByRemoval {
	return referencedByRemoval{`
		delete from graph_tuples t where t.seq > $1 and t.seq <= $2 and ` + referencedByAttributed("t"), []any{tuples.after, tuples.through}}
}

func referencedByAttributed(tuple string) string {
	writtenAt := func(writer string) string {
		return writer + `.node_kind = 'block' and ` + writer + `.node_address = ` + tuple + `.from_id and ` + writer + `.kind = ` + tuple + `.kind
			and ` + writer + `.to_kind = ` + tuple + `.to_kind and ` + writer + `.to_id = ` + tuple + `.to_id and ` + writer + `.created_at = ` + tuple + `.at`
	}
	return `(` + tuple + `.from_kind <> 'block' or ` + tuple + `.source_event <> 0 or ` + tuple + `.asserted and exists (select 1 from block_refs writer
		where ` + writtenAt("writer") + ` and (writer.source_seq is not distinct from ` + tuple + `.legacy_source_seq
			or (writer.source_seq is null or ` + tuple + `.legacy_source_seq is null) and not exists (select 1 from block_refs exact
				where ` + writtenAt("exact") + ` and exact.source_seq is not distinct from ` + tuple + `.legacy_source_seq))))`
}

func referencedByHiddenNode(name string, hidden func(referencedByReader) bool, kind, id string) referencedByItem {
	return referencedByItem{name: name, hidden: hidden, removal: []referencedByRemoval{
		{`delete from refs where from_kind = $1 and from_id = $2`, []any{kind, id}},
		{`delete from graph_tuples where from_kind = $1 and from_id = $2`, []any{kind, id}},
		{`delete from graph_nodes where kind = $1 and id = $2`, []any{kind, id}},
	}}
}

func referencedByHiddenItemLinks(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return []referencedByRemoval{{`delete from ` + tables.refs + ` where ` + tables.item + ` = $1::uuid`, []any{item}}}
}

func referencedByHiddenItemBlocks(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return append(referencedByHiddenItemLinks(kind, item),
		referencedByRemoval{`delete from ` + tables.blocks + ` where ` + tables.item + ` = $1::uuid`, []any{item}})
}

func referencedByHiddenPost(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return append(referencedByHiddenItemBlocks(kind, item),
		referencedByRemoval{`delete from refs where from_kind = $1 and from_id = $2`, []any{string(kind), item}},
		referencedByRemoval{`delete from ` + tables.items + ` where id = $1::uuid`, []any{item}},
		referencedByRemoval{`delete from graph_nodes where kind = $1 and id = $2`, []any{string(kind), item}})
}
