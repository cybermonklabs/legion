package generate

import (
	"crypto/sha256"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// Namer finds the names of each request the recorder records.
type Namer struct {
	rows  map[string]sidebyside.Change
	named map[string]bool
	alike map[[sha256.Size]byte][]string
}

// Wrote reads the rows a request wrote, whose ids a later request can name. A row that a trigger
// writes can hold the id of the row that fired it, as a queue's does, and the change log can hold it
// first; such rows are alike but for the id, so an id names the row that a statement wrote itself.
func (n *Namer) Wrote(rows []sidebyside.Change) {
	if n.rows == nil {
		n.rows = map[string]sidebyside.Change{}
	}
	for _, row := range rows {
		key, held := idOf(row)
		if !held {
			continue
		}
		n.order(key, row)
		if made, known := n.rows[key]; !known || row.Depth < made.Depth {
			n.rows[key] = row
		}
	}
}

func (n *Namer) order(key string, row sidebyside.Change) {
	if n.alike == nil {
		n.alike = map[[sha256.Size]byte][]string{}
	}
	likeness := likenessOf(row)
	n.alike[likeness] = append(n.alike[likeness], key)
}

func likenessOf(row sidebyside.Change) [sha256.Size]byte {
	var held map[string]json.RawMessage
	if json.Unmarshal(row.New, &held) != nil {
		return sha256.Sum256([]byte(row.Table + string(row.New)))
	}
	delete(held, "id")
	columns := slices.Sorted(maps.Keys(held))
	var text strings.Builder
	text.WriteString(row.Table)
	for _, column := range columns {
		text.WriteString("\n" + column + "=")
		text.Write(held[column])
	}
	return sha256.Sum256([]byte(sidebyside.Generated.ReplaceAllStringFunc(text.String(), func(found string) string {
		if sidebyside.Generated.FindStringSubmatch(found)[sidebyside.Generated.SubexpIndex("time")] != "" {
			return ""
		}
		return found
	})))
}

func idOf(row sidebyside.Change) (string, bool) {
	if row.Op != "INSERT" {
		return "", false
	}
	var held struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(row.New, &held) != nil {
		return "", false
	}
	var text string
	if json.Unmarshal(held.ID, &text) == nil {
		return text, sidebyside.Generated.FindString(text) == text && text != ""
	}
	named := slices.ContainsFunc(sidebyside.NumberMembers, func(member sidebyside.NumberMember) bool { return member.Table == row.Table })
	return numbered(row.Table, string(held.ID)), named
}

func numbered(table, number string) string { return table + "#" + number }

// Names answers the name of each row whose id the line names and no line before it did. A
// replay's own rows hold their ids on every side, so it names none of them.
func (n *Namer) Names(request sidebyside.Request) []sidebyside.Name {
	if n.named == nil {
		n.named = map[string]bool{}
	}
	for _, row := range request.Replay {
		if key, held := idOf(row); held && row.Depth == 1 {
			n.named[key] = true
			n.order(key, row)
		}
	}
	var names []sidebyside.Name
	name := func(key, value string) {
		if row, held := n.rows[key]; held && !n.named[key] {
			n.named[key] = true
			alike := n.alike[likenessOf(row)]
			names = append(names, sidebyside.Name{Value: value, Table: row.Table, Row: row.New, Place: slices.Index(alike, key), Alike: len(alike)})
		}
	}
	read := func(text string) {
		for _, id := range sidebyside.Generated.FindAllString(text, -1) {
			name(id, id)
		}
	}
	read(request.Target)
	for _, values := range request.Header {
		for _, value := range values {
			read(value)
		}
	}
	read(string(request.Body))
	for _, row := range request.Replay {
		read(string(row.Old))
		read(string(row.New))
	}
	if request.State != nil {
		if state, err := json.Marshal(request.State); err == nil {
			read(string(state))
		}
	}
	for _, member := range sidebyside.NumberMembers {
		for _, found := range member.Written.FindAllSubmatch(request.Body, -1) {
			name(numbered(member.Table, string(found[2])), string(found[2]))
		}
	}
	return names
}
