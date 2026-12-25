package store

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

// IndexLifecycleName encodes a catalog schema and index name for lifecycle lists. Ordinary
// schema.name entries keep their existing spelling; other names use a JSON pair.
func IndexLifecycleName(schema, index string) string {
	if plainIndexName(schema) && plainIndexName(index) {
		return schema + "." + index
	}
	encoded, _ := json.Marshal([2]string{schema, index})
	return string(encoded)
}

// ParseIndexLifecycleName reads an ordinary schema.name entry or a JSON pair without changing
// either catalog name.
func ParseIndexLifecycleName(entry string) (schema, index string, ok bool) {
	if strings.HasPrefix(strings.TrimSpace(entry), "[") {
		var names []string
		if err := json.Unmarshal([]byte(entry), &names); err != nil || len(names) != 2 || names[0] == "" || names[1] == "" {
			return "", "", false
		}
		return names[0], names[1], true
	}
	schema, index, ok = strings.Cut(entry, ".")
	return schema, index, ok && plainIndexName(schema) && plainIndexName(index)
}

func plainIndexName(name string) bool {
	if name == "" {
		return false
	}
	return !strings.ContainsAny(name, ".,\"[]#") && strings.IndexFunc(name, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func indexListed(list []string, schema, index string) bool {
	return slices.ContainsFunc(list, func(entry string) bool {
		s, n, ok := ParseIndexLifecycleName(entry)
		return ok && s == schema && n == index
	})
}

func (s *Store) noLongerOwedIndexNames() (schemas, names []string) {
	for _, entry := range s.noLongerOwedIndexes() {
		if schema, index, ok := ParseIndexLifecycleName(entry); ok {
			schemas = append(schemas, schema)
			names = append(names, index)
		}
	}
	return schemas, names
}

func (r retiredIndex) lifecycleName(name string) string {
	return IndexLifecycleName(r.schema, name)
}
