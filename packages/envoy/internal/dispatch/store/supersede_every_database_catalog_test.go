package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

func supersedeRetentionChanges(beforeL, afterL, preN, postN dbcompare.Catalog) []string {
	touched := map[string]bool{}
	for name, fact := range afterL {
		before, present := beforeL[name]
		if !present || before.Definition != fact.Definition {
			for _, table := range fact.Tables {
				touched[table] = true
			}
		}
	}
	for name, fact := range beforeL {
		if _, present := afterL[name]; !present {
			for _, table := range fact.Tables {
				touched[table] = true
			}
		}
	}
	removedColumns := map[string][]int{}
	for name, fact := range preN {
		if _, present := postN[name]; present || fact.Kind != "column" || len(fact.Tables) == 0 {
			continue
		}
		var definition []json.RawMessage
		var position int
		if json.Unmarshal([]byte(fact.Definition), &definition) == nil && len(definition) > 0 &&
			json.Unmarshal(definition[0], &position) == nil {
			removedColumns[fact.Tables[0]] = append(removedColumns[fact.Tables[0]], position)
		}
	}
	changed := map[string]bool{}
	for name, previous := range preN {
		fact, present := postN[name]
		if !present || fact.Definition != previous.Definition {
			if present && previous.Kind == "column" && fact.Kind == "column" && len(previous.Tables) > 0 &&
				dbcompare.ColumnShift(previous.Definition, fact.Definition, removedColumns[previous.Tables[0]]) {
				continue
			}
			changed[name] = true
		}
	}
	for name, fact := range postN {
		if fact.Kind != "constraint" && fact.Kind != "index" && fact.Kind != "trigger" {
			continue
		}
		if previous, present := preN[name]; present && previous.Definition == fact.Definition {
			continue
		}
		if slices.ContainsFunc(fact.Tables, func(table string) bool { return touched[table] }) {
			changed[name] = true
		}
	}
	return slices.Sorted(maps.Keys(changed))
}

func checkSupersedeRetention(pair supersedePairCase, changes []string) error {
	listed := map[string]bool{}
	for _, change := range pair.entry.Changes {
		if change.Name == "" || strings.TrimSpace(change.Reason) == "" {
			return fmt.Errorf("retention for L %s N %s: each changed object needs a name and reason", pair.old.Name, pair.next.Name)
		}
		if listed[change.Name] {
			return fmt.Errorf("retention for L %s N %s: duplicate change %s", pair.old.Name, pair.next.Name, change.Name)
		}
		listed[change.Name] = true
		if pair.proof.changes[change.Name] == nil {
			return fmt.Errorf("retention for L %s N %s: changed object %s has no older-release statement assertion", pair.old.Name, pair.next.Name, change.Name)
		}
	}
	var unlisted []string
	for _, name := range changes {
		if !listed[name] {
			unlisted = append(unlisted, name)
		}
	}
	if len(unlisted) > 0 {
		return fmt.Errorf("retention for L %s N %s: objects removed, changed or added without listing the change: %s", pair.old.Name, pair.next.Name, strings.Join(unlisted, ", "))
	}
	return nil
}
