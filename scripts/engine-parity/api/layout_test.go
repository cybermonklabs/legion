//go:build engineparity

package pmdoc

// What a writing records of each top-level block for a later splice (RenderWithLayout's Layout).
// The Layout's fields are its own, so this file reads them by their names at this revision and is
// left out of a revision that names them otherwise.
func init() {
	parityWriteFacts["layout"] = func(tree *Node) (any, error) {
		_, _, layout, err := RenderWithLayout(tree)
		if err != nil || layout == nil {
			return nil, err
		}
		flags := make([]int, len(layout.flags))
		for index, flag := range layout.flags {
			flags[index] = int(flag)
		}
		return map[string]any{
			"ends": layout.ends, "flags": flags, "span_cells": layout.spanCells, "incremental": layout.incremental,
		}, nil
	}
}
