package pmdoc

import (
	"crypto/sha256"
	"encoding/binary"
)

// spellMemo is what one Spell's renders would otherwise judge again on each reading of a block: a
// title's spelling (writeTitle), whether a line reads as text with its first character escaped
// (endLine), and how far a run's or a group's markdown reads back (readsBackUnder). Each answer is
// a function of its key alone, so a block read again at other rungs reuses the answers for the
// nodes, lines and runs its new rungs leave as they were. A render outside Spell holds none and
// judges each time.
type spellMemo struct {
	titles map[titleKey]string
	lines  map[lineKey]bool
	reads  map[[sha256.Size]byte]int
}

// titleKey is what writeTitle's spelling of a title reads: the title, the line it is written on so
// far (titleLine), whether it writes a pipe escaped, whether each line feed is its reference
// (oneLine), and whether the block stands in a container, which paragraphLineOpens reads.
type titleKey struct {
	title, lineSoFar                  string
	escapePipes, oneLine, inContainer bool
}

// lineKey is what a line's reading as text reads (lineReadsAsText, or the block kinds after a line
// of inline HTML, htmlLine): the lines as written and as rewritten, the line above, the prefix and
// the footnote label the read begins with.
type lineKey struct {
	before, judged, rewritten, prefix, footnote string
	afterHTML                                   bool
}

func newSpellMemo() *spellMemo { return &spellMemo{} }

// spelledTitle is the spelling the memo holds for key, and whether it holds one.
func (m *spellMemo) spelledTitle(key titleKey) (string, bool) {
	if m == nil {
		return "", false
	}
	spellScanWork.Add(uint64(len(key.title) + len(key.lineSoFar)))
	spelled, held := m.titles[key]
	return spelled, held
}

func (m *spellMemo) keepTitle(key titleKey, spelled string) {
	if m == nil {
		return
	}
	if m.titles == nil {
		m.titles = map[titleKey]string{}
	}
	m.titles[key] = spelled
}

// lineReads is whether the line key names reads as text, as the memo holds it, and whether it
// holds it.
func (m *spellMemo) lineReads(key lineKey) (reads, held bool) {
	if m == nil {
		return false, false
	}
	spellScanWork.Add(uint64(len(key.before) + len(key.judged) + len(key.rewritten) + len(key.prefix) + len(key.footnote)))
	reads, held = m.lines[key]
	return reads, held
}

func (m *spellMemo) keepLine(key lineKey, reads bool) {
	if m == nil {
		return
	}
	if m.lines == nil {
		m.lines = map[lineKey]bool{}
	}
	m.lines[key] = reads
}

// readsBackUnder is readsBackUnder's answer for written read with prefix, labels and signature,
// read once per Spell: its key is the digest of all four, each part behind its length. The
// spelling u, where a spelling's render asks, counts what it reads.
func (m *spellMemo) readsBackUnder(written []byte, prefix string, labels, signature []string, u *spellBudget) int {
	if m == nil {
		return readsBackUnderIn(written, prefix, labels, signature, u)
	}
	digest := sha256.New()
	var size [binary.MaxVarintLen64]byte
	read, copied := len(written), 0
	part := func(bytes []byte) {
		digest.Write(binary.AppendUvarint(size[:0], uint64(len(bytes))))
		digest.Write(bytes)
	}
	text := func(value string) {
		read, copied = read+len(value), copied+len(value)
		part([]byte(value))
	}
	text(prefix)
	for _, list := range [][]string{labels, signature} {
		digest.Write(binary.AppendUvarint(size[:0], uint64(len(list))))
		for _, item := range list {
			text(item)
		}
	}
	part(written)
	spellScanWork.Add(uint64(read))
	spellCopyWork.Add(uint64(copied))
	var key [sha256.Size]byte
	digest.Sum(key[:0])
	if depth, held := m.reads[key]; held {
		return depth
	}
	depth := readsBackUnderIn(written, prefix, labels, signature, u)
	if m.reads == nil {
		m.reads = map[[sha256.Size]byte]int{}
	}
	m.reads[key] = depth
	return depth
}
