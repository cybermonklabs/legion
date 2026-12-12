//go:build engineparity

package pmdoc

// The marker a text's first line opens with (LeadingBlockMarker) and its task checkbox
// (LeadingTaskCheckbox).
func init() {
	parityFacts["leading_block_marker"] = func(markdown string) (any, error) {
		marker, width := LeadingBlockMarker(markdown)
		return map[string]any{"marker": marker, "width": width}, nil
	}
	parityFacts["leading_task_checkbox"] = func(markdown string) (any, error) {
		checked, found, width := LeadingTaskCheckbox(markdown)
		return map[string]any{"checked": checked, "found": found, "width": width}, nil
	}
}
