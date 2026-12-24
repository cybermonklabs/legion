package pmdoc

import (
	"strings"
	"sync/atomic"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

var parseWork atomic.Uint64
var renderWork atomic.Uint64
var updateWork atomic.Uint64

var spellRenderWork atomic.Uint64
var spellParseWork atomic.Uint64
var spellScanWork atomic.Uint64
var spellCopyWork atomic.Uint64

// scanWork holds the process total for tab, tilde delimiter, and HTML comment scans.
var scanWork atomic.Uint64

// ParseWork returns the process total of bytes on lines read while looking for an inline HTML
// closer: the declaration's walk to > and Goldmark's walks to -->, ?> and ]]>. It does not count
// open tags matched by a regexp. Coverage counts calls to the searches, not the bytes they read.
func ParseWork() uint64 { return parseWork.Load() }

// RenderWork returns the bytes read by the process's forward scans for a closing bracket or angle
// bracket in rendered text. It counts through the closer, or to the end if there is none. Coverage
// counts the calls to strings.IndexByte, not the bytes it reads.
func RenderWork() uint64 { return renderWork.Load() }

// UpdateWork returns the items the process's writes reach in the fragment through pmdoc's own
// calls: the children each Children call lists, and the children or text removed or inserted. A
// text deletion length uses Yjs's UTF-16 units, and a text insertion counts the bytes passed to Yjs.
// It leaves out ygo's search for the index each edit is given: ygo finds it from the type's nearest
// search marker (crdt/search_marker.go and crdt/yxml.go findXMLChildMarker, in the pinned fork), a
// walk no call of pmdoc's sees. Coverage counts that walk's statements in ygo, and does not separate
// the items counted here from ygo's work.
func UpdateWork() uint64 { return updateWork.Load() }

// ScanWork returns the bytes that scans read apart from ParseWork and RenderWork.
// The tab scan in readSource counts through the first tab or to the end of the source.
// tildeParser counts the run of tildes read by Goldmark's delimiter scan, even if the run is too long
// to become a delimiter. withoutHTMLComments and htmlCommentEnd count each search for an HTML
// comment opener or closer through its match or to the end if there is none, and so does
// headlineTagReader's search for the `-->` that ends a comment (commentCloser). Coverage does not
// count the bytes of these scans.
func ScanWork() uint64 { return scanWork.Load() }

var settleReuses atomic.Uint64
var leftSettleReuses atomic.Uint64
var parseReuses atomic.Uint64

// SettleReuses returns how many spellings of the process took, for their settle, the settle that a
// search of the same tree in the same place made already through the write's Spellings
// (Spellings.SpellBeside), rather than settling the tree again.
func SettleReuses() uint64 { return settleReuses.Load() }

// LeftSettleReuses returns how many searches of the process took the settle that a spelling of the
// same tree in the same place left in the write's Spellings (Spellings.SpellBeside), rather than
// settling the tree again.
func LeftSettleReuses() uint64 { return leftSettleReuses.Load() }

// ParseReuses returns how many parses of the process a write's Spellings answered with a parse of
// the same bytes by the same reader it made already (writeMemo.read), rather than parsing them
// again.
func ParseReuses() uint64 { return parseReuses.Load() }

// parseTally is what one parse counted into the process's counters: the bytes its reads parsed
// (spellParseWork, which a spelling the parse is made for counts as well), the bytes its scans read
// (ScanWork) and the lines its walks for an inline HTML closer read (ParseWork), and the bytes its
// reading of a code span's rung scanned and copied (spellScanWork, spellCopyWork). A parse a
// write's Spellings answers again counts them again (charge).
type parseTally struct {
	parsed, scanned, walked, spellScanned, spellCopied uint64
}

// charge counts t into the process's counters and into spelling, the spelling a parse of the same
// bytes is made for, as that parse would have counted it.
func (t *parseTally) charge(spelling *spellBudget) {
	spellParseWork.Add(t.parsed)
	spelling.count(int(t.parsed))
	scanWork.Add(t.scanned)
	parseWork.Add(t.walked)
	spellScanWork.Add(t.spellScanned)
	spellCopyWork.Add(t.spellCopied)
}

func (t *parseTally) scan(bytes uint64) {
	if t != nil {
		t.scanned += bytes
	}
}

func (t *parseTally) spellScan(bytes uint64) {
	if t != nil {
		t.spellScanned += bytes
	}
}

func (t *parseTally) spellCopy(bytes uint64) {
	if t != nil {
		t.spellCopied += bytes
	}
}

// tallyOf is the record of what the parse context is made for counts (tallyKey), nil for none.
func tallyOf(context parser.Context) *parseTally {
	tally, _ := context.Get(tallyKey).(*parseTally)
	return tally
}

// tallyAttr marks the root of a parse that keeps a record of its counts with that record
// (tallyKey), which the conversion of its nodes counts into.
var tallyAttr = []byte("pmdoc-tally")

// tallyIn is the record of the counts of the parse node stands in (tallyAttr), nil for none.
func tallyIn(node ast.Node) *parseTally {
	value, _ := parseRoot(node).Attribute(tallyAttr)
	tally, _ := value.(*parseTally)
	return tally
}

// indexByteWork counts the bytes an IndexByte search reaches, including a match if it finds one.
func indexByteWork(length, found int) uint64 {
	return indexWork(length, found, 1)
}

// indexWork counts the bytes a search reaches through its match or, on a miss, to the end.
func indexWork(length, found, matchLength int) uint64 {
	if found < 0 {
		return uint64(length)
	}
	return uint64(found + matchLength)
}

func spellIndexByte(value string, char byte) int {
	found := strings.IndexByte(value, char)
	spellScanWork.Add(indexByteWork(len(value), found))
	return found
}

func spellContains(value, part string) bool {
	found := strings.Index(value, part)
	spellScanWork.Add(indexWork(len(value), found, len(part)))
	return found >= 0
}
