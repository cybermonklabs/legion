import os,re
R=os.environ["TMPDIR"]+"/b3/packages/envoy/internal/dispatch/refs/"
def edit(p,*pairs):
    s=open(R+p).read()
    for a,b,*n in pairs:
        want=n[0] if n else 1
        assert s.count(a)==want,(p,s.count(a),a)
        s=s.replace(a,b)
    open(R+p,"w").write(s)
edit("item_blocks.go",
('	"github.com/sjawhar/envoy/internal/dispatch/graphstore"\n	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"\n','	"github.com/sjawhar/envoy/internal/dispatch/doctext"\n	"github.com/sjawhar/envoy/internal/dispatch/graphstore"\n	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"\n'),
("""// counts (ItemIndexing.Moved). origins are the server's, whose dashboard URLs each block's
// excerpt is cut around (BlockExcerpt).
func IndexItem(
	ctx context.Context,
	tx pgx.Tx,
""","""// counts (ItemIndexing.Moved). origins are the server's, whose dashboard URLs each block's
// excerpt is cut around (BlockExcerpt). texts reads body, and an error of its that is
// doctext.ErrNoAnswer leaves the index as it was.
func IndexItem(
	ctx context.Context,
	tx pgx.Tx,
	texts *doctext.Texts,
"""),
("""	indexing, err := planItemBlocks(index, kind, itemID, at, itemBodySource(index, kind, body, origins, located, carried))
	if err != nil {
		return nil, err
	}
""","""	indexing, err := PlanItemIndex(ctx, texts, index, kind, itemID, body, origins, at, located, carried)
	if err != nil {
		return nil, err
	}
"""),
("It is ReadItemIndex, planItemBlocks and Queue","It is ReadItemIndex, PlanItemIndex and Queue"),
("""func itemBodySource(index ItemIndex, kind ItemKind, body string, origins text.Origins, located []text.Located, carried *CarriedEdit) itemBlockSource {
	bodySum := itemblocks.BodySHA256(body)
	return itemBlockSource{
		blocks:  index.blocksOf(body, bodySum),
""","""func itemBodySource(
	ctx context.Context, texts *doctext.Texts, index ItemIndex, kind ItemKind, body string, origins text.Origins,
	located []text.Located, carried *CarriedEdit,
) (itemBlockSource, error) {
	bodySum := itemblocks.BodySHA256(body)
	blocks, err := index.blocksOf(ctx, texts, body, bodySum)
	if err != nil {
		return itemBlockSource{}, err
	}
	return itemBlockSource{
		blocks:  blocks,
"""),
("""			return itemBlockPairs(next, ids, located)
		},
	}
}
""","""			return itemBlockPairs(next, ids, located)
		},
	}, nil
}
"""),
("""// server's (BlockExcerpt), and the targets they move. It reads nothing, and it is where the
""","""// server's (BlockExcerpt), and the targets they move. It reads nothing but body, with texts, and it is where the
"""),
("""func PlanItemIndex(
	index ItemIndex,
""","""func PlanItemIndex(
	ctx context.Context,
	texts *doctext.Texts,
	index ItemIndex,
"""),
("""	return planItemBlocks(index, kind, itemID, at, itemBodySource(index, kind, body, origins, located, carried))
}
""","""	source, err := itemBodySource(ctx, texts, index, kind, body, origins, located, carried)
	if err != nil {
		return ItemIndexing{}, err
	}
	return planItemBlocks(index, kind, itemID, at, source)
}
"""),
("""// indexed, with no block and no block mention. It reads nothing and writes nothing; its document
// work - the split of body, the excerpts""","""// indexed, with no block and no block mention. It writes nothing, and its document
// work - the split of body, which texts reads, the excerpts"""),
("""func PlanNewItemIndex(kind ItemKind, body string, origins text.Origins, located []text.Located) (NewItemPlan, error) {
	fresh := NeverIndexed()
	indexing, err := planItemBlocks(fresh, kind, "", time.Time{}, itemBodySource(fresh, kind, body, origins, located, nil))
""","""func PlanNewItemIndex(
	ctx context.Context, texts *doctext.Texts, kind ItemKind, body string, origins text.Origins, located []text.Located,
) (NewItemPlan, error) {
	indexing, err := PlanItemIndex(ctx, texts, NeverIndexed(), kind, "", body, origins, time.Time{}, located, nil)
"""),
("func IndexOwedItemBlocks(ctx context.Context, begin func(context.Context) (pgx.Tx, error), item OwedItemBlock, origins text.Origins) (bool, error) {",
"func IndexOwedItemBlocks(\n	ctx context.Context, begin func(context.Context) (pgx.Tx, error), texts *doctext.Texts, item OwedItemBlock, origins text.Origins,\n) (bool, error) {"),
("IndexItemIfOwed(ctx, tx, item.Kind, item.ID, origins)","IndexItemIfOwed(ctx, tx, texts, item.Kind, item.ID, origins)"),
("""	return blocksAsStored(body, stored), title, true, nil
}

func (i ItemIndex) blocksOf(body, bodySum string) []itemblocks.Block {
	if i.state.indexed && i.state.bodySHA256 == bodySum {
		return blocksAsStored(body, i.stored)
	}
	return itemblocks.Split(body)
}

func blocksAsStored(body string, stored []itemblocks.Stored) []itemblocks.Block {
""","""	blocks, held := blocksAsStored(body, stored)
	return blocks, title, held, true, nil
}

func (i ItemIndex) blocksOf(ctx context.Context, texts *doctext.Texts, body, bodySum string) ([]itemblocks.Block, error) {
	if i.state.indexed && i.state.bodySHA256 == bodySum {
		if blocks, held := blocksAsStored(body, i.stored); held {
			return blocks, nil
		}
	}
	return itemblocks.Split(ctx, texts, body)
}

func blocksAsStored(body string, stored []itemblocks.Stored) ([]itemblocks.Block, bool) {
"""),
("""	if !ok {
		return itemblocks.Split(body)
	}
	blocks := make([]itemblocks.Block, len(spans))
""","""	if !ok {
		return nil, false
	}
	blocks := make([]itemblocks.Block, len(spans))
"""),
("""			From: span.From, To: span.To,
		}
	}
	return blocks
}
""","""			From: span.From, To: span.To,
		}
	}
	return blocks, true
}
"""),
("""	blocks, windowContext, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)
	if err != nil || !found {
		return false, err
	}
	ids, aligned := currentItemBlockIDs(stored, blocks)
	if !aligned {
""","""	blocks, windowContext, held, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)
	if err != nil || !found {
		return false, err
	}
	ids, aligned := currentItemBlockIDs(stored, blocks)
	if !held || !aligned {
"""),
("itemID string, stored []itemblocks.Stored) ([]itemblocks.Block, string, bool, error) {","itemID string, stored []itemblocks.Stored) (blocks []itemblocks.Block, title string, held, found bool, err error) {"),
("""			return nil, "", false, err
		}
		return AskParts(read.ask), read.ask.Question, true, nil
	}
	var body, title string
""","""			return nil, "", false, false, err
		}
		return AskParts(read.ask), read.ask.Question, true, true, nil
	}
	var body string
"""),
("""		return nil, "", false, nil
	case err != nil:
		return nil, "", false, fmt""","""		return nil, "", false, false, nil
	case err != nil:
		return nil, "", false, false, fmt"""),
("""// answers. A comment on a document and an agent's direct message stand on no issue and have no
// context: their blocks are embedded with their own text alone. found is false when the item is
// gone.
""","""// answers. A comment on a document and an agent's direct message stand on no issue and have no
// context: their blocks are embedded with their own text alone. held is false when the text holds
// other blocks than the index, and found when the item is gone.
"""),
)
edit("reply_blocks.go",
("func IndexItemIfOwed(ctx context.Context, tx pgx.Tx, kind ItemKind,","func IndexItemIfOwed(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind,"),
("PlanItemIfOwed(ctx, tx, kind, itemID, origins)","PlanItemIfOwed(ctx, tx, texts, kind, itemID, origins)"),
("func PlanItemIfOwed(ctx context.Context, q store.Queryer, kind ItemKind, itemID string, origins text.Origins) (ItemRepair, error) {","func PlanItemIfOwed(\n	ctx context.Context, q store.Queryer, texts *doctext.Texts, kind ItemKind, itemID string, origins text.Origins,\n) (ItemRepair, error) {"),
("PlanItemIndex(index, kind,","PlanItemIndex(ctx, texts, index, kind,"),
)
edit("rebuild.go",
("func ReindexOwed(ctx context.Context, begin func(context.Context) (pgx.Tx, error), source Owed, origins text.Origins) (bool, error) {","func ReindexOwed(\n	ctx context.Context, begin func(context.Context) (pgx.Tx, error), texts *doctext.Texts, source Owed, origins text.Origins,\n) (bool, error) {"),
("planReindex(ctx, tx, source.Kind,","planReindex(ctx, tx, texts, source.Kind,"),
("planReindex(ctx, tx, kind, id,","planReindex(ctx, tx, texts, kind, id,"),
("func planReindex(ctx context.Context, tx pgx.Tx, kind, id, body string, origins text.Origins, author []byte, writtenAt time.Time, found bool) (reindexPlan, error) {","func planReindex(\n	ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind, id, body string, origins text.Origins, author []byte,\n	writtenAt time.Time, found bool,\n) (reindexPlan, error) {"),
("PlanItemIndex(index, itemKind,","PlanItemIndex(ctx, texts, index, itemKind,"),
("func ReindexScopeSource(ctx context.Context, pool store.Queryer, begin func(context.Context) (pgx.Tx, error), kind, id string, origins text.Origins, change ScopeChange) (bool, error) {","func ReindexScopeSource(\n	ctx context.Context, pool store.Queryer, begin func(context.Context) (pgx.Tx, error), texts *doctext.Texts, kind, id string,\n	origins text.Origins, change ScopeChange,\n) (bool, error) {"),
)
