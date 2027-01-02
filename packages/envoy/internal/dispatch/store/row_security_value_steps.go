//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func itemLockKey(repository, number string) string {
	return ValueLockKey("pull_request_items", repository+" || '#' || "+number)
}

type namedParent struct {
	stored, created string
	key             []string
}

var parentsNamedInText = map[string]namedParent{
	"artifacts":  {"held.ref_key", "coalesce(new.issue_key, new.project_key) || '/' || new.slug", []string{"id"}},
	"components": {"held.project_key || '/' || held.id", "new.project_key || '/' || new.id", []string{"project_key", "id"}},
	"issues":     {"held.key", "new.key", []string{"key"}},
	"projects":   {"held.key", "new.key", []string{"key"}},
}

func (l RowSecurityList) stampValueSteps(name string) (string, error) {
	table := l[name]
	var looked []string
	read := []string{}
	take := func(sql string) error {
		columns, err := columnsRead(sql, "t")
		read = append(read, columns...)
		return err
	}
	finds := func(edge RowSecurityParent) bool { return edge.Table == "pull_request_items" && edge.Late }
	if table.SourceRule && slices.ContainsFunc(table.edges(), finds) {
		if table.PullRequests == "" {
			return "", fmt.Errorf("row security: %s finds an item by its number and does not say in PullRequests which numbers it holds, so its stamp cannot take their locks", name)
		}
		repository := ItemRepositorySQL(table.repository())
		looked = append(looked, "select 0 as place, "+itemLockKey(repository, "named.number")+" as key from (select "+listedPullRequestNumber+
			" as number from jsonb_array_elements("+table.PullRequests+") listed(number)) named where named.number > 0 and not exists (select from public.pull_request_items item where item.repo = "+
			repository+" and item.number = named.number)")
		if err := take(repository + " " + table.PullRequests); err != nil {
			return "", err
		}
	}
	for _, edge := range table.edges() {
		if edge.Value == "" {
			continue
		}
		if err := take(edge.Value); err != nil {
			return "", err
		}
		parent, named := parentsNamedInText[edge.Table]
		if !named {
			return "", fmt.Errorf("row security: %s finds a row of %s by a value, and no insert of one takes the lock on it", name, edge.Table)
		}
		missing := "select 1 as place, " + ValueLockKey(edge.Table, "named.value") + " as key from (select " + edge.Value +
			" as value) named where not exists (select from public." + edge.Table + " held where " + parent.stored + " = named.value)"
		if !slices.Contains(looked, missing) {
			looked = append(looked, missing)
		}
	}
	if len(looked) == 0 {
		return "", nil
	}
	locks := sharedValueLocks("select distinct place, key from (" + strings.Join(looked, " union all ") + ") looked where key is not null order by place, key")
	slices.Sort(read)
	return "if was_unfilled or tg_op = 'INSERT' or " + changedColumns(slices.Compact(read)) + " then\n  " + locks + "\nend if;\n", nil
}

const itemValueLocks = "20270102100005_item_value_locks"

// ItemValueLockMigration renders the triggers by which a new item, and a new document, component or project, wait for each
// row that looked for it (stampValueSteps). The trigger of a new issue comes with the item claims.
func ItemValueLockMigration() RowSecurityMigration {
	triggers := ValueLockTriggerSQL("pull_request_items", "new.repo || '#' || new.number", "repo", "number")
	parents := []string{"pull_request_items"}
	for _, parent := range slices.Sorted(maps.Keys(parentsNamedInText)) {
		if parent == "issues" {
			continue
		}
		triggers += ValueLockTriggerSQL(parent, parentsNamedInText[parent].created, parentsNamedInText[parent].key...)
		parents = append(parents, parent)
	}
	var down strings.Builder
	for _, parent := range parents {
		fmt.Fprintf(&down, "drop trigger %[1]s_value_lock on public.%[1]s;\ndrop function public.%[1]s_value_lock();\n", parent)
	}
	return RowSecurityMigration{
		Name: itemValueLocks,
		Up: `-- A row that names an item, a document, a component or a project that is not stored takes a shared lock on that name.
-- The insert of it takes the lock alone, so it waits for such a row and then gives it its keys. The table lock lets every open
-- insert end first: one from before these triggers would take no lock.
set local lock_timeout = '500ms';
lock table public.` + strings.Join(parents, ", public.") + ` in share row exclusive mode nowait;
` + triggers,
		Down: "set local lock_timeout = '500ms';\n" + down.String() + forgetsVersion(itemValueLocks),
	}
}
