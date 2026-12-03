package blocktexttest

import (
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"unicode/utf8"
)

// Production's block texts on 2026-12-01 and 2026-12-02, which History's documents of
// production's shape (shapedDocuments) bring the whole fixture near: the raw bytes of a text row
// at the 50th, 90th and 99th percentiles; text rows a version that wrote any; indexed versions a
// document (466,413 of 63,028 documents); the share of stored text bytes in rows another row of
// the same version holds (5,196,865 of 12,529,795 bytes in 148 sampled versions,
// dispatch://INFRA-7336/comment/1dd57cfe-7015-437e-b1d6-fe2865424bce); and document_block_texts'
// bytes a row (13,160,087,552 bytes for 10,441,877 rows at 2026-12-01T23:58:40Z,
// dispatch://INFRA-7336/comment/b289785b-207c-41e6-930b-1f24830720bf).
const (
	ProductionTextBytesP50      = 248
	ProductionTextBytesP90      = 1651
	ProductionTextBytesP99      = 10789
	ProductionTextRowsAVersion  = 19.0
	ProductionVersionsADocument = ProductionVersionsPerDocument
	ProductionHeldShare         = 5196865.0 / 12529795
	ProductionTableBytesARow    = 13160087552.0 / 10441877
)

// shapedDocuments is how many documents of production's shape History writes, shapedSections the
// sections of each, shapedItems the items of a section's list, and shapedLongItems those of the
// long list every third document opens with; shapedLongEvery is that third.
const (
	shapedDocuments = 64
	shapedSections  = 8
	shapedItems     = 4
	shapedLongItems = 34
	shapedLongEvery = 2
)

// shapedDocument is one document of production's shape, as a model its versions render: a title
// and sections, each a heading, an introduction and a bullet list, which every third section sets
// in a blockquote; every third item of a list holds a list of two items of its own. Its texts are
// drawn from the fixture's sources (shapedPool), each prefixed with its place in the document, so
// no text of one block occurs by coincidence in another's.
type shapedDocument struct {
	number   int
	title    string
	sections []shapedSection
}

type shapedSection struct {
	heading, intro string
	quoted         bool
	items          []shapedItem
}

type shapedItem struct {
	text string
	sub  []string
}

// shapedVersions is how many versions document is written in: 7 for the first 25 of the documents
// and 8 for the rest, which with History's other documents is 7.40 indexed versions a document.
func shapedVersions(document int) int {
	if document < 25 {
		return 7
	}
	return 8
}

// newShapedDocument is the first version of document number.
func newShapedDocument(number int) *shapedDocument {
	d := &shapedDocument{number: number, title: fmt.Sprintf("Shaped document %02d", number)}
	for section := range shapedSections {
		place := fmt.Sprintf("%d.%d", number, section+1)
		s := shapedSection{
			heading: "Part " + place + ": " + shapedText(place+"h", 40),
			intro:   shapedLeaf(place + ".0"),
			quoted:  section%3 == 1,
		}
		items := shapedItems
		if section == 0 && number%shapedLongEvery == 0 {
			items = shapedLongItems
		}
		for item := range items {
			itemPlace := fmt.Sprintf("%s.%d", place, item+1)
			entry := shapedItem{text: shapedLeaf(itemPlace)}
			if items == shapedItems && item%3 == 2 {
				entry.sub = []string{shapedLeaf(itemPlace + ".1"), shapedLeaf(itemPlace + ".2")}
			}
			s.items = append(s.items, entry)
		}
		d.sections = append(d.sections, s)
	}
	return d
}

// edit changes the document for version: one leaf, taken in turn from the document's own start,
// gets a sentence more, as a leaf edit of a version write does.
func (d *shapedDocument) edit(version int) {
	var leaves []*string
	for index := range d.sections {
		section := &d.sections[index]
		leaves = append(leaves, &section.intro)
		for item := range section.items {
			leaves = append(leaves, &section.items[item].text)
			for sub := range section.items[item].sub {
				leaves = append(leaves, &section.items[item].sub[sub])
			}
		}
	}
	leaf := leaves[(d.number*5+version*7)%len(leaves)]
	*leaf += fmt.Sprintf(" Revised in version %d.", version)
}

// markdown is the document's markdown as its model now holds it.
func (d *shapedDocument) markdown() string {
	var markdown strings.Builder
	markdown.WriteString("# " + d.title + "\n")
	for _, section := range d.sections {
		prefix := ""
		if section.quoted {
			prefix = "> "
		}
		fmt.Fprintf(&markdown, "\n## %s\n\n%s\n\n", section.heading, section.intro)
		for _, item := range section.items {
			fmt.Fprintf(&markdown, "%s- %s\n", prefix, item.text)
			for _, sub := range item.sub {
				fmt.Fprintf(&markdown, "%s  - %s\n", prefix, sub)
			}
		}
	}
	return markdown.String()
}

// shapedLeaf is the text of the leaf at place: from 115 to 675 bytes of the sources' prose, more
// of them short than long, as production's leaves are.
func shapedLeaf(place string) string {
	return shapedText(place, 115+int(560*math.Pow(shapedUnit(place), 1.6)))
}

// shapedUnit is a number in [0, 1) that place gives, the same in every run: FNV-1a of place, whose
// high bits two places differing in their last character share, mixed by splitmix64's finalizer.
func shapedUnit(place string) float64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(place))
	mixed := hash.Sum64()
	mixed = (mixed ^ mixed>>30) * 0xbf58476d1ce4e5b9
	mixed = (mixed ^ mixed>>27) * 0x94d049bb133111eb
	mixed ^= mixed >> 31
	return float64(mixed>>11) / float64(1<<53)
}

// shapedText is about bytes bytes of the sources' prose (shapedPool), from a start that place
// gives, prefixed with place: the pool's pieces one after the other, the last cut at a word.
func shapedText(place string, bytes int) string {
	pool := shapedPool()
	at := int(shapedUnit(place+"/start") * float64(len(pool)))
	text := "§" + place
	for len(text) < bytes {
		text += " " + pool[at%len(pool)]
		at++
	}
	for len(text) > bytes && !utf8.RuneStart(text[bytes]) {
		bytes--
	}
	text = text[:min(len(text), bytes)]
	if space := strings.LastIndexByte(text, ' '); space > len(text)-20 {
		text = text[:space]
	}
	return strings.TrimRight(text, " \\`*_[")
}

// shapedPool is the prose of the fixture's sources (designSource and workerSource), one piece a
// paragraph line or list item, its markers and front matter taken off: no heading, table row or
// code line, and no character that would open a block, a link or raw markup where a piece starts
// a list item or sits inside a blockquote.
var shapedPool = sync.OnceValue(func() []string {
	var pool []string
	for _, source := range []string{designSource, workerSource} {
		lines := strings.Split(source, "\n")
		fenced, front := false, strings.HasPrefix(source, "---")
		for index, line := range lines {
			trimmed := strings.TrimSpace(line)
			switch {
			case front:
				front = index == 0 || trimmed != "---"
				continue
			case strings.HasPrefix(trimmed, "```"):
				fenced = !fenced
				continue
			case fenced, trimmed == "", strings.HasPrefix(trimmed, "#"), strings.HasPrefix(trimmed, "|"), trimmed == "---":
				continue
			}
			for _, marker := range []string{"- ", "* ", "> "} {
				trimmed = strings.TrimPrefix(trimmed, marker)
			}
			if number, rest, found := strings.Cut(trimmed, ". "); found && strings.Trim(number, "0123456789") == "" {
				trimmed = rest
			}
			trimmed = strings.NewReplacer("<", "", ">", "", "://", ": ", "\\", "").Replace(trimmed)
			if len(trimmed) >= 20 {
				pool = append(pool, trimmed)
			}
		}
	}
	return pool
})
