//go:build testhooks

package api

import (
	"fmt"
	"maps"
	"slices"
)

func (p *storedFormatPlaces) place(value any) any {
	switch value := value.(type) {
	case map[string]any:
		placed := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			placed[key] = p.place(value[key])
		}
		return placed
	case []any:
		placed := make([]any, len(value))
		for index, element := range value {
			placed[index] = p.place(element)
		}
		return placed
	case string:
		if _, ok := resultsFixtureTime(value); ok {
			if _, held := p.times[value]; !held {
				p.times[value] = fmt.Sprintf("<time %d>", len(p.times)+1)
			}
			return p.times[value]
		}
		return storedFormatUUID.ReplaceAllStringFunc(value, func(id string) string {
			if _, held := p.ids[id]; !held {
				p.ids[id] = fmt.Sprintf("<id %d>", len(p.ids)+1)
			}
			return p.ids[id]
		})
	default:
		return value
	}
}
