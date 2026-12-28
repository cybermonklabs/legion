package store

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The classes as declared: a package variable is set before any init runs.
var zzDeclared = cloneRowSecurityClasses(RowSecurityClasses)

func zzEdges(edges []RowSecurityParent, whole bool) map[string]bool {
	set := map[string]bool{}
	for _, edge := range edges {
		key := fmt.Sprintf("%s on [%s] second=%t copy=%t", edge.Table, strings.Join(strings.Fields(edge.On), " "), edge.Second, edge.Copy)
		if whole {
			key += fmt.Sprintf(" required=[%s] late=%t when=[%s]", edge.Required, edge.Late, edge.LateWhen)
		}
		set[key] = true
	}
	return set
}

func zzCompare(t *testing.T, stage string, before, after RowSecurityList) {
	tables, lost, changed := 0, 0, 0
	for _, name := range slices.Sorted(maps.Keys(before)) {
		tables++
		if _, found := after[name]; !found {
			t.Logf("ZZ %s | %s | the table is gone", stage, name)
			lost++
			continue
		}
		old, now := reflect.ValueOf(before[name]), reflect.ValueOf(after[name])
		for index := range old.NumField() {
			field := old.Type().Field(index)
			if field.Type == reflect.TypeOf([]RowSecurityParent(nil)) {
				olds, news := old.Field(index).Interface().([]RowSecurityParent), now.Field(index).Interface().([]RowSecurityParent)
				short, whole := zzEdges(news, false), zzEdges(news, true)
				for _, edge := range olds {
					one := []RowSecurityParent{edge}
					for key := range zzEdges(one, false) {
						if !short[key] {
							lost++
							t.Logf("ZZ LOST %s | %s | %s | %s", stage, name, field.Name, key)
							continue
						}
						for key := range zzEdges(one, true) {
							if !whole[key] {
								changed++
								t.Logf("ZZ NARROWED %s | %s | %s | %s", stage, name, field.Name, key)
							}
						}
					}
				}
				if len(olds) == 0 && len(news) != 0 || len(news) > len(olds) {
					t.Logf("ZZ added %s | %s | %s | %d to %d", stage, name, field.Name, len(olds), len(news))
				}
				continue
			}
			before, after := fmt.Sprintf("%v", old.Field(index)), fmt.Sprintf("%v", now.Field(index))
			if before != after && !old.Field(index).IsZero() {
				t.Logf("ZZ VALUE %s | %s | %s | %.200s -> %.200s", stage, name, field.Name, before, after)
			}
		}
	}
	added := 0
	for name := range after {
		if _, found := before[name]; !found {
			added++
			t.Logf("ZZ new table %s | %s", stage, name)
		}
	}
	t.Logf("ZZ SUM %s: %d tables, %d sources lost, %d narrowed, %d tables new", stage, tables, lost, changed, added)
}

func TestZZClasses(t *testing.T) {
	zzCompare(t, "declared->content init", zzDeclared, contentMigrationRegistry)
	zzCompare(t, "content init->all inits", contentMigrationRegistry, RowSecurityClasses)
	zzCompare(t, "all inits->contentSQLRegistry", contentMigrationRegistry, contentSQLRegistry())
	zzCompare(t, "all inits->contentFinalRegistry", RowSecurityClasses, contentFinalRegistry())
	zzCompare(t, "all inits->beforeSessionTuples", RowSecurityClasses, beforeSessionTuples(RowSecurityClasses))
	surfaces := map[string]bool{}
	for _, table := range RowSecurityClasses {
		surfaces[table.Surface] = true
	}
	for _, surface := range slices.Sorted(maps.Keys(surfaces)) {
		classes := cloneRowSecurityClasses(RowSecurityClasses)
		RegisterRowSecuritySurface(classes, surface)
		zzCompare(t, "all inits->surface "+surface, RowSecurityClasses, classes)
	}
	// A control: a target that a change replaces has to show.
	classes := cloneRowSecurityClasses(RowSecurityClasses)
	table := classes["messages"]
	table.Targets = table.Targets[1:]
	classes["messages"] = table
	zzCompare(t, "CONTROL one target of messages taken away", RowSecurityClasses, classes)
}
