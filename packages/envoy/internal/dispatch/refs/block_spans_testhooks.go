//go:build testhooks

package refs

import "context"

// blockTextsAsMainKey is the context key WriteBlockTextsAsMain stores its switch under.
type blockTextsAsMainKey struct{}

// WriteBlockTextsAsMain is ctx under which a block index plans its texts as main's build writes
// them (PlanBlocks): each into document_block_texts by main's own statement, at the version it is
// recorded at (textVersions), no row of document_block_spans and no read of a version's other rows.
// Only a test sets it, to time the writer against main's (docs'
// TestTheInRequestBlockIndexKeepsItsBudget).
func WriteBlockTextsAsMain(ctx context.Context) context.Context {
	return context.WithValue(ctx, blockTextsAsMainKey{}, true)
}

// writesBlockTextsAsMain reports whether ctx carries WriteBlockTextsAsMain.
func writesBlockTextsAsMain(ctx context.Context) bool {
	asMain, _ := ctx.Value(blockTextsAsMainKey{}).(bool)
	return asMain
}
