package refs // want `^revisionfence: item_blocks\.go holds no func IndexOwedItemBlocks: the item block pass, which the revision fence reads as a writer outside it, is not where the rule looks$`

// indexOwedItemBlocks is no longer the pass the rule reads.
func indexOwedItemBlocks() {}
