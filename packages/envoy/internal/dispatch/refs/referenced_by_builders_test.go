package refs

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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
		referencedByRemoval{`delete from text_links where from_kind = 'artifact' and from_id = $1::uuid`, []any{document}},
		referencedByRemoval{`delete from graph_nodes where kind = 'artifact' and id = (select ref_key from artifacts where id = $1::uuid)`, []any{document}},
		referencedByRemoval{`delete from artifact_versions where artifact_id = $1::uuid`, []any{document}},
		referencedByRemoval{`delete from artifacts where id = $1::uuid`, []any{document}},
	)
	return item
}

func referencedByWrittenTuples(tuples referencedByTuples) referencedByRemoval {
	return referencedByRemoval{`delete from graph_tuples where seq > $1 and seq <= $2`, []any{tuples.after, tuples.through}}
}

func referencedByHiddenNode(name string, hidden func(referencedByReader) bool, kind, id string) referencedByItem {
	return referencedByItem{name: name, hidden: hidden, removal: []referencedByRemoval{
		{`delete from graph_tuples where from_kind = $1 and from_id = $2`, []any{kind, id}},
		{`delete from graph_nodes where kind = $1 and id = $2`, []any{kind, id}},
	}}
}

func referencedByHiddenPost(kind ItemKind, item string) []referencedByRemoval {
	tables, _ := kind.tables()
	return []referencedByRemoval{
		{`delete from text_links where from_kind = $1 and from_id = $2::uuid`, []any{string(kind), item}},
		{`delete from ` + tables.blocks + ` where ` + tables.item + ` = $1::uuid`, []any{item}},
		{`delete from ` + tables.items + ` where id = $1::uuid`, []any{item}},
		{`delete from graph_nodes where kind = $1 and id = $2`, []any{string(kind), item}},
	}
}
