package humadoc

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

var writtenFirst = []string{"name", "in", "style", "description", "default", "headers", "content", "required", "schema"}

func encodeEntry(key string, value any) (json.RawMessage, error) {
	if key == "schema" || strings.HasPrefix(key, "x-") {
		return json.Marshal(value)
	}
	switch value := value.(type) {
	case map[string]any:
		written := &object{}
		for _, name := range slices.SortedFunc(maps.Keys(value), byWritten) {
			held, err := encodeEntry(name, value[name])
			if err != nil {
				return nil, err
			}
			written.members = append(written.members, member{name: name, value: held})
		}
		return written.encode(), nil
	case []any:
		written := make([]json.RawMessage, len(value))
		for index, each := range value {
			var err error
			if written[index], err = encodeEntry("", each); err != nil {
				return nil, err
			}
		}
		return json.Marshal(written)
	}
	return json.Marshal(value)
}

func byWritten(a, b string) int {
	rank := func(key string) int {
		if at := slices.Index(writtenFirst, key); at >= 0 {
			return at
		}
		return len(writtenFirst)
	}
	return cmp.Or(rank(a)-rank(b), strings.Compare(a, b))
}
