package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

func blockPointersOfBlocks(blocks []pmdoc.BlockOffset) []pmdoc.BlockPointer {
	var found []pmdoc.BlockPointer
	var held map[string]struct{}
	var attrs pmdoc.BlockValues
	for _, block := range blocks {
		if !pmdoc.IsTypedBlock(block.Type) {
			continue
		}
		if block.ID != "" {
			if _, repeated := held[block.ID]; repeated {
				continue
			}
			if held == nil {
				held = map[string]struct{}{}
			}
			held[block.ID] = struct{}{}
		}
		if len(block.Attributes) == 0 {
			continue
		}
		if attrs == nil {
			attrs = make(pmdoc.BlockValues, len(block.Attributes))
		}
		clear(attrs)
		for _, attribute := range block.Attributes {
			if attribute.Kind == string(pmdoc.BlockAttributeBlockList) {
				if values, err := pmdoc.ParseBlockPointerValue(attribute.Value); err == nil {
					attrs[attribute.Name] = values
				}
			}
		}
		found = append(found, pmdoc.BlockPointersOf(block.ID, block.Type, pmdoc.Attrs{Block: attrs})...)
	}
	return found
}
