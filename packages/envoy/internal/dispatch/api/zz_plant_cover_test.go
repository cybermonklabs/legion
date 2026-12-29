//go:build testhooks

package api

// SCRATCH COVERAGE PLANT FOR INFRA-9347 tour-setup. NOT FOR MERGE.

import "strings"

var plantedCoverDropped string

func plantedCoverDrop(group, name string) bool {
	if plantedCoverDropped == "" && group == "unauthenticated" && strings.HasPrefix(name, "GET /api/v2/projects/{key}/labels") {
		plantedCoverDropped = name
	}
	return group == "unauthenticated" && name == plantedCoverDropped
}
