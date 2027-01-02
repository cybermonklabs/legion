package store

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func lockAtOnce(mode string, tables []string) string {
	leading := []string{"events", "artifacts"}
	ordered := slices.Clone(tables)
	slices.SortFunc(ordered, func(left, right string) int {
		rank := func(name string) int {
			if at := slices.Index(leading, name); at >= 0 {
				return at
			}
			return len(leading)
		}
		return cmp.Or(cmp.Compare(rank(left), rank(right)), strings.Compare(left, right))
	})
	ordered = slices.Compact(ordered)
	for index, name := range ordered {
		ordered[index] = pgx.Identifier{"public", name}.Sanitize()
	}
	return "lock table " + strings.Join(ordered, ",\n  ") + "\n  in " + mode + " mode nowait;\n"
}

var installedTrigger = regexp.MustCompile(`(?m)^create (?:or replace )?(?:constraint )?trigger [^;]*? on (?:public\.)?(\w+)\b[^;]*;\n`)

var (
	migrationOpening = regexp.MustCompile(`\A(?:--[^\n]*\n|set local [^\n]*\n)*`)
	functionStart    = regexp.MustCompile(`(?m)^(create|alter) (?:or replace )?function (?:public\.)?(\w+)`)
)

func functionsAhead(sql string, replaced []string) (added, rest string) {
	starts := functionStart.FindAllStringSubmatchIndex(sql, -1)
	if len(starts) == 0 {
		return "", sql
	}
	rest = sql[:starts[0][0]]
	for index, start := range starts {
		end := len(sql)
		if index+1 < len(starts) {
			end = starts[index+1][0]
		}
		if part := sql[start[0]:end]; sql[start[2]:start[3]] == "alter" || slices.Contains(replaced, sql[start[4]:start[5]]) {
			rest += part
		} else {
			added += part
		}
	}
	return added, rest
}

func triggersAtOnce(sql string) string {
	var tables []string
	var triggers strings.Builder
	rest := installedTrigger.ReplaceAllStringFunc(sql, func(trigger string) string {
		tables = append(tables, installedTrigger.FindStringSubmatch(trigger)[1])
		triggers.WriteString(trigger)
		return ""
	})
	if len(tables) == 0 {
		return sql
	}
	opening := migrationOpening.FindString(rest)
	return opening + lockAtOnce("share row exclusive", tables) + rest[len(opening):] + triggers.String()
}

func (l RowSecurityList) partitioned(name string) bool {
	for _, table := range l {
		if table.PartitionOf == name {
			return true
		}
	}
	return false
}

func (l RowSecurityList) readsStopped(wait string, tables []string, sql string) string {
	if len(tables) == 1 && !l.partitioned(tables[0]) {
		return "set local lock_timeout = '" + wait + "';\n" + sql
	}
	return "set local lock_timeout = '500ms';\n" + lockAtOnce("access exclusive", tables) + sql
}

const migrationVersion = "20060102150405"

type tableStage struct {
	Step, First, Other string
	Wait               string
	About, AboutOther  string
}

func (l RowSecurityList) tableMigrations(stage tableStage, parts map[string]string) ([]RowSecurityMigration, error) {
	first, err := time.Parse(migrationVersion, stage.First)
	if err != nil {
		return nil, fmt.Errorf("row security: the first version of %s: %w", stage.Step, err)
	}
	sql := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		if parts[name] != "" {
			sql[cmp.Or(l[name].PartitionOf, name)] += parts[name]
		}
	}
	var alone, others []string
	for _, name := range slices.Sorted(maps.Keys(sql)) {
		if busyTable(name) || l[name].View || l.partitioned(name) {
			alone = append(alone, name)
		} else {
			others = append(others, name)
		}
	}
	slices.SortStableFunc(alone, func(left, right string) int { return cmp.Compare(busyRank(left), busyRank(right)) })
	var migrations []RowSecurityMigration
	add := func(version, file, about string, tables ...string) {
		var changes strings.Builder
		for _, name := range tables {
			changes.WriteString(sql[name])
		}
		migrations = append(migrations, RowSecurityMigration{Name: version + "_" + stage.Step + "_" + file,
			Up: "-- " + about + "\n" + l.readsStopped(stage.Wait, tables, changes.String())})
	}
	for index, name := range alone {
		add(first.Add(time.Duration(index)*time.Second).Format(migrationVersion), name, fmt.Sprintf(stage.About, name), name)
	}
	if len(others) != 0 && stage.Other == "" {
		return nil, fmt.Errorf("row security: %s has no file for several tables, and busy_tables.txt does not name %s", stage.Step, strings.Join(others, ", "))
	}
	if len(others) != 0 {
		add(stage.Other, "other", stage.AboutOther, others...)
	}
	return migrations, nil
}
