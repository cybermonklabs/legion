package main

import (
	_ "embed"
	"slices"
	"strings"
)

// upstreamInventory lists every schema at octokitCommit, not just the vendored derivation subset.
// Each line is a directory followed by its schema basenames, without .schema.json.
//
//go:embed schemas/upstream.txt
var upstreamInventory string

var upstreamSchemas = func() map[string][]string {
	byEvent := map[string][]string{}
	for line := range strings.Lines(upstreamInventory) {
		names := strings.Fields(line)
		if len(names) > 0 {
			byEvent[names[0]] = names[1:]
		}
	}
	return byEvent
}()

func hasUpstreamSchema(event, action string) bool {
	if action == "none" {
		action = "event"
	}
	return slices.Contains(upstreamSchemas[event], action)
}
