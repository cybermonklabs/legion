package store

import (
	"slices"

	"github.com/jackc/pgx/v5"
)

type RowSecurityTable struct {
	Key              string
	Parties          string
	CustomKeyColumns []string
	CopyChanges      []string
	EachTarget       bool
	Activated        bool
}

func (t RowSecurityTable) Keyed() bool { return t.Key != "" }

func (t RowSecurityTable) HasTargets() bool { return t.EachTarget }

func (t RowSecurityTable) KeyColumn() string { return t.Key }

func (t RowSecurityTable) PartiesColumn() string { return t.Parties }

func (t RowSecurityTable) TargetColumn() string { return "target_project_key" }

type RowSecurityList map[string]RowSecurityTable

func (l RowSecurityList) HoldsOwner(name string) bool { return l[name].Parties != "" }

var RowSecurityClasses RowSecurityList

func RowSecurityKeyCheck(classes RowSecurityList, name string) (checkName, expression string, ok bool) {
	table, found := classes[name]
	if !found || !table.Keyed() || len(table.CustomKeyColumns) != 0 {
		return "", "", false
	}
	key := pgx.Identifier{table.KeyColumn()}.Sanitize()
	expression = key + " is not null and " + key + " <> ''"
	if classes.HoldsOwner(name) {
		parties := pgx.Identifier{table.PartiesColumn()}.Sanitize()
		expression = "num_nonnulls(" + key + ", owner) = 1 and (" + key + " is null or (" + key + " <> '' and " + parties + " is null)) and (owner is null or (owner <> '' and " + parties + " is not null))"
	}
	if table.HasTargets() {
		target := pgx.Identifier{table.TargetColumn()}.Sanitize()
		expression = "(" + expression + ") and " + target + " is not null and target_owner_required is not null and target_parties is not null"
		if table.EachTarget {
			expression += " and array_position(" + target + ", null) is null and not ('' = any(" + target + "))"
		}
	}
	if known := liveRowSecuritySourcesKnown(name, table, ""); known != "" {
		expression = "(" + expression + ") and " + known
	}
	return name + "_row_security_key_check", expression, true
}

func liveRowSecuritySourcesKnown(name string, table RowSecurityTable, alias string) string {
	if name != "messages" || !slices.Contains(table.CopyChanges, "undelivered_event_ids") {
		return ""
	}
	if alias != "" {
		alias += "."
	}
	return "(coalesce(" + alias + "author ->> 'kind', '') <> 'system' or coalesce(" + alias + "author ->> 'id', '') <> 'dispatch-outbox' or (" +
		alias + "undelivered_role is not null and " + alias + "undelivered_event_ids is not null))"
}
