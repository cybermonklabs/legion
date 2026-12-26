package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func (w *relationWalk) replicationSetting(s statement, entry *StatementLock, bound *EffectiveLockTimeout) (bool, error) {
	setting := s.tree.GetVariableSetStmt()
	if setting == nil || !strings.EqualFold(setting.GetName(), "session_replication_role") {
		return false, nil
	}
	if setting.GetKind() == pg_query.VariableSetKind_VAR_SET_VALUE && len(setting.GetArgs()) == 1 {
		role := strings.ToLower(setting.GetArgs()[0].GetAConst().GetSval().GetSval())
		if role == "origin" || role == "local" || role == "replica" {
			w.replicationRole = role
			return true, nil
		}
	}
	w.resolutionUnknown = "unresolved session_replication_role: " + firstLine(s.text)
	return true, w.fallback(entry, bound, w.resolutionUnknown)
}

func (w *relationWalk) triggerEnabled(mode string) bool {
	if mode == "D" {
		return false
	}
	if mode == "A" {
		return true
	}
	if w.replicationRole == "replica" {
		return mode == "R"
	}
	return mode != "R"
}

func (w *relationWalk) rememberTriggerModes(s statement) {
	alter := s.tree.GetAlterTableStmt()
	if alter == nil {
		return
	}
	name := relationName(alter.GetRelation())
	for _, node := range alter.GetCmds() {
		cmd := node.GetAlterTableCmd()
		mode, trigger := "", cmd.GetName()
		switch cmd.GetSubtype() {
		case pg_query.AlterTableType_AT_DisableTrig:
			mode = "D"
		case pg_query.AlterTableType_AT_EnableTrig:
			mode = "O"
		case pg_query.AlterTableType_AT_EnableAlwaysTrig:
			mode = "A"
		case pg_query.AlterTableType_AT_EnableReplicaTrig:
			mode = "R"
		case pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_DisableTrigUser:
			mode, trigger = "D", "*"
		case pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser:
			mode, trigger = "O", "*"
		}
		if mode == "" {
			continue
		}
		if w.triggerModes[name] == nil {
			w.triggerModes[name] = map[string]string{}
		}
		if trigger == "*" {
			clear(w.triggerModes[name])
		}
		w.triggerModes[name][trigger] = mode
	}
}

func (w *relationWalk) triggerMode(name, trigger, mode string) string {
	if changed := w.triggerModes[name][trigger]; changed != "" {
		return changed
	}
	if changed := w.triggerModes[name]["*"]; changed != "" {
		return changed
	}
	return mode
}

func triggerColumnsMatch(columns, updated []string, events rowOps) bool {
	return events != updatesRows || len(columns) == 0 || len(updated) == 0 ||
		slices.ContainsFunc(columns, func(column string) bool { return slices.Contains(updated, column) })
}

func (w *relationWalk) triggerEffects(name string, events rowOps, updated []string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if events == updatesRows && len(updated) != 0 {
		before := slices.ContainsFunc(w.triggers[name], func(trigger localLockTrigger) bool {
			return trigger.before && trigger.events&updatesRows != 0 && w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode))
		})
		if w.q != nil && !w.created[name] {
			var catalogBefore bool
			if err := w.q.QueryRow(w.ctx, `select exists(select from pg_trigger t where t.tgrelid=to_regclass($1)
				and not t.tgisinternal and (t.tgtype::int & 18)=18 and t.tgenabled <> 'D'
				and (t.tgenabled='A' or (t.tgenabled='R')=($2='replica')))`, name, w.replicationRole).Scan(&catalogBefore); err != nil {
				return err
			}
			before = before || catalogBefore
		}
		if before {
			updated = nil
		}
	}
	for _, trigger := range w.triggers[name] {
		if trigger.events&events == 0 || !w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode)) || !triggerColumnsMatch(trigger.columns, updated, events) {
			continue
		}
		if err := w.expression(trigger.when, entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.call(trigger.call, entry, bound); err != nil {
			return err
		}
	}
	if w.q == nil || w.created[name] {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select t.tgname::text, t.tgenabled::text, pg_get_triggerdef(t.oid,true), t.tgfoid::text
		from pg_trigger t where t.tgrelid=to_regclass($1) and not t.tgisinternal and (t.tgtype::int & $2::int) <> 0 order by t.oid`, name, triggerMask(events))
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	type storedTrigger struct {
		name, mode, definition, function string
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedTrigger, error) {
		var trigger storedTrigger
		err := row.Scan(&trigger.name, &trigger.mode, &trigger.definition, &trigger.function)
		return trigger, err
	})
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	for _, trigger := range triggers {
		if slices.ContainsFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger.name }) ||
			!w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode)) {
			continue
		}
		statements, ok := parseStatements(trigger.definition)
		if !ok || len(statements) != 1 || statements[0].tree.GetCreateTrigStmt() == nil {
			return w.fallback(entry, bound, "unreadable trigger of "+name)
		}
		node := statements[0].tree.GetCreateTrigStmt()
		if !triggerColumnsMatch(stringNodes(node.GetColumns()), updated, events) {
			continue
		}
		if err := w.expression(node.GetWhenClause(), entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.functionOID(trigger.function, entry, bound); err != nil {
			return err
		}
	}
	return nil
}
