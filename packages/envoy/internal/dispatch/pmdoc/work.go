package pmdoc

import "sync/atomic"

var parseWork atomic.Uint64
var renderWork atomic.Uint64
var updateWork atomic.Uint64

// scanWork holds the process total of HTML-comment search bytes reported by the engine.
var scanWork atomic.Uint64

// ParseWork returns the retained parse-work counter. The engine's parser does not increment it.
func ParseWork() uint64 { return parseWork.Load() }

// RenderWork returns the bytes of Markdown the engine's writer has written in this process
// (engineWrite): a write reaches at least every byte it writes, so the count grows with its output.
func RenderWork() uint64 { return renderWork.Load() }

// UpdateWork returns the items the process's writes reach in the fragment through pmdoc's own
// calls: the children each Children call lists, and the children or text removed or inserted. A
// text deletion length uses Yjs's UTF-16 units, and a text insertion counts the bytes passed to Yjs.
// It leaves out ygo's search for the index each edit is given: ygo finds it from the type's nearest
// search marker (crdt/search_marker.go and crdt/yxml.go findXMLChildMarker, in the pinned fork), a
// walk no call of pmdoc's sees. Coverage counts that walk's statements in ygo, and does not separate
// the items counted here from ygo's work.
func UpdateWork() uint64 { return updateWork.Load() }

// ScanWork returns the UTF-8 bytes reached by the engine's searches for an HTML-comment opener or
// closer: through each match, or to the end if there is none. withoutHTMLComments accumulates
// those reported bytes; Go statement coverage does not count them.
func ScanWork() uint64 { return scanWork.Load() }
