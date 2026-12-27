package pmdoc

import (
	"crypto/sha256"
	"encoding/binary"
)

type spellMemo struct {
	titles map[titleKey]string
	lines  map[lineKey]bool
	reads  map[[sha256.Size]byte]int
}

type titleKey struct {
	title, lineSoFar                  string
	escapePipes, oneLine, inContainer bool
}

type lineKey struct {
	before, judged, rewritten, prefix, footnote string
	afterHTML                                   bool
}

func newSpellMemo() *spellMemo { return &spellMemo{} }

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
