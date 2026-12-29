package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func (op parityOp) String() string {
	if op.kind == "install" {
		return fmt.Sprintf("install creatable=%t mid=%t", op.creatable, op.mid)
	}
	parts := []string{op.kind}
	if op.block != "" {
		parts = append(parts, fmt.Sprintf("block=%q", op.block))
	}
	if op.quote != "" {
		parts = append(parts, fmt.Sprintf("quote=%q heading=%t after=%t", op.quote, op.heading, op.after))
	}
	if op.occurrence != nil {
		parts = append(parts, fmt.Sprintf("occurrence=%d", *op.occurrence))
	}
	if op.with != "" {
		parts = append(parts, fmt.Sprintf("with=%q", op.with))
	}
	switch op.kind {
	case "delete_row", "delete_column":
		parts = append(parts, fmt.Sprintf("index=%d", op.index))
	case "retype":
		parts = append(parts, fmt.Sprintf("type=%q attributes=%v", op.retype, op.attrs))
	}
	return strings.Join(parts, " ")
}

func (c parityCase) describe(t *testing.T, schemas [2]BlockSchema) string {
	t.Helper()
	var out strings.Builder
	fmt.Fprintf(&out, "case %s, starting with size creatable=%t\n", c.name, c.creatable)
	if err := Install(schemas[boolInt(c.creatable)]); err != nil {
		fmt.Fprintf(&out, "schema does not install: %v\n", err)
	} else if markdown, err := Render(&Node{Type: "doc", Attrs: c.attrs, Children: c.blocks}); err != nil {
		fmt.Fprintf(&out, "document does not render: %v\n", err)
	} else {
		fmt.Fprintf(&out, "document:\n%s", markdown)
	}
	for index, block := range c.blocks {
		fmt.Fprintf(&out, "block %d: %s %q\n", index, block.Type, block.ID())
	}
	for index, op := range c.ops {
		fmt.Fprintf(&out, "operation %d: %s\n", index, op)
	}
	return out.String()
}

func (c parityCase) shrunk(t *testing.T, schemas [2]BlockSchema, totals bool) parityCase {
	t.Helper()
	budget := 200
	fails := func(candidate parityCase) bool {
		budget--
		for _, op := range candidate.ops {
			if op.kind != "install" {
				continue
			}
			sized := false
			for _, block := range candidate.blocks {
				Walk(block, func(node *Node) bool {
					sized = sized || node.Type == "plan_task" && node.Attrs.Block["size"] != nil
					return !sized
				})
			}
			if !sized {
				return false
			}
			break
		}
		return !t.Run(fmt.Sprintf("shrink/%d", 200-budget), func(t *testing.T) { candidate.run(t, schemas, totals) })
	}
	for progress := true; progress && budget > 0; {
		progress = false
		for index := 0; index < len(c.ops) && budget > 0; index++ {
			candidate := c
			candidate.ops = slices.Delete(slices.Clone(c.ops), index, index+1)
			if fails(candidate) {
				c, progress = candidate, true
				index--
			}
		}
		for index := 0; index < len(c.blocks) && len(c.blocks) > 1 && budget > 0; index++ {
			candidate := c
			candidate.blocks = slices.Delete(slices.Clone(c.blocks), index, index+1)
			if fails(candidate) {
				c, progress = candidate, true
				index--
			}
		}
	}
	return c
}
