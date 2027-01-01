package docs

import (
	"sort"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func actorKey(actor model.Actor) string {
	return actor.Kind + "\x00" + actor.ID
}

func mergeAuthor(authors map[string]model.Actor, actor model.Actor) {
	key := actorKey(actor)
	if held, merged := authors[key]; merged {
		actor.Proven = actor.Proven && held.Proven
	}
	authors[key] = actor
}

func mergeAuthors(authors, from map[string]model.Actor) {
	for _, actor := range from {
		mergeAuthor(authors, actor)
	}
}

func actorSlice(actors map[string]model.Actor) []model.Actor {
	keys := make([]string, 0, len(actors))
	for key := range actors {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]model.Actor, 0, len(keys))
	for _, key := range keys {
		result = append(result, actors[key])
	}
	return result
}
