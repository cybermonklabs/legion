package main

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// Output paths distinguish actions and configurations of the same target. Entry ordinals,
// invocation IDs, action digests and cache hits do not identify an action across two runs.
type ranSpawnID struct {
	label, mnemonic, outputs string
}

type ranSpawnKey struct {
	log   *execlog.Log
	spawn *execlog.Spawn
	count int
}

type ranKeys map[ranSpawnID]map[string]*ranSpawnKey

func readRanKeys(dirs []string) (ranKeys, error) {
	keys := ranKeys{}
	for _, dir := range dirs {
		a, err := bep.ReadInvocation(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		for i := range a.Log.Spawns {
			s := &a.Log.Spawns[i]
			key, err := a.Log.InputKey(s)
			if err != nil {
				return nil, fmt.Errorf("%s: target %q spawn %q entry %d: %w", dir, s.TargetLabel, s.Mnemonic, s.Entry, err)
			}
			id := ranSpawnID{s.TargetLabel, s.Mnemonic, ranJSON(s.Outputs)}
			if keys[id] == nil {
				keys[id] = map[string]*ranSpawnKey{}
			}
			if keys[id][key] == nil {
				keys[id][key] = &ranSpawnKey{log: a.Log, spawn: s}
			}
			keys[id][key].count++
		}
	}
	return keys, nil
}

func diffRan(out io.Writer, baseline, current []string) error {
	old, err := readRanKeys(baseline)
	if err != nil {
		return err
	}
	new, err := readRanKeys(current)
	if err != nil {
		return err
	}
	ids := slices.Collect(maps.Keys(old))
	for id := range new {
		if _, ok := old[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b ranSpawnID) int {
		return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.mnemonic, b.mnemonic), cmp.Compare(a.outputs, b.outputs))
	})
	different := false
	for _, id := range ids {
		before, after := old[id], new[id]
		// Cancel equal keys one occurrence at a time, not just one entry per label or key.
		for key, a := range before {
			if b := after[key]; b != nil {
				n := min(a.count, b.count)
				a.count -= n
				b.count -= n
				if b.count == 0 {
					delete(after, key)
				}
			}
			if a.count == 0 {
				delete(before, key)
			}
		}
		if len(before)+len(after) == 0 {
			continue
		}
		different = true
		fmt.Fprintf(out, "target %s spawn %s outputs %s\n", ranJSON(id.label), ranJSON(id.mnemonic), id.outputs)
		// Only a unique residual pair has an unambiguous old/new correspondence.
		// Several remaining actions must be named as missing/extra, never zipped by log order.
		if len(before) == 1 && len(after) == 1 {
			var a, b *ranSpawnKey
			for _, a = range before {
			}
			for _, b = range after {
			}
			if a.count == 1 && b.count == 1 {
				if err := diffRanParts(out, a, b); err != nil {
					return err
				}
				continue
			}
		}
		for side, group := range []map[string]*ranSpawnKey{before, after} {
			for _, key := range slices.Sorted(maps.Keys(group)) {
				s := group[key]
				kind := "missing"
				oldCount, newCount := s.count, 0
				var a, b *ranSpawnKey = s, nil
				if side == 1 {
					kind = "extra"
					oldCount, newCount = 0, s.count
					a, b = nil, s
				}
				fmt.Fprintf(out, "  %s input_key %s count old=%d new=%d\n", kind, key, oldCount, newCount)
				if err := diffRanParts(out, a, b); err != nil {
					return err
				}
			}
		}
	}
	if different {
		return fmt.Errorf("the runs have different spawn input keys or counts")
	}
	fmt.Fprintln(out, "the runs have equal spawn input keys and counts")
	return nil
}

// ranParts decodes only bytes from the canonical encoder. In particular, environment values
// are already SHA-256 digests here. No diagnostic path receives a raw environment value.
func ranParts(s *ranSpawnKey) (map[string]string, error) {
	parts := map[string]string{}
	if s == nil {
		return parts, nil
	}
	data, err := execlog.InputKeyBytes(s.log.KeyParts(s.spawn))
	if err != nil {
		return nil, err
	}
	count := func() uint64 {
		n := binary.BigEndian.Uint64(data)
		data = data[8:]
		return n
	}
	str := func() string {
		n := count()
		v := string(data[:n])
		data = data[n:]
		return v
	}
	str() // The canonical encoding's KeyTag.
	for i, n := uint64(0), count(); i < n; i++ {
		parts[fmt.Sprintf("argument[%d]", i)] = ranJSON(str())
	}
	for _, section := range []struct {
		name         string
		width, keyAt int
	}{{"environment", 2, 0}, {"platform", 2, 0}, {"input", 3, 1}} {
		// Keep all records for a name/path, including multiple kinds at a runfiles path.
		records := map[string][][]string{}
		for i, n := uint64(0), count(); i < n; i++ {
			r := make([]string, section.width)
			for j := range r {
				r[j] = str()
			}
			key := section.name + "[" + ranJSON(r[section.keyAt]) + "]"
			records[key] = append(records[key], r)
		}
		for key, rs := range records {
			parts[key] = ranJSON(rs)
		}
	}
	return parts, nil
}

func diffRanParts(out io.Writer, a, b *ranSpawnKey) error {
	old, err := ranParts(a)
	if err != nil {
		return err
	}
	new, err := ranParts(b)
	if err != nil {
		return err
	}
	keys := slices.Collect(maps.Keys(old))
	for key := range new {
		if _, ok := old[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		before, after := old[key], new[key]
		if before == after {
			continue
		}
		if before == "" {
			before = "null"
		}
		if after == "" {
			after = "null"
		}
		fmt.Fprintf(out, "  %s old=%s new=%s\n", key, before, after)
	}
	return nil
}

// ranJSON quotes diagnostic values, not input keys. All callers pass strings or slices of them.
func ranJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
