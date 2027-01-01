package specgraph

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type Unit struct {
	ID      string   `json:"id" input:"nonzero"`
	Serves  []string `json:"serves" input:"present: [] serves no statement"`
	Needs   []string `json:"needs" input:"present: [] needs no unit"`
	WaitsOn []string `json:"waits_on" input:"present: [] waits on no statement"`
}

func unitsFault(units []Unit) string {
	ids := make(map[string]bool, len(units))
	for i, u := range units {
		if u.ID == "" {
			return fmt.Sprintf("unit %d has no id", i+1)
		}
		if !text.HasWordRune(u.ID) {
			return fmt.Sprintf("unit %d: its id has no letter and no digit, so it names no unit", i+1)
		}
		if ids[u.ID] {
			return fmt.Sprintf("unit %s is in the list two times", quoted(u.ID))
		}
		ids[u.ID] = true
		for _, list := range []struct {
			member, what string
			ids          []string
		}{{"serves", "statement", u.Serves}, {"needs", "unit", u.Needs}, {"waits_on", "statement", u.WaitsOn}} {
			if list.ids == nil {
				return fmt.Sprintf("unit %s: it sets no %s; a unit with none sets an empty list", quoted(u.ID), list.member)
			}
			for _, id := range list.ids {
				if !text.HasWordRune(id) {
					return fmt.Sprintf("unit %s: %s holds %s, which names no %s", quoted(u.ID), list.member, quoted(id), list.what)
				}
			}
		}
	}
	return ""
}

func WaitCycle(units []Unit) ([]string, error) {
	if fault := unitsFault(units); fault != "" {
		return nil, errors.New("specgraph: " + fault)
	}
	servedBy := map[string][]string{}
	for _, u := range units {
		for _, s := range u.Serves {
			servedBy[s] = append(servedBy[s], u.ID)
		}
	}
	edges := make(map[string][]edge, len(units))
	for _, u := range units {
		for _, needed := range u.Needs {
			edges[u.ID] = append(edges[u.ID], edge{to: needed})
		}
		for _, s := range u.WaitsOn {
			for _, server := range servedBy[s] {
				edges[u.ID] = append(edges[u.ID], edge{to: server, relation: s})
			}
		}
	}
	loops := findLoops(edges)
	if len(loops) == 0 {
		return nil, nil
	}
	cycle := make([]string, 0, len(loops[0]))
	for _, step := range loops[0] {
		if step != "" {
			cycle = append(cycle, step)
		}
	}
	return cycle, nil
}
