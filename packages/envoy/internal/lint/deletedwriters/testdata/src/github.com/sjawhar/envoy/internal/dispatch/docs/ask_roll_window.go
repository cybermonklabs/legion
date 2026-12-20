// Package docs keeps the roll-window helper and the approved text's restore, and declares a
// deleted writer.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// rollWindowAskAttributes returns nothing on a fleet of one build.
func rollWindowAskAttributes(twoBuilds bool, copied string) func(*pmdoc.Node) bool { // allowed: it opens with its fleet guard
	if !twoBuilds {
		return nil
	}
	return func(node *pmdoc.Node) bool { return node.Attributes[copied] != nil }
}
