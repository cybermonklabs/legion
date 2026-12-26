package refs

import (
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *referencedBySeed) documentWithID(id, issue, slug string, at time.Time) string {
	s.t.Helper()
	execFixture(s.t, s.tx, "create document "+slug+" as "+id, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1::uuid, $2, 'ACME', $3, $3, 'doc', '{"kind":"user","id":"alice"}', $4)`, id, issue, slug, at)
	return id
}

func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	s.indexBlockLinks(document, version, at, nil, nil, paragraphs)
}

func (s *referencedBySeed) indexedNamedBlockLinks(document string, version int, at time.Time, ids []string, paragraphs ...string) {
	s.t.Helper()
	s.indexBlockLinks(document, version, at, nil, ids, paragraphs)
}

func (s *referencedBySeed) causedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	s.causedNamedBlockLinks(document, version, at, nil, paragraphs...)
}

func (s *referencedBySeed) causedNamedBlockLinks(document string, version int, at time.Time, ids []string, paragraphs ...string) {
	s.t.Helper()
	issue := scanFixture(s.t, s.tx, "read the issue of "+document, `select issue_key from artifacts where id = $1::uuid`, document)
	written := model.Event{IssueKey: &issue, Type: "artifact.version", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"artifact_id": document, "version": map[string]any{"number": version}}}
	if version == 1 {
		written.Type, written.Payload = "artifact.created", map[string]any{"artifact": map[string]any{"id": document}}
	}
	s.indexBlockLinks(document, version, at, &written, ids, paragraphs)
}

func (s *referencedBySeed) issueCreatedBlockLinks(document string, at time.Time, paragraphs ...string) {
	s.t.Helper()
	issue := scanFixture(s.t, s.tx, "read the issue of "+document, `select issue_key from artifacts where id = $1::uuid`, document)
	s.indexBlockLinks(document, 1, at, &model.Event{IssueKey: &issue, Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"key": issue, "primary_artifact_id": document}}, nil, paragraphs)
}

func (s *referencedBySeed) indexBlockLinks(document string, version int, at time.Time, written *model.Event, ids, paragraphs []string) {
	s.t.Helper()
	after := s.lastTupleSeq()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		id := "b" + strconv.Itoa(index+1)
		if ids != nil {
			id = ids[index]
		}
		blocks = append(blocks, model.ArtifactBlock{ID: id, Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, versions.HeadForm, document, version, at, markdown, blocks, located, nil, referencedByOrigins, TypedFacts{})
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	event := graphstore.NoEvent
	if written != nil {
		if err := store.RunWrite(s.ctx, s.tx, func(b *store.WriteBatch) error {
			if err := events.NewBroker().QueueAppend(b, *written, func(model.Event) {}); err != nil {
				return err
			}
			QueueStamp(b, "artifact", document)
			return nil
		}); err != nil {
			s.t.Fatalf("append the event of version %d of %s: %v", version, document, err)
		}
		event = graphstore.LatestEvent
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, event); err != nil {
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

func (s *referencedBySeed) indexedDocument(issue, slug string, at time.Time, paragraphs ...string) (string, string) {
	s.t.Helper()
	id, refKey := s.document(issue, slug, at)
	s.indexedBlockLinks(id, 1, at, paragraphs...)
	return id, refKey
}

func (s *referencedBySeed) sourceMention(issue, documentIssue string, minute int) {
	s.t.Helper()
	source, _ := s.indexedDocument(documentIssue, "source-md", s.at(minute), "A source note[^1].\n", "[^1]: The source note.\n")
	execFixture(s.t, s.tx, "cite "+issue+" in source-md's text, its excerpt cut from block b1", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', $2, 'mentions', $3, 'b1', 'A source note[^1].', 1)`, source, issue, s.at(minute))
}

func (s *referencedBySeed) reserveDocument(document string) referencedByItem {
	s.t.Helper()
	refKey := scanFixture(s.t, s.tx, "read the ref_key of "+document, `select ref_key from artifacts where id = $1::uuid`, document)
	reserveForAuthor(s.t, s.tx, graphstore.KindArtifact, refKey)
	return referencedByHiddenDocument("the document "+refKey+" reserved for alice", reservedForAlice, document, s.written[document]...)
}

func (s *referencedBySeed) reserveBlock(document, blockID string) referencedByItem {
	s.t.Helper()
	address := scanFixture(s.t, s.tx, "read the address of block "+blockID+" of "+document, `
		select coalesce(node_address, node_id) from document_blocks where artifact_id = $1::uuid and block_id = $2`, document, blockID)
	reserveForAuthor(s.t, s.tx, BlockNodeKind, address)
	execFixture(s.t, s.tx, "make alice the author of "+address, `
		update graph_nodes set made_by = '{"kind":"user","id":"alice"}' where kind = 'block' and id = $1`, address)
	return referencedByHiddenBlock("the block "+address+" reserved for alice", reservedForAlice, document, blockID, s.written[document]...)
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

func referencedByHiddenDocument(name string, hidden func(referencedByReader) bool, document string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByWrittenTuples(tuples))
	}
	item.removal = append(item.removal,
		referencedByRemoval{`
			update comments set anchor = anchor - 'artifact_id'
			where anchor->>'artifact_id' = $1 and not exists (
				select 1 from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key
				where a.id = $1::uuid and n.visibility = 'author')`, []any{document}},
		referencedByRemoval{`
			update asks set anchor = anchor - 'artifact_id'
			where anchor->>'artifact_id' = $1 and not exists (
				select 1 from artifacts a join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key
				where a.id = $1::uuid and n.visibility = 'author')`, []any{document}},
		referencedByRemoval{`delete from refs where from_kind = 'artifact' and from_id = $1`, []any{document}},
		referencedByRemoval{`
			delete from graph_nodes where kind = 'artifact' and id = (select ref_key from artifacts where id = $1::uuid)
			and visibility <> 'author'`, []any{document}},
		referencedByRemoval{`delete from artifact_versions where artifact_id = $1::uuid`, []any{document}},
		referencedByRemoval{`delete from document_blocks where artifact_id = $1::uuid`, []any{document}},
		referencedByRemoval{`
			delete from artifacts where id = $1::uuid and not exists (
				select 1 from graph_nodes n where n.kind = 'artifact' and n.id = artifacts.ref_key and n.visibility = 'author')`, []any{document}},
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

func referencedByHiddenBlock(name string, hidden func(referencedByReader) bool, document, blockID string, written ...referencedByTuples) referencedByItem {
	item := referencedByItem{name: name, hidden: hidden}
	for _, tuples := range written {
		item.removal = append(item.removal, referencedByRemoval{`
			delete from graph_tuples t
			where t.from_kind = 'block' and substr(t.from_id, strpos(t.from_id, '#') + 1) = $1
			  and t.seq > $2 and t.seq <= $3 and ` + referencedByAttributed("t"), []any{blockID, tuples.after, tuples.through}})
	}
	item.removal = append(item.removal,
		referencedByRemoval{`
			update graph_nodes n set visibility = 'project' from document_blocks d
			where d.artifact_id = $1::uuid and d.block_id = $2 and n.kind = 'block' and n.id = coalesce(d.node_address, d.node_id)`, []any{document, blockID}},
		referencedByRemoval{`
			update refs set excerpt_block_id = null, excerpt_text = null, excerpt_version = null
			where from_kind = 'artifact' and from_id = $1 and excerpt_block_id = $2`, []any{document, blockID}},
		referencedByRemoval{`delete from block_refs where artifact_id = $1::uuid and block_id = $2`, []any{document, blockID}},
		referencedByRemoval{`delete from document_blocks where artifact_id = $1::uuid and block_id = $2`, []any{document, blockID}},
	)
	return item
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
		referencedByRemoval{`
			update comments set reply_to = null
			where $1 = 'comment' and reply_to = $2::uuid and not exists (
				select 1 from graph_nodes n where n.kind = $1 and n.id = $2 and n.visibility = 'author')`, []any{string(kind), item}},
		referencedByRemoval{`
			update comments set ask_id = null
			where $1 = 'ask' and ask_id = $2::uuid and not exists (
				select 1 from graph_nodes n where n.kind = $1 and n.id = $2 and n.visibility = 'author')`, []any{string(kind), item}},
		referencedByRemoval{`delete from refs where from_kind = $1 and from_id = $2`, []any{string(kind), item}},
		referencedByRemoval{`delete from graph_nodes where kind = $1 and id = $2 and visibility <> 'author'`, []any{string(kind), item}},
		referencedByRemoval{`delete from ` + tables.items + ` where id = $1::uuid and not exists (
			select 1 from graph_nodes n where n.kind = $2 and n.id = $1 and n.visibility = 'author')`, []any{item, string(kind)}})
}
