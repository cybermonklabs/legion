package nativeclient

import (
	"encoding/json"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestHeard(t *testing.T) {
	out, err := os.Create(os.Getenv("HEARD"))
	if err != nil {
		t.Skip("no file to write to")
	}
	defer out.Close()
	n, _ := strconv.Atoi(os.Getenv("ORDERS"))
	lines := json.NewEncoder(out)
	starts, rare := followStarts(), map[string]int{"the host saves": 4, "the host puts it off": 3, "the host ends the session": 6}
	names := slices.Sorted(maps.Keys(starts))
	events := append(slices.Clone(followEvents), "the list is answered", "the list is answered", "the list is answered", "an earlier list is answered", "time passes")
	for _, text := range strings.Fields(os.Getenv("SEEDS")) {
		seed, _ := strconv.ParseUint(text, 10, 64)
		for i := range n {
			r := rand.New(rand.NewPCG(seed, uint64(i)))
			order := slices.Clone(starts[names[r.IntN(len(names))]])
			w, begun := replayFollows(order)
			for range 4 + r.IntN(20) {
				e := events[r.IntN(len(events))]
				one := rare[e]
				if one > 0 && r.IntN(one) != 0 {
					continue
				}
				if w.wrong != "" {
					break
				}
				if w.happens(e) {
					order = append(order, e)
				} else {
					order = append(order, "-"+e)
				}
			}
			calls := len(w.calls)
			if w.wrong == "" {
				w.settles()
			}
			_ = lines.Encode(map[string]any{"seed": seed, "i": i, "begun": begun, "order": order, "wrong": w.wrong, "heard": w.heard, "calls": calls, "topics": w.disk.saved.topics})
		}
	}
}
