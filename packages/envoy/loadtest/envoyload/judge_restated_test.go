package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type storedRow struct {
	part  string
	line  int
	value *jsonNode
}

type readRepeat struct{ read, field *jsonNode }

var errNoRepeat = errors.New("no section of the record repeats a stored row")

func sameValueKey(raw []byte) (string, error) {
	var value any
	err := json.Unmarshal(raw, &value)
	return string(encodedJSON(value)), err
}

func (r *shortRun) findRepeats() error {
	root := r.text.root
	sections := map[string][]*jsonNode{routeProbeRow: {root.member("routes")}}
	for _, name := range []string{"events", "faults", "drives"} {
		section := root.member(name)
		if section == nil {
			continue
		}
		for _, records := range section.kids {
			sections[eventRow] = append(sections[eventRow], records.kids...)
		}
	}
	for _, drives := range nodeKids(root.member("drives")) {
		for _, drive := range drives.kids {
			last := map[string]*jsonNode{}
			for _, read := range nodeKids(drive.member("reads")) {
				last[r.text.text(read.member("name"))] = read.member("value")
			}
			for name, value := range last {
				if field := drive.member(name); field != nil && value != nil && bytes.Equal(r.text.raw(field), r.text.raw(value)) {
					r.repeats = append(r.repeats, readRepeat{read: value, field: field})
				}
			}
		}
	}
	if r.whole.LoadSections == nil || len(r.whole.StoredRows) == 0 {
		return nil
	}
	var stored ObservationParts
	if err := json.Unmarshal(r.whole.StoredRows, &stored); err != nil {
		return err
	}
	unread := map[string][]*jsonNode{}
	for kind, nodes := range sections {
		for _, n := range nodes {
			if n == nil {
				continue
			}
			key, err := sameValueKey(r.text.raw(n))
			if err != nil {
				return err
			}
			unread[kind+key] = append(unread[kind+key], n)
		}
	}
	for _, part := range stored.Parts {
		for i, line := range partLines(r.parts.keptParts[part]) {
			var row workloadEventLineText
			if err := json.Unmarshal(line, &row); err != nil {
				return fmt.Errorf("%s: %w", part, err)
			}
			if _, repeated := sections[row.Kind]; !repeated {
				continue
			}
			key, err := sameValueKey(row.Value)
			if err != nil {
				return err
			}
			found := unread[row.Kind+key]
			if len(found) == 0 {
				return fmt.Errorf("%s line %d: %w", part, i, errNoRepeat)
			}
			unread[row.Kind+key] = found[1:]
			r.rows = append(r.rows, storedRow{part: part, line: i, value: found[0]})
		}
	}
	return nil
}

type workloadEventLineText struct {
	At    json.RawMessage `json:"at"`
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

func nodeKids(n *jsonNode) []*jsonNode {
	if n == nil {
		return nil
	}
	return n.kids
}

func partLines(data []byte) [][]byte {
	return bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
}

func (r *shortRun) repeated(edits []jsonEdit) []jsonEdit {
	var more []jsonEdit
	for _, p := range r.repeats {
		for _, e := range edits {
			if p.read.start <= e.from && e.to <= p.read.end {
				by := p.field.start - p.read.start
				more = append(more, jsonEdit{from: e.from + by, to: e.to + by, with: e.with})
			}
		}
	}
	if len(more) == 0 {
		return edits
	}
	all := slices.Concat(edits, more)
	slices.SortFunc(all, func(a, b jsonEdit) int { return a.from - b.from })
	return slices.CompactFunc(all, func(a, b jsonEdit) bool { return a.from == b.from && a.to == b.to })
}

func (r *shortRun) restated(rec *EndRecord, edits []jsonEdit) (keptParts, error) {
	lines := map[string][][]byte{}
	for _, row := range r.rows {
		if !touches(row.value, edits) {
			continue
		}
		if lines[row.part] == nil {
			lines[row.part] = partLines(r.parts.keptParts[row.part])
		}
		line, err := restatedRow(r.text.data, lines[row.part][row.line], row.value, edits)
		if err != nil {
			return nil, err
		}
		lines[row.part][row.line] = line
	}
	if len(lines) == 0 || rec.LoadSections == nil {
		return nil, nil
	}
	var stored ObservationParts
	if err := json.Unmarshal(rec.StoredRows, &stored); err != nil {
		return nil, err
	}
	parts := maps.Clone(r.parts.keptParts)
	rec.EventParts = slices.Clone(rec.EventParts)
	stored.Count = 0
	stored.Parts = slices.DeleteFunc(slices.Clone(stored.Parts), func(part string) bool {
		data := parts[part]
		if own, changed := lines[part]; changed {
			data = bytes.Join(slices.DeleteFunc(own, func(line []byte) bool { return len(line) == 0 }), []byte("\n"))
			parts[part] = data
			for i, ref := range rec.EventParts {
				if ref.Object == part {
					rec.EventParts[i].Bytes, rec.EventParts[i].SHA256 = uint64(len(data)), sha256Hex(data)
				}
			}
		}
		if len(data) == 0 {
			return true
		}
		stored.Count += len(partLines(data))
		return false
	})
	rec.StoredRows = encodedJSON(stored)
	return parts, nil
}

func restatedRow(record, line []byte, value *jsonNode, edits []jsonEdit) ([]byte, error) {
	for _, e := range edits {
		if e.from <= value.start && value.end <= e.to && e.to-e.from > value.end-value.start {
			return nil, nil
		}
	}
	var row workloadEventLineText
	var values []json.RawMessage
	data := slices.Concat([]byte("["), spliced(record, value.start, value.end, edits), []byte("]"))
	if err := checkJSON("a stored row", data); err != nil {
		return nil, err
	}
	if err := errors.Join(json.Unmarshal(line, &row), json.Unmarshal(data, &values)); err != nil {
		return nil, err
	}
	rows := make([][]byte, len(values))
	for i, one := range values {
		row.Value = one
		rows[i] = encodedJSON(row)
	}
	return bytes.Join(rows, []byte("\n")), nil
}
