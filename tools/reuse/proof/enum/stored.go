package enum

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/reuse"
)

func (w *Walker) pools() [][]candidate {
	pools := slices.Clone(w.singles)
	return append(pools, w.pairs[0], w.pairs[1], w.classes[0], w.classes[1], w.classes[2])
}

func (w *Walker) checkStoredForm() error {
	byID := map[reuse.RecordID]reuse.Record{}
	for _, pool := range w.pools() {
		records := make([]reuse.Record, 0, len(pool))
		for _, c := range pool {
			records = append(records, c.record)
			held, taken := byID[c.record.ID]
			if taken {
				if !sameRecord(held, c.record) {
					return fmt.Errorf("two records of the bound share the identity %s:\n%+v\n%+v", held.ID, held, c.record)
				}
				continue
			}
			byID[c.record.ID] = c.record
			if err := storesUnchanged(c.record); err != nil {
				return err
			}
		}
		if err := setKeeps(records); err != nil {
			return err
		}
	}
	for _, kind := range kinds {
		for _, bad := range w.refused[kind] {
			if data, err := reuse.EncodeRecord(bad, decided); err == nil {
				return fmt.Errorf("a record that must be refused was written to the stored form: %s", data)
			}
		}
	}
	return checkNames(w.holding[reuse.UnitTest])
}

func setKeeps(records []reuse.Record) error {
	unreadable := []string{"unreadable.json"}
	for name, set := range map[string]reuse.RecordSet{
		"RecordSetOf":   reuse.RecordSetOf(records...),
		"RecordSetFrom": reuse.RecordSetFrom(records, unreadable),
	} {
		held := set.Records()
		if len(held) != len(records) {
			return fmt.Errorf("%s holds %d records of %d", name, len(held), len(records))
		}
		for i, rec := range held {
			if !sameRecord(rec, records[i]) {
				return fmt.Errorf("%s holds %+v at place %d, where %+v was put", name, rec, i, records[i])
			}
		}
	}
	from := reuse.RecordSetFrom(records, unreadable)
	if !slices.Equal(from.Unreadable(), unreadable) {
		return fmt.Errorf("RecordSetFrom names %q as the records it could not read, not %q", from.Unreadable(), unreadable)
	}
	if of := reuse.RecordSetOf(records...); len(of.Unreadable()) != 0 {
		return fmt.Errorf("RecordSetOf names %q as records it could not read", of.Unreadable())
	}
	edited := slices.Clone(records)
	names := slices.Clone(unreadable)
	set := reuse.RecordSetFrom(edited, names)
	names[0] = "edited after the set was made"
	for i := range edited {
		edited[i] = reuse.Record{}
	}
	if len(set.Unreadable()) == 0 || set.Unreadable()[0] != unreadable[0] || !sameRecord(set.Records()[0], records[0]) {
		return fmt.Errorf("a record set changed when its caller edited the slices it was given: %+v", set)
	}
	return nil
}

func storesUnchanged(rec reuse.Record) error {
	data, err := reuse.EncodeRecord(rec, decided)
	if err != nil {
		return fmt.Errorf("a record of the bound does not encode: %w", err)
	}
	decoded, added, err := reuse.DecodeRecord(data)
	if err != nil {
		return fmt.Errorf("a record of the bound does not decode: %w", err)
	}
	if !sameRecord(decoded, rec) || !added.Equal(decided) {
		return fmt.Errorf("a record changed in its stored form: %+v at %s, not %+v at %s", decoded, added, rec, decided)
	}
	return nil
}

func checkNames(rec reuse.Record) error {
	unit := reuse.Unit{Kind: reuse.UnitTest, Name: []string{`a|b`, `c\d`, ``, `|\`, `e`}}
	const name = `test|a\|b|c\\d||\|\\|e`
	if unit.String() != name {
		return fmt.Errorf("the unit %q is named %q, not %q", unit, unit.String(), name)
	}
	parsed, err := reuse.ParseUnit(name)
	if err != nil || !sameUnit(parsed, unit) {
		return fmt.Errorf("the name %q reads back as (%q, %v), not %q", name, parsed, err, unit)
	}
	for _, refused := range []string{``, `test`, `nothing|a`, `test|a\`} {
		if parsed, err := reuse.ParseUnit(refused); err == nil {
			return fmt.Errorf("the name %q was read as the unit %q", refused, parsed)
		}
	}
	record, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	at, err := json.Marshal(decided.Format(time.RFC3339))
	if err != nil {
		return err
	}
	form := func(version int, record, at string) string {
		return fmt.Sprintf(`{"version":%d,"record":%s,"added":%s}`, version, record, at)
	}
	if _, _, err := reuse.DecodeRecord([]byte(form(reuse.RecordFormat, string(record), string(at)))); err != nil {
		return fmt.Errorf("a stored form of the bound does not decode: %w", err)
	}
	for _, refused := range []string{
		`{`,
		form(reuse.RecordFormat+1, string(record), string(at)),
		form(reuse.RecordFormat, strings.Replace(string(record), `"r0"`, `"r1"`, 1), string(at)),
		form(reuse.RecordFormat, string(record), `"no moment"`),
	} {
		if _, _, err := reuse.DecodeRecord([]byte(refused)); err == nil {
			return fmt.Errorf("a stored form that must be refused was read: %s", refused)
		}
	}
	return nil
}
