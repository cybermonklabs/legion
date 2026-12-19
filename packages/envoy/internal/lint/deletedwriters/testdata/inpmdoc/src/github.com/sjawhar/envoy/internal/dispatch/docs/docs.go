// Package docs declares neither kept function; pmdoc does.
package docs // allowed: pmdoc declares both kept functions

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// node is a block.
var node pmdoc.Node
