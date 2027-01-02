import sys
def sub(p,pairs):
    s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a[:70])
        s=s.replace(a,b)
    open(p,'w').write(s)
sub('ask_blocks.go',[
("// Question is the text the ask's refs rows index: its question for an ask no document block\n","// Question is the text the links of the ask's question come from: its question for an ask no document block\n"),
("//     its refs rows are the references of its question, and its part pairs (ask_block_refs) the\n//     references of each part's own text.\n","//     its question's links are the references of its question, and its part pairs the\n//     references of each part's own text.\n"),
("//     so the ask's row is a copy of the block. So its refs rows are nothing, and of its parts only\n","//     so the ask's row is a copy of the block. So its question has no link of its own, and of its parts only\n"),
("// block's own edges (block_refs): so the ask reads","// block's own links: so the ask reads"),
("// Before is what the ask's refs rows read of previous,","// Before is what the links of the ask's question read of previous,"),
("// is where it settles what the forms queue holds for the ask (RefsFormsOwed), after the parts'\n// own delete from ask_block_refs, which owes that queue the ask (migration 20261117025910), and\n// after the question's delete from refs (20261117025906). A write that queued","// is where it settles what the forms queue holds for the ask (RefsFormsOwed). A write that queued"),
])
sub('backlink_counts.go',[
("// followed_by, and a decision block's from_ask and decided_by, which the\n// arm renders through the block_refs row of the pair as it renders a block's every other link, and\n","// followed_by, and a decision block's from_ask and decided_by, and\n"),
("// TupleKinds is every relation kind this build writes as tuples and graph_edges answers, from\n// them but for in_document, sorted:","// TupleKinds is every relation kind that text_links or a tuple states and a graph read answers, but for\n// in_document, sorted:"),
])
sub('blocks.go',[
("// BlockRefKindsSQL is a select of every tuple kind the block index writes into block_refs, one\n// row each, so of every kind of tuple out of a block that a block_refs row is the projection of: a\n// block's mention","// BlockRefKindsSQL is a select of every kind of link the block index writes into text_links, one\n// row each: a\n// block's mention"),
("// installed by none, while the block_refs rows of its kind stand until a version re-indexes their\n// documents. So an attribute node is read at any state. A tuple of any other kind out of a block -\n// its placement, in_document and part_of, or one another writer states of it - is no part of that\n// projection, and the store census holds the block_refs rows to the tuples of these kinds alone\n// (graphcensus).\n","// installed by none, while the links of its kind stand until a version re-indexes their\n// documents. So an attribute node is read at any state.\n"),
('"read the kinds block_refs projects: %w"','"read the kinds of a block\'s links: %w"'),
("// writer, as a dropped pair of block_refs is.\n","// writer.\n"),
])
sub('item_blocks.go',[
("// or at the item's first indexing its own refs row's created_at and source_seq for that target;\n","// or at the item's first indexing the created_at and source_seq of the whole text's link to that target;\n"),
("// moves before it writes. For an ask the same statement reads the targets of the ask's own refs rows\n// too,","// moves before it writes. For an ask the same statement reads the targets of the question's own links\n// too,"),
("// takes the source_seq of the item's own refs row for its target at the item's first indexing\n","// takes the source_seq of the whole text's link to its target at the item's first indexing\n"),
])
sub('rebuild.go',[("an ask a document block holds writes no\n		// refs rows of its own, so its text","an ask a document block holds has no\n		// link of its question's own, so its text")])
sub('../text/refs.go',[
("// it in B-tree keys - document_blocks', document_block_texts' and block_refs' primary keys, and a\n// reference's refs.to_id - and","// it in B-tree keys - the primary keys of document_blocks, document_block_texts and text_links, and a\n// link's to_id - and"),
("// MaxTargetBytes bounds a reference's target id in text, in bytes: TargetID, which refs.to_id and\n// block_refs.to_id store in B-tree keys (refs_pkey, refs_to, block_refs_pkey, block_refs_to_source)\n// of at most 2704 bytes.","// MaxTargetBytes bounds a reference's target id in text, in bytes: TargetID, which text_links.to_id\n// stores in B-tree keys of at most 2704 bytes."),
("// request naming it reads it (ParseRef). At the bound the widest of those keys, block_refs_pkey\n// with a citing block id of MaxBlockIDBytes, is about 2360 bytes, block_refs_to_source with the\n// citing document's uuid as text about 2130, and refs_pkey with a uuid source and a `component`\n// target about 2120. Its twin","// request naming it reads it (ParseRef). At the bound the widest of those keys, text_links_pkey\n// with a citing block id of MaxBlockIDBytes, is about 2360 bytes. Its twin"),
("// TargetID is the durable id the reference graph stores an edge to ref under, refs.to_id and\n// block_refs.to_id: an issue's key;","// TargetID is the durable id the reference graph stores an edge to ref under, text_links.to_id:\n// an issue's key;"),
])
sub('../api/inbox/inbox_read.go',[("//     (document_blocks, block_refs and comments, migration 20261109022248)","//     (document_blocks and comments, migration 20261109022248)")])
