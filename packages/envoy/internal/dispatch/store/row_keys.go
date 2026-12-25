package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// CopyKeys updates the live parent and target keys of rows below one row of parent, and the rows
// below each row it changes, in q's transaction. RowSecurityClasses defines those relationships.
// Copied words retain the keys stored with them. row names each identifying column and its value.
// Where parent holds no such row, as for a repository that no project owns, the rows below take
// what they hold without it. The caller writes the parent's own key first.
//
// A trigger that copies a key at an insert must lock the parent's row for share, so that the insert
// commits before the parent's key changes, or reads the new key.
func CopyKeys(ctx context.Context, q Queryer, parent string, row map[string]any) error {
	return RowSecurityClasses.copyKeys(ctx, q, parent, row)
}

func (l RowSecurityList) copyKeys(ctx context.Context, q Queryer, parent string, row map[string]any) error {
	return l.copyKeysBelow(parent, row, func(child, statement string, identity []byte) (bool, error) {
		changed := false
		for {
			var stale int64
			if err := q.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)", identity).Scan(&stale); err != nil {
				return false, err
			}
			if stale == 0 {
				return changed, nil
			}
			changed = true
		}
	})
}

// CopyKeysInBatches is CopyKeys in small committed batches, for a parent with more rows below it than
// one transaction should lock. Until it returns, a reader can meet some of those rows under the old
// key. A call that failed is made again.
func (s *Store) CopyKeysInBatches(ctx context.Context, parent string, row map[string]any) error {
	return RowSecurityClasses.copyKeysInBatches(ctx, s, parent, row)
}

func (l RowSecurityList) copyKeysInBatches(ctx context.Context, s *Store, parent string, row map[string]any) error {
	return l.copyKeysBelow(parent, row, func(child, statement string, identity []byte) (bool, error) {
		var place blockPlace
		return true, s.walkBlocks(ctx, blockWalk{
			over:      child,
			load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
			committed: func(reached blockPlace) { place = reached },
			run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
				err = tx.QueryRow(ctx, statement, first, past, identity).Scan(&stale)
				return stale, err
			},
		})
	})
}

func (l RowSecurityList) copyKeysBelow(parent string, row map[string]any, copyTo func(child, statement string, identity []byte) (bool, error)) error {
	table, found := l[parent]
	if !found || !table.Keyed() || table.View || table.PartitionOf != "" {
		return fmt.Errorf("copy keys: %q is not a keyed parent table", parent)
	}
	if len(row) == 0 {
		return fmt.Errorf("copy keys: name the row of %s whose key moved", parent)
	}
	identity, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("name the row of %s whose key moved: %w", parent, err)
	}
	matches := make([]string, 0, len(row))
	for _, column := range slices.Sorted(maps.Keys(row)) {
		name := pgx.Identifier{column}.Sanitize()
		matches = append(matches, `standing.`+name+` = (named.given).`+name)
	}
	rows := `select (coalesce(standing, named.given)).*
		from (select jsonb_populate_record(null::public.` + parent + `, $3::jsonb) as given) named
		left join public.` + parent + ` standing on ` + strings.Join(matches, " and ")

	var below func(parent, rows string, path []string) error
	below = func(parent, rows string, path []string) error {
		path = append(slices.Clone(path), parent)
		for _, child := range slices.Sorted(maps.Keys(l)) {
			table := l[child]
			seen := 0
			for _, passed := range path {
				if passed == child {
					seen++
				}
			}
			if !table.Keyed() || table.Unkeyed || table.View || table.PartitionOf != "" || seen > 1 {
				continue
			}
			for _, from := range slices.Concat(table.Parents, table.Targets) {
				if from.Table != parent || from.Copy {
					continue
				}
				children := `select t.ctid as row_place, t.* from (` + rows + `) p join public.` + child + ` t on ` + from.On
				statement, err := l.keyStatement(child, children, true)
				if err != nil {
					return err
				}
				changed, err := copyTo(child, statement, identity)
				if err != nil {
					return fmt.Errorf("copy the key of a row of %s to %s: %w", parent, child, err)
				}
				if changed {
					if err := below(child, children, path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	return below(parent, rows, nil)
}

func (l RowSecurityList) fillStatement(name string) (string, error) {
	columns := l.KeyColumns(name)
	home := columns[:1]
	if l.HoldsOwner(name) {
		home = columns[:2]
	}
	unfilled := `num_nonnulls(t.` + strings.Join(home, ", t.") + `) = 0`
	if table := l[name]; table.Class == RowSecurityLink {
		unfilled += ` or t.` + table.TargetColumn() + ` is null`
	}
	return l.keyStatement(name, `select t.ctid as row_place, t.* from public.`+name+` t where `+unfilled, false)
}

func (l RowSecurityList) keyStatement(name, rows string, copying bool) (string, error) {
	keys, err := l.keysOfRow(name, copying)
	if err != nil {
		return "", err
	}
	columns := l.KeyColumns(name)
	assignments := make([]string, len(columns))
	for index, column := range columns {
		assignments[index] = column + ` = stale.key_` + column
	}
	return `
		with stale as materialized (
			select t.row_place, k.*
			from (` + rows + `) t
			cross join lateral (` + keys + `) k
			where t.row_place >= $1::tid and t.row_place < $2::tid
				and (t.` + strings.Join(columns, ", t.") + `) is distinct from (k.key_` + strings.Join(columns, ", k.key_") + `)
		), changed as (
			update public.` + name + ` held set ` + strings.Join(assignments, ", ") + `
			from stale
			where held.ctid = stale.row_place
		)
		select count(*) from stale`, nil
}

func (l RowSecurityList) keysOfRow(name string, copying bool) (string, error) {
	table := l[name]
	key, ownerColumn, parties := table.KeyColumn(), `null::text`, `null::text[]`
	holdsOwner := l.HoldsOwner(name)
	var homes []string
	home := func(project, owner, parties, rows string) {
		homes = append(homes, fmt.Sprintf(`select %d as place, %s as project, %s as owner, %s as parties %s`, len(homes), project, owner, parties, rows))
	}
	for _, parent := range table.Parents {
		if copying && parent.Copy {
			owner, persons := ownerColumn, parties
			if holdsOwner {
				owner, persons = `t.owner`, `t.`+table.PartiesColumn()
			}
			home(`t.`+key, owner, persons, ``)
			continue
		}
		above := l[parent.Table]
		if above.Unkeyed {
			return "", fmt.Errorf("%s takes its project from %s, which holds no key yet", name, parent.Table)
		}
		owner, persons := ownerColumn, parties
		if l.HoldsOwner(parent.Table) {
			owner, persons = `p.owner`, `p.`+above.PartiesColumn()
		}
		home(`p.`+above.KeyColumn(), owner, persons, `from public.`+parent.Table+` p where `+parent.On)
	}
	if table.Writer {
		home(`t.`+key, `t.owner`, `t.`+table.PartiesColumn(), ``)
	}
	if table.Owner != "" {
		home(`null::text`, `(`+table.Owner+`)::text`, `'{}'::text[]`, ``)
	}
	selected := `home.project as key_` + key
	if holdsOwner {
		selected += `, case when home.project is null then home.owner end as key_owner,
			case when home.project is null then home.parties end as key_` + table.PartiesColumn()
	}
	if table.Class == RowSecurityLink {
		target, err := l.targetOfRow(name, copying)
		if err != nil {
			return "", err
		}
		selected += `, ` + target + ` as key_` + table.TargetColumn()
	}
	return `select ` + selected + ` from (values (0)) one left join lateral (
		select * from (` + strings.Join(homes, " union all ") + `) homes
		where num_nonnulls(homes.project, homes.owner) > 0 order by homes.place, homes.project limit 1) home on true`, nil
}

func (l RowSecurityList) targetOfRow(name string, copying bool) (string, error) {
	table := l[name]
	targets := make([]string, 0, len(table.Targets)+1)
	if table.EachTarget {
		targets = append(targets, `select 0 as place, unnest(t.`+table.TargetColumn()+`) as project`)
	}
	for _, target := range table.Targets {
		if copying && target.Copy {
			if !table.EachTarget {
				targets = append(targets, fmt.Sprintf(`select %d as place, t.%s as project`, len(targets), table.TargetColumn()))
			}
			continue
		}
		above := l[target.Table]
		if above.Unkeyed {
			return "", fmt.Errorf("%s takes its second project from %s, which holds no key yet", name, target.Table)
		}
		column := above.KeyColumn()
		if target.Second {
			column = above.TargetColumn()
		}
		targets = append(targets, fmt.Sprintf(`select %d as place, p.%s as project from public.%s p where %s`, len(targets), column, target.Table, target.On))
	}
	named := `(` + strings.Join(targets, " union all ") + `) targets where targets.project <> ''`
	if table.EachTarget {
		return `array(select distinct targets.project from ` + named + ` order by targets.project)`, nil
	}
	return `coalesce((select targets.project from ` + named + ` order by targets.place, targets.project limit 1), '')`, nil
}
