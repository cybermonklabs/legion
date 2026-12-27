package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/dispatch/store/supersedecases"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func upgradeSupersedeEntries(source, head []pgmigrate.Migration, recorded versionRows, allowances map[string]supersedecases.Entry) []supersedecases.Entry {
	inSource := make(map[int]bool, len(source))
	for _, migration := range source {
		inSource[migration.Version] = true
	}
	var entries []supersedecases.Entry
	for _, old := range head {
		next, ok := pgmigrate.SupersededBy(head, old)
		if !ok || inSource[next.Version] {
			continue
		}
		_, hasOld := recorded.rows[strconv.Itoa(old.Version)]
		_, hasNext := recorded.rows[strconv.Itoa(next.Version)]
		if !hasOld || hasNext {
			continue
		}
		if entry, ok := allowances[next.Name]; ok {
			entries = append(entries, entry)
		}
	}
	return entries
}

func readUpgradeCatalog(ctx context.Context, databaseURL string) (dbcompare.Catalog, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return dbcompare.ReadCatalog(ctx, conn)
}

func normalizeUpgradeSupersedes(ctx context.Context, databases []string, entries []supersedecases.Entry, releaseCatalog dbcompare.Catalog) error {
	var items []dbcompare.Leftover
	seen := map[string]bool{}
	for _, entry := range entries {
		for _, object := range entry.Objects {
			if seen[object.Name] {
				return fmt.Errorf("duplicate listed leftover %s", object.Name)
			}
			seen[object.Name] = true
			items = append(items, dbcompare.Leftover{Object: object})
		}
	}
	if len(items) == 0 {
		return nil
	}
	var catalogs [2]dbcompare.Catalog
	for i := range catalogs {
		conn, err := connect(ctx, databases[i])
		if err != nil {
			return err
		}
		catalogs[i], err = dbcompare.ReadCatalog(ctx, conn)
		_ = conn.Close(ctx)
		if err != nil {
			return err
		}
	}
	for _, item := range items {
		_, applied := catalogs[0][item.Object.Name]
		_, skipped := catalogs[1][item.Object.Name]
		if applied == skipped {
			return fmt.Errorf("listed leftover %s does not differ between the applied-L and skipped-L databases", item.Object.Name)
		}
	}
	for i, databaseURL := range databases {
		conn, err := connect(ctx, databaseURL)
		if err != nil {
			return err
		}
		var origin func(dbcompare.Leftover, string) error
		if i == 0 {
			origin = func(item dbcompare.Leftover, object string) error {
				if _, present := releaseCatalog[object]; !present {
					return fmt.Errorf("removal of %s also removed %s, which was absent from the release catalog", item.Object.Name, object)
				}
				return nil
			}
		}
		err = dbcompare.RemoveLeftovers(ctx, conn, items, origin)
		_ = conn.Close(ctx)
		if err != nil {
			return err
		}
	}
	return nil
}

func checkUpgradeSequences(ctx context.Context, applied, skipped string, entries []supersedecases.Entry, a, b map[string]*tableRows) (map[column]bool, map[string]bool, error) {
	columns, states := map[column]bool{}, map[string]bool{}
	var listed []supersedecases.SequenceDifference
	for _, entry := range entries {
		listed = append(listed, entry.Baseline.Sequences...)
	}
	if len(listed) == 0 {
		return columns, states, nil
	}
	af, err := readCatalog(ctx, applied)
	if err != nil {
		return nil, nil, err
	}
	bf, err := readCatalog(ctx, skipped)
	if err != nil {
		return nil, nil, err
	}
	for _, sequence := range listed {
		name := strings.TrimPrefix(sequence.Name, "public.")
		if name == "" || strings.TrimSpace(sequence.Reason) == "" {
			return nil, nil, fmt.Errorf("listed sequence %q needs its name and reason", sequence.Name)
		}
		if states[name] {
			return nil, nil, fmt.Errorf("duplicate listed sequence %s", sequence.Name)
		}
		for _, side := range []struct {
			label  string
			facts  catalogFacts
			want   supersedecases.SequenceState
			tables map[string]*tableRows
		}{{"C (applied L)", af, sequence.Applied, a}, {"the fresh database (skipped L)", bf, sequence.Skipped, b}} {
			want := fmt.Sprintf("last_value %d, is_called %t", side.want.LastValue, side.want.IsCalled)
			if got, ok := side.facts.sequences[name]; !ok || got != want {
				return nil, nil, fmt.Errorf("listed sequence %s in %s stands at %s, want %s", sequence.Name, side.label, orAbsent(got, ok), want)
			}
			for _, listedColumn := range sequence.Columns {
				c := column{Schema: listedColumn.Schema, Table: listedColumn.Table, Column: listedColumn.Column}
				table := side.tables[c.tableName()]
				if table == nil {
					return nil, nil, fmt.Errorf("listed sequence %s names missing table %s in %s", sequence.Name, c.tableName(), side.label)
				}
				at := slices.IndexFunc(table.info.columns, func(info columnInfo) bool { return info.name == c.Column })
				if c.Schema == "" || at < 0 {
					return nil, nil, fmt.Errorf("listed sequence %s names missing column %s in %s", sequence.Name, c, side.label)
				}
				for _, r := range table.rows {
					cell := r.cells[at]
					if cell == nil {
						continue
					}
					number, err := strconv.ParseInt(*cell, 10, 64)
					if err != nil || number > side.want.LastValue || (!side.want.IsCalled && number == side.want.LastValue) {
						return nil, nil, fmt.Errorf("listed sequence %s: %s row %s in %s holds %s above or outside its stated position %s", sequence.Name, c, r.key, side.label, cellText(cell), want)
					}
				}
			}
		}
		for _, listedColumn := range sequence.Columns {
			c := column{Schema: listedColumn.Schema, Table: listedColumn.Table, Column: listedColumn.Column}
			if columns[c] {
				return nil, nil, fmt.Errorf("duplicate listed sequence column %s", c)
			}
			columns[c] = true
		}
		states[name] = true
	}
	return columns, states, nil
}

func sequenceNumbersDiffer(a, b map[string]*tableRows, columns []supersedecases.SequenceColumn) bool {
	for _, listed := range columns {
		c := column{Schema: listed.Schema, Table: listed.Table, Column: listed.Column}
		values := func(table *tableRows) []string {
			at := slices.IndexFunc(table.info.columns, func(info columnInfo) bool { return info.name == c.Column })
			read := make([]string, len(table.rows))
			for i, r := range table.rows {
				read[i] = cellText(r.cells[at])
			}
			slices.Sort(read)
			return read
		}
		if !slices.Equal(values(a[c.tableName()]), values(b[c.tableName()])) {
			return true
		}
	}
	return false
}

func applyUpgradeRows(applied, skipped map[string]*tableRows, varying map[column][]key, entries []supersedecases.Entry) error {
	type cell struct {
		column column
		key    key
	}
	absent, stated := map[string]bool{}, map[cell]bool{}
	for _, entry := range entries {
		for _, listed := range entry.Baseline.Rows {
			c := column{Schema: listed.Schema, Table: listed.Table}
			name, k := c.tableName(), keyOf(listed.Key...)
			if listed.Schema == "" || listed.Table == "" || strings.TrimSpace(listed.Reason) == "" {
				return fmt.Errorf("listed row %s %s needs its schema, table and reason", name, k)
			}
			identity := name + " " + string(k)
			oneSided := listed.Applied.Present != listed.Skipped.Present
			if wasOneSided, repeated := absent[identity]; repeated && (oneSided || wasOneSided) {
				return fmt.Errorf("duplicate listed row %s: a row stated absent in one database has no other declaration", identity)
			}
			absent[identity] = oneSided
			names := slices.Sorted(maps.Keys(listed.Applied.Values))
			for _, name := range names {
				c.Column = name
				id := cell{c, k}
				if stated[id] {
					return fmt.Errorf("duplicate listed row %s column %s", identity, name)
				}
				stated[id] = true
			}
			a, b := applied[name], skipped[name]
			if a == nil || b == nil || len(b.info.key) == 0 || len(listed.Key) != len(b.info.key) || !slices.Equal(a.info.columns, b.info.columns) || !slices.Equal(a.info.key, b.info.key) {
				return fmt.Errorf("listed row %s needs matching tables and a complete primary key", identity)
			}
			for _, side := range []struct {
				label string
				table *tableRows
				want  supersedecases.RowState
			}{{"applied-L", a, listed.Applied}, {"skipped-L", b, listed.Skipped}} {
				at, present := side.table.byKey[k]
				if present != side.want.Present || (!present && len(side.want.Values) != 0) {
					return fmt.Errorf("listed row %s in %s has present=%t, want present=%t with %d named values", identity, side.label, present, side.want.Present, len(side.want.Values))
				}
				for _, name := range slices.Sorted(maps.Keys(side.want.Values)) {
					index := slices.IndexFunc(side.table.info.columns, func(info columnInfo) bool { return info.name == name })
					c.Column = name
					if index < 0 || slices.Contains(side.table.info.key, index) || slices.Contains(varying[c], k) {
						return fmt.Errorf("listed row %s names a missing, key or varying column %s", identity, name)
					}
					if cellText(side.table.rows[at].cells[index]) != cellText(side.want.Values[name]) {
						return fmt.Errorf("listed row %s column %s in %s is %s, want %s", identity, name, side.label, cellText(side.table.rows[at].cells[index]), cellText(side.want.Values[name]))
					}
				}
			}
			if oneSided {
				table, want := a, listed.Applied
				if listed.Skipped.Present {
					table, want = b, listed.Skipped
				}
				for i, info := range table.info.columns {
					c.Column = info.name
					if slices.Contains(table.info.key, i) || slices.Contains(varying[c], k) {
						continue
					}
					if _, ok := want.Values[info.name]; !ok {
						return fmt.Errorf("listed row %s omits stable column %s", identity, info.name)
					}
				}
				dropUpgradeRow(table, k)
				continue
			}
			if !listed.Applied.Present || len(listed.Applied.Values) == 0 || len(listed.Applied.Values) != len(listed.Skipped.Values) {
				return fmt.Errorf("listed row %s states no exact value difference", identity)
			}
			for _, name := range names {
				other, ok := listed.Skipped.Values[name]
				if !ok || cellText(listed.Applied.Values[name]) == cellText(other) {
					return fmt.Errorf("listed row %s column %s states no value difference", identity, name)
				}
				index := slices.IndexFunc(a.info.columns, func(info columnInfo) bool { return info.name == name })
				a.rows[a.byKey[k]].cells[index] = b.rows[b.byKey[k]].cells[index]
			}
		}
	}
	return nil
}

func dropUpgradeRow(table *tableRows, k key) {
	at := table.byKey[k]
	table.rows = slices.Delete(table.rows, at, at+1)
	delete(table.byKey, k)
	for i := at; i < len(table.rows); i++ {
		table.byKey[table.rows[i].key] = i
	}
}

func matchUpgradeSequenceRows(applied, skipped map[string]*tableRows, varying map[column][]key, columns map[column]bool) (map[column][]key, map[column][]key, []finding) {
	aVarying := map[column][]key{}
	for c, keys := range varying {
		for _, k := range keys {
			if table := applied[c.tableName()]; table != nil {
				if _, ok := table.byKey[k]; ok {
					aVarying[c] = append(aVarying[c], k)
				}
			}
		}
	}
	bVarying := varying
	var findings []finding
	for _, name := range slices.Sorted(maps.Keys(skipped)) {
		a, b := applied[name], skipped[name]
		if a == nil || !slices.Equal(a.info.columns, b.info.columns) || !slices.Equal(a.info.key, b.info.key) {
			continue
		}
		masked := make([]bool, len(b.info.columns))
		anyMasked := false
		for i, info := range b.info.columns {
			masked[i] = columns[column{Schema: b.info.schema, Table: b.info.name, Column: info.name}]
			anyMasked = anyMasked || masked[i]
		}
		if !anyMasked {
			continue
		}
		for c := range aVarying {
			if c.tableName() == name {
				delete(aVarying, c)
			}
		}
		matches := make([]int, len(a.rows))
		for i := range matches {
			matches[i] = -1
		}
		rowVarying := make([]map[key]bool, len(b.info.columns))
		for i, info := range b.info.columns {
			c := column{Schema: b.info.schema, Table: b.info.name, Column: info.name}
			if len(varying[c]) > 0 {
				keys := make(map[key]bool, len(varying[c]))
				for _, k := range varying[c] {
					keys[k] = true
				}
				rowVarying[i] = keys
			}
		}
		equal := func(ai, bi int) bool {
			for i := range b.info.columns {
				if masked[i] {
					if (a.rows[ai].cells[i] == nil) != (b.rows[bi].cells[i] == nil) {
						return false
					}
					continue
				}
				if !rowVarying[i][b.rows[bi].key] && !sameUpgradeCell(a.rows[ai].cells[i], b.rows[bi].cells[i]) {
					return false
				}
			}
			return true
		}
		var place func(int, []bool) bool
		place = func(bi int, seen []bool) bool {
			for ai := range a.rows {
				if !seen[ai] && matches[ai] < 0 && equal(ai, bi) {
					seen[ai], matches[ai] = true, bi
					return true
				}
			}
			for ai := range a.rows {
				if seen[ai] || !equal(ai, bi) {
					continue
				}
				seen[ai] = true
				if place(matches[ai], seen) {
					matches[ai] = bi
					return true
				}
			}
			return false
		}
		var problems []string
		seen := make([]bool, len(a.rows))
		for bi := range b.rows {
			clear(seen)
			if !place(bi, seen) {
				problems = append(problems, fmt.Sprintf("fresh row %s has no applied-L row with the same non-sequence, non-varying cells", b.rows[bi].key))
			}
		}
		for ai, bi := range matches {
			if bi < 0 {
				problems = append(problems, fmt.Sprintf("applied-L row %s has no fresh row with the same non-sequence, non-varying cells", a.rows[ai].key))
				continue
			}
			for i, info := range b.info.columns {
				c := column{Schema: b.info.schema, Table: b.info.name, Column: info.name}
				if rowVarying[i][b.rows[bi].key] {
					aVarying[c] = append(aVarying[c], a.rows[ai].key)
				}
			}
		}
		for _, problem := range capped(name, problems) {
			findings = append(findings, finding{"rows", problem})
		}
		delete(applied, name)
		delete(skipped, name)
	}
	return aVarying, bVarying, findings
}

func sameUpgradeCell(a, b *string) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func checkUpgradeRows(ctx context.Context, applied, skipped string, varying map[column][]key, found map[column]varyingKind, entries []supersedecases.Entry) (map[string]bool, []finding) {
	if len(entries) == 0 {
		findings := checkKinds(ctx, [][2]string{{"C", applied}, {"the fresh database", skipped}}, varying, found)
		return nil, append(findings, compareRows(ctx, "the fresh database", skipped, "C", applied, varying)...)
	}
	a, err := readTables(ctx, applied)
	if err != nil {
		return nil, []finding{{"rows", err.Error()}}
	}
	b, err := readTables(ctx, skipped)
	if err != nil {
		return nil, []finding{{"rows", err.Error()}}
	}
	columns, states, err := checkUpgradeSequences(ctx, applied, skipped, entries, a, b)
	if err != nil {
		return nil, []finding{{"normalization", err.Error()}}
	}
	if err := applyUpgradeRows(a, b, varying, entries); err != nil {
		return nil, []finding{{"normalization", err.Error()}}
	}
	for _, entry := range entries {
		for _, sequence := range entry.Baseline.Sequences {
			if sequence.Applied == sequence.Skipped && !sequenceNumbersDiffer(a, b, sequence.Columns) {
				return nil, []finding{{"normalization", fmt.Sprintf("listed sequence %s states no position or stored number difference", sequence.Name)}}
			}
		}
	}
	aVarying, bVarying, findings := matchUpgradeSequenceRows(a, b, varying, columns)
	findings = append(findings, checkKinds(ctx, [][2]string{{"C", applied}}, aVarying, found)...)
	findings = append(findings, checkKinds(ctx, [][2]string{{"the fresh database", skipped}}, bVarying, found)...)
	findings = append(findings, compareTableRows(b, a, "the fresh database", "C", varying)...)
	return states, findings
}
