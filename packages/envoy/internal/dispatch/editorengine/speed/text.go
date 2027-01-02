package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

var errOutside = errors.New("outside the window")

type block struct {
	Block json.RawMessage `json:"block"`
	Size  int             `json:"size"`
}

type went struct {
	R []int `json:"r,omitempty"`
	M []int `json:"m,omitempty"`
}

type commit struct {
	Raw json.RawMessage
	Map went
}

func (c *commit) UnmarshalJSON(raw []byte) error {
	c.Raw = bytes.Clone(raw)
	return json.Unmarshal(raw, &struct {
		Map *went `json:"map"`
	}{&c.Map})
}

func (c commit) MarshalJSON() ([]byte, error) { return c.Raw, nil }

func (w went) place(pos, assoc int) int {
	if len(w.M) == 3 {
		from, to, target := w.M[0], w.M[1], w.M[2]
		size, at := to-from, target
		if target >= to {
			at = target - size
		}
		if pos > from && pos < to {
			return at + pos - from
		}
		rest := pos
		if pos >= to {
			rest = pos - size
		}
		if rest > at || (rest == at && assoc > 0) {
			return rest + size
		}
		return rest
	}
	diff := 0
	for i := 0; i < len(w.R); i += 3 {
		start, old, size := w.R[i], w.R[i+1], w.R[i+2]
		if start > pos {
			break
		}
		if pos <= start+old {
			side := assoc
			if old > 0 && pos == start {
				side = -1
			} else if old > 0 && pos == start+old {
				side = 1
			}
			if side < 0 {
				return start + diff
			}
			return start + diff + size
		}
		diff += size - old
	}
	return pos + diff
}

func (w went) changed() [][2]int {
	if len(w.M) == 3 {
		from, to, target := w.M[0], w.M[1], w.M[2]
		if target >= to {
			return [][2]int{{from, from}, {target - (to - from), target}}
		}
		return [][2]int{{target, target + to - from}, {to, to}}
	}
	var out [][2]int
	diff := 0
	for i := 0; i < len(w.R); i += 3 {
		start, old, size := w.R[i], w.R[i+1], w.R[i+2]
		out = append(out, [2]int{start + diff, start + diff + size})
		diff += size - old
	}
	return out
}

func touched(since []commit, at [][2]int) [][2]int {
	out := make([][2]int, 0, len(at)+len(since))
	out = append(out, at...)
	for _, one := range since {
		for i, place := range out {
			out[i] = [2]int{one.Map.place(place[0], -1), one.Map.place(place[1], 1)}
		}
		out = append(out, one.Map.changed()...)
	}
	return out
}

type entry struct{ from, to, size int }

const gapMost = 2

func window(blocks []block, since []commit, at [][2]int) []entry {
	places := touched(since, at)
	wanted := make([]bool, len(blocks))
	starts := make([]int, len(blocks)+1)
	for i, one := range blocks {
		starts[i+1] = starts[i] + one.Size
	}
	for _, place := range places {
		low, high := 0, len(blocks)
		for low < high {
			if mid := (low + high) / 2; starts[mid+1] < place[0] {
				low = mid + 1
			} else {
				high = mid
			}
		}
		for i := max(0, low-1); i < len(blocks); i++ {
			wanted[i] = true
			if starts[i] > place[1] {
				break
			}
		}
	}
	var out []entry
	for i := 0; i < len(blocks); {
		if wanted[i] {
			out = append(out, entry{i, i + 1, 0})
			i++
			continue
		}
		end := i
		for end < len(blocks) && !wanted[end] {
			end++
		}
		if size := starts[end] - starts[i]; size > gapMost {
			out = append(out, entry{i, end, size})
		} else {
			for ; i < end; i++ {
				out = append(out, entry{i, i + 1, 0})
			}
		}
		i = end
	}
	return out
}

func whole(blocks []block) []entry {
	out := make([]entry, len(blocks))
	for i := range blocks {
		out[i] = entry{i, i + 1, 0}
	}
	return out
}

func appendBlocks(out []byte, blocks []block, entries []entry) []byte {
	out = append(out, '[')
	for i, one := range entries {
		if i > 0 {
			out = append(out, ',')
		}
		if one.size > 0 {
			out = append(append(append(out, `{"gap":`...), strconv.Itoa(one.size)...), '}')
		} else {
			out = append(out, blocks[one.from].Block...)
		}
	}
	return append(out, ']')
}

func request(blocks []byte, version int, batch, since, ids []byte) []byte {
	out := make([]byte, 0, len(blocks)+len(batch)+len(since)+len(ids)+100)
	out = append(out, `{"op":"steps","version":`...)
	out = strconv.AppendInt(out, int64(version), 10)
	out = append(append(out, `,"batch":`...), batch...)
	out = append(append(out, `,"since":`...), since...)
	out = append(append(out, `,"ids":`...), ids...)
	out = append(append(out, `,"blocks":`...), blocks...)
	return append(out, '}')
}

type answer struct {
	Error *struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
	} `json:"error"`
	Outside string            `json:"outside"`
	Version int               `json:"version"`
	Steps   []commit          `json:"steps"`
	Blocks  []json.RawMessage `json:"blocks"`
	Results []struct {
		Key string `json:"key"`
		Way string `json:"way"`
		Why string `json:"why"`
	} `json:"results"`
	Times map[string]float64 `json:"times"`
}

func readAnswer(text string) (answer, error) {
	var out answer
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return out, err
	}
	if out.Error != nil {
		return out, fmt.Errorf("the editor's code: %s\n%s", out.Error.Message, out.Error.Stack)
	}
	if out.Outside != "" {
		return out, fmt.Errorf("%w: %s", errOutside, out.Outside)
	}
	return out, nil
}

func (a answer) apply(blocks []block, entries []entry) ([]block, int, error) {
	out := make([]block, 0, len(blocks)+len(a.Blocks))
	changed := 0
	for _, raw := range a.Blocks {
		if raw[0] == '[' {
			var run [2]int
			if err := json.Unmarshal(raw, &run); err != nil {
				return nil, 0, err
			}
			out = append(out, blocks[entries[run[0]].from:entries[run[1]-1].to]...)
			continue
		}
		var one block
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, 0, err
		}
		out = append(out, one)
		changed++
	}
	return out, changed, nil
}
