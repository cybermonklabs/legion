package blocktexttest

import (
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"unicode/utf8"
)

// Production's block texts, which History's documents of production's shape (shapedDocuments)
// bring the whole fixture near: the raw bytes of a text row at the 50th, 90th and 99th
// percentiles; text rows a version that wrote any; indexed versions a document (466,413 of 63,028
// documents); the share of stored text bytes in rows another row of the same version holds
// (5,196,865 of 12,529,795 bytes in 148 sampled versions); and document_block_texts' bytes a row
// (13,160,087,552 bytes for 10,441,877 rows).
const (
	ProductionTextBytesP50      = 248
	ProductionTextBytesP90      = 1651
	ProductionTextBytesP99      = 10789
	ProductionTextRowsAVersion  = 19.0
	ProductionVersionsADocument = ProductionVersionsPerDocument
	ProductionHeldShare         = 5196865.0 / 12529795
	ProductionTableBytesARow    = 13160087552.0 / 10441877
)

const (
	shapedDocuments = 64
	shapedSections  = 8
	shapedItems     = 4
	shapedLongItems = 34
	shapedLongEvery = 2
)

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

func shapedVersions(document int) int {
	if document < 25 {
		return 7
	}
	return 8
}

func shapedSource(document int) int {
	first := 0
	for _, start := range []int{16, 25, 48} {
		if document >= start {
			first = start
		}
	}
	return first + (document-first)%2
}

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

func shapedLeaf(place string) string {
	return shapedText(place, 115+int(560*math.Pow(shapedUnit(place), 1.6)))
}

func shapedUnit(place string) float64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(place))
	mixed := hash.Sum64()
	mixed = (mixed ^ mixed>>30) * 0xbf58476d1ce4e5b9
	mixed = (mixed ^ mixed>>27) * 0x94d049bb133111eb
	mixed ^= mixed >> 31
	return float64(mixed>>11) / float64(1<<53)
}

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
