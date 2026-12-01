package manifest

import "slices"

// ChecksAt maps the ad-hoc sim depth to the ci property selection.
func (p Property) ChecksAt(depth string) bool {
	if depth == "sim" {
		depth = "ci"
	}
	return depth == "" || len(p.Depths) == 0 || slices.Contains(p.Depths, depth)
}

// ChecksStage is the search-stage contract shared by validation, budgets and runs.
func (p Property) ChecksStage(stage string) bool {
	return p.GoTest == "" && p.Theorem == "" && (p.Stage == "" || p.Stage == stage) &&
		(stage == "exhaustive" || stage == "simulate" && !p.Temporal)
}
